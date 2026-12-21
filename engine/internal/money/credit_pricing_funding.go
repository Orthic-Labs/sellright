package money

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// How much of a redeemed account credit is still spent on an order, proven from the redemption and every restoration
// posted since. This is the reading half of account-credit/edit-funding.ts; current pricing cannot be proven without it.

const (
	invalidRedemption = "INVALID_REDEMPTION"
	ambiguousHistory  = "AMBIGUOUS_HISTORY"
)

// fundingRefusal is a proof that failed, as opposed to malformed input that raised another error.
type fundingRefusal struct{ code, message string }

func (e *fundingRefusal) Error() string { return e.message }

func funded(ok bool, code, message string) {
	if !ok {
		throwErr(&fundingRefusal{code, message})
	}
}

type fundingState struct {
	remaining, returned          *jsObject
	redeemed, restored, retained float64
}

func (s *fundingState) value() *jsObject {
	return newObject("remaining", s.remaining, "returnedIndexes", s.returned, "redeemed", s.redeemed, "restored", s.restored, "retained", s.retained)
}

// isReturned is state.returnedIndexes[line]?.includes(index).
func (s *fundingState) isReturned(line string, index any) bool {
	a, ok := s.returned.get(line).(*jsArray)
	return ok && slices.Contains(a.items, index)
}

func isCredit(v any) bool { return isCents(v, false) }

func isUUID(v any) bool { return uuidShape.MatchString(text(v)) }

func creditSum(values []any, code string) float64 {
	n := number(total(values, ""))
	funded(isCredit(n), code, "Credit sum exceeds integer cents")
	return n
}

// flat is Object.values(v).flat().
func flat(v any) []any {
	var out []any
	for _, k := range objectKeys(v) {
		if a, ok := get(v, k).(*jsArray); ok {
			out = append(out, a.items...)
		} else {
			out = append(out, get(v, k))
		}
	}
	return out
}

// creditDigest identifies a stored snapshot or a frozen refund.
func creditDigest(v any) string {
	if isUndefined(v) {
		throwErr(&StackError{"ERR_INVALID_ARG_TYPE", "The \"data\" argument must be of type string or an instance of Buffer, TypedArray, or DataView. Received undefined"})
	}
	return sha(serialUTF16(v))
}

func originalUnitID(redemptionID, lineID, index any) string {
	return "original:" + text(redemptionID) + ":" + text(lineID) + ":" + text(index)
}

var unitNumber = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

func isUnitNumber(s string) bool {
	n, ok := jsnum.Number(s)
	return unitNumber.MatchString(s) && ok && isSafeInteger(n)
}

func isImportedUnitID(id any, lineID any) bool {
	s, _ := id.(string)
	p := strings.Split(s, ":")
	return len(p) == 4 && p[0] == "vendure" && digestShape.MatchString(p[1]) && p[2] == lineID && isUnitNumber(p[3])
}

func isEditUnitID(id any, lineID any) bool {
	s, _ := id.(string)
	p := strings.Split(s, ":")
	return len(p) == 4 && p[0] == "edit" && uuidShape.MatchString(p[1]) && p[2] == lineID && isUnitNumber(p[3])
}

func isIndex(v any) bool { return isSafeInteger(v) && number(v) >= 0 }

