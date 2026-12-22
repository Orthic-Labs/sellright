package refunds

import (
	"context"
	"errors"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const systemActor = "gateway:reconciliation"

// Finalize records what a provider said about a reserved refund and, the first time it is settled, does everything a
// refund causes. It is the only place that does. A settled refund never goes back, whatever arrives later; effects that
// failed then are tried again. tx must hold the order's lock set, because licences and holds are changed under it.
func (s *Service) Finalize(ctx context.Context, tx *tenancy.Tx, attemptID string, result gateway.RefundResult) (*View, error) {
	switch result.State {
	case gateway.Settled, gateway.Pending, gateway.Failed:
	default:
		return nil, fmt.Errorf("%q is not a refund outcome", string(result.State))
	}
	attempt, err := FindAttempt(ctx, tx, "id = $2", attemptID)
	if err != nil {
		return nil, err
	}
	if attempt == nil || attempt.Operation != "refund" {
		return nil, refuse(404, "Refund attempt not found")
	}
	o, err := lockOrder(ctx, tx, attempt.OrderID)
	if err != nil {
		return nil, err
	}
	if attempt, err = FindAttempt(ctx, tx, "id = $2 FOR UPDATE", attemptID); err != nil {
		return nil, err
	}
	r, err := FindRefund(ctx, tx, "attempt_id = $2 FOR UPDATE", attemptID)
	if err != nil {
		return nil, err
	}
	if o == nil || attempt == nil || r == nil {
		return nil, conflict("Refund reservation is incomplete")
	}
	quarantined := orderstate.ReconciliationRequired(o.metadata)
	if r.State == gateway.Settled && !quarantined {
		return s.settledAgain(ctx, tx, o, attempt, r, result)
	}
	if r.ProviderRef != nil && *r.ProviderRef != "" && result.ProviderRef != nil && *result.ProviderRef != "" && *r.ProviderRef != *result.ProviderRef {
		return nil, conflict("Refund reference mismatch")
	}
	state := result.State
	ref := result.ProviderRef
	if ref == nil {
		ref = r.ProviderRef
	}
	if quarantined { // what the provider did is kept; nothing else of an unreconciled import may move
		switch {
		case r.State == gateway.Settled:
			state = gateway.Settled
		case r.State == gateway.Failed && state != gateway.Settled:
			state = gateway.Failed
		}
		metadata, err := with(r.Metadata, "financialReconciliation", map[string]string{"state": "required", "errorCode": "IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED"})
		if err != nil {
			return nil, err
		}
		if err := s.setMetadata(ctx, tx, r, metadata); err != nil {
			return nil, err
		}
	} else if r.State == gateway.Failed && state != gateway.Settled {
		return viewOf(ctx, tx, r)
	}
	if err := setOutcome(ctx, tx, attempt, r, state, ref); err != nil {
		return nil, err
	}
	if quarantined || state != gateway.Settled {
		return viewOf(ctx, tx, r)
	}
	return s.settle(ctx, tx, o, attempt, r)
}

// setOutcome writes the refund and its attempt. pending means the provider gave a reference and has not finished;
// unknown means no reference ever arrived.
func setOutcome(ctx context.Context, tx *tenancy.Tx, attempt *Attempt, r *Refund, state gateway.State, ref *string) error {
	if _, err := tx.Exec(ctx, "UPDATE refund SET state = $3::text::refund_state, provider_ref = $4 WHERE id = $1 AND store_id = $2", r.ID, tx.StoreID(), string(state), ref); err != nil {
		return err
	}
	status := "unknown"
	switch {
	case state == gateway.Settled:
		status = "settled"
	case state == gateway.Failed:
		status = "failed"
	case deref(ref) != "":
		status = "pending"
	}
	result, err := jsonx.Marshal(map[string]gateway.State{"state": state})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE payment_attempt SET status = $3, provider_ref = $4, result = $5::text::jsonb, updated_at = $6 WHERE id = $1 AND store_id = $2",
		attempt.ID, tx.StoreID(), status, ref, string(result), effects.Now())
	r.State, r.ProviderRef = state, ref
	return err
}

