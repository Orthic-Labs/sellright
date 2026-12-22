package refunds

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// The proof of what is left of an order's store credit, unit by unit: the redemption says what each unit carried, and
// every restoration since says which units gave it back. A history that does not add up to the redemption is refused, never
// repaired. (money has the same reader unexported; see the package's notes on what it should export.)

const (
	editRestore    = "account_credit.edit_restore"
	unitRestore    = "account_credit.unit_restore"
	quantityReturn = "quantity_return"
	unitCorrection = "unit_correction"
)

var (
	uuidShape   = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	digestShape = regexp.MustCompile(`^[a-f0-9]{64}$`)
	unitNumber  = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
)

type funding struct {
	remaining map[string][]int64
	returned  map[string][]int64 // unit indexes given back for good
	lines     []string
}

func (f *funding) isReturned(line string, index int64) bool {
	return slices.Contains(f.returned[line], index)
}

// open is the first n units of a line that were not returned.
func (f *funding) open(line string, n int64) []int64 {
	var out []int64
	for i := range f.remaining[line] {
		if !f.isReturned(line, int64(i)) && int64(len(out)) < n {
			out = append(out, int64(i))
		}
	}
	return out
}

// Field order is the sorted key order the text is stored in.
type restoreOperation struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type unitChange struct {
	After  int64 `json:"after"`
	Before int64 `json:"before"`
	Index  int64 `json:"index"`
}

type restoreEnvelope struct {
	AccountCreditID string            `json:"accountCreditId"`
	Cause           string            `json:"cause"`
	EditID          string            `json:"editId,omitempty"`
	Operation       *restoreOperation `json:"operation,omitempty"`
	OrderID         string            `json:"orderId"`
	OrderLineID     string            `json:"orderLineId"`
	RedemptionID    string            `json:"redemptionId"`
	RequestDigest   string            `json:"requestDigest,omitempty"`
	Type            string            `json:"type"`
	Units           []unitChange      `json:"units"`
	Version         int64             `json:"version"`
}

func (e *restoreEnvelope) key() string {
	if e.Type == editRestore {
		return "edit:" + e.EditID + ":credit:" + e.RedemptionID + ":line:" + e.OrderLineID + ":" + e.Cause
	}
	if e.Operation.Kind == "refund" {
		return "refund:" + e.Operation.ID + ":line:" + e.OrderLineID
	}
	return "manual:" + e.Operation.ID
}

func validOperation(o *restoreOperation) bool {
	return o != nil && (o.Kind == "refund" || o.Kind == "manual_return") && o.ID != "" && jsnum.Len(o.ID) <= 153 && (o.Kind != "refund" || uuidShape.MatchString(o.ID))
}

// parseEnvelope returns nil for a row from before envelopes existed.
func parseEnvelope(allocation *string) (*restoreEnvelope, error) {
	if allocation == nil {
		return nil, nil
	}
	if !json.Valid([]byte(*allocation)) {
		return nil, errors.New("Unreadable restoration allocation")
	}
	kind := text(fields(json.RawMessage(*allocation))["type"])
	if kind != editRestore && kind != unitRestore {
		if strings.HasPrefix(kind, "account_credit.") {
			return nil, errors.New("Unsupported account-credit restoration provenance")
		}
		return nil, nil
	}
	var e restoreEnvelope
	ok := json.Unmarshal([]byte(*allocation), &e) == nil && e.Version == 1 && len(e.Units) > 0
	if kind == unitRestore {
		if !ok || e.Cause != quantityReturn || !validOperation(e.Operation) {
			return nil, errors.New("Invalid unit-restoration operation provenance")
		}
		return &e, nil
	}
	if !ok || e.Cause != quantityReturn && e.Cause != unitCorrection || !uuidShape.MatchString(e.EditID) || !digestShape.MatchString(e.RequestDigest) {
		return nil, errors.New("Invalid versioned restoration provenance")
	}
	return &e, nil
}

func isCents(v int64) bool { return v >= 0 && v <= credit.MaxCents }

