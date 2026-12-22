package credit

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// EditFunding is a planned edit's effect on the credit an order was paid with.
type EditFunding struct {
	Evidence *Evidence
	Plan     *money.EditFundingPlan
}

func allocated(redeem *Entry) error {
	if isNull(redeem.OperationalAllocation) {
		return fail(Allocated, "Imported credit allocation requires reconciliation before restoration or edit funding.")
	}
	return nil
}

// PrepareEdit plans what an edit gives back, under the order's and the account's locks. nil means the order was not paid
// with credit.
func (s *Service) PrepareEdit(ctx context.Context, tx *tenancy.Tx, orderID, editID string, lines []money.FundingTargetLine, committed *money.CommittedEdit) (*EditFunding, error) {
	f, _, err := s.prepareEdit(ctx, tx, orderID, editID, lines, committed)
	return f, err
}

func (s *Service) prepareEdit(ctx context.Context, tx *tenancy.Tx, orderID, editID string, lines []money.FundingTargetLine, committed *money.CommittedEdit) (*EditFunding, *Account, error) {
	o, err := s.lockOrder(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	redeem, err := redemptionForOrder(ctx, tx, orderID)
	if err != nil || redeem == nil {
		return nil, nil, err
	}
	if err := allocated(redeem); err != nil {
		return nil, nil, err
	}
	a, err := lockAccount(ctx, tx, redeem.AccountCreditID)
	if err != nil {
		return nil, nil, err
	}
	if a.Currency != o.currency {
		return nil, nil, fail(Conflict, "Credit funding currency differs from order")
	}
	e, err := ReadFunding(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	plan, err := money.PlanEditCreditFunding(&e.CreditEvidence, editID, lines, committed)
	if err != nil {
		return nil, nil, refused(err)
	}
	return &EditFunding{e, plan}, a, nil
}

func refused(err error) error {
	if r, ok := err.(*money.FundingRefusal); ok {
		return fail(Allocated, "%s", r.Message)
	}
	return err
}

// PostEdit gives back what a committed edit freed. The transaction must also store the edit's receipt.
func (s *Service) PostEdit(ctx context.Context, tx *tenancy.Tx, orderID, editID string, lines []money.FundingTargetLine) (*EditFunding, error) {
	f, a, err := s.prepareEdit(ctx, tx, orderID, editID, lines, nil)
	if err != nil || f == nil {
		return nil, err
	}
	redeem, err := redemptionForOrder(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	for i := range f.Plan.Postings {
		if a, _, err = s.postRestoration(ctx, tx, a, redeem, &f.Plan.Postings[i], nil, "Committed order edit"); err != nil {
			return nil, err
		}
	}
	return f, nil
}

func (s *Service) postRestoration(ctx context.Context, tx *tenancy.Tx, a *Account, redeem *Entry, p *money.EditFundingPosting, actor *string, reason string) (*Account, *Entry, error) {
	a, err := s.setBalance(ctx, tx, a, a.Balance+p.Amount)
	if err != nil {
		return nil, nil, err
	}
	operational, err := json.Marshal(map[string][]int64{p.OrderLineID: p.Units})
	if err != nil {
		return nil, nil, err
	}
	e, err := oneEntry(ctx, tx, `INSERT INTO account_credit_transaction (store_id, account_credit_id, kind, status, amount, delta, balance_after, related_transaction_id, idempotency_key,
		reason, actor, order_id, order_code, order_line_id, quantity, allocation, operational_allocation)
		VALUES ($1, $2, 'RESTORE', 'POSTED', $3, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::text::jsonb) RETURNING `+entryColumns,
		tx.StoreID(), a.ID, p.Amount, a.Balance, redeem.ID, p.IdempotencyKey, reason, actor, redeem.OrderID, redeem.OrderCode, p.OrderLineID, p.Quantity, p.Allocation, string(operational))
	return a, e, err
}

// ManualReturn is goods an admin took back outside a refund.
type ManualReturn struct {
	AccountID, OrderID, OrderLineID string
	Quantity, ExpectedCents         int64
	Operator
}

func billedQuantities(ctx context.Context, tx *tenancy.Tx, orderID string) ([]money.LineQuantity, error) {
	lines, err := billedLines(ctx, tx, orderID)
	out := make([]money.LineQuantity, len(lines))
	for i, l := range lines {
		out[i] = money.LineQuantity{ID: l.id, Quantity: l.quantity}
	}
	return out, err
}

// AnchorImported writes the placement of an imported credited order onto the order, before a refund or return changes the
// history it was built on. An order that has a snapshot is left alone. It returns the order's snapshot and evidence.
func (s *Service) AnchorImported(ctx context.Context, tx *tenancy.Tx, orderID string) (json.RawMessage, *Evidence, error) {
	o, err := s.lockOrder(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	redeem, err := redemptionForOrder(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	if redeem != nil {
		if _, err := lockAccount(ctx, tx, redeem.AccountCreditID); err != nil {
			return nil, nil, err
		}
	}
	read := func() (snapshot json.RawMessage, e *Evidence, err error) {
		if err := tx.QueryRow(ctx, `SELECT pricing_snapshot FROM "order" WHERE store_id = $1 AND id = $2`, tx.StoreID(), orderID).Scan(&snapshot); err != nil {
			return nil, nil, err
		}
		e, err = ReadEvidence(ctx, tx, orderID)
		return snapshot, e, err
	}
	snapshot, e, err := read()
	if err != nil || !isNull(snapshot) || e == nil || isNull(e.ImportedOrigin) {
		return snapshot, e, err
	}
	quantities, err := billedQuantities(ctx, tx, orderID)
	if err != nil {
		return nil, nil, err
	}
	prove := func(snapshot json.RawMessage, e *Evidence) error {
		_, err := money.ReadCurrentOrderPricingSnapshot(snapshot, money.CurrentPricingContext{
			SnapshotContext: money.SnapshotContext{Currency: o.currency, OrderLines: quantities, Mode: money.ModeRefund}, Evidence: &e.CreditEvidence, Sources: e.Sources})
		return err
	}
	if err := prove(e.ImportedOrigin, e); err != nil {
		return nil, nil, err
	}
	if _, err := tx.Exec(ctx, `UPDATE "order" SET pricing_snapshot = $3::text::jsonb WHERE store_id = $1 AND id = $2 AND pricing_snapshot IS NULL`, tx.StoreID(), orderID, string(e.ImportedOrigin)); err != nil {
		return nil, nil, err
	}
	if snapshot, e, err = read(); err != nil {
		return nil, nil, err
	}
	if e == nil || isNull(snapshot) {
		return nil, nil, fail(Conflict, "Imported origin adoption lost canonical snapshot")
	}
	return snapshot, e, prove(snapshot, e)
}

// RestoreManual gives back the credit spent on returned units. Replaying the operation returns the first restoration.
func (s *Service) RestoreManual(ctx context.Context, tx *tenancy.Tx, in ManualReturn) (*Entry, error) {
	if err := in.check(); err != nil {
		return nil, err
	}
	if err := cents(in.ExpectedCents, "Expected restoration", false); err != nil {
		return nil, err
	}
	if in.Quantity < 1 {
		return nil, fail(InvalidInput, "Positive return quantity required")
	}
	o, err := s.lockOrder(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if pending, err := orderstate.HasPendingEdit(ctx, tx, in.OrderID); err != nil || pending {
		return nil, fail(Conflict, "Resolve pending order edit before manual credit restoration")
	}
	redeem, err := redemptionForOrder(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if redeem == nil || redeem.AccountCreditID != in.AccountID {
		return nil, fail(Missing, "No redeemed credit on linked order")
	}
	if err := allocated(redeem); err != nil {
		return nil, err
	}
	a, err := lockAccount(ctx, tx, in.AccountID)
	if err != nil {
		return nil, err
	}
	if a.Currency != o.currency {
		return nil, fail(Conflict, "Restoration currency differs from order")
	}
	key := "manual:" + in.Key
	prior, err := priorOperation(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if e, err := ReadFunding(ctx, tx, in.OrderID); err != nil {
			return nil, err
		} else if _, err := money.ReadCreditFundingState(&e.CreditEvidence); err != nil {
			return nil, provenOrConflict(err)
		}
		if prior.Kind != KindRestore || prior.Status != StatusPosted || prior.AccountCreditID != a.ID || !same(prior.RelatedTransactionID, redeem.ID) || !same(prior.OrderID, in.OrderID) ||
			!same(prior.OrderLineID, in.OrderLineID) || prior.Quantity == nil || *prior.Quantity != in.Quantity || !same(prior.Actor, in.Actor) || !same(prior.Reason, in.Reason) ||
			prior.RefundID != nil || prior.Amount != in.ExpectedCents {
			return nil, fail(Conflict, "Restoration key conflicts with existing operation")
		}
		return prior, nil
	}
	indexes, err := s.returnable(ctx, tx, in, o, redeem)
	if err != nil {
		return nil, err
	}
	var owned bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM order_line WHERE store_id = $1 AND order_id = $2 AND id = $3)", tx.StoreID(), in.OrderID, in.OrderLineID).Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, fail(Allocated, "Proven linked order line required for restoration")
	}
	e, err := ReadFunding(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	posting, err := money.PlanManualCreditReturn(&e.CreditEvidence, in.Key, in.OrderLineID, indexes)
	if err != nil {
		return nil, refused(err)
	}
	if posting == nil {
		return nil, fail(Allocated, "Manual return requires original funded-unit identity")
	}
	if posting.Amount != in.ExpectedCents {
		return nil, fail(Conflict, "Restoration amount conflicts with expected cents")
	}
	_, entry, err := s.postRestoration(ctx, tx, a, redeem, posting, &in.Actor, in.Reason)
	return entry, err
}

func provenOrConflict(err error) error {
	if r, ok := err.(*money.FundingRefusal); ok {
		return fail(Allocated, "Proven credit allocation missing or restoration conflicts: %s", r.Message)
	}
	return err
}

// returnable picks the first units of the line that still carry credit and that no refund has claimed.
func (s *Service) returnable(ctx context.Context, tx *tenancy.Tx, in ManualReturn, o *order, redeem *Entry) ([]*int64, error) {
	snapshot, e, err := s.AnchorImported(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	state, err := money.ReadCreditFundingState(&e.CreditEvidence)
	if err != nil {
		return nil, refused(err)
	}
	quantities, err := billedQuantities(ctx, tx, in.OrderID)
	if err != nil {
		return nil, err
	}
	if isNull(snapshot) {
		snapshot = e.ImportedOrigin
	}
	current, err := money.ReadCurrentOrderPricingSnapshot(snapshot, money.CurrentPricingContext{
		SnapshotContext: money.SnapshotContext{Currency: o.currency, OrderLines: quantities, Mode: money.ModeRefund}, Evidence: &e.CreditEvidence, Sources: e.Sources})
	if err != nil {
		return nil, err
	}
	var mapping []*int64
	var units []money.SourceRefundUnit
	known := false
	if current != nil {
		units, known = current.SourceRefundUnits[in.OrderLineID]
	}
	if known {
		for _, u := range units {
			mapping = append(mapping, u.OriginalIndex)
		}
	} else {
		for i := range state.Remaining[in.OrderLineID] {
			index := int64(i)
			mapping = append(mapping, &index)
		}
	}
	reserved := map[int64]bool{}
	for _, r := range e.Refunds {
		if r.State == "Failed" || current != nil && slices.Contains(current.AdmittedLegacyRefundIDs, r.ID) {
			continue
		}
		frozen, err := money.ReadCreditUnitReturns(r.Metadata)
		if err != nil {
			return nil, fail(Allocated, "Refund reservation requires reconciliation")
		}
		if frozen != nil {
			if frozen.RedemptionID != redeem.ID {
				return nil, fail(Allocated, "Refund reservation redemption differs")
			}
			for _, l := range frozen.Lines {
				if l.OrderLineID == in.OrderLineID {
					for _, i := range l.OriginalIndexes {
						if i != nil {
							reserved[*i] = true
						}
					}
				}
			}
			continue
		}
		var quantity []int64
		if err := tx.QueryRow(ctx, "SELECT coalesce(array_agg(quantity), '{}') FROM refund_line WHERE store_id = $1 AND refund_id = $2 AND order_line_id = $3", tx.StoreID(), r.ID, in.OrderLineID).Scan(&quantity); err != nil {
			return nil, err
		}
		if len(quantity) == 0 {
			continue
		}
		var restored []money.CreditRestoration
		for _, h := range e.History {
			if same(h.RefundID, r.ID) && same(h.OrderLineID, in.OrderLineID) {
				restored = append(restored, h)
			}
		}
		// The proof above covers these rows. Another line's restoration, or part of this line's, does not free the units.
		if r.State != "Settled" || len(quantity) != 1 || len(restored) != 1 || restored[0].Quantity == nil || *restored[0].Quantity != quantity[0] {
			return nil, fail(Allocated, "Unmapped refund reserves returned units")
		}
	}
	var out []*int64
	for _, i := range mapping {
		if int64(len(out)) < in.Quantity && i != nil && !slices.Contains(state.ReturnedIndexes[in.OrderLineID], *i) && !reserved[*i] {
			out = append(out, i)
		}
	}
	if int64(len(out)) != in.Quantity {
		return nil, fail(Allocated, "Proven unreserved original return units required")
	}
	return out, nil
}