func (s *Service) settledAgain(ctx context.Context, tx *tenancy.Tx, o *order, attempt *Attempt, r *Refund, result gateway.RefundResult) (*View, error) {
	if deref(r.ProviderRef) == "" && deref(result.ProviderRef) != "" {
		if _, err := tx.Exec(ctx, "UPDATE refund SET provider_ref = $3 WHERE id = $1 AND store_id = $2", r.ID, tx.StoreID(), result.ProviderRef); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, "UPDATE payment_attempt SET provider_ref = $3, updated_at = $4 WHERE id = $1 AND store_id = $2", attempt.ID, tx.StoreID(), result.ProviderRef, effects.Now()); err != nil {
			return nil, err
		}
		r.ProviderRef = result.ProviderRef
	}
	if text(fields(fields(r.Metadata)["stockEffects"])["state"]) == "pending" {
		lines, err := refundLines(ctx, tx, r.ID)
		if err != nil {
			return nil, err
		}
		if err := s.applyStock(ctx, tx, o, r, lines, attempt.Fingerprint); err != nil {
			return nil, err
		}
	}
	if err := s.restoreCredit(ctx, tx, r); err != nil {
		return nil, err
	}
	if attempt.Method == creditMerchandise {
		if err := s.completeMerchandise(ctx, tx, o, r); err != nil {
			return nil, err
		}
	}
	if orderstate.IsEditRefund(r.Metadata) {
		if err := s.Edits.ActivateForRefund(ctx, tx, o.id, r.ID); err != nil {
			return nil, err
		}
	}
	return s.current(ctx, tx, r.ID)
}

func (s *Service) current(ctx context.Context, tx *tenancy.Tx, refundID string) (*View, error) {
	r, err := FindRefund(ctx, tx, "id = $2", refundID)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, errors.New("the refund vanished")
	}
	return viewOf(ctx, tx, r)
}