func readUnitReturns(metadata any) *jsObject {
	var raw any = undefinedValue{}
	if isObject(metadata) {
		raw = get(metadata, "creditUnitReturns")
	}
	if isUndefined(raw) {
		return nil
	}
	hashed := func(v any) bool { s, ok := v.(string); return ok && digestShape.MatchString(s) }
	r, ok := raw.(*jsObject)
	if !ok || (r.get("version") != 1.0 && r.get("version") != 2.0) || !isString(r.get("redemptionId")) || !hashed(r.get("snapshotDigest")) ||
		!isArray(r.get("lines")) || !isString(r.get("requestDigest")) || (r.get("version") == 2.0 && !hashed(r.get("snapshotHash"))) {
		throw("Invalid frozen refund unit identity")
	}
	v2 := r.get("version") == 2.0
	lines, units := map[any]bool{}, map[any]bool{}
	for _, line := range r.get("lines").(*jsArray).items {
		if !isObject(line) || !isString(get(line, "orderLineId")) || lines[get(line, "orderLineId")] || !isArray(get(line, "positions")) ||
			!isArray(get(line, "originalIndexes")) || !isArray(get(line, "creditCents")) {
			throw("Invalid frozen refund unit vectors")
		}
		lineID := get(line, "orderLineId")
		positions, indexes, cents := get(line, "positions").(*jsArray).items, get(line, "originalIndexes").(*jsArray).items, get(line, "creditCents").(*jsArray).items
		var originals []any
		unfunded := false
		for p, i := range indexes {
			if i != nil {
				originals = append(originals, i)
			} else if p < len(cents) && cents[p] != 0.0 {
				unfunded = true
			}
		}
		if len(positions) == 0 || len(positions) != len(indexes) || len(positions) != len(cents) || !all(positions, isIndex) || distinct(positions) != len(positions) ||
			!all(indexes, func(i any) bool { return i == nil || isIndex(i) }) || distinct(originals) != len(originals) || !all(cents, isCredit) || unfunded {
			throw("Invalid frozen refund unit vectors")
		}
		if v2 {
			ids, okIDs := get(line, "unitIds").(*jsArray)
			economics, okEconomics := get(line, "unitEconomics").(*jsArray)
			if !okIDs || !okEconomics || len(ids.items) != len(positions) || len(economics.items) != len(positions) {
				throw("Frozen refund lacks stable unit custody")
			}
			if v := get(line, "presentUnitIds"); !isUndefined(v) {
				present, ok := v.(*jsArray)
				if !ok || distinct(present.items) != len(present.items) || !all(present.items, func(id any) bool { return isString(id) && slices.Contains(ids.items, id) }) {
					throw("Invalid frozen physical unit membership")
				}
			}
			for p, id := range ids.items {
				e, index := economics.items[p], indexes[p]
				named := isImportedUnitID(id, lineID) || isEditUnitID(id, lineID)
				if index != nil {
					named = id == originalUnitID(r.get("redemptionId"), lineID, index)
				}
				if !isString(id) || units[id] || !named || !isObject(e) || !isCredit(get(e, "net")) || !isCredit(get(e, "gross")) || !isCredit(get(e, "cashRefundGross")) {
					throw("Invalid frozen stable unit identity or economics")
				}
				units[id] = true
			}
		}
		lines[lineID] = true
	}
	base := newObject("version", r.get("version"), "redemptionId", r.get("redemptionId"), "snapshotDigest", r.get("snapshotDigest"), "lines", r.get("lines"))
	if v2 {
		base.set("snapshotHash", r.get("snapshotHash"))
	}
	if creditDigest(base) != r.get("requestDigest") {
		throw("Frozen refund unit digest differs")
	}
	return r
}

func readRefundEvidence(refund any) *jsObject {
	frozen := readUnitReturns(get(refund, "metadata"))
	if frozen == nil {
		return nil
	}
	actual := items(get(refund, "lines"), "refund.lines.map")
	ids := map[any]bool{}
	for _, l := range actual {
		ids[get(l, "orderLineId")] = true
	}
	lines := frozen.get("lines").(*jsArray).items
	matches := func(line any) bool {
		return some(actual, func(a any) bool {
			return get(a, "orderLineId") == get(line, "orderLineId") && get(a, "quantity") == path(line, "positions", "length") &&
				(frozen.get("version") != 2.0 || get(a, "amount") == total(get(line, "unitEconomics").(*jsArray).items, "cashRefundGross"))
		})
	}
	if len(ids) != len(actual) || len(lines) != len(actual) || !all(lines, matches) {
		throw("Frozen refund unit closure differs from refund lines")
	}
	return frozen
}

const (
	editRestore = "account_credit.edit_restore"
	unitRestore = "account_credit.unit_restore"
)

func restorationKey(e *jsObject) string {
	if e.get("type") == editRestore {
		return "edit:" + text(e.get("editId")) + ":credit:" + text(e.get("redemptionId")) + ":line:" + text(e.get("orderLineId")) + ":" + text(e.get("cause"))
	}
	id := text(path(e, "operation", "id"))
	if path(e, "operation", "kind") == "refund" {
		return "refund:" + id + ":line:" + text(e.get("orderLineId"))
	}
	return "manual:" + id
}

