package refunds

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The credit a settled refund gives back. It belongs beside credit.RestoreManual; package credit has no restoration by
// refund yet.

func creditFail(code credit.Code, message string) error {
	return &credit.Error{Code: code, Message: message}
}

const importedCreditKind = "vendure-retained-credit-v1"

type creditAccount struct {
	id, currency string
	balance      int64
}

func lockAccount(ctx context.Context, tx *tenancy.Tx, id string) (a creditAccount, err error) {
	err = tx.QueryRow(ctx, "SELECT id::text, currency, balance FROM account_credit WHERE store_id = $1 AND id = $2 FOR UPDATE", tx.StoreID(), id).Scan(&a.id, &a.currency, &a.balance)
	if tenancy.NoRows(err) {
		err = creditFail(credit.Missing, "Credit account missing in store")
	}
	return a, err
}

// restoreRefund posts the credit of a settled refund's units, one row per line. Repeating it returns the rows that exist.
func (s *Service) restoreRefund(ctx context.Context, tx *tenancy.Tx, orderID, refundID string) (count int, total int64, err error) {
	if err := s.Locker.LockOrderRowsInTx(ctx, tx, []string{orderID}); err != nil {
		return 0, 0, err
	}
	o, err := lockOrder(ctx, tx, orderID)
	if err != nil {
		return 0, 0, err
	}
	if o == nil {
		return 0, 0, creditFail(credit.Missing, "Credit order missing in store")
	}
	if orderstate.ReconciliationRequired(o.metadata) {
		return 0, 0, &reservation.ReconciliationRequiredError{}
	}
	refund, err := FindRefund(ctx, tx, "order_id = $2 AND id = $3", orderID, refundID)
	if err != nil {
		return 0, 0, err
	}
	if refund == nil || refund.State != gateway.Settled {
		return 0, 0, creditFail(credit.Unavailable, "Credit restoration requires settled refund in store")
	}
	ledger, err := credit.ReadFunding(ctx, tx, orderID)
	if err != nil || ledger == nil {
		return 0, 0, err
	}
	if ledger.Redemption.OperationalAllocation == nil {
		return 0, 0, creditFail(credit.Allocated, "Proven native redemption allocation required before restoration")
	}
	account, err := lockAccount(ctx, tx, ledger.Redemption.AccountCreditID)
	if err != nil {
		return 0, 0, err
	}
	lines, err := refundLines(ctx, tx, refundID)
	if err != nil {
		return 0, 0, err
	}
	e, err := credit.ReadEvidence(ctx, tx, orderID)
	if err != nil {
		return 0, 0, err
	}
	frozen, err := readRefundEvidence(refund.Metadata, lines)
	if err != nil {
		return 0, 0, creditFail(credit.Allocated, "Frozen refund unit identity requires reconciliation")
	}
	if account.currency != o.currency {
		return 0, 0, creditFail(credit.Conflict, "Restoration currency differs from order")
	}
	if frozen != nil && frozen.RedemptionID != e.Redemption.ID {
		return 0, 0, creditFail(credit.Conflict, "Frozen refund unit closure differs from refund lines")
	}
	if frozen == nil && string(fields(o.pricingSnapshot)["version"]) == "2" {
		return 0, 0, creditFail(credit.Allocated, "Edited credit refund lacks frozen unit identity")
	}
	if frozen != nil && slices.ContainsFunc(frozen.Lines, func(l unitReturn) bool {
		return slices.ContainsFunc(l.OriginalIndexes, func(i *int64) bool { return i != nil }) &&
			!slices.ContainsFunc(e.History, func(h money.CreditRestoration) bool {
				return deref(h.RefundID) == refund.ID && deref(h.OrderLineID) == l.OrderLineID
			})
	}) {
		if err := proveFrozen(ctx, tx, o, e, frozen); err != nil {
			return 0, 0, err
		}
	}
	seen := map[string]bool{}
	for _, l := range lines {
		if seen[l.orderLineID] {
			return 0, 0, creditFail(credit.Conflict, "Refund repeats an order line")
		}
		seen[l.orderLineID] = true
		amount, posted, err := s.postRestoration(ctx, tx, &account, e, orderID, refundID, l, frozen.line(l.orderLineID))
		if err != nil {
			return 0, 0, err
		}
		if posted {
			count++
			total += amount
		}
	}
	return count, total, nil
}