func (s *Service) settle(ctx context.Context, tx *tenancy.Tx, o *order, attempt *Attempt, r *Refund) (*View, error) {
	details := fields(r.Metadata)
	actor := text(details["actor"])
	if details["actor"] == nil || string(details["actor"]) == "null" {
		actor = systemActor
	}
	returnID := text(details["returnId"])
	lines, err := refundLines(ctx, tx, r.ID)
	if err != nil {
		return nil, err
	}
	mark := func(pairs ...any) error {
		m, err := with(r.Metadata, pairs...)
		if err != nil {
			return err
		}
		return s.setMetadata(ctx, tx, r, m)
	}
	if orderstate.IsEditRefund(r.Metadata) {
		return s.settleEdit(ctx, tx, o, attempt, r, lines, actor, returnID, mark)
	}
	if err := s.applyStock(ctx, tx, o, r, lines, attempt.Fingerprint); err != nil {
		return nil, err
	}
	if attempt.Method == string(gateway.GiftCard) {
		if err := creditGiftCard(ctx, tx, o.id, r.Amount); err != nil {
			return nil, err
		}
	}
	p, err := paymentByID(ctx, tx, r.PaymentID)
	if err != nil {
		return nil, err
	}
	if p != nil && p.duplicate() { // giving back money the order never needed changes nothing about the order
		if err := mark("effectsApplied", true, "duplicate", true); err != nil {
			return nil, err
		}
		if err := auditOrder(ctx, tx, actor, o.id, "duplicate_payment_refunded", o.state, &o.state, map[string]any{"refundId": r.ID, "paymentId": p.id, "amount": r.Amount, "providerRef": p.providerRef}); err != nil {
			return nil, err
		}
		if err := s.Mail.SendRefundConfirmation(ctx, tx, o.id, r.ID, r.Amount); err != nil {
			return nil, err
		}
		return &View{RefundID: r.ID, RefundState: gateway.Settled, State: o.state, Refunded: r.Amount}, nil
	}
	b, err := OrderBasis(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	if _, err := s.Loyalty.ReconcileRefund(ctx, tx, o.id, r.ID, b.Refunded, b.Captured, actor); err != nil {
		return nil, err
	}
	merchandise := attempt.Method == creditMerchandise && text(details["authority"]) == creditMerchandise && r.Amount == 0
	full := b.Captured > 0 && b.Refunded >= b.Captured
	var done *completion
	if merchandise {
		covered, pending := s.fullMerchandise(ctx, tx, o)
		full = covered && b.Refunded >= b.Captured
		done = &completion{State: "incomplete"}
		if pending {
			done = &completion{"pending", completionPending}
		} else if full {
			done.State = "applied"
		}
	}
	if full {
		if err := revokeLicences(ctx, tx, o.id); err != nil {
			return nil, err
		}
	}
	to := orderstate.PartiallyRefunded
	switch {
	case o.state == orderstate.Cancelled:
		to = orderstate.Cancelled
	case merchandise && (o.state == orderstate.Refunded || full), !merchandise && b.Refunded >= b.Captured:
		to = orderstate.Refunded
	}
	if err := setOrderState(ctx, tx, o.id, &to); err != nil {
		return nil, err
	}
	if to == orderstate.Refunded && (!merchandise || full) {
		if err := s.reverseEntitlement(ctx, tx, o.id, &r.ID); err != nil {
			return nil, err
		}
	}
	if returnID != "" {
		if _, err := tx.Exec(ctx, "UPDATE return_request SET status = 'refunded', refund_id = $4, updated_at = $5 WHERE id = $1 AND order_id = $2 AND store_id = $3",
			returnID, o.id, tx.StoreID(), r.ID, effects.Now()); err != nil {
			return nil, err
		}
	}
	pairs := []any{"effectsApplied", true}
	if done != nil {
		pairs = append(pairs, "merchandiseCompletion", done)
	}
	if err := mark(pairs...); err != nil {
		return nil, err
	}
	if err := s.announce(ctx, tx, o, r, actor, to); err != nil {
		return nil, err
	}
	if err := s.restoreCredit(ctx, tx, r); err != nil {
		return nil, err
	}
	return s.current(ctx, tx, r.ID)
}

// announce is the audit row, the merchant event and the customer's mail, in the transaction that settles the refund.
func (s *Service) announce(ctx context.Context, tx *tenancy.Tx, o *order, r *Refund, actor string, to orderstate.State) error {
	if err := auditOrder(ctx, tx, actor, o.id, "refund", o.state, &to, map[string]any{"refundId": r.ID, "amount": r.Amount}); err != nil {
		return err
	}
	if err := events.Emit(ctx, tx, "order.refunded", map[string]any{"code": o.code, "amount": r.Amount, "state": to, "refundId": r.ID}); err != nil {
		return err
	}
	return s.Mail.SendRefundConfirmation(ctx, tx, o.id, r.ID, r.Amount)
}

// settleEdit is the refund of the difference an order edit made. The order was not returned: its state, stock, points and
// licences stay, and the edit itself goes live.
func (s *Service) settleEdit(ctx context.Context, tx *tenancy.Tx, o *order, attempt *Attempt, r *Refund, lines []refundLine, actor, returnID string, mark func(...any) error) (*View, error) {
	var items int64
	for _, l := range lines {
		items += l.amount
	}
	if r.ShippingAmount == nil || *r.ShippingAmount != 0 || returnID != "" || r.ItemsAmount == nil || items != *r.ItemsAmount {
		return nil, conflict("Order edit refund must be money-only")
	}
	if attempt.Method == string(gateway.GiftCard) {
		if err := creditGiftCard(ctx, tx, o.id, r.Amount); err != nil {
			return nil, err
		}
	}
	if err := mark("effectsApplied", true); err != nil {
		return nil, err
	}
	if err := s.Edits.ActivateForRefund(ctx, tx, o.id, r.ID); err != nil {
		return nil, err
	}
	if err := s.announce(ctx, tx, o, r, actor, o.state); err != nil {
		return nil, err
	}
	return s.current(ctx, tx, r.ID)
}

// reverseEntitlement releases the holds that asked for it and queues the entitlement reversal, once per order.
func (s *Service) reverseEntitlement(ctx context.Context, tx *tenancy.Tx, orderID string, refundID *string) error {
	if _, _, err := s.Reservations.ReleaseOnFullRefundInSet(ctx, tx, orderID, refundID); err != nil {
		return err
	}
	return s.recordReversal(ctx, tx, orderID)
}

func (s *Service) recordReversal(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	_, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderRefunded, ID: orderID, OrderID: orderID, Deferred: true,
		Effects: []settlement.EffectRequest{{Payload: settlement.EntitlementReversalPayload{OrderID: orderID, Reason: policy.FullRefund}}}})
	return err
}

var errStock = errors.New("refund stock effects")

// lockStock locks the stock rows of the refunded lines in the shared order. The refund may name its lines in any other.
func lockStock(ctx context.Context, tx *tenancy.Tx, lines []refundLine) error {
	ids := make([]string, len(lines))
	for i, l := range lines {
		ids[i] = l.orderLineID
	}
	rows, err := tx.Query(ctx, "SELECT DISTINCT variant_id::text FROM order_line WHERE id = ANY($1::text[]::uuid[]) AND store_id = $2 AND variant_id IS NOT NULL", ids, tx.StoreID())
	if err != nil {
		return err
	}
	defer rows.Close()
	var variants []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		variants = append(variants, id)
	}
	if err := rows.Err(); err != nil || len(variants) == 0 {
		return err
	}
	_, err = locks.StockRowsInOrder(ctx, tx, variants)
	return err
}

