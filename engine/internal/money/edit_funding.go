package money

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
)

// The planning half of account-credit/edit-funding.ts: which cents of a redeemed credit an edit or a hand return gives
// back. A redemption is never rewritten; what comes back is posted beside it.

const (
	invalidRequest = "INVALID_REQUEST"
	replayConflict = "REPLAY_CONFLICT"
)

// FundingRefusal is a restoration that cannot be proven from the ledger. An admin has to reconcile it.
type FundingRefusal struct{ Code, Message string }

func (e *FundingRefusal) Error() string { return e.Message }

func catchFunding(err *error) {
	malformed(recover(), err)
	var r *fundingRefusal
	if *err != nil && errors.As(*err, &r) {
		*err = &FundingRefusal{r.code, r.message}
	}
}

// EditFundingPosting is one RESTORE row to post.
type EditFundingPosting struct {
	OrderLineID    string
	Quantity       int64
	Amount         int64
	IdempotencyKey string
	Allocation     string // the provenance, exactly as stored
	Units          []int64
	RefundID       *string
	Redemption     *CreditRedemption
}

// Restoration is the ledger row this posting becomes, under the id given.
func (p *EditFundingPosting) Restoration(id string) CreditRestoration {
	r := p.Redemption
	return CreditRestoration{ID: id, IdempotencyKey: p.IdempotencyKey, OrderID: r.OrderID, AccountCreditID: r.AccountCreditID, RelatedTransactionID: &r.ID, OrderLineID: &p.OrderLineID,
		RefundID: p.RefundID, Kind: "RESTORE", Status: "POSTED", Quantity: &p.Quantity, Amount: p.Amount, Delta: p.Amount, Allocation: &p.Allocation,
		OperationalAllocation: map[string][]int64{p.OrderLineID: p.Units}}
}

// CommittedEdit is the receipt of an edit whose restorations were posted before.
type CommittedEdit struct {
	RequestDigest string
	PostingKeys   []string
}

type EditFundingPlan struct {
	Replay        bool
	RequestDigest string
	Postings      []EditFundingPosting
	Allocation    map[string][]int64 // by the lines' new unit positions; nil on a replay
	State         CreditFundingState
}

func fundingStateOf(e *CreditEvidence) *fundingState {
	v := evidenceValue(e)
	return readFundingState(get(v, "redemption"), get(v, "history"), get(v, "historyComplete"))
}

func (s *fundingState) view() (out CreditFundingState) {
	if err := json.Unmarshal([]byte(plainJSON(s.value())), &out); err != nil {
		throwErr(err)
	}
	return out
}

// ReadCreditFundingState proves how much of each sold unit's credit is still spent.
func ReadCreditFundingState(e *CreditEvidence) (out CreditFundingState, err error) {
	defer catchFunding(&err)
	return fundingStateOf(e).view(), nil
}

func funds(ok bool, message string) { funded(ok, invalidRequest, message) }

func numbers(vs []int64) *jsArray {
	out := list()
	for _, v := range vs {
		out.items = append(out.items, float64(v))
	}
	return out
}

type creditChange struct{ index, before, after int64 }

func planPosting(r *CreditRedemption, envelope *jsObject, line string, quantity int64, changes []creditChange) EditFundingPosting {
	units, cents, amount := list(), []int64{}, int64(0)
	for _, c := range changes {
		units.items = append(units.items, newObject("index", float64(c.index), "before", float64(c.before), "after", float64(c.after)))
		cents = append(cents, c.before-c.after)
		amount += c.before - c.after
	}
	funds(amount <= MaxCents, "Credit sum exceeds integer cents")
	envelope = envelope.with("version", 1.0, "redemptionId", r.ID, "orderId", *r.OrderID, "accountCreditId", r.AccountCreditID, "orderLineId", line, "units", units)
	return EditFundingPosting{OrderLineID: line, Quantity: quantity, Amount: amount, IdempotencyKey: restorationKey(envelope), Allocation: serialUTF16(envelope), Units: cents, Redemption: r}
}

func remove(s *CreditFundingState, line string, changes []creditChange, returned bool) {
	for _, c := range changes {
		s.Remaining[line][c.index] = c.after
		if returned {
			s.ReturnedIndexes[line] = append(s.ReturnedIndexes[line], c.index)
		}
	}
	slices.Sort(s.ReturnedIndexes[line])
}

func sumUnits(m map[string][]int64) (n int64) {
	for _, units := range m {
		for _, v := range units {
			n += v
		}
	}
	return n
}