// restorationEnvelope returns nil for a row from before envelopes existed.
func restorationEnvelope(row any) *jsObject {
	allocation := get(row, "allocation")
	if allocation == nil {
		return nil
	}
	v, err := parseValue([]byte(text(allocation)))
	funded(err == nil, ambiguousHistory, "Unreadable restoration allocation")
	raw, ok := v.(*jsObject)
	if !ok {
		return nil
	}
	kind := raw.get("type")
	if t := text(kind); t != editRestore && t != unitRestore {
		s, isText := kind.(string)
		funded(!isText || !strings.HasPrefix(s, "account_credit."), ambiguousHistory, "Unsupported account-credit restoration provenance")
		return nil
	}
	units, hasUnits := raw.get("units").(*jsArray)
	hasUnits = hasUnits && len(units.items) > 0
	if kind == unitRestore {
		op, ok := raw.get("operation").(*jsObject)
		valid := raw.get("version") == 1.0 && raw.get("cause") == "quantity_return" && ok
		if valid {
			id, isText := op.get("id").(string)
			k := text(op.get("kind"))
			valid = (k == "refund" || k == "manual_return") && isText && id != "" && jsnum.Len(id) <= 153 && (op.get("kind") != "refund" || uuidShape.MatchString(id)) && hasUnits
		}
		funded(valid, ambiguousHistory, "Invalid unit-restoration operation provenance")
		return raw
	}
	cause, digest := text(raw.get("cause")), raw.get("requestDigest")
	funded(raw.get("version") == 1.0 && (cause == "quantity_return" || cause == "unit_correction") && isString(raw.get("editId")) && isUUID(raw.get("editId")) &&
		isString(digest) && digestShape.MatchString(text(digest)) && hasUnits, ambiguousHistory, "Invalid versioned restoration provenance")
	return raw
}

type unitChange struct {
	before, after  float64
	quantityReturn bool
}