func sum(values []int64) (int64, error) {
	var total int64
	for _, v := range values {
		total += v
	}
	if !isCents(total) {
		return 0, errors.New("Credit sum exceeds integer cents")
	}
	return total, nil
}

// readFunding proves the state of a redemption from its complete history.
func readFunding(r money.CreditRedemption, history []money.CreditRestoration) (*funding, error) {
	if r.Kind != "REDEEM" || r.Status != "POSTED" || !uuidShape.MatchString(r.ID) || r.OrderID == nil || !uuidShape.MatchString(*r.OrderID) ||
		!uuidShape.MatchString(r.AccountCreditID) || !isCents(r.Amount) || r.Amount == 0 || r.Delta != -r.Amount || r.OperationalAllocation == nil {
		return nil, errors.New("Proven POSTED redemption & native order allocation required")
	}
	if len(r.OperationalAllocation) == 0 {
		return nil, errors.New("Missing full redemption allocation")
	}
	f := &funding{remaining: map[string][]int64{}, returned: map[string][]int64{}, lines: slices.Sorted(maps.Keys(r.OperationalAllocation))}
	var all []int64
	for _, l := range f.lines {
		units := r.OperationalAllocation[l]
		if !uuidShape.MatchString(l) || len(units) == 0 || slices.ContainsFunc(units, func(v int64) bool { return !isCents(v) }) {
			return nil, errors.New("Invalid immutable native-line unit vector")
		}
		f.remaining[l], f.returned[l] = slices.Clone(units), []int64{}
		all = append(all, units...)
	}
	if total, err := sum(all); err != nil || total != r.Amount {
		return nil, cmp.Or(err, errors.New("Full allocation differs from redemption amount"))
	}
	type modern struct {
		row money.CreditRestoration
		env *restoreEnvelope
	}
	type group struct {
		quantity int64
		amounts  []int64
	}
	var envelopes []modern
	legacy, ids, keys := map[string]*group{}, map[string]bool{}, map[string]bool{}
	var restored int64
	for _, h := range history {
		if h.ID == "" || ids[h.ID] || h.IdempotencyKey == "" || keys[h.IdempotencyKey] || h.Kind != "RESTORE" || h.Status != "POSTED" || deref(h.OrderID) != *r.OrderID ||
			h.AccountCreditID != r.AccountCreditID || deref(h.RelatedTransactionID) != r.ID || h.OrderLineID == nil || f.remaining[*h.OrderLineID] == nil ||
			!isCents(h.Amount) || h.Delta != h.Amount {
			return nil, errors.New("Restoration identity, native line or posted amount is unproven")
		}
		ids[h.ID], keys[h.IdempotencyKey] = true, true
		restored += h.Amount
		e, err := parseEnvelope(h.Allocation)
		if err != nil {
			return nil, err
		}
		if e != nil {
			envelopes = append(envelopes, modern{h, e})
			continue
		}
		if h.Quantity == nil || *h.Quantity <= 0 {
			return nil, errors.New("Unversioned monetary restoration requires reconciliation")
		}
		g := legacy[*h.OrderLineID]
		if g == nil {
			g = &group{}
			legacy[*h.OrderLineID] = g
		}
		g.quantity += *h.Quantity
		g.amounts = append(g.amounts, h.Amount)
	}
	for l, g := range legacy { // rows from before envelopes returned units from the front
		units := r.OperationalAllocation[l]
		if g.quantity > int64(len(units)) {
			return nil, errors.New("Legacy restoration fails frozen prefix proof")
		}
		got, err := sum(g.amounts)
		want, err2 := sum(units[:g.quantity])
		if err != nil || err2 != nil || got != want {
			return nil, errors.New("Legacy restoration fails frozen prefix proof")
		}
		for i := range g.quantity {
			f.returned[l] = append(f.returned[l], i)
			f.remaining[l][i] = 0
		}
	}
	type edge struct {
		before, after int64
		returns       bool
	}
	chains, digests := map[string][]edge{}, map[string]string{}
	at := func(line string, index int64) string { return line + ":" + strconv.FormatInt(index, 10) }
	for _, m := range envelopes {
		e, returns := m.env, m.env.Cause == quantityReturn
		quantity := int64(0)
		if returns {
			quantity = int64(len(e.Units))
		}
		if e.RedemptionID != r.ID || e.OrderID != *r.OrderID || e.AccountCreditID != r.AccountCreditID || e.OrderLineID != *m.row.OrderLineID ||
			m.row.IdempotencyKey != e.key() || m.row.Quantity == nil || *m.row.Quantity != quantity {
			return nil, errors.New("Envelope & restoration row differ")
		}
		if e.Type == unitRestore {
			if e.Operation.Kind == "refund" && deref(m.row.RefundID) != e.Operation.ID || e.Operation.Kind != "refund" && m.row.RefundID != nil {
				return nil, errors.New("Restoration operation differs from refund linkage")
			}
		} else {
			if m.row.RefundID != nil {
				return nil, errors.New("Edit restoration cannot carry refund linkage")
			}
			if d, seen := digests[e.EditID]; seen && d != e.RequestDigest {
				return nil, errors.New("Edit has conflicting request digests")
			}
			digests[e.EditID] = e.RequestDigest
		}
		seen := map[int64]bool{}
		var freed []int64
		for _, u := range e.Units {
			if u.Index < 0 || u.Index >= int64(len(r.OperationalAllocation[e.OrderLineID])) || seen[u.Index] || !isCents(u.Before) || !isCents(u.After) || u.After > u.Before ||
				returns && u.After != 0 || !returns && u.After >= u.Before || f.isReturned(e.OrderLineID, u.Index) {
				return nil, errors.New("Invalid, duplicate or legacy-returned unit index")
			}
			seen[u.Index] = true
			k := at(e.OrderLineID, u.Index)
			chains[k] = append(chains[k], edge{u.Before, u.After, returns})
			freed = append(freed, u.Before-u.After)
		}
		if total, err := sum(freed); err != nil || total != m.row.Amount || !reflect.DeepEqual(m.row.OperationalAllocation, map[string][]int64{e.OrderLineID: freed}) {
			return nil, errors.New("Restoration allocation does not conserve cents")
		}
	}
	var retained []int64
	for _, l := range f.lines { // before and after amounts prove the order of events without timestamps
		for i := range f.remaining[l] {
			chain := chains[at(l, int64(i))]
			slices.SortStableFunc(chain, func(a, b edge) int {
				return cmp.Or(cmp.Compare(b.before, a.before), cmp.Compare(boolInt(a.returns), boolInt(b.returns)))
			})
			current, returned := r.OperationalAllocation[l][i], false
			for _, e := range chain {
				if returned || e.before != current {
					return nil, errors.New("Unit restoration chain has a gap, overlap or double consumption")
				}
				current, returned = e.after, e.returns
			}
			if len(chain) > 0 {
				f.remaining[l][i] = current
			}
			if returned {
				f.returned[l] = append(f.returned[l], int64(i))
			}
		}
		slices.Sort(f.returned[l])
		retained = append(retained, f.remaining[l]...)
	}
	if left, err := sum(retained); err != nil || restored+left != r.Amount {
		return nil, errors.New("Full redemption conservation failed")
	}
	return f, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// unitPosting is one RESTORE row to write.
type unitPosting struct {
	quantity, amount int64
	key, allocation  string
	operational      map[string][]int64
}

// planUnitReturn gives back exactly the units at indexes. A nil index is a unit an edit added, which never carried credit;
// a selection of only those posts nothing.
func planUnitReturn(f *funding, r money.CreditRedemption, op restoreOperation, lineID string, indexes []*int64) (*unitPosting, error) {
	if !uuidShape.MatchString(lineID) || len(indexes) == 0 || !validOperation(&op) {
		return nil, errors.New("Explicit unit-return identity required")
	}
	seen := map[int64]bool{}
	var units []unitChange
	var cents []int64
	for _, i := range indexes {
		if i == nil {
			continue
		}
		if *i < 0 || *i >= int64(len(f.remaining[lineID])) || seen[*i] || f.isReturned(lineID, *i) {
			return nil, errors.New("Returned unit identity is missing, repeated or already consumed")
		}
		seen[*i] = true
		units = append(units, unitChange{Index: *i, Before: f.remaining[lineID][*i]})
		cents = append(cents, f.remaining[lineID][*i])
	}
	if len(units) == 0 {
		return nil, nil
	}
	amount, err := sum(cents)
	if err != nil {
		return nil, err
	}
	e := restoreEnvelope{Version: 1, Type: unitRestore, Cause: quantityReturn, RedemptionID: r.ID, OrderID: deref(r.OrderID), AccountCreditID: r.AccountCreditID,
		OrderLineID: lineID, Operation: &op, Units: units}
	b, err := jsonx.Marshal(e)
	if err != nil {
		return nil, err
	}
	return &unitPosting{int64(len(units)), amount, e.key(), string(b), map[string][]int64{lineID: cents}}, nil
}

func originalUnitID(redemptionID, lineID string, index int64) string {
	return fmt.Sprintf("original:%s:%s:%d", redemptionID, lineID, index)
}

// digest is the source's stable digest: keys sorted, SHA-256 of the text.
func digest(v any) (string, error) {
	raw, ok := v.(json.RawMessage)
	if !ok {
		b, err := jsonx.Marshal(v)
		if err != nil {
			return "", err
		}
		raw = b
	}
	if len(raw) == 0 {
		raw = json.RawMessage("null")
	}
	return money.CreditPricingSnapshotDigest(raw)
}

type economics struct {
	Net             int64 `json:"net"`
	Gross           int64 `json:"gross"`
	CashRefundGross int64 `json:"cashRefundGross"`
}

// unitReturn is the units of one line a refund froze when it was reserved.
type unitReturn struct {
	OrderLineID     string      `json:"orderLineId"`
	Positions       []int64     `json:"positions"`
	OriginalIndexes []*int64    `json:"originalIndexes"`
	CreditCents     []int64     `json:"creditCents"`
	UnitIDs         []string    `json:"unitIds,omitempty"`
	PresentUnitIDs  *[]string   `json:"presentUnitIds,omitempty"`
	UnitEconomics   []economics `json:"unitEconomics,omitempty"`
}

// unitReturns is stored in refund.metadata.creditUnitReturns. Later returns and edits read it; positions are evidence of
// that moment only, the unit ids are what stays true.
type unitReturns struct {
	Version        int64        `json:"version"`
	RedemptionID   string       `json:"redemptionId"`
	SnapshotHash   string       `json:"snapshotHash,omitempty"`
	SnapshotDigest string       `json:"snapshotDigest"`
	RequestDigest  string       `json:"requestDigest,omitempty"`
	Lines          []unitReturn `json:"lines"`
}

func (u *unitReturns) line(id string) *unitReturn {
	if u == nil {
		return nil
	}
	for i := range u.Lines {
		if u.Lines[i].OrderLineID == id {
			return &u.Lines[i]
		}
	}
	return nil
}

func distinct[T comparable](xs []T) bool {
	seen := map[T]bool{}
	for _, x := range xs {
		if seen[x] {
			return false
		}
		seen[x] = true
	}
	return true
}

func bornUnitID(id, lineID string) bool {
	p := strings.Split(id, ":")
	if len(p) != 4 || p[2] != lineID || !unitNumber.MatchString(p[3]) {
		return false
	}
	if n, err := strconv.ParseInt(p[3], 10, 64); err != nil || n > jsnum.MaxSafeInteger {
		return false
	}
	return p[0] == "vendure" && digestShape.MatchString(p[1]) || p[0] == "edit" && uuidShape.MatchString(p[1])
}

// readUnitReturns returns nil when the refund froze no units.
func readUnitReturns(metadata json.RawMessage) (*unitReturns, error) {
	raw, ok := fields(metadata)["creditUnitReturns"]
	if !ok {
		return nil, nil
	}
	var u unitReturns
	d := fields(raw)
	if json.Unmarshal(raw, &u) != nil || u.Version != 1 && u.Version != 2 || !digestShape.MatchString(u.SnapshotDigest) || u.Lines == nil || d["requestDigest"] == nil ||
		d["redemptionId"] == nil || u.Version == 2 && !digestShape.MatchString(u.SnapshotHash) {
		return nil, errors.New("Invalid frozen refund unit identity")
	}
	seenLines, seenUnits := map[string]bool{}, map[string]bool{}
	for _, l := range u.Lines {
		var originals []int64
		bad := seenLines[l.OrderLineID] || len(l.Positions) == 0 || len(l.Positions) != len(l.OriginalIndexes) || len(l.Positions) != len(l.CreditCents) || !distinct(l.Positions) ||
			slices.ContainsFunc(l.Positions, func(i int64) bool { return i < 0 }) || slices.ContainsFunc(l.CreditCents, func(v int64) bool { return !isCents(v) })
		for p, i := range l.OriginalIndexes {
			switch {
			case bad:
			case i == nil:
				bad = l.CreditCents[p] != 0
			default:
				originals = append(originals, *i)
				bad = *i < 0
			}
		}
		if bad || !distinct(originals) {
			return nil, errors.New("Invalid frozen refund unit vectors")
		}
		seenLines[l.OrderLineID] = true
		if u.Version == 1 {
			continue
		}
		if len(l.UnitIDs) != len(l.Positions) || len(l.UnitEconomics) != len(l.Positions) {
			return nil, errors.New("Frozen refund lacks stable unit custody")
		}
		if l.PresentUnitIDs != nil && (!distinct(*l.PresentUnitIDs) || slices.ContainsFunc(*l.PresentUnitIDs, func(id string) bool { return !slices.Contains(l.UnitIDs, id) })) {
			return nil, errors.New("Invalid frozen physical unit membership")
		}
		for p, id := range l.UnitIDs {
			named := bornUnitID(id, l.OrderLineID)
			if i := l.OriginalIndexes[p]; i != nil {
				named = id == originalUnitID(u.RedemptionID, l.OrderLineID, *i)
			}
			e := l.UnitEconomics[p]
			if seenUnits[id] || !named || !isCents(e.Net) || !isCents(e.Gross) || !isCents(e.CashRefundGross) {
				return nil, errors.New("Invalid frozen stable unit identity or economics")
			}
			seenUnits[id] = true
		}
	}
	delete(d, "requestDigest")
	base := map[string]json.RawMessage{"version": d["version"], "redemptionId": d["redemptionId"], "snapshotDigest": d["snapshotDigest"], "lines": d["lines"]}
	if u.Version == 2 {
		base["snapshotHash"] = d["snapshotHash"]
	}
	got, err := digest(base)
	if err != nil {
		return nil, err
	}
	if got != u.RequestDigest {
		return nil, errors.New("Frozen refund unit digest differs")
	}
	return &u, nil
}

// readRefundEvidence also checks that the frozen units are exactly the refund's lines.
func readRefundEvidence(metadata json.RawMessage, lines []refundLine) (*unitReturns, error) {
	u, err := readUnitReturns(metadata)
	if err != nil || u == nil {
		return nil, err
	}
	closed := len(u.Lines) == len(lines)
	for _, l := range lines {
		f := u.line(l.orderLineID)
		if f == nil || int64(len(f.Positions)) != l.quantity {
			closed = false
			break
		}
		if u.Version == 2 {
			var cash int64
			for _, e := range f.UnitEconomics {
				cash += e.CashRefundGross
			}
			closed = closed && cash == l.amount
		}
	}
	if !closed {
		return nil, errors.New("Frozen refund unit closure differs from refund lines")
	}
	return u, nil
}