func sortedLines[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.SortFunc(out, localeCompare)
	return out
}

// PlanEditCreditFunding compares what each unit of an edited order may keep with what is still spent on it. A unit that
// left the order gives everything back for good; one that became cheaper gives back the difference and stays.
func PlanEditCreditFunding(e *CreditEvidence, editID string, lines []FundingTargetLine, committed *CommittedEdit) (out *EditFundingPlan, err error) {
	defer catchFunding(&err)
	state, r := fundingStateOf(e).view(), &e.Redemption
	funds(uuidShape.MatchString(editID), "Native edit identity & target lines required")
	targets := map[string]FundingTargetLine{}
	for _, l := range lines {
		_, seen := targets[l.OrderLineID]
		funds(uuidShape.MatchString(l.OrderLineID) && !seen, "Duplicate or unproven target line")
		targets[l.OrderLineID] = l
		indexes := map[int64]bool{}
		for _, u := range l.Units {
			ok := u.MaximumCredit >= 0 && u.MaximumCredit <= MaxCents && len(u.UnitID) <= 255
			if i := u.OriginalIndex; i != nil {
				ok = ok && *i >= 0 && *i < int64(len(state.Remaining[l.OrderLineID])) && !indexes[*i]
				indexes[*i] = true
			}
			funds(ok, "Invalid or transferred immutable unit index")
		}
	}
	sorted := slices.Clone(lines)
	slices.SortFunc(sorted, func(a, b FundingTargetLine) int { return localeCompare(a.OrderLineID, b.OrderLineID) })
	digest := sha(serialUTF16(newObject("redemptionId", r.ID, "editId", editID, "lines", toValue(sorted))))

	var keys []string
	same := true
	for _, h := range e.History {
		if env := restorationEnvelope(toValue(h)); env != nil && env.get("type") == editRestore && env.get("editId") == editID {
			keys = append(keys, h.IdempotencyKey)
			same = same && env.get("requestDigest") == digest
		}
	}
	if committed != nil {
		posted := slices.Clone(committed.PostingKeys)
		slices.SortFunc(posted, compareUTF16)
		slices.SortFunc(keys, compareUTF16)
		funded(committed.RequestDigest == digest && len(slices.Compact(slices.Clone(posted))) == len(posted) && slices.Equal(posted, keys) && same, replayConflict,
			"Edit replay payload or posted effect closure differs")
		return &EditFundingPlan{Replay: true, RequestDigest: digest, State: state}, nil
	}
	funded(len(keys) == 0, replayConflict, "Posted edit restoration lacks durable edit receipt")

	out = &EditFundingPlan{RequestDigest: digest, Allocation: map[string][]int64{}}
	for _, line := range sortedLines(state.Remaining) {
		wanted := map[int64]int64{}
		for _, u := range targets[line].Units {
			if u.OriginalIndex == nil {
				continue
			}
			wanted[*u.OriginalIndex] = u.MaximumCredit
			funds(slices.Contains(state.ReturnedIndexes[line], *u.OriginalIndex) == (u.Consumed != nil && *u.Consumed), "Returned unit funding cannot be reattached or consumed without posted proof")
		}
		var gone, cheaper []creditChange
		for i, before := range state.Remaining[line] {
			index := int64(i)
			if slices.Contains(state.ReturnedIndexes[line], index) {
				continue
			}
			keep, retained := wanted[index]
			if !retained {
				gone = append(gone, creditChange{index, before, 0})
			} else if keep < before {
				cheaper = append(cheaper, creditChange{index, before, keep})
			}
		}
		envelope := newObject("type", editRestore, "editId", editID, "requestDigest", digest)
		if len(gone) > 0 {
			out.Postings = append(out.Postings, planPosting(r, envelope.with("cause", "quantity_return"), line, int64(len(gone)), gone))
			remove(&state, line, gone, true)
		}
		if len(cheaper) > 0 {
			out.Postings = append(out.Postings, planPosting(r, envelope.with("cause", "unit_correction"), line, 0, cheaper))
			remove(&state, line, cheaper, false)
		}
	}
	for _, l := range lines {
		units := make([]int64, len(l.Units))
		for i, u := range l.Units {
			if u.OriginalIndex != nil {
				units[i] = state.Remaining[l.OrderLineID][*u.OriginalIndex]
			}
		}
		out.Allocation[l.OrderLineID] = units
	}
	for _, p := range out.Postings {
		state.Restored += p.Amount
	}
	state.Retained = sumUnits(state.Remaining)
	funded(state.Restored+state.Retained == state.Redeemed && sumUnits(out.Allocation) == state.Retained, ambiguousHistory, "Planned funding does not conserve full redemption")
	out.State = state
	return out, nil
}