// applyStock moves the refunded units: those not shipped are cancelled and their allocation freed, those that came back
// go on the shelf when asked. The money has moved, so a failure undoes only this and leaves the receipt pending.
func (s *Service) applyStock(ctx context.Context, tx *tenancy.Tx, o *order, r *Refund, lines []refundLine, fingerprint string) error {
	prior := readStockEffects(r.Metadata)
	if prior != nil && prior.State == "applied" {
		return nil
	}
	receipt := fingerprint
	if prior != nil {
		receipt = prior.RequestDigest
	}
	actor := null(text(fields(r.Metadata)["actor"]))
	base := r.Metadata
	err := locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) error {
		frozen, err := readRefundEvidence(r.Metadata, lines)
		if err != nil {
			return err
		}
		if frozen != nil {
			if prior != nil && prior.RequestDigest != frozen.RequestDigest {
				return errStock
			}
			receipt = frozen.RequestDigest
		}
		imported := false
		if len(lines) > 0 && !presenceKnown(frozen) {
			if imported, err = importedCustody(ctx, tx, o); err != nil {
				return err
			}
		}
		if err := lockStock(ctx, tx, lines); err != nil {
			return err
		}
		for _, l := range lines {
			quantity := l.quantity // units that still exist on the line
			known := false
			if f := frozen.line(l.orderLineID); f != nil && frozen.Version == 2 && f.PresentUnitIDs != nil {
				quantity, known = int64(len(*f.PresentUnitIDs)), true
			}
			if imported && !known {
				return errStock
			}
			var orderID string
			var variant *string
			var ordered, fulfilled, cancelled int64
			err := tx.QueryRow(ctx, "SELECT order_id::text, variant_id::text, quantity, fulfilled_qty, cancelled_qty FROM order_line WHERE id = $1 AND store_id = $2 FOR UPDATE", l.orderLineID, tx.StoreID()).
				Scan(&orderID, &variant, &ordered, &fulfilled, &cancelled)
			if err != nil {
				return err
			}
			if orderID != o.id {
				return errStock
			}
			unshipped := min(quantity, max(0, ordered-fulfilled-cancelled))
			back := quantity - unshipped
			if _, err := tx.Exec(ctx, "UPDATE order_line SET refunded_qty = refunded_qty + $3, cancelled_qty = cancelled_qty + $4 WHERE id = $1 AND store_id = $2",
				l.orderLineID, tx.StoreID(), l.quantity, unshipped); err != nil {
				return err
			}
			if variant == nil {
				continue
			}
			if unshipped > 0 {
				if _, err := tx.Exec(ctx, "UPDATE stock SET allocated = greatest(0, allocated - $3) WHERE variant_id = $1 AND store_id = $2", *variant, tx.StoreID(), unshipped); err != nil {
					return err
				}
			}
			if l.restock && back > 0 {
				if _, err := tx.Exec(ctx, "UPDATE stock SET on_hand = on_hand + $3 WHERE variant_id = $1 AND store_id = $2", *variant, tx.StoreID(), back); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, "INSERT INTO stock_movement (store_id, variant_id, delta, reason, ref_order_id, actor) VALUES ($1, $2, $3, 'refund_restock', $4, $5)",
					tx.StoreID(), *variant, back, o.id, actor); err != nil {
					return err
				}
			}
		}
		m, err := with(base, "stockEffects", stockEffects{State: "applied", RequestDigest: receipt})
		if err != nil {
			return err
		}
		return s.setMetadata(ctx, tx, r, m)
	})
	if err == nil {
		return nil
	}
	s.Log.Error("refund stock effects are pending", "orderId", o.id, "refundId", r.ID, "err", err)
	m, err := with(base, "stockEffects", stockEffects{"pending", receipt, "stock_effects_reconciliation_required"})
	if err != nil {
		return err
	}
	return s.setMetadata(ctx, tx, r, m)
}

func presenceKnown(u *unitReturns) bool {
	if u == nil || u.Version != 2 {
		return false
	}
	for _, l := range u.Lines {
		if l.PresentUnitIDs == nil {
			return false
		}
	}
	return true
}

