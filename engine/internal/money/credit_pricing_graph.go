package money

import (
	"math"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// The proof behind current prices of an order edited after an account credit was redeemed on it
// (money/current-credit-pricing.ts). A version 2 snapshot is accepted only when the whole chain that produced it, from
// placement through each activated edit row, recomputes to the same bytes. Values stay unconverted here; see
// snapshot_value.go.

func current(ok bool, message string) {
	if !ok {
		throw("Invalid current credit pricing: %s", message)
	}
}

func currentCents(v any, negative bool) float64 {
	current(isCents(v, negative), "integer cents")
	return v.(float64) + 0
}

func currentSum(xs []any) float64 { return currentCents(total(xs, ""), true) }

func currentRound(n float64) float64 { return currentCents(jsnum.Round(n), false) }

// pricingDigest is the hash over keys in localeCompare order; creditDigest orders them by code unit.
func pricingDigest(v any) string { return sha(serial(v)) }

func sameSerial(a, b any) bool { return serial(a) == serial(b) }

func currentFunding(e any) *fundingState {
	s, refusal := tryFundingState(get(e, "redemption"), get(e, "history"), get(e, "historyComplete"))
	if refusal != nil {
		current(false, refusal.message)
	}
	return s
}

func historyDigest(history []any) string { return pricingDigest(restoreFacts(history)) }

func linesOf(s any) []any { return items(get(s, "lines"), "s.lines.map") }

func lineID(l any) string { return text(get(l, "orderLineId")) }

func intOf(v any) int { return int(number(v)) }

// ordinaryUnits recovers the unrounded unit prices from the producer's exact facts. Rounded totals cannot give them.
func ordinaryUnits(s any, producer any) map[string]exactUnit {
	lines := linesOf(s)
	current(isObject(producer) && len(objectKeys(producer)) == len(lines), "ordinary producer line closure")
	out := map[string]exactUnit{}
	for _, l := range lines {
		p := get(producer, lineID(l))
		quantity := number(get(l, "quantity"))
		current(truthy(p) && currentCents(get(p, "sourceAdjustmentTotal"), true) <= 0 &&
			currentCents(get(p, "sourceAdjustmentDivisor"), false) == max(quantity, number(get(l, "placedQuantity"))), "ordinary producer divisor/adjustment")
		price := number(get(l, "unitListPrice"))
		if quantity != 0 {
			price += number(get(p, "sourceAdjustmentTotal")) / number(get(p, "sourceAdjustmentDivisor"))
		}
		current(price >= 0, "ordinary unit below zero")
		factor := 1 + number(get(l, "taxRateBps"))/10000
		u := exactUnit{price, float64(price * factor)}
		if truthy(get(l, "priceIncludesTax")) {
			u = exactUnit{price / factor, price}
		}
		current(currentRound(float64(u.net*quantity)) == get(l, "lineNet") && currentRound(float64(u.gross*quantity)) == get(l, "lineGross") &&
			currentRound(u.gross) == get(l, "proratedUnitPriceWithTax"), "ordinary unrounded pricing provenance")
		out[lineID(l)] = u
	}
	return out
}

func (u exactUnit) basis(name any) float64 {
	if name == "gross" {
		return u.gross
	}
	return u.net
}

func hasCredit(s any) bool {
	return truthy(get(s, "selectedCredit")) || some(items(get(s, "applied"), "s.applied.some"), func(a any) bool { return get(a, "kind") == "account_credit" })
}

func includes(v any, x any) bool {
	a, ok := v.(*jsArray)
	return ok && slices.Contains(a.items, x)
}

// optionIncludes is v?.includes(x): an option of the wrong type is an error, never "not consumed".
func optionIncludes(v any, x any, name string) bool {
	if s, ok := v.(string); ok {
		return strings.Contains(s, text(x))
	}
	return !isNullish(v) && slices.Contains(items(v, name+"?.includes"), x)
}

// fundingTargets is what each unit may keep of the original credit under new ordinary prices, before restorations are
// planned. options holds consumedPositions, sourceCustody, liveDetachedAllocation and consumedUnitIds.
func fundingTargets(ordinary, indexes, basis, producer any, options *jsObject) *jsArray {
	s := strictSnapshot(ordinary, "s")
	current(!hasCredit(s), "ordinary pricing contains credit")
	current(oneOf(basis, "net", "gross"), "credit basis")
	units := ordinaryUnits(s, producer)
	lines := linesOf(s)
	current(truthy(indexes) && len(objectKeys(indexes)) == len(lines), "identity line closure")
	out := list()
	for _, l := range lines {
		id := lineID(l)
		mapped, ok := get(indexes, id).(*jsArray)
		current(ok && float64(len(mapped.items)) == get(l, "quantity"), "identity quantity")
		targets := list()
		for position, index := range mapped.items {
			t := newObject("originalIndex", index)
			if optionIncludes(maybe(options.get("consumedPositions"), id), float64(position), "options.consumedPositions?.[l.orderLineId]") {
				t.set("consumed", true)
			}
			t.set("maximumCredit", currentCents(math.Floor(units[id].basis(basis)), false))
			targets.items = append(targets.items, t)
		}
		if custody := options.get("sourceCustody"); !isNullish(custody) {
			for position, unit := range items(orElse(path(custody, "detached", id), list()), "detached.map") {
				t := newObject("originalIndex", get(unit, "originalIndex"), "unitId", get(unit, "unitId"))
				if optionIncludes(options.get("consumedUnitIds"), get(unit, "unitId"), "options.consumedUnitIds") {
					t.set("consumed", true)
				}
				t.set("maximumCredit", currentCents(orElse(maybe(maybe(options.get("liveDetachedAllocation"), id), numberText(float64(position), "")), 0.0), false))
				targets.items = append(targets.items, t)
			}
		}
		out.items = append(out.items, newObject("orderLineId", get(l, "orderLineId"), "units", targets))
	}
	return out
}

func detachedOf(custody any) any { return orElse(maybe(custody, "detached"), newObject()) }

func allocationFor(sold any, indexes any, state *fundingState, custody any) *jsObject {
	current(isObject(indexes) && float64(len(objectKeys(indexes))) == get(sold, "length"), "identity line closure")
	lines := items(sold, "s.lines.map")
	used := map[string]map[any]bool{}
	valid := func(line string, index any) bool {
		return isIndex(index) && state.remaining.has(line) && number(index) < number(path(state.remaining, line, "length")) && !used[line][index]
	}
	allocation := newObject()
	for _, l := range lines {
		id := lineID(l)
		mapped, ok := get(indexes, id).(*jsArray)
		current(ok && float64(len(mapped.items)) == get(l, "quantity"), "identity quantity")
		used[id] = map[any]bool{}
		units := list()
		for _, index := range mapped.items {
			if index == nil {
				units.items = append(units.items, 0.0)
				continue
			}
			current(valid(id, index), "invalid, duplicate or transferred original index")
			used[id][index] = true
			units.items = append(units.items, at(state.remaining.get(id), intOf(index)))
		}
		allocation.set(id, units)
	}
	detached := detachedOf(custody)
	for _, line := range objectKeys(detached) {
		current(used[line] != nil, "detached source line outside ordinary closure")
		for _, unit := range each(get(detached, line), "units") {
			index := get(unit, "originalIndex")
			if index == nil {
				continue
			}
			current(valid(line, index), "duplicate or invalid detached original index")
			used[line][index] = true
		}
	}
	for _, line := range state.remaining.keys() {
		for i := range state.remaining.get(line).(*jsArray).items {
			current(state.isReturned(line, float64(i)) || used[line][float64(i)], "unmapped surviving original index")
		}
	}
	current(currentSum(append(flat(allocation), flat(detachedAllocation(custody, state))...)) == state.retained, "current funding conservation")
	return allocation
}

func detachedAllocation(custody any, state *fundingState) *jsObject {
	out := newObject()
	detached := detachedOf(custody)
	for _, line := range objectKeys(detached) {
		cents := list()
		for _, unit := range items(get(detached, line), "units.map") {
			var n any = 0.0
			if index := get(unit, "originalIndex"); index != nil {
				n = orElse(maybe(state.remaining.get(line), text(index)), 0.0)
			}
			cents.items = append(cents.items, n)
		}
		out.set(line, cents)
	}
	return out
}

// custodyOf splits a line amount into cents per unit.
func custodyOf(amount any, quantity int) []any {
	return floats(prorate(ones(int64(quantity)), int64(number(amount))))
}

func floats(ns []int64) []any {
	out := make([]any, len(ns))
	for i, n := range ns {
		out[i] = float64(n)
	}
	return out
}

func filledList(v any, n int) *jsArray {
	a := &jsArray{make([]any, n)}
	for i := range a.items {
		a.items[i] = v
	}
	return a
}

type unitFact struct {
	line      string
	position  int
	index     any
	economics *jsObject
	credit    any
}

func unitMap(view any) *ordered[unitFact] {
	out := newOrdered[unitFact]()
	snapshot, sources := get(view, "snapshot"), get(view, "sourceRefundUnits")
	// lookup is o?.[line]?.[position] ?? 0
	lookup := func(o any, line string, position any) any {
		return orElse(maybe(maybe(o, line), text(position)), 0.0)
	}
	for _, line := range objectKeys(sources) {
		for position, unit := range items(get(sources, line), "units.map") {
			index := get(unit, "originalIndex")
			var credit any = 0.0
			switch {
			case truthy(get(unit, "present")):
				if c := get(view, "selectedCredit"); !isNullish(c) {
					credit = lookup(get(c, "allocation"), line, float64(position))
				}
			case get(snapshot, "version") == 2.0:
				credit = lookup(path(snapshot, "credit", "sourceCustodyAllocation"), line, float64(position)-number(path(view, "unitIds", line, "length")))
			case index != nil && isImportedOrigin(snapshot):
				credit = lookup(path(snapshot, "redemptionSource", "operationalAllocation"), line, index)
			}
			out.set(text(get(unit, "unitId")), unitFact{line, position, index, pickFields(unit, "net", "gross", "cashRefundGross"), credit})
		}
	}
	return out
}

// importedOriginOf is the imported placement a view rests on, or nil.
func importedOriginOf(snapshot any) any {
	if isImportedOrigin(snapshot) {
		return snapshot
	}
	if get(snapshot, "version") == 2.0 && isImportedOrigin(get(snapshot, "origin")) {
		return get(snapshot, "origin")
	}
	return nil
}

func originSourceUnits(origin any) []any {
	if origin == nil {
		return nil
	}
	return flat(orElse(path(origin, "capture", "sourceUnits"), newObject()))
}

func withDomain(view *jsObject, state *fundingState) *jsObject {
	origin := importedOriginOf(view.get("snapshot"))
	units := newObject()
	for _, l := range linesOf(view) {
		id := lineID(l)
		rows := list()
		for position, unitID := range items(path(view, "unitIds", id), "view.unitIds.map") {
			rows.items = append(rows.items, newObject("unitId", unitID, "originalIndex", at(path(view, "originalUnitIndexes", id), position)).
				with(spread(at(path(view, "unitEconomics", id), position))...).with("present", true))
		}
		if custody := view.get("sourceCustody"); !isNullish(custody) {
			for _, u := range items(orElse(path(custody, "detached", id), list()), "detached.map") {
				rows.items = append(rows.items, newObject("unitId", get(u, "unitId"), "originalIndex", get(u, "originalIndex"), "net", 0.0, "gross", 0.0,
					"cashRefundGross", get(u, "cashRefundGross"), "present", false))
			}
		}
		units.set(id, rows)
	}
	view.set("sourceRefundUnits", units)
	detached := newObject()
	if state != nil {
		detached = detachedAllocation(view.get("sourceCustody"), state)
	}
	view.set("liveDetachedAllocation", detached)
	admitted, consumed, reserved := list(), list(), list()
	if origin != nil {
		for _, refund := range items(path(origin, "capture", "legacyRefunds"), "imported.capture.legacyRefunds.map") {
			admitted.items = append(admitted.items, get(refund, "id"))
		}
	}
	for _, u := range originSourceUnits(origin) {
		if truthy(get(u, "consumed")) {
			consumed.items = append(consumed.items, get(u, "unitId"))
		}
		if truthy(get(u, "legacyRefundId")) {
			reserved.items = append(reserved.items, get(u, "unitId"))
		}
	}
	view.set("admittedLegacyRefundIds", admitted)
	view.set("consumedSourceUnitIds", consumed)
	view.set("reservedSourceUnitIds", reserved)
	return view
}

// spread is ...v inside an object literal.
func spread(v any) []any {
	o, ok := v.(*jsObject)
	if !ok {
		return nil
	}
	var out []any
	for _, k := range o.keys() {
		out = append(out, k, o.fields[k])
	}
	return out
}

func emptyPositions(lines []any) *jsObject {
	o := newObject()
	for _, l := range lines {
		o.set(lineID(l), list())
	}
	return o
}

func viewV1(s *jsObject, evidence any) *jsObject {
	lines, credit := linesOf(s), s.get("selectedCredit")
	indexes, unitIDs, economics, unfunded := newObject(), newObject(), newObject(), newObject()
	proofed := truthy(credit) && truthy(evidence)
	var state *fundingState
	var stateValue any
	if proofed {
		state = currentFunding(evidence)
		stateValue = state.value()
		r := get(evidence, "redemption")
		current(get(r, "accountCreditId") == get(credit, "accountId") && get(r, "amount") == get(credit, "appliedAmount") &&
			sameSerial(get(r, "operationalAllocation"), get(credit, "allocation")), "immutable V1 redemption differs")
	}
	priced := list()
	for _, l := range lines {
		id, quantity := lineID(l), intOf(get(l, "quantity"))
		index, ids, units := filledList(nil, quantity), filledList(nil, quantity), list()
		for i := range quantity {
			if truthy(credit) {
				index.items[i] = float64(i)
			}
			if proofed {
				ids.items[i] = originalUnitID(path(evidence, "redemption", "id"), id, float64(i))
			} else {
				ids.items[i] = "placement:" + text(s.get("quoteHash")) + ":" + id + ":" + numberText(float64(i), "")
			}
		}
		net, gross := custodyOf(get(l, "lineNet"), quantity), custodyOf(get(l, "lineGross"), quantity)
		for i := range net {
			units.items = append(units.items, newObject("net", net[i], "gross", gross[i], "cashRefundGross", get(l, "proratedUnitPriceWithTax")))
		}
		indexes.set(id, index)
		unitIDs.set(id, ids)
		economics.set(id, units)
		unfunded.set(id, filledList(0.0, quantity))
		priced.items = append(priced.items, l.(*jsObject).with("cashRefundGrossUnits", filledList(get(l, "proratedUnitPriceWithTax"), quantity)))
	}
	var live any = unfunded
	switch {
	case state != nil:
		live = allocationFor(s.get("lines"), indexes, state, nil)
	case truthy(credit):
		live = clone(get(credit, "allocation"))
	}
	return withDomain(newObject("snapshot", s, "currency", s.get("currency"), "pricesIncludeTax", s.get("pricesIncludeTax"), "couponCodes", s.get("couponCodes"), "quoteHash", s.get("quoteHash"),
		"lines", priced, "totals", s.get("totals"), "selectedCredit", credit, "originalUnitIndexes", indexes, "unitIds", unitIDs, "unitEconomics", economics,
		"consumedPositions", emptyPositions(lines), "liveAllocation", live, "fundingState", stateValue), state)
}

func viewV2(s any, state *fundingState) *jsObject {
	credit := get(s, "credit")
	codes := list(each(get(s, "couponCodes"), "s.couponCodes")...)
	view := newObject("snapshot", clone(s), "currency", get(s, "currency"), "pricesIncludeTax", get(s, "pricesIncludeTax"), "couponCodes", codes, "quoteHash", get(s, "quoteHash"),
		"lines", clone(get(s, "lines")), "totals", clone(get(s, "totals")),
		"selectedCredit", newObject("accountId", get(credit, "accountId"), "promotionId", get(credit, "promotionId"), "appliedAmount", currentSum(flat(get(credit, "allocation"))), "allocation", clone(get(credit, "allocation"))),
		"originalUnitIndexes", clone(get(s, "originalUnitIndexes")), "unitIds", clone(get(s, "unitIds")), "unitEconomics", clone(get(s, "unitEconomics")),
		"consumedPositions", emptyPositions(linesOf(s)),
		"liveAllocation", allocationFor(path(s, "ordinary", "lines"), get(s, "originalUnitIndexes"), state, get(s, "sourceCustody")), "fundingState", state.value())
	if custody := get(s, "sourceCustody"); truthy(custody) {
		view.set("sourceCustody", clone(custody))
	}
	return withDomain(view, state)
}

func findUnit(units any, id any) any {
	for _, u := range items(units, "units.find") {
		if get(u, "unitId") == id {
			return u
		}
	}
	return undefinedValue{}
}

func viewImported(s *jsObject, evidence any) *jsObject {
	origin, state := decodeOrigin(s, evidence), currentFunding(evidence)
	facts := originBasis(s).lines
	capture := s.get("capture")
	captured := list()
	for _, row := range get(evidence, "history").(*jsArray).items {
		if includes(get(capture, "restoreIds"), get(row, "id")) {
			captured.items = append(captured.items, row)
		}
	}
	capturedState := currentFunding(evidence.(*jsObject).with("history", captured))
	indexes, detached, economics := newObject(), newObject(), newObject()
	lines, seen := list(), get(capture, "lines").(*jsArray).items
	for _, l := range seen {
		id := text(get(l, "id"))
		held, sources := path(capture, "currentUnitIds", id), path(capture, "sourceUnits", id)
		index, cash, away := list(), list(), list()
		for _, unitID := range items(held, "currentUnitIds.map") {
			u := findUnit(sources, unitID)
			index.items = append(index.items, get(u, "originalIndex"))
			cash.items = append(cash.items, get(u, "cashRefundGross"))
		}
		for _, u := range items(sources, "sourceUnits.filter") {
			if !includes(held, get(u, "unitId")) {
				away.items = append(away.items, u.(*jsObject).omit("legacyRefundId", "consumed"))
			}
		}
		indexes.set(id, index)
		detached.set(id, away)
		var fact *jsObject
		for _, f := range facts {
			if f.get("key") == id {
				fact = f
				break
			}
		}
		net := number(get(l, "lineSubtotal")) - number(get(l, "lineDiscount"))
		quantity := intOf(get(l, "quantity"))
		nets, grosses, units := custodyOf(net, quantity), custodyOf(get(l, "lineTotal"), quantity), list()
		for i := range nets {
			units.items = append(units.items, newObject("net", nets[i], "gross", grosses[i], "cashRefundGross", cash.items[i]))
		}
		economics.set(id, units)
		first := any(0.0)
		if len(cash.items) > 0 {
			first = cash.items[0]
		}
		lines.items = append(lines.items, fact.with("orderLineId", id, "lineNet", net, "lineGross", get(l, "lineTotal"), "proratedUnitPriceWithTax", first, "cashRefundGrossUnits", cash))
	}
	custody := newObject("version", 1.0, "originDigest", s.get("captureDigest"), "detached", detached)
	allocation := allocationFor(lines, indexes, capturedState, custody)
	return withDomain(newObject("snapshot", clone(s), "currency", origin.currency, "pricesIncludeTax", origin.inclusive, "couponCodes", list(each(get(capture, "couponCodes"), "s.capture.couponCodes")...),
		"quoteHash", s.get("captureDigest"), "lines", lines, "totals", clone(get(capture, "totals")),
		"selectedCredit", newObject("accountId", origin.accountID, "promotionId", origin.promotionID, "appliedAmount", currentSum(flat(allocation)), "allocation", allocation),
		"originalUnitIndexes", indexes, "unitIds", clone(get(capture, "currentUnitIds")), "unitEconomics", economics, "consumedPositions", emptyPositions(lines.items),
		"liveAllocation", allocationFor(lines, indexes, state, custody), "fundingState", state.value(), "sourceCustody", custody), state)
}

// verifyPredecessor recomputes a normalized view from the raw snapshot inside it, so a view altered after reading fails.
func verifyPredecessor(p, evidence any) {
	raw := get(p, "snapshot")
	var expected *jsObject
	switch {
	case isImportedOrigin(raw):
		expected = viewImported(raw.(*jsObject), evidence)
	case get(raw, "version") == 1.0:
		expected = viewV1(strictSnapshot(raw, "s"), evidence)
	default:
		expected = viewV2(raw, currentFunding(evidence))
	}
	if get(raw, "version") == 2.0 {
		current(get(raw, "quoteHash") == currentHash(raw), "predecessor economic hash")
	}
	for _, k := range []string{"currency", "pricesIncludeTax", "couponCodes", "quoteHash", "lines", "totals", "selectedCredit", "originalUnitIndexes", "unitIds", "unitEconomics", "sourceCustody", "sourceRefundUnits", "admittedLegacyRefundIds"} {
		current(sameSerial(get(p, k), expected.get(k)), "normalized predecessor "+k+" differs from raw source")
	}
}

func currentHash(snapshot any) string { return pricingDigest(snapshot.(*jsObject).omit("quoteHash")) }

type pricingResolver func(hash string) *jsObject

func appendMissing(view any, key string, id any) {
	a := get(view, key).(*jsArray)
	if !slices.Contains(a.items, id) {
		a.items = append(a.items, id)
	}
}

// refundUnits are the source units an admitted imported refund took.
func refundUnits(view *jsObject, refund any) []any {
	var out []any
	for _, u := range originSourceUnits(importedOriginOf(view.get("snapshot"))) {
		if get(u, "legacyRefundId") == get(refund, "id") {
			out = append(out, u)
		}
	}
	return out
}

// consumedUnits resolves which unit ids are gone for good. It also updates the view's reserved ids.
func consumedUnits(view *jsObject, evidence any, resolve pricingResolver, joinPostings bool) *stringSet {
	consumed, refunded := newOrdered[struct{}](), newOrdered[struct{}]()
	for _, id := range view.get("consumedSourceUnitIds").(*jsArray).items {
		consumed.set(text(id), struct{}{})
	}
	units, state := unitMap(view), currentFunding(evidence)
	type proof struct {
		refund any
		frozen *jsObject
	}
	proofs := map[any]*proof{}
	refunds := each(orElse(get(evidence, "refunds"), list()), "")
	for _, refund := range refunds {
		id := get(refund, "id")
		current(isString(id) && proofs[id] == nil, "duplicate refund evidence")
		proofs[id] = &proof{refund: refund}
	}
	for _, id := range units.keys {
		if u := units.m[id]; u.index != nil && state.isReturned(u.line, u.index) {
			consumed.set(id, struct{}{})
		}
	}
	for _, refund := range refunds {
		if get(refund, "state") == "Failed" {
			failed := map[any]bool{}
			for _, u := range refundUnits(view, refund) {
				failed[get(u, "unitId")] = true
			}
			kept := list()
			for _, id := range view.get("reservedSourceUnitIds").(*jsArray).items {
				if !failed[id] {
					kept.items = append(kept.items, id)
				}
			}
			view.set("reservedSourceUnitIds", kept)
			continue
		}
		settled := get(refund, "state") == "Settled"
		if includes(view.get("admittedLegacyRefundIds"), get(refund, "id")) {
			for _, u := range refundUnits(view, refund) {
				appendMissing(view, "reservedSourceUnitIds", get(u, "unitId"))
				if id := text(get(u, "unitId")); settled && units.has(id) {
					consumed.set(id, struct{}{})
				}
			}
			continue
		}
		frozen := readRefundEvidence(refund)
		proofs[get(refund, "id")].frozen = frozen
		if frozen == nil {
			current(path(view, "snapshot", "version") == 1.0 || all(items(get(refund, "lines"), "refund.lines.every"), func(l any) bool { return get(l, "quantity") == 0.0 }), "settled merchandise refund lacks frozen unit lineage")
			continue
		}
		current(frozen.get("redemptionId") == path(evidence, "redemption", "id"), "settled refund redemption differs")
		source := resolve(frozen.get("snapshotDigest").(string))
		sourceUnits, sourceSnapshot := unitMap(source), source.get("snapshot")
		v2 := frozen.get("version") == 2.0
		if v2 {
			current(frozen.get("snapshotHash") == source.get("quoteHash"), "settled refund source quote differs")
		}
		for _, l := range frozen.get("lines").(*jsArray).items {
			line := l.(*jsObject)
			key := lineID(line)
			ids, isV2Line := line.get("unitIds").(*jsArray)
			hasEconomics := line.has("unitEconomics")
			for i, position := range line.get("positions").(*jsArray).items {
				var id any
				if line.has("unitIds") {
					id = get(line.get("unitIds"), numberText(float64(i), ""))
				} else {
					id = maybe(get(source.get("unitIds"), key), text(position))
				}
				u, known := unitFact{}, false
				if truthy(id) {
					u, known = sourceUnits.m[text(id)], sourceUnits.has(text(id))
				}
				current(known && u.line == key && float64(u.position) == position && u.index == at(line.get("originalIndexes"), i), "settled refund source identity differs")
				unitID := text(id)
				if hasEconomics {
					present := newOrdered[struct{}]()
					if isV2Line {
						for _, x := range ids.items {
							for _, unit := range each(orElse(get(source.get("sourceRefundUnits"), key), list()), "units") {
								if get(unit, "unitId") == x {
									if get(unit, "present") == true {
										present.set(text(x), struct{}{})
									}
									break
								}
							}
						}
					}
					ok := false
					if claimed := line.get("presentUnitIds"); isUndefined(claimed) {
						ok = !truthy(source.get("sourceCustody")) && importedOriginOf(sourceSnapshot) == nil
					} else {
						ok = sameSerial(sortedText(claimed.(*jsArray).items), present.sorted())
					}
					current(ok, "refund source present membership differs")
					current(sameSerial(u.economics, at(line.get("unitEconomics"), i)), "settled refund source economics differ")
				}
				now, still := units.m[unitID], units.has(unitID)
				if still {
					current(now.line == u.line && now.index == u.index, "settled unit transferred across native lineage")
				}
				current(!refunded.has(unitID), "unit consumed by multiple settled refunds")
				refunded.set(unitID, struct{}{})
				appendMissing(view, "reservedSourceUnitIds", unitID)
				if still && settled {
					consumed.set(unitID, struct{}{})
				}
			}
		}
	}
	if !joinPostings {
		return consumed
	}
	history := get(evidence, "history").(*jsArray).items
	envelopes := make([]any, len(history))
	prefix, matched := map[string]float64{}, map[string]bool{}
	restores := func(v any) bool { t := text(get(v, "type")); return t == editRestore || t == unitRestore }
	for i, row := range history {
		if a := get(row, "allocation"); a != nil {
			envelopes[i] = parsed(text(a))
		}
		if !truthy(envelopes[i]) || !restores(envelopes[i]) {
			prefix[lineID(row)] += number(get(row, "quantity"))
		}
	}
	for i, row := range history {
		refundID := get(row, "refundId")
		if isNullish(refundID) || includes(view.get("admittedLegacyRefundIds"), refundID) {
			continue
		}
		current(get(evidence, "refundsComplete") == true, "complete refund evidence required for posted restoration")
		p := proofs[refundID]
		current(p != nil && get(p.refund, "state") == "Settled" && p.frozen != nil, "posted restoration lacks settled frozen refund")
		var line any
		for _, l := range p.frozen.get("lines").(*jsArray).items {
			if get(l, "orderLineId") == get(row, "orderLineId") {
				line = l
				break
			}
		}
		current(line != nil, "posted restoration refund line absent")
		var expected []any
		amount := 0.0
		for n, index := range get(line, "originalIndexes").(*jsArray).items {
			if index != nil {
				before := at(get(line, "creditCents"), n)
				expected = append(expected, newObject("index", index, "before", before, "after", 0.0))
				amount += number(before)
			}
		}
		key := text(refundID) + ":" + lineID(row)
		current(len(expected) > 0 && !matched[key] && get(row, "quantity") == float64(len(expected)) && get(row, "amount") == currentCents(amount, true), "posted restoration refund unit closure")
		matched[key] = true
		raw := envelopes[i]
		if maybe(raw, "type") == unitRestore {
			byIndex := func(xs []any) *jsArray {
				ys := slices.Clone(xs)
				slices.SortStableFunc(ys, func(a, b any) int { return compareFloat(number(get(a, "index")), number(get(b, "index"))) })
				return list(ys...)
			}
			posted, ok := get(raw, "units").(*jsArray)
			current(ok && sameSerial(byIndex(posted.items), byIndex(expected)), "posted restoration differs from frozen refund selection")
			continue
		}
		// Rows from before envelopes prove one prefix together; a frozen selection binds a row only inside that prefix.
		current(!truthy(raw) || !restores(raw), "refund restoration operation differs")
		units := path(evidence, "redemption", "operationalAllocation", lineID(row))
		current(all(expected, func(u any) bool {
			return number(get(u, "index")) < prefix[lineID(row)] && at(units, intOf(get(u, "index"))) == get(u, "before")
		}), "legacy refund selection differs from proven prefix")
	}
	return consumed
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// sortedText is [...values].sort().
func sortedText(xs []any) *jsArray {
	ys := slices.Clone(xs)
	slices.SortStableFunc(ys, func(a, b any) int { return compareUTF16(text(a), text(b)) })
	return list(ys...)
}

func consumedPositions(view *jsObject, consumed *stringSet) *jsObject {
	out := newObject()
	ids := view.get("unitIds")
	for _, line := range objectKeys(ids) {
		at := list()
		for position, id := range get(ids, line).(*jsArray).items {
			if consumed.has(text(id)) {
				at.items = append(at.items, float64(position))
			}
		}
		out.set(line, at)
	}
	return out
}

// finalFacts prices the edited lines: ordinary unit prices less each unit's surviving credit. A line whose live units,
// funding and prices did not change keeps its stored economics to the cent.
func finalFacts(ordinary *jsObject, allocation *jsObject, basis string, producer, ids any, consumed *stringSet, predecessor any) []any {
	units, previous := ordinaryUnits(ordinary, producer), unitMap(predecessor)
	oldSnapshot := get(predecessor, "snapshot")
	economicsByLine, lines := newObject(), list()
	var netDiscount, grossDiscount, lineGrossTotal []any
	for _, l := range linesOf(ordinary) {
		id := lineID(l)
		f, factor := units[id], 1+number(get(l, "taxRateBps"))/10000
		funded, unitIDs := allocation.get(id).(*jsArray).items, get(ids, id).(*jsArray).items
		quantity := number(get(l, "quantity"))
		for i, n := range funded {
			ok := n == 0.0
			if !consumed.has(text(unitIDs[i])) {
				ok = currentCents(n, false) <= math.Floor(f.basis(basis))
			}
			current(ok, "unit funding exceeds ordinary price")
		}
		var live []int
		for position, unitID := range unitIDs {
			if !consumed.has(text(unitID)) {
				live = append(live, position)
			}
		}
		var oldLine any = undefinedValue{}
		for _, p := range get(predecessor, "lines").(*jsArray).items {
			if get(p, "orderLineId") == id {
				oldLine = p
				break
			}
		}
		oldIDs, _ := get(get(predecessor, "unitIds"), id).(*jsArray)
		oldLive := map[any]bool{}
		oldCount := 0
		if oldIDs != nil {
			for _, x := range oldIDs.items {
				if !consumed.has(text(x)) {
					oldLive[x] = true
					oldCount++
				}
			}
		}
		unchanged := oldCount == len(live)
		for _, p := range live {
			unchanged = unchanged && oldLive[unitIDs[p]] && previous.has(text(unitIDs[p])) && previous.m[text(unitIDs[p])].credit == funded[p]
		}
		sameLine := func(k string) bool { return !isUndefined(oldLine) && get(oldLine, k) == get(l, k) }
		switch {
		case !unchanged:
		case get(oldSnapshot, "version") == 2.0:
			old, ok := ordinaryUnits(get(oldSnapshot, "ordinary"), get(oldSnapshot, "ordinaryUnitFacts"))[id]
			unchanged = ok && old == f && sameLine("taxRateBps")
		case isImportedOrigin(oldSnapshot):
			old, ok := originUnits(oldSnapshot)[id]
			unchanged = ok && old == f && sameLine("taxRateBps") && sameLine("priceIncludesTax")
		default:
			// A version 1 placement has no exact unit facts; its aggregates prove unchanged economics instead.
			var credits []any
			for _, x := range unitIDs {
				credit := any(0.0)
				if previous.has(text(x)) {
					credit = previous.m[text(x)].credit
				}
				credits = append(credits, credit)
			}
			baseline := float64(f.basis(basis)*quantity) - currentSum(credits)
			unchanged = sameLine("unitListPrice") && sameLine("taxRateBps") && sameLine("priceIncludesTax") && oldIDs != nil && float64(len(oldIDs.items)) == quantity
			if unchanged {
				net, gross := baseline, baseline
				if basis == "net" {
					gross = float64(baseline * factor)
				} else {
					net = baseline / factor
				}
				unchanged = currentRound(net) == get(oldLine, "lineNet") && currentRound(gross) == get(oldLine, "lineGross")
			}
		}
		var liveNet, liveGross []any
		bases := make([]float64, len(live))
		if !unchanged {
			var netSum, grossSum float64
			for i, p := range live {
				bases[i] = f.basis(basis) - number(funded[p])
				if basis == "net" {
					netSum += bases[i]
					grossSum += float64(bases[i] * factor)
				} else {
					netSum += bases[i] / factor
					grossSum += bases[i]
				}
			}
			liveNet = custodyOf(currentRound(netSum), len(live))
			liveGross = custodyOf(currentRound(grossSum), len(live))
		}
		active := 0
		economics, cash := list(), list()
		var nets, grosses []any
		for _, unitID := range unitIDs {
			var e *jsObject
			if consumed.has(text(unitID)) || unchanged {
				prior, ok := previous.m[text(unitID)]
				current(ok, "frozen unit lacks predecessor custody")
				e = clone(prior.economics).(*jsObject)
			} else {
				b := bases[active]
				if basis == "net" {
					b = float64(b * factor)
				}
				e = newObject("net", liveNet[active], "gross", liveGross[active], "cashRefundGross", currentRound(b))
				active++
			}
			economics.items = append(economics.items, e)
			nets, grosses, cash.items = append(nets, e.get("net")), append(grosses, e.get("gross")), append(cash.items, e.get("cashRefundGross"))
		}
		economicsByLine.set(id, economics)
		lineNet, lineGross := currentSum(nets), currentSum(grosses)
		unit := 0.0
		if quantity != 0 {
			unit = currentRound(lineGross / quantity)
		}
		lines.items = append(lines.items, clone(l).(*jsObject).with("lineNet", lineNet, "lineGross", lineGross, "proratedUnitPriceWithTax", unit, "cashRefundGrossUnits", cash))
		netDiscount = append(netDiscount, number(get(l, "lineNet"))-lineNet)
		grossDiscount = append(grossDiscount, number(get(l, "lineGross"))-lineGross)
		lineGrossTotal = append(lineGrossTotal, lineGross)
	}
	net, gross := currentSum(netDiscount), currentSum(grossDiscount)
	basisFacts, old := ordinary.get("shippingBasis"), ordinary.get("totals")
	shippingGross := number(get(old, "shippingTotal"))
	if final := ordinary.get("retainedShippingFinal"); truthy(final) {
		shippingGross = currentCents(total(items(final, "ordinary.retainedShippingFinal.map"), "gross"), true)
	} else if !truthy(get(basisFacts, "includesTax")) {
		shippingGross = currentRound(float64(shippingGross * (1 + number(get(basisFacts, "taxRateBps"))/10000)))
	}
	adjustments := ordinary.get("adjustments").(*jsArray).items
	adjustmentTotal := currentCents(total(adjustments, "amount"), true)
	var taxable, sourceTax, rate float64
	exact := truthy(ordinary.get("retainedShipping"))
	for _, a := range adjustments {
		if c := get(a, "sourceSurcharge"); truthy(c) {
			sourceTax += number(get(c, "gross")) - number(get(c, "net"))
			exact = true
		} else if truthy(get(a, "taxable")) {
			taxable += number(get(a, "amount"))
		}
	}
	currentCents(taxable, true)
	currentCents(sourceTax, true)
	if first := linesOf(ordinary); len(first) > 0 {
		rate = number(get(first[0], "taxRateBps"))
	}
	inclusive := truthy(ordinary.get("pricesIncludeTax"))
	extra, discount := sourceTax, gross
	if inclusive {
		currentCents(jsnum.Round(taxable/(1+rate/10000)), true)
	} else {
		extra += currentCents(jsnum.Round(float64(taxable*rate)/10000), true)
		discount = net
	}
	grand := currentSum([]any{currentSum(lineGrossTotal), shippingGross, adjustmentTotal, extra})
	if !exact {
		grand = max(0, grand)
	}
	totals := old.(*jsObject).with("discountTotal", currentCents(number(get(old, "discountTotal"))+discount, true),
		"taxTotal", currentCents(number(get(old, "taxTotal"))-(gross-net), true), "grandTotal", currentCents(grand, exact))
	return []any{"lines", lines, "totals", totals, "unitEconomics", economicsByLine}
}

func buildPricing(input *jsObject, reading bool, resolve pricingResolver) *jsObject {
	e := input.get("evidence")
	var origin *jsObject
	if v := input.get("origin"); isImportedOrigin(v) {
		origin = clone(v).(*jsObject)
	} else {
		origin = strictSnapshot(v, "s")
	}
	original := decodeOrigin(origin, e)
	ordinary, state := strictSnapshot(input.get("ordinary"), "s"), currentFunding(e)
	current(get(e, "refundsComplete") == true && isArray(get(e, "refunds")), "complete refund lineage evidence required")
	current(!hasCredit(ordinary), "placement credit & ordinary pricing required")
	redemption := get(e, "redemption")
	current(original.currency == ordinary.get("currency") && original.accountID == get(redemption, "accountCreditId") && original.amount == get(redemption, "amount") &&
		sameSerial(original.allocation, get(redemption, "operationalAllocation")), "immutable origin redemption differs")
	codes, ok := input.get("couponCodes").(*jsArray)
	folded := map[string]bool{}
	if ok {
		for _, c := range codes.items {
			s, isText := c.(string)
			ok = ok && isText && s != "" && jsnum.Len(s) <= 255
			folded[jsnum.Lower(s)] = true
		}
	}
	current(ok && len(folded) == len(codes.items), "coupon membership")
	for _, c := range ordinary.get("couponCodes").(*jsArray).items {
		current(folded[jsnum.Lower(c.(string))], "ordinary coupon membership")
	}
	imported := isImportedOrigin(origin)
	given := !isNullish(input.get("predecessor"))
	predecessor := input.get("predecessor")
	switch {
	case given:
	case imported:
		predecessor = viewImported(origin, e)
	default:
		predecessor = viewV1(origin, e)
	}
	verifyPredecessor(predecessor, e)
	oldSnapshot := get(predecessor, "snapshot")
	placement := oldSnapshot
	if get(oldSnapshot, "version") != 1.0 {
		placement = get(oldSnapshot, "origin")
	}
	current(sameSerial(placement, origin), "predecessor immutable origin differs")
	validateSourceComponents(ordinary, origin, predecessor.(*jsObject), e, input.get("pricingSources"), resolve)
	custody := orElse(input.get("sourceCustody"), get(predecessor, "sourceCustody"))
	current(sameSerial(custody, get(predecessor, "sourceCustody")), "initial detached source custody changed")
	current(!truthy(custody) || imported && get(custody, "version") == 1.0 && get(custody, "originDigest") == origin.get("captureDigest"), "source custody origin")
	lineage := input.get("lineage")
	consumedList, isList := maybe(lineage, "consumedUnitIds").(*jsArray)
	current(truthy(lineage) && isUUID(get(lineage, "editId")) && get(lineage, "predecessorSnapshotDigest") == creditDigest(oldSnapshot) &&
		isList && distinct(consumedList.items) == len(consumedList.items), "predecessor lineage binding")
	previous, seen := unitMap(predecessor), newOrdered[struct{}]()
	lines, unitIDs, indexes := linesOf(ordinary), input.get("unitIds"), input.get("originalUnitIndexes")
	current(truthy(unitIDs) && len(objectKeys(unitIDs)) == len(lines), "unit ID line closure")
	for _, l := range lines {
		line := lineID(l)
		ids, okIDs := get(unitIDs, line).(*jsArray)
		index, okIndex := get(indexes, line).(*jsArray)
		current(okIDs && float64(len(ids.items)) == get(l, "quantity") && okIndex && float64(len(index.items)) == get(l, "quantity"), "unit ID quantity")
		for position, v := range ids.items {
			id, isText := v.(string)
			current(isText && !seen.has(id), "duplicate unit ID")
			seen.set(id, struct{}{})
			prior, known := previous.m[id]
			if i := index.items[position]; i != nil {
				current(id == originalUnitID(get(redemption, "id"), line, i), "original unit ID differs")
			} else if !known {
				current(strings.HasPrefix(id, "edit:"+text(get(lineage, "editId"))+":"+line+":") && isUnitNumber(id[strings.LastIndexByte(id, ':')+1:]), "new unit birth identity")
			}
			if known {
				current(prior.line == get(l, "orderLineId") && prior.index == index.items[position], "unit identity transferred or replaced")
			}
		}
	}
	detached := detachedOf(custody)
	for _, line := range objectKeys(detached) {
		for _, unit := range each(get(detached, line), "units") {
			id := text(get(unit, "unitId"))
			prior, known := previous.m[id]
			current(!seen.has(id) && known && prior.line == line && prior.index == get(unit, "originalIndex"), "detached source identity transferred")
			seen.set(id, struct{}{})
		}
	}
	consumed := newOrdered[struct{}]()
	for _, v := range consumedList.items {
		id, isText := v.(string)
		current(isText && previous.has(id) && seen.has(id), "consumed predecessor unit removed")
		consumed.set(id, struct{}{})
	}
	if get(oldSnapshot, "version") == 2.0 {
		for _, id := range each(path(oldSnapshot, "lineage", "consumedUnitIds"), "predecessor.snapshot.lineage.consumedUnitIds") {
			current(consumed.has(text(id)), "prior frozen unit lost consumed custody")
		}
	}
	if !reading {
		var evidenced *jsArray
		if given {
			seen := map[any]bool{}
			var ids []any
			for _, id := range each(orElse(get(predecessor, "consumedSourceUnitIds"), list()), "") {
				if !seen[id] {
					seen[id], ids = true, append(ids, id)
				}
			}
			evidenced = sortedText(ids)
		} else {
			evidenced = consumedUnits(predecessor.(*jsObject), e, func(hash string) *jsObject {
				current(hash == creditDigest(origin), "initial refund source is not immutable origin")
				return predecessor.(*jsObject)
			}, true).sorted()
		}
		current(sameSerial(consumed.sorted(), evidenced), "current consumed lineage differs")
	}
	for _, id := range previous.keys {
		if u := previous.m[id]; seen.has(id) && u.index != nil && state.isReturned(u.line, u.index) {
			current(consumed.has(id), "returned original unit requires frozen custody")
		}
	}
	allocation, basis := allocationFor(ordinary.get("lines"), indexes, state, custody), "net"
	if truthy(original.inclusive) {
		basis = "gross"
	}
	for _, l := range lines {
		for p, id := range get(unitIDs, lineID(l)).(*jsArray).items {
			current(!consumed.has(id.(string)) || at(allocation.get(lineID(l)), p) == 0.0, "consumed unit retains live credit")
		}
	}
	unitFacts := pickFields(predecessor, "unitIds", "originalUnitIndexes", "unitEconomics")
	if truthy(custody) {
		unitFacts.set("sourceCustody", get(predecessor, "sourceCustody"))
		unitFacts.set("sourceRefundUnits", get(predecessor, "sourceRefundUnits"))
	}
	mapDigest := pricingDigest(unitFacts)
	if d := get(lineage, "predecessorUnitMapDigest"); !isUndefined(d) {
		current(d == mapDigest, "predecessor unit map digest")
	}
	history := get(e, "history").(*jsArray).items
	restoreIDs := make([]any, len(history))
	for i, h := range history {
		restoreIDs[i] = get(h, "id")
	}
	credit := newObject("redemptionId", get(redemption, "id"), "orderId", get(redemption, "orderId"), "accountId", get(redemption, "accountCreditId"), "promotionId", original.promotionID,
		"basis", basis, "originDigest", pricingDigest(get(redemption, "operationalAllocation")), "atPricingRestoreIds", sortedText(restoreIDs), "atPricingRestoreDigest", historyDigest(history), "allocation", allocation)
	if truthy(custody) {
		credit.set("sourceCustodyAllocation", detachedAllocation(custody, state))
	}
	result := newObject("version", 2.0, "pricingProfile", "retained-credit-edit-v1", "currency", ordinary.get("currency"), "pricesIncludeTax", ordinary.get("pricesIncludeTax"),
		"couponCodes", list(codes.items...), "quoteHash", "", "origin", origin, "ordinary", ordinary, "ordinaryUnitFacts", clone(input.get("ordinaryUnitFacts")), "credit", credit,
		"originalUnitIndexes", clone(indexes), "unitIds", clone(unitIDs),
		"lineage", clone(lineage).(*jsObject).with("consumedUnitIds", consumed.sorted(), "predecessorUnitMapDigest", mapDigest))
	if truthy(custody) {
		result.set("sourceCustody", clone(custody))
	}
	result = result.with(finalFacts(ordinary, allocation, basis, input.get("ordinaryUnitFacts"), unitIDs, consumed, predecessor)...)
	result.set("quoteHash", currentHash(result))
	return result
}

// durable reports a non-null JSON object field of a pricing row.
func durable(row any, key string) (*jsObject, bool) { o, ok := get(row, key).(*jsObject); return o, ok }

func readPricingGraph(raw any, ctx *jsObject, onResolved func(hash string, view *jsObject)) *jsObject {
	if isNullish(raw) {
		return nil
	}
	sources, rows := newOrdered[any](), newOrdered[any]()
	add := func(s any) {
		if isNullish(s) {
			return
		}
		hash := creditDigest(s)
		current(!sources.has(hash) || sameSerial(sources.m[hash], s), "duplicate source digest differs")
		sources.set(hash, s)
	}
	add(raw)
	pricingSources := orElse(ctx.get("pricingSources"), list())
	for _, row := range each(pricingSources, "") {
		ok := truthy(row) && isString(get(row, "id")) && !rows.has(text(get(row, "id"))) && isObject(get(row, "before")) && isObject(get(row, "after"))
		current(ok, "duplicate or malformed durable pricing row")
		rows.set(get(row, "id").(string), row)
		add(path(row, "before", "currentPricing"))
		add(path(row, "after", "activatedPricingSnapshot"))
	}
	for _, hash := range slices.Clone(sources.keys) {
		if s := sources.m[hash]; isObject(s) && get(s, "version") == 2.0 {
			add(get(s, "origin"))
		}
	}
	evidence := ctx.get("creditEvidence")
	cache, visiting, visitingEdits := map[string]*jsObject{}, map[string]bool{}, map[any]bool{}
	var resolve pricingResolver
	resolve = func(hash string) *jsObject {
		if v := cache[hash]; v != nil {
			return v
		}
		source, known := sources.m[hash]
		current(known && truthy(source), "pricing source absent from durable edit history")
		current(!visiting[hash], "cyclic pricing source")
		visiting[hash] = true
		var view *jsObject
		switch {
		case isImportedOrigin(source):
			current(truthy(maybe(evidence, "importedSource")), "actual imported credit source evidence required")
			adopted := get(evidence, "importedOrigin")
			current(anchored(source, rows, hash) || truthy(adopted) && sameSerial(adopted, source), "imported capture lacks first durable financial anchor")
			view = viewImported(source.(*jsObject), evidence)
		case get(source, "version") != 2.0:
			view = viewV1(strictSnapshot(source, "s"), evidence)
		default:
			v := source.(*jsObject)
			restoreIDs, isList := maybe(v.get("credit"), "atPricingRestoreIds").(*jsArray)
			editID := maybe(v.get("lineage"), "editId")
			current(v.get("pricingProfile") == "retained-credit-edit-v1" && v.get("currency") == ctx.get("currency") && truthy(evidence) && truthy(v.get("credit")) && isList &&
				distinct(restoreIDs.items) == len(restoreIDs.items) && truthy(v.get("lineage")) && !visitingEdits[editID], "version/profile/credit evidence")
			visitingEdits[editID] = true
			view = readActivated(v, hash, rows, evidence, pricingSources, resolve)
			delete(visitingEdits, editID)
		}
		delete(visiting, hash)
		cache[hash] = view
		if onResolved != nil {
			onResolved(hash, view)
		}
		return view
	}
	view := resolve(creditDigest(raw))
	snapshot := view.get("snapshot")
	settlement := ctx.get("mode") == ModeSettlement
	orderLines := items(ctx.get("orderLines"), "context.orderLines.map")
	native := snapshotContext{currency: ctx.get("currency"), settlement: settlement, totals: undefinedValue{}}
	for _, l := range orderLines {
		native.lines = append(native.lines, lineCount{get(l, "id"), get(l, "quantity")})
	}
	switch {
	case isImportedOrigin(snapshot):
		saved := linesOf(view)
		current(view.get("currency") == ctx.get("currency") && len(orderLines) == len(saved) && all(orderLines, func(l any) bool {
			return some(saved, func(s any) bool {
				return get(s, "orderLineId") == get(l, "id") && (settlement && get(l, "quantity") == get(s, "quantity") || !settlement && number(get(l, "quantity")) <= number(get(s, "quantity")))
			})
		}), "imported current native line closure")
	case get(snapshot, "version") == 1.0:
		native.totals = ctx.get("totals")
		readSnapshot(raw, native)
	default:
		readSnapshot(get(snapshot, "ordinary"), native)
	}
	if t := ctx.get("totals"); truthy(t) {
		current(sameSerial(view.get("totals"), t), "stored order totals")
	}
	if truthy(evidence) {
		consumed := consumedUnits(view, evidence, resolve, true)
		view.set("consumedPositions", consumedPositions(view, consumed))
		view.set("consumedSourceUnitIds", consumed.sorted())
	}
	return clone(view).(*jsObject)
}

// anchored reports that an edit row captured the imported order's own financial columns before its first edit.
func anchored(source any, rows *ordered[any], hash string) bool {
	captured := get(source, "capture")
	for _, id := range rows.keys {
		row := rows.m[id]
		before, ok := durable(row, "before")
		if !ok || creditDigest(before.get("currentPricing")) != hash || !isObject(before.get("storedOrder")) || !isArray(before.get("financialLines")) {
			continue
		}
		order := before.get("storedOrder")
		var points any = 0.0
		if m := get(order, "metadata"); isObject(m) && isObject(get(m, "loyalty")) {
			points = orElse(path(m, "loyalty", "pointsDiscount"), 0.0)
		}
		if !isIndex(points) {
			continue
		}
		totals := newObject()
		for _, k := range objectKeys(get(captured, "totals")) {
			totals.set(k, get(order, k))
			if k == "pointsDiscount" {
				totals.set(k, points)
			}
		}
		var lines []any
		for _, l := range before.get("financialLines").(*jsArray).items {
			current(isObject(l), "first imported financial line")
			lines = append(lines, pickFields(l, "id", "orderId", "storeId", "quantity", "unitPrice", "lineSubtotal", "lineDiscount", "lineTax", "lineTotal", "metadata"))
		}
		byID := func(l any) string { return text(get(l, "id")) }
		if get(row, "orderId") == get(source, "orderId") && get(order, "id") == get(source, "orderId") && get(order, "storeId") == get(source, "storeId") && sameSerial(totals, get(captured, "totals")) &&
			sameSerial(list(sortedBy(lines, byID)...), list(sortedByID(each(get(captured, "lines"), "captured.lines"))...)) {
			return true
		}
	}
	return false
}

// readActivated proves one version 2 snapshot against the edit row that activated it.
func readActivated(v *jsObject, hash string, rows *ordered[any], e, pricingSources any, resolve pricingResolver) *jsObject {
	lineage, credit := v.get("lineage"), v.get("credit")
	editID, _ := get(lineage, "editId").(string)
	row := rows.m[editID]
	ok := row != nil && get(row, "orderId") == path(e, "redemption", "orderId")
	var before, after, settlement *jsObject
	if ok {
		var a, b, c bool
		before, a = durable(row, "before")
		after, b = durable(row, "after")
		settlement, c = durable(row, "settlement")
		ok = a && b && c
	}
	current(ok, "activated pricing row custody required")
	predecessorHash := get(lineage, "predecessorSnapshotDigest")
	current(creditDigest(before.get("currentPricing")) == predecessorHash && sameSerial(after.get("activatedPricingSnapshot"), v) && settlement.get("phase") == "activated" &&
		isObject(settlement.get("activationReceipt")) && isObject(after.get("proposal")), "activated pricing row binding")
	receipt, proposal := settlement.get("activationReceipt").(*jsObject), after.get("proposal").(*jsObject)
	current(receipt.get("activatedSnapshotHash") == hash && receipt.get("proposalDigest") == proposal.get("proposalDigest") &&
		proposal.get("proposalDigest") == pricingDigest(proposal.omit("proposalDigest")) && isObject(proposal.get("pricingSnapshot")) &&
		isObject(proposal.get("lineIds")) && isObject(proposal.get("activation")), "activation receipt/proposal binding")
	proposed, activation, lineIDs := proposal.get("pricingSnapshot").(*jsObject), proposal.get("activation").(*jsObject), proposal.get("lineIds").(*jsObject)
	request, isText := proposal.get("requestDigest").(string)
	postingKeys, isKeys := proposal.get("postingKeys").(*jsArray)
	current(proposal.get("editId") == get(row, "id") && proposal.get("orderId") == get(row, "orderId") && receipt.get("requestDigest") == proposal.get("requestDigest") && isText &&
		digestShape.MatchString(request) && isKeys && sameSerial(receipt.get("postingKeys"), postingKeys), "activation operation receipt")
	for _, k := range []string{"origin", "ordinary", "ordinaryUnitFacts", "unitEconomics", "lines", "totals", "couponCodes", "pricesIncludeTax", "currency", "sourceCustody"} {
		current(sameSerial(proposed.get(k), v.get(k)), "proposal "+k+" differs from activation")
	}
	proposedCredit, isCredit := proposed.get("credit").(*jsObject)
	current(isCredit && sameSerial(proposedCredit.get("allocation"), get(credit, "allocation")) && sameSerial(proposedCredit.get("sourceCustodyAllocation"), get(credit, "sourceCustodyAllocation")) &&
		proposedCredit.get("basis") == get(credit, "basis") && proposedCredit.get("originDigest") == get(credit, "originDigest"), "proposal immutable funding differs")
	ids := map[any]bool{}
	for _, k := range lineIDs.names {
		ids[lineIDs.fields[k]] = true
	}
	lineCountOf := func() float64 { return number(path(v, "lines", "length")) }
	current(sameSerial(proposed.get("unitIds"), v.get("unitIds")) && sameSerial(proposed.get("originalUnitIndexes"), v.get("originalUnitIndexes")) &&
		sameSerial(proposed.get("lineage"), lineage) && sameSerial(activation.get("unitIds"), v.get("unitIds")) && sameSerial(activation.get("indexes"), v.get("originalUnitIndexes")) &&
		float64(len(lineIDs.names)) == lineCountOf() && float64(len(ids)) == lineCountOf() &&
		all(items(v.get("lines"), "v.lines.every"), func(l any) bool { return ids[get(l, "orderLineId")] }), "proposal unit lineage closure")
	predecessor := resolve(text(predecessorHash))
	byID := map[any]any{}
	for _, h := range items(get(e, "history"), "e.history.map") {
		byID[get(h, "id")] = h
	}
	staged, isStaged := activation.get("predecessor").(*jsObject)
	current(isStaged && creditDigest(staged.get("snapshot")) == predecessorHash && sameSerial(activation.get("lineage"), lineage) && sameSerial(activation.get("origin"), v.get("origin")) &&
		sameSerial(activation.get("ordinary"), v.get("ordinary")) && sameSerial(activation.get("ordinaryUnitFacts"), v.get("ordinaryUnitFacts")), "proposal predecessor source binding")
	verifyPredecessor(staged, e)
	captured, isCaptured := staged.get("consumedPositions").(*jsObject)
	oldLines := linesOf(predecessor)
	current(isCaptured && len(captured.names) == len(oldLines), "proposal consumed line closure")
	var capturedIDs []any
	for _, l := range oldLines {
		unitIDs := get(predecessor.get("unitIds"), lineID(l)).(*jsArray).items
		positions, ok := captured.get(lineID(l)).(*jsArray)
		current(ok && distinct(positions.items) == len(positions.items) && all(positions.items, func(p any) bool { return isIndex(p) && number(p) < float64(len(unitIDs)) }), "proposal consumed positions")
		for _, p := range positions.items {
			capturedIDs = append(capturedIDs, unitIDs[intOf(p)])
		}
	}
	sourceIDs, isSources := staged.get("consumedSourceUnitIds").(*jsArray)
	domain, present := unitMap(predecessor), flat(predecessor.get("unitIds"))
	ok = isSources && distinct(sourceIDs.items) == len(sourceIDs.items) && all(sourceIDs.items, func(id any) bool { return isString(id) && domain.has(id.(string)) })
	if ok {
		var held []any
		for _, id := range sourceIDs.items {
			if slices.Contains(present, id) {
				held = append(held, id)
			}
		}
		ok = sameSerial(sortedText(capturedIDs), sortedText(held)) && sameSerial(sortedText(sourceIDs.items), sortedText(each(get(lineage, "consumedUnitIds"), "v.lineage.consumedUnitIds")))
	}
	current(ok, "proposal consumed boundary differs")
	atActivation := list()
	for _, id := range get(credit, "atPricingRestoreIds").(*jsArray).items {
		h := byID[id]
		current(h != nil && truthy(h), "activation restoration absent from complete ledger")
		atActivation.items = append(atActivation.items, h)
	}
	current(historyDigest(atActivation.items) == get(credit, "atPricingRestoreDigest"), "activation restoration digest")
	var ownKeys []any
	for _, r := range atActivation.items {
		if !truthy(get(r, "allocation")) {
			continue
		}
		envelope := parsed(text(get(r, "allocation")))
		if get(envelope, "type") != editRestore || get(envelope, "editId") != get(lineage, "editId") {
			continue
		}
		current(get(envelope, "requestDigest") == request, "activation posted request digest")
		ownKeys = append(ownKeys, get(r, "idempotencyKey"))
	}
	current(sameSerial(sortedText(ownKeys), sortedText(postingKeys.items)), "activation posted effect closure")
	frozen := newOrdered[struct{}]()
	for _, id := range each(get(lineage, "consumedUnitIds"), "") {
		frozen.set(text(id), struct{}{})
	}
	refunds := list()
	for _, refund := range items(orElse(get(e, "refunds"), list()), "refunds.filter") {
		if includes(predecessor.get("admittedLegacyRefundIds"), get(refund, "id")) {
			refunds.items = append(refunds.items, refund)
			continue
		}
		if get(refund, "state") != "Settled" {
			continue
		}
		units := readRefundEvidence(refund)
		if units != nil && some(units.get("lines").(*jsArray).items, func(l any) bool {
			line := l.(*jsObject)
			if line.has("unitIds") {
				ids, ok := line.get("unitIds").(*jsArray)
				current(ok && all(ids.items, isString), "frozen unit ID vector")
				return some(ids.items, func(id any) bool { return frozen.has(id.(string)) })
			}
			return some(line.get("originalIndexes").(*jsArray).items, func(index any) bool {
				return index != nil && frozen.has(originalUnitID(path(e, "redemption", "id"), line.get("orderLineId"), index))
			})
		}) {
			refunds.items = append(refunds.items, refund)
		}
	}
	activationEvidence := e.(*jsObject).with("history", atActivation, "refunds", refunds)
	actual := consumedUnits(predecessor, activationEvidence, resolve, false)
	for _, id := range frozen.keys {
		current(actual.has(id), "frozen consumed unit lacks activation evidence")
	}
	input := pickFields(v, "origin", "ordinary", "couponCodes", "originalUnitIndexes", "ordinaryUnitFacts", "unitIds", "lineage").
		with("predecessor", predecessor, "evidence", activationEvidence, "pricingSources", pricingSources)
	if truthy(v.get("sourceCustody")) {
		input.set("sourceCustody", v.get("sourceCustody"))
	}
	current(sameSerial(buildPricing(input, true, resolve), v), "saved activation facts/hash differ")
	return viewV2(v, currentFunding(e))
}
