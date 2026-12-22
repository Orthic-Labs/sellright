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

// The restoration half of the store-credit ledger: returned merchandise gives back the credit its units carried. It
// belongs in package credit; it is here because refunds need it and credit has no restoration yet.

func creditFail(code credit.Code, message string) error {
	return &credit.Error{Code: code, Message: message}
}

const importedCreditKind = "vendure-retained-credit-v1"

// ErrImportedOrigin refuses an imported order that was paid with credit and has never been priced by the engine since the
// import. Its first refund has to be made by an engine that can rebuild the imported placement; after that the order
// carries the proof and refunds normally.
var ErrImportedOrigin = errors.New("Imported credit placement is not anchored on this order yet")

// creditEvidence is everything known about the credit an order was paid with.
type creditEvidence struct {
	money.CreditEvidence
	sources   []money.PricingSource
	account   creditAccount
	orderCode *string // as the redemption recorded it
}

type creditAccount struct {
	id, currency string
	balance      int64
}

// redemption returns nil when the order was not paid with credit.
func redemption(ctx context.Context, tx *tenancy.Tx, orderID string) (r *money.CreditRedemption, code *string, source json.RawMessage, err error) {
	rows, err := tx.Query(ctx, `SELECT id::text, order_id::text, account_credit_id::text, kind, status, amount, delta, operational_allocation, order_code,
		CASE WHEN source_key IS NOT NULL OR source_id IS NOT NULL THEN true ELSE false END,
		jsonb_build_object('id', id, 'storeId', store_id, 'orderId', order_id, 'accountCreditId', account_credit_id, 'kind', kind, 'status', status, 'amount', amount,
		  'delta', delta, 'operationalAllocation', operational_allocation, 'sourceKey', source_key, 'sourceId', source_id, 'sourceRecord', source_record,
		  'sourceDigest', source_digest, 'allocation', allocation, 'sourceOrderId', source_order_id)
		FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'REDEEM' AND status = 'POSTED'`, tx.StoreID(), orderID)
	if err != nil {
		return nil, nil, nil, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var x money.CreditRedemption
		var allocation, facts json.RawMessage
		var imported bool
		if err := rows.Scan(&x.ID, &x.OrderID, &x.AccountCreditID, &x.Kind, &x.Status, &x.Amount, &x.Delta, &allocation, &code, &imported, &facts); err != nil {
			return nil, nil, nil, err
		}
		if json.Unmarshal(allocation, &x.OperationalAllocation) != nil { // unreadable: the funding proof refuses it
			x.OperationalAllocation = nil
		}
		source = nil
		if imported {
			source = facts
		}
		r = &x
		n++
	}
	if err := rows.Err(); err != nil {
		return nil, nil, nil, err
	}
	if n > 1 {
		return nil, nil, nil, creditFail(credit.Conflict, "Multiple redemptions require explicit reconciliation")
	}
	return r, code, source, nil
}