// importedCustody is true for an order whose credit came from the previous platform: which units are still on the order is
// then only known from the frozen selection.
func importedCustody(ctx context.Context, tx *tenancy.Tx, o *order) (imported bool, err error) {
	snapshot := fields(o.pricingSnapshot)
	if text(snapshot["kind"]) == importedCreditKind || text(fields(snapshot["origin"])["kind"]) == importedCreditKind {
		return true, nil
	}
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'REDEEM' AND status = 'POSTED'
		AND (source_key IS NOT NULL OR source_id IS NOT NULL))`, tx.StoreID(), o.id).Scan(&imported)
	return imported, err
}

const completionPending = "merchandise_completion_reconciliation_required"

// fullMerchandise reports whether every unit ever sold on the order was given back. pending means it could not be proven.
func (s *Service) fullMerchandise(ctx context.Context, tx *tenancy.Tx, o *order) (full, pending bool) {
	err := locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) error {
		lines, err := orderLines(ctx, tx, o.id, false)
		if err != nil {
			return err
		}
		e, err := credit.ReadEvidence(ctx, tx, o.id)
		if err != nil {
			return err
		}
		if e == nil {
			return errors.New("Credit merchandise evidence missing")
		}
		p, err := pricing(o, lines, e)
		if err != nil {
			return err
		}
		if p == nil {
			if e.ImportedSource != nil {
				return errors.New("Imported merchandise domain is unresolved")
			}
			full = len(lines) > 0
			for i := range lines {
				full = full && lines[i].refunded >= refundableQuantity(&lines[i])
			}
			return nil
		}
		consumed := map[string]bool{}
		for _, id := range p.ConsumedSourceUnitIDs {
			consumed[id] = true
		}
		n := 0
		full = true
		for _, units := range p.SourceRefundUnits {
			for _, u := range units {
				n++
				full = full && consumed[u.UnitID]
			}
		}
		full = full && n > 0
		return nil
	})
	if err != nil {
		s.Log.Warn("credit merchandise proof failed", "orderId", o.id, "err", err)
		return false, true
	}
	return full, false
}

// completeMerchandise retries the last step of a zero-cash return whose proof failed before.
func (s *Service) completeMerchandise(ctx context.Context, tx *tenancy.Tx, o *order, r *Refund) error {
	if text(fields(r.Metadata)["authority"]) != creditMerchandise || r.Amount != 0 {
		return nil
	}
	if c := readCompletion(r.Metadata); c != nil && c.State == "applied" {
		return nil
	}
	base := r.Metadata
	err := locks.Savepoint(ctx, tx, func(ctx context.Context, tx *tenancy.Tx) error {
		covered, pending := s.fullMerchandise(ctx, tx, o)
		b, err := OrderBasis(ctx, tx, o.id)
		if err != nil {
			return err
		}
		if pending {
			return errors.New("Merchandise completion proof requires reconciliation")
		}
		done := completion{State: "incomplete"}
		if covered && b.Refunded >= b.Captured {
			done.State = "applied"
			if err := revokeLicences(ctx, tx, o.id); err != nil {
				return err
			}
			if o.state != orderstate.Cancelled {
				to := orderstate.Refunded
				if err := setOrderState(ctx, tx, o.id, &to); err != nil {
					return err
				}
				if err := s.reverseEntitlement(ctx, tx, o.id, &r.ID); err != nil {
					return err
				}
			}
		}
		m, err := with(base, "merchandiseCompletion", done)
		if err != nil {
			return err
		}
		return s.setMetadata(ctx, tx, r, m)
	})
	if err == nil {
		return nil
	}
	m, err := with(base, "merchandiseCompletion", completion{"pending", completionPending})
	if err != nil {
		return err
	}
	return s.setMetadata(ctx, tx, r, m)
}

func revokeLicences(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	now := effects.Now()
	if _, err := tx.Exec(ctx, "UPDATE license SET status = 'revoked', updated_at = $3 WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID, now); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE license_activation SET state = 'revoked', revoked_at = $3, updated_at = $3, generation = generation + 1
		WHERE store_id = $1 AND state = 'active' AND license_id IN (SELECT id FROM license WHERE store_id = $1 AND order_id = $2)`, tx.StoreID(), orderID, now)
	return err
}

func creditGiftCard(ctx context.Context, tx *tenancy.Tx, orderID string, amount int64) error {
	var card string
	err := tx.QueryRow(ctx, "SELECT gift_card_id::text FROM gift_card_transaction WHERE store_id = $1 AND order_id = $2 AND amount < 0 ORDER BY created_at DESC LIMIT 1", tx.StoreID(), orderID).Scan(&card)
	if tenancy.NoRows(err) {
		return fmt.Errorf("gift_card refund on order %s: no gift-card redemption found to credit back", orderID)
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "UPDATE gift_card SET balance = balance + $3, updated_at = $4 WHERE id = $1 AND store_id = $2", card, tx.StoreID(), amount, effects.Now()); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, "INSERT INTO gift_card_transaction (store_id, gift_card_id, order_id, amount) VALUES ($1, $2, $3, $4)", tx.StoreID(), card, orderID, amount)
	return err
}