// proveFrozen checks that the units frozen at reservation are still the same units under the order's current prices.
func proveFrozen(ctx context.Context, tx *tenancy.Tx, o *order, e *credit.Evidence, frozen *unitReturns) error {
	if frozen.Version == 1 {
		d, err := digest(o.pricingSnapshot)
		if err != nil {
			return err
		}
		if d != frozen.SnapshotDigest {
			return creditFail(credit.Conflict, "Frozen refund pricing snapshot differs")
		}
	}
	lines, err := orderLines(ctx, tx, o.id, false)
	if err != nil {
		return err
	}
	p, err := pricing(o, lines, e)
	if err != nil {
		return err
	}
	same := func(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
	for _, l := range frozen.Lines {
		for i, original := range l.OriginalIndexes {
			if frozen.Version == 1 {
				position := l.Positions[i]
				ok := false
				if p != nil {
					units := p.SourceRefundUnits[l.OrderLineID]
					ok = position < int64(len(units)) && same(units[position].OriginalIndex, original)
				} else {
					ok = position < int64(len(e.Redemption.OperationalAllocation[l.OrderLineID])) && same(&position, original)
				}
				if !ok {
					return creditFail(credit.Conflict, "Frozen refund original identity differs")
				}
				continue
			}
			found := false
			if p != nil {
				for _, u := range p.SourceRefundUnits[l.OrderLineID] {
					if u.UnitID == l.UnitIDs[i] {
						found = same(u.OriginalIndex, original)
						break
					}
				}
			}
			if !found {
				return creditFail(credit.Conflict, "Frozen refund stable identity differs")
			}
		}
	}
	return nil
}

const restoreReason = "Settled merchandise refund"

func (s *Service) postRestoration(ctx context.Context, tx *tenancy.Tx, account *creditAccount, e *credit.Evidence, orderID, refundID string, l refundLine, frozen *unitReturn) (amount int64, posted bool, err error) {
	ledger, err := credit.ReadFunding(ctx, tx, orderID) // again: the line before may have posted
	if err != nil {
		return 0, false, err
	}
	history := ledger.History
	f, err := money.ReadCreditFundingState(&ledger.CreditEvidence)
	if err != nil {
		return 0, false, creditFail(credit.Allocated, "Proven credit allocation missing or restoration conflicts: "+err.Error())
	}
	key := "refund:" + refundID + ":line:" + l.orderLineID
	var expected *int64
	funded := l.quantity
	if frozen != nil {
		var cents int64
		funded = 0
		for i, c := range frozen.CreditCents {
			cents += c
			if frozen.OriginalIndexes[i] != nil {
				funded++
			}
		}
		expected = &cents
	}
	var prior *money.CreditRestoration
	for i, h := range history {
		if h.IdempotencyKey == key || deref(h.RefundID) == refundID && deref(h.OrderLineID) == l.orderLineID {
			if prior != nil {
				return 0, false, creditFail(credit.Conflict, "Restoration identity conflicts with existing operations")
			}
			prior = &history[i]
		}
	}
	if prior != nil {
		var actor, reason *string
		if err := tx.QueryRow(ctx, "SELECT actor, reason FROM account_credit_transaction WHERE store_id = $1 AND id = $2", tx.StoreID(), prior.ID).Scan(&actor, &reason); err != nil {
			return 0, false, err
		}
		if prior.Status != "POSTED" || prior.AccountCreditID != account.id || deref(prior.RelatedTransactionID) != e.Redemption.ID || deref(prior.OrderLineID) != l.orderLineID ||
			prior.Quantity == nil || *prior.Quantity != funded || actor != nil || deref(reason) != restoreReason || deref(prior.RefundID) != refundID ||
			expected != nil && prior.Amount != *expected {
			return 0, false, creditFail(credit.Conflict, "Restoration key conflicts with existing operation")
		}
		if frozen != nil && prior.Allocation != nil {
			var env struct { // proven with the rest of the history above
				Type  string
				Units []struct{ Index int64 }
			}
			if json.Unmarshal([]byte(*prior.Allocation), &env) == nil && env.Type == "account_credit.unit_restore" {
				var want, got []int64
				for _, i := range frozen.OriginalIndexes {
					if i != nil {
						want = append(want, *i)
					}
				}
				for _, u := range env.Units {
					got = append(got, u.Index)
				}
				if !slices.Equal(want, got) {
					return 0, false, creditFail(credit.Conflict, "Restoration key conflicts with selected units")
				}
			}
		}
		return prior.Amount, true, nil
	}
	var known bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM order_line WHERE store_id = $1 AND order_id = $2 AND id = $3)", tx.StoreID(), orderID, l.orderLineID).Scan(&known); err != nil {
		return 0, false, err
	}
	if !known || deref(e.Redemption.OrderID) != orderID {
		return 0, false, creditFail(credit.Allocated, "Proven linked order line required for restoration")
	}
	var indexes []*int64
	if frozen != nil {
		indexes = frozen.OriginalIndexes
	} else {
		indexes = openUnits(&f, l.orderLineID, l.quantity)
	}
	if int64(len(indexes)) != l.quantity {
		return 0, false, creditFail(credit.Allocated, "Proven credit allocation missing for returned units")
	}
	p, err := planReturn(&ledger.CreditEvidence, refundID, l.orderLineID, indexes)
	if err != nil {
		return 0, false, creditFail(credit.Allocated, err.Error())
	}
	if p == nil {
		if expected != nil && *expected != 0 {
			return 0, false, creditFail(credit.Conflict, "Unfunded merchandise cannot restore credit")
		}
		return 0, false, nil
	}
	if expected != nil && p.Amount != *expected {
		return 0, false, creditFail(credit.Conflict, "Restoration amount conflicts with expected cents")
	}
	balance := account.balance + p.Amount
	if !isCents(balance) {
		return 0, false, creditFail(credit.InvalidInput, "Balance must fit nonnegative integer cents")
	}
	if _, err := tx.Exec(ctx, "UPDATE account_credit SET balance = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", tx.StoreID(), account.id, balance, effects.Now()); err != nil {
		return 0, false, err
	}
	operational, err := jsonx.Marshal(map[string][]int64{l.orderLineID: p.Units})
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO account_credit_transaction (store_id, account_credit_id, kind, status, amount, delta, balance_after, related_transaction_id,
		idempotency_key, reason, order_id, order_code, refund_id, order_line_id, quantity, allocation, operational_allocation)
		SELECT $1, $2, 'RESTORE', 'POSTED', $3, $3, $4, id, $6, $7, order_id, order_code, $8, $9, $10, $11, $12::text::jsonb FROM account_credit_transaction WHERE store_id = $1 AND id = $5`, tx.StoreID(), account.id, p.Amount, balance, e.Redemption.ID,
		p.IdempotencyKey, restoreReason, refundID, l.orderLineID, p.Quantity, p.Allocation, string(operational)); err != nil {
		return 0, false, err
	}
	account.balance = balance
	return p.Amount, true, nil
}

// restoreCredit runs beside a refund the provider already made. A failure undoes only the credit posting, is kept on the
// refund as reconciliation_required, and is tried again whenever the refund is replayed.
func (s *Service) restoreCredit(ctx context.Context, tx *tenancy.Tx, r *Refund) error {
	p, err := paymentByID(ctx, tx, r.PaymentID)
	if err != nil {
		return err
	}
	if r.State != gateway.Settled || p == nil || p.duplicate() || orderstate.IsEditRefund(r.Metadata) {
		return nil
	}
	var count int
	var total int64
	outcome := creditRestoration{State: "not_applicable"}
	err = locks.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx) (err error) {
		count, total, err = s.restoreRefund(ctx, sp, r.OrderID, r.ID)
		return err
	})
	switch {
	case err != nil:
		outcome = creditRestoration{State: "reconciliation_required", ErrorCode: "posting_failed"}
		var known *credit.Error
		if errors.As(err, &known) {
			outcome.ErrorCode = string(known.Code)
		}
		s.Log.Error("Account credit requires reconciliation", "event", "account_credit.reconciliation_required", "operation", "restore_refund", "storeId", tx.StoreID(),
			"orderId", r.OrderID, "refundId", r.ID, "errorCode", outcome.ErrorCode)
	case count > 0:
		outcome = creditRestoration{State: "posted", Amount: total}
	}
	metadata, err := with(r.Metadata, "creditRestoration", outcome)
	if err != nil {
		return err
	}
	return s.setMetadata(ctx, tx, r, metadata)
}