// PlanManualCreditReturn gives back the credit of units an admin returned by hand. A nil index is a unit the credit never
// paid for; nil without an error means there is nothing to post.
func PlanManualCreditReturn(e *CreditEvidence, operationID, line string, indexes []*int64) (out *EditFundingPosting, err error) {
	defer catchFunding(&err)
	state := fundingStateOf(e).view()
	funds(uuidShape.MatchString(line) && len(indexes) > 0 && operationID != "" && len(operationID) <= 153, "Explicit unit-return identity required")
	var changes []creditChange
	seen := map[int64]bool{}
	for _, i := range indexes {
		if i == nil {
			continue
		}
		funds(*i >= 0 && *i < int64(len(state.Remaining[line])) && !seen[*i] && !slices.Contains(state.ReturnedIndexes[line], *i), "Returned unit identity is missing, repeated or already consumed")
		seen[*i] = true
		changes = append(changes, creditChange{*i, state.Remaining[line][*i], 0})
	}
	if len(changes) == 0 {
		return nil, nil
	}
	p := planPosting(&e.Redemption, newObject("type", unitRestore, "cause", "quantity_return", "operation", newObject("kind", "manual_return", "id", operationID)), line, int64(len(changes)), changes)
	return &p, nil
}

// EditLedgerDigest identifies the ledger an edit was planned on. It covers the whole stored rows, each as its JSON.
func EditLedgerDigest(redemption json.RawMessage, history []json.RawMessage) (digest string, err error) {
	defer catchMalformed(&err)
	rows := list()
	for _, h := range history {
		rows.items = append(rows.items, toValue(h))
	}
	return sha(serial(newObject("redemption", toValue(redemption), "history", list(sortedByID(rows.items)...)))), nil
}

// EditRefundsDigest identifies the refunds an edit was planned on. own are the edit's own refunds: the one that settles it
// and those that failed before it. An edit is planned before it asks for any, so leaving them out gives the digest of the
// plan again. They may not carry merchandise.
func EditRefundsDigest(refunds []CreditRefund, own map[string]bool) (digest string, err error) {
	defer catchMalformed(&err)
	kept := []CreditRefund{}
	for _, r := range refunds {
		if !own[r.ID] {
			kept = append(kept, r)
		} else if len(r.Lines) > 0 {
			return "", errors.New("Prepared settlement refund cannot consume merchandise.")
		}
	}
	slices.SortFunc(kept, func(a, b CreditRefund) int { return localeCompare(a.ID, b.ID) })
	return sha(serial(toValue(kept))), nil
}

// CreditUnitReturns is a refund's frozen choice of the units it returns.
type CreditUnitReturns struct {
	RedemptionID string `json:"redemptionId"`
	Lines        []struct {
		OrderLineID     string   `json:"orderLineId"`
		OriginalIndexes []*int64 `json:"originalIndexes"`
	} `json:"lines"`
}

// ReadCreditUnitReturns reads a refund's frozen units; nil means it froze none.
func ReadCreditUnitReturns(metadata json.RawMessage) (out *CreditUnitReturns, err error) {
	defer catchFunding(&err)
	v := readUnitReturns(toValue(metadata))
	if v == nil {
		return nil, nil
	}
	out = &CreditUnitReturns{}
	return out, json.Unmarshal([]byte(plainJSON(v)), out)
}

// MarshalJSON is the plan as a prepared edit stores it.
func (p EditFundingPlan) MarshalJSON() ([]byte, error) {
	postings := make([]map[string]any, len(p.Postings))
	for i := range p.Postings {
		r := p.Postings[i].Restoration("")
		postings[i] = map[string]any{"kind": r.Kind, "status": r.Status, "relatedTransactionId": r.RelatedTransactionID, "orderId": r.OrderID, "accountCreditId": r.AccountCreditID, "orderLineId": r.OrderLineID,
			"quantity": r.Quantity, "amount": r.Amount, "delta": r.Delta, "idempotencyKey": r.IdempotencyKey, "allocation": r.Allocation, "operationalAllocation": r.OperationalAllocation}
	}
	return jsonx.Marshal(map[string]any{"ok": true, "replay": p.Replay, "requestDigest": p.RequestDigest, "postings": postings, "allocation": p.Allocation, "state": p.State})
}