func readFundingState(redemption, history any, complete any) *fundingState {
	funded(truthy(redemption) && get(redemption, "kind") == "REDEEM" && get(redemption, "status") == "POSTED" && isUUID(get(redemption, "id")) &&
		isString(get(redemption, "orderId")) && isUUID(get(redemption, "orderId")) && isUUID(get(redemption, "accountCreditId")) && isCredit(get(redemption, "amount")) &&
		number(get(redemption, "amount")) > 0 && get(redemption, "delta") == -number(get(redemption, "amount")) && isObject(get(redemption, "operationalAllocation")),
		invalidRedemption, "Proven POSTED redemption & native order allocation required")
	amount := number(get(redemption, "amount"))
	original := get(redemption, "operationalAllocation").(*jsObject)
	funded(len(original.names) > 0, invalidRedemption, "Missing full redemption allocation")
	for _, line := range original.keys() {
		units, ok := original.get(line).(*jsArray)
		funded(uuidShape.MatchString(line) && ok && len(units.items) > 0 && all(units.items, isCredit), invalidRedemption, "Invalid immutable native-line unit vector")
	}
	funded(creditSum(flat(original), invalidRedemption) == amount, invalidRedemption, "Full allocation differs from redemption amount")
	const h = ambiguousHistory
	rows, ok := history.(*jsArray)
	funded(complete == true && ok, h, "Complete restoration history required")
	state := &fundingState{remaining: clone(original).(*jsObject), returned: newObject(), redeemed: amount}
	unitsOf := func(o *jsObject, line string) []any { return o.get(line).(*jsArray).items }
	for _, line := range original.keys() {
		state.returned.set(line, list())
	}
	type legacyGroup struct {
		quantity float64
		amounts  []any
	}
	type modernRow struct {
		row      any
		envelope *jsObject
	}
	ids, keys, legacy := map[any]bool{}, map[any]bool{}, newOrdered[*legacyGroup]()
	var modern []modernRow
	for _, row := range rows.items {
		line, isLine := maybe(row, "orderLineId").(string)
		funded(truthy(row) && filled(get(row, "id")) && !ids[get(row, "id")] && filled(get(row, "idempotencyKey")) && !keys[get(row, "idempotencyKey")] &&
			get(row, "kind") == "RESTORE" && get(row, "status") == "POSTED" && get(row, "orderId") == get(redemption, "orderId") &&
			get(row, "accountCreditId") == get(redemption, "accountCreditId") && get(row, "relatedTransactionId") == get(redemption, "id") &&
			isLine && original.has(line) && isCredit(get(row, "amount")) && get(row, "delta") == get(row, "amount"),
			h, "Restoration identity, native line or posted amount is unproven")
		ids[get(row, "id")], keys[get(row, "idempotencyKey")] = true, true
		if e := restorationEnvelope(row); e != nil {
			modern = append(modern, modernRow{row, e})
			continue
		}
		quantity := get(row, "quantity")
		funded(isSafeInteger(quantity) && number(quantity) > 0, h, "Unversioned monetary restoration requires reconciliation")
		if !legacy.has(line) {
			legacy.set(line, &legacyGroup{})
		}
		g := legacy.m[line]
		g.quantity += number(quantity)
		g.amounts = append(g.amounts, get(row, "amount"))
	}
	for _, line := range legacy.keys {
		g, units := legacy.m[line], unitsOf(original, line)
		funded(isSafeInteger(g.quantity) && g.quantity <= float64(len(units)) && creditSum(g.amounts, h) == creditSum(units[:int(g.quantity)], h), h, "Legacy restoration fails frozen prefix proof")
		returned := list()
		for i := range int(g.quantity) {
			returned.items = append(returned.items, float64(i))
			unitsOf(state.remaining, line)[i] = 0.0
		}
		state.returned.set(line, returned)
	}
	transitions, editDigests := map[string][]unitChange{}, map[any]any{}
	for _, m := range modern {
		row, e := m.row, m.envelope
		units := e.get("units").(*jsArray).items
		isReturn := e.get("cause") == "quantity_return"
		quantity := 0.0
		if isReturn {
			quantity = float64(len(units))
		}
		lineID := get(row, "orderLineId")
		funded(e.get("redemptionId") == get(redemption, "id") && e.get("orderId") == get(redemption, "orderId") && e.get("accountCreditId") == get(redemption, "accountCreditId") &&
			e.get("orderLineId") == lineID && get(row, "idempotencyKey") == restorationKey(e) && get(row, "quantity") == quantity, h, "Envelope & restoration row differ")
		line, refundID := lineID.(string), get(row, "refundId")
		if e.get("type") == unitRestore {
			linked := isNullish(refundID)
			if path(e, "operation", "kind") == "refund" {
				linked = refundID == path(e, "operation", "id")
			}
			funded(linked, h, "Restoration operation differs from refund linkage")
		} else {
			funded(isNullish(refundID), h, "Edit restoration cannot carry refund linkage")
			known, seen := editDigests[e.get("editId")]
			funded(!seen || known == e.get("requestDigest"), h, "Edit has conflicting request digests")
			editDigests[e.get("editId")] = e.get("requestDigest")
		}
		seen := map[any]bool{}
		projected := list()
		for _, u := range units {
			ok := isObject(u) && isIndex(get(u, "index")) && number(get(u, "index")) < float64(len(unitsOf(original, line))) && !seen[get(u, "index")] && isCredit(get(u, "before")) && isCredit(get(u, "after"))
			var before, after float64
			if ok {
				before, after = number(get(u, "before")), number(get(u, "after"))
				ok = after <= before && (isReturn && after == 0 || !isReturn && after < before) && !state.isReturned(line, get(u, "index"))
			}
			funded(ok, h, "Invalid, duplicate or legacy-returned unit index")
			index := get(u, "index")
			seen[index] = true
			key := line + ":" + text(index)
			transitions[key] = append(transitions[key], unitChange{before, after, isReturn})
			projected.items = append(projected.items, before-after)
		}
		funded(creditSum(projected.items, h) == get(row, "amount") && serialUTF16(orUndefinedText(get(row, "operationalAllocation"))) == serialUTF16(newObject(line, projected)), h, "Restoration allocation does not conserve cents")
	}
	// Before and after amounts prove the chronology without timestamps.
	for _, line := range original.keys() {
		for index, unit := range unitsOf(original, line) {
			chain := transitions[line+":"+strconv.Itoa(index)]
			slices.SortStableFunc(chain, func(a, b unitChange) int {
				return cmp.Or(cmp.Compare(b.before, a.before), cmp.Compare(boolInt(a.quantityReturn), boolInt(b.quantityReturn)))
			})
			current, returned := number(unit), false
			for _, edge := range chain {
				funded(!returned && edge.before == current, h, "Unit restoration chain has a gap, overlap or double consumption")
				current, returned = edge.after, edge.quantityReturn
			}
			if len(chain) > 0 {
				unitsOf(state.remaining, line)[index] = current
			}
			if returned {
				a := state.returned.get(line).(*jsArray)
				a.items = append(a.items, float64(index))
			}
		}
	}
	amounts := make([]any, len(rows.items))
	for i, row := range rows.items {
		amounts[i] = get(row, "amount")
	}
	state.restored, state.retained = creditSum(amounts, h), creditSum(flat(state.remaining), h)
	funded(state.restored+state.retained == amount, h, "Full redemption conservation failed")
	for _, line := range state.returned.keys() {
		slices.SortStableFunc(unitsOf(state.returned, line), func(a, b any) int { return cmp.Compare(number(a), number(b)) })
	}
	return state
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// orUndefinedText keeps an absent value from comparing equal to null.
func orUndefinedText(v any) any {
	if isUndefined(v) {
		return "undefined"
	}
	return v
}