func restorations(ctx context.Context, tx *tenancy.Tx, orderID string) ([]money.CreditRestoration, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, idempotency_key, order_id::text, account_credit_id::text, related_transaction_id::text, order_line_id::text, refund_id::text, kind,
		status, quantity, amount, delta, allocation, operational_allocation FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'RESTORE'`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []money.CreditRestoration{}
	for rows.Next() {
		var h money.CreditRestoration
		var allocation json.RawMessage
		if err := rows.Scan(&h.ID, &h.IdempotencyKey, &h.OrderID, &h.AccountCreditID, &h.RelatedTransactionID, &h.OrderLineID, &h.RefundID, &h.Kind, &h.Status, &h.Quantity,
			&h.Amount, &h.Delta, &h.Allocation, &allocation); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(allocation, &h.OperationalAllocation)
		out = append(out, h)
	}
	return out, rows.Err()
}

// readEvidence loads the whole credit history of an order, unfiltered, so that a malformed row is refused by the proof
// and not overlooked. nil means the order was not paid with credit.
func readEvidence(ctx context.Context, tx *tenancy.Tx, orderID string) (*creditEvidence, error) {
	r, code, redemptionSource, err := redemption(ctx, tx, orderID)
	if err != nil || r == nil {
		return nil, err
	}
	e := &creditEvidence{orderCode: code}
	e.Redemption, e.HistoryComplete, e.RefundsComplete = *r, true, true
	if e.History, err = restorations(ctx, tx, orderID); err != nil {
		return nil, err
	}
	var accountImported bool
	var promotion *string
	var accountSource json.RawMessage
	err = tx.QueryRow(ctx, `SELECT a.id::text, a.currency, a.balance, a.source_key IS NOT NULL OR a.source_id IS NOT NULL, p.type::text,
		jsonb_build_object('id', a.id, 'storeId', a.store_id, 'promotionId', a.promotion_id, 'currency', a.currency, 'sourceKey', a.source_key, 'sourceId', a.source_id,
		  'sourceRecord', a.source_record, 'sourcePromotionRecord', a.source_promotion_record, 'sourceDigest', a.source_digest,
		  'promotion', jsonb_build_object('id', p.id, 'storeId', p.store_id, 'type', p.type))
		FROM account_credit a LEFT JOIN promotion p ON p.id = a.promotion_id AND p.store_id = a.store_id WHERE a.store_id = $1 AND a.id = $2`, tx.StoreID(), r.AccountCreditID).
		Scan(&e.account.id, &e.account.currency, &e.account.balance, &accountImported, &promotion, &accountSource)
	if tenancy.NoRows(err) {
		return nil, creditFail(credit.Allocated, "Credit source account is missing")
	}
	if err != nil {
		return nil, err
	}
	if deref(promotion) != "account_credit" {
		return nil, creditFail(credit.Allocated, "Credit source promotion linkage differs")
	}
	all, err := queryRefunds(ctx, tx, "order_id = $2", orderID)
	if err != nil {
		return nil, err
	}
	e.Refunds = []money.CreditRefund{}
	for _, x := range all {
		out := money.CreditRefund{ID: x.ID, State: string(x.State), Metadata: x.Metadata, Amount: &x.Amount, Lines: []money.CreditRefundLine{}}
		if len(out.Metadata) == 0 {
			out.Metadata = json.RawMessage("null")
		}
		if !orderstate.IsEditRefund(x.Metadata) { // an edit refund's lines name units that are no longer billed
			rows, err := tx.Query(ctx, "SELECT id::text, order_line_id::text, quantity, amount FROM refund_line WHERE store_id = $1 AND refund_id = $2", tx.StoreID(), x.ID)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var l money.CreditRefundLine
				if err := rows.Scan(&l.ID, &l.OrderLineID, &l.Quantity, &l.Amount); err != nil {
					rows.Close()
					return nil, err
				}
				out.Lines = append(out.Lines, l)
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return nil, err
			}
		}
		e.Refunds = append(e.Refunds, out)
	}
	rows, err := tx.Query(ctx, `SELECT id::text, order_id::text, before, after, settlement FROM order_edit WHERE store_id = $1 AND order_id = $2`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	e.sources = []money.PricingSource{}
	for rows.Next() {
		var p money.PricingSource
		if err := rows.Scan(&p.ID, &p.OrderID, &p.Before, &p.After, &p.Settlement); err != nil {
			return nil, err
		}
		if len(p.Settlement) == 0 {
			p.Settlement = json.RawMessage("null")
		}
		e.sources = append(e.sources, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if redemptionSource == nil && !accountImported {
		return e, nil
	}
	if redemptionSource == nil {
		if err := tx.QueryRow(ctx, `SELECT jsonb_build_object('id', id, 'storeId', store_id, 'orderId', order_id, 'accountCreditId', account_credit_id, 'kind', kind, 'status', status,
			'amount', amount, 'delta', delta, 'operationalAllocation', operational_allocation, 'sourceKey', source_key, 'sourceId', source_id, 'sourceRecord', source_record,
			'sourceDigest', source_digest, 'allocation', allocation, 'sourceOrderId', source_order_id) FROM account_credit_transaction WHERE store_id = $1 AND id = $2`,
			tx.StoreID(), r.ID).Scan(&redemptionSource); err != nil {
			return nil, err
		}
	}
	if e.ImportedSource, err = jsonx.Marshal(map[string]json.RawMessage{"accountSource": accountSource, "redemptionSource": redemptionSource}); err != nil {
		return nil, err
	}
	var snapshot json.RawMessage
	if err := tx.QueryRow(ctx, `SELECT pricing_snapshot FROM "order" WHERE store_id = $1 AND id = $2`, tx.StoreID(), orderID).Scan(&snapshot); err != nil {
		return nil, err
	}
	if len(snapshot) == 0 || string(snapshot) == "null" {
		return nil, ErrImportedOrigin
	}
	if text(fields(snapshot)["kind"]) == importedCreditKind { // proven when the snapshot is read
		e.ImportedOrigin = snapshot
	}
	return e, nil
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
	r, _, _, err := redemption(ctx, tx, orderID)
	if err != nil || r == nil {
		return 0, 0, err
	}
	if r.OperationalAllocation == nil {
		return 0, 0, creditFail(credit.Allocated, "Proven native redemption allocation required before restoration")
	}
	account, err := lockAccount(ctx, tx, r.AccountCreditID)
	if err != nil {
		return 0, 0, err
	}
	lines, err := refundLines(ctx, tx, refundID)
	if err != nil {
		return 0, 0, err
	}
	e, err := readEvidence(ctx, tx, orderID)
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
	if frozen != nil && frozen.RedemptionID != r.ID {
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
func proveFrozen(ctx context.Context, tx *tenancy.Tx, o *order, e *creditEvidence, frozen *unitReturns) error {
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

func (s *Service) postRestoration(ctx context.Context, tx *tenancy.Tx, account *creditAccount, e *creditEvidence, orderID, refundID string, l refundLine, frozen *unitReturn) (amount int64, posted bool, err error) {
	history, err := restorations(ctx, tx, orderID)
	if err != nil {
		return 0, false, err
	}
	f, err := readFunding(e.Redemption, history)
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
			env, err := parseEnvelope(prior.Allocation)
			if err == nil && env != nil && env.Type == unitRestore {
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
		for _, i := range f.open(l.orderLineID, l.quantity) {
			indexes = append(indexes, &i)
		}
	}
	if int64(len(indexes)) != l.quantity {
		return 0, false, creditFail(credit.Allocated, "Proven credit allocation missing for returned units")
	}
	p, err := planUnitReturn(f, e.Redemption, restoreOperation{Kind: "refund", ID: refundID}, l.orderLineID, indexes)
	if err != nil {
		return 0, false, creditFail(credit.Allocated, err.Error())
	}
	if p == nil {
		if expected != nil && *expected != 0 {
			return 0, false, creditFail(credit.Conflict, "Unfunded merchandise cannot restore credit")
		}
		return 0, false, nil
	}
	if expected != nil && p.amount != *expected {
		return 0, false, creditFail(credit.Conflict, "Restoration amount conflicts with expected cents")
	}
	balance := account.balance + p.amount
	if !isCents(balance) {
		return 0, false, creditFail(credit.InvalidInput, "Balance must fit nonnegative integer cents")
	}
	if _, err := tx.Exec(ctx, "UPDATE account_credit SET balance = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", tx.StoreID(), account.id, balance, effects.Now()); err != nil {
		return 0, false, err
	}
	operational, err := jsonx.Marshal(p.operational)
	if err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO account_credit_transaction (store_id, account_credit_id, kind, status, amount, delta, balance_after, related_transaction_id,
		idempotency_key, reason, order_id, order_code, refund_id, order_line_id, quantity, allocation, operational_allocation)
		VALUES ($1, $2, 'RESTORE', 'POSTED', $3, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::text::jsonb)`, tx.StoreID(), account.id, p.amount, balance, e.Redemption.ID,
		p.key, restoreReason, orderID, e.orderCode, refundID, l.orderLineID, p.quantity, p.allocation, string(operational)); err != nil {
		return 0, false, err
	}
	account.balance = balance
	return p.amount, true, nil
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
