package webhooks

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type refundedPayment struct {
	id, orderID   string
	account, mode *string
}

// reconcileRefund applies what Stripe says about one refund. It belongs to, in this order: the row that has its id; the
// attempt whose id the engine stamped on it, which is how a refund whose answer was lost comes back; or the only
// reservation of exactly this amount that is still waiting for a reference. Several such reservations are left to a person:
// binding the wrong one would move another refund's stock. What is left was made at Stripe's dashboard and is recorded as
// money only. stock reports whether stock may have moved.
func (s *Service) reconcileRefund(ctx context.Context, tx *tenancy.Tx, r refundEvent, mode gateway.Mode) (stock bool, err error) {
	var p refundedPayment
	err = tx.QueryRow(ctx, "SELECT id::text, order_id::text, gateway_account, gateway_mode FROM payment WHERE store_id = $1 AND provider_ref = $2 AND method = 'stripe' LIMIT 1 FOR UPDATE",
		tx.StoreID(), r.intentID).Scan(&p.id, &p.orderID, &p.account, &p.mode)
	if tenancy.NoRows(err) { // events come in any order; failing gives the claim back and Stripe sends it again
		return false, fmt.Errorf("refund %s references payment_intent %s with no matching payment row yet — retrying", r.id, r.intentID)
	}
	if err != nil {
		return false, err
	}
	if r.amount == nil {
		return false, fmt.Errorf("refund %s has no amount", r.id)
	}
	st := stripe.RefundState(r.status)
	finalize := func(attemptID string) (bool, error) {
		v, err := s.Refunds.Finalize(ctx, tx, attemptID, gateway.RefundResult{State: st, ProviderRef: &r.id})
		var refused *refunds.Error
		if errors.As(err, &refused) && refused.Status == http.StatusConflict { // it can never match, so it must not be retried forever
			return false, s.quarantine(ctx, tx, r, p, mode, refused.Message)
		}
		if err != nil {
			return false, err
		}
		return v.RefundState == gateway.Settled, nil
	}
	known, err := refunds.FindRefund(ctx, tx, "provider_ref = $2 AND payment_id = $3", r.id, p.id)
	if err != nil {
		return false, err
	}
	if known != nil {
		if known.AttemptID != nil {
			return finalize(*known.AttemptID)
		}
		return false, s.advance(ctx, tx, known, st)
	}
	if looseUUID(r.attemptID) {
		// The stamp is authoritative. When it names no refund of this payment, matching by amount could take a reservation that
		// is somebody else's.
		bound, err := refunds.FindRefund(ctx, tx, "attempt_id = $2 AND payment_id = $3", r.attemptID, p.id)
		if err != nil {
			return false, err
		}
		// A refund made at the dashboard for the same amount may have taken this reservation first. Then this is a second
		// refund, and it is recorded beside the first.
		if bound != nil && (bound.ProviderRef == nil || *bound.ProviderRef == "" || *bound.ProviderRef == r.id) {
			return finalize(r.attemptID)
		}
	} else {
		rows, err := tx.Query(ctx, `SELECT attempt_id::text FROM refund WHERE store_id = $1 AND payment_id = $2 AND state = 'Pending' AND provider_ref IS NULL AND attempt_id IS NOT NULL AND amount = $3`,
			tx.StoreID(), p.id, *r.amount)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		var waiting []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return false, err
			}
			waiting = append(waiting, id)
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		if len(waiting) == 1 {
			return finalize(waiting[0])
		}
		if len(waiting) > 1 {
			return false, s.quarantine(ctx, tx, r, p, mode, "ambiguous_pending_reservations")
		}
	}
	n, err := tx.Exec(ctx, `INSERT INTO refund (store_id, payment_id, order_id, amount, reason, state, provider_ref, metadata)
		VALUES ($1, $2, $3, $4, 'stripe_dashboard', $5::text::refund_state, $6, '{"source": "stripe_reconcile"}'::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), p.id, p.orderID, *r.amount, string(st), r.id)
	if err != nil {
		return false, err
	}
	if known, err = refunds.FindRefund(ctx, tx, "provider_ref = $2 AND payment_id = $3", r.id, p.id); err != nil || known == nil {
		return false, err
	}
	if n == 0 { // another delivery inserted it first
		if known.AttemptID != nil {
			return finalize(*known.AttemptID)
		}
		return false, s.advance(ctx, tx, known, st)
	}
	if err := effects.Audit(ctx, tx, webhookActor, "order", p.orderID, "refund_reconciled", map[string]any{"refundId": r.id, "amount": r.amount, "status": r.status}); err != nil {
		return false, err
	}
	if st != gateway.Settled {
		return false, nil
	}
	return false, s.dashboardSettled(ctx, tx, known)
}

// advance moves a dashboard refund forward. A settled one never goes back, however late an older event arrives.
func (s *Service) advance(ctx context.Context, tx *tenancy.Tx, r *refunds.Refund, st gateway.State) error {
	if r.State == gateway.Settled || r.State == st {
		return nil
	}
	if _, err := tx.Exec(ctx, "UPDATE refund SET state = $3::text::refund_state WHERE id = $1 AND store_id = $2", r.ID, tx.StoreID(), string(st)); err != nil || st != gateway.Settled {
		return err
	}
	return s.dashboardSettled(ctx, tx, r)
}

func (s *Service) dashboardSettled(ctx context.Context, tx *tenancy.Tx, r *refunds.Refund) error {
	if err := s.recomputeOrder(ctx, tx, r.OrderID); err != nil {
		return err
	}
	return s.Mail.SendRefundConfirmation(ctx, tx, r.OrderID, r.ID, r.Amount)
}

func (s *Service) recomputeOrder(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	var raw, code string
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT state::text, code, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1`, orderID, tx.StoreID()).Scan(&raw, &code, &metadata)
	if tenancy.NoRows(err) || err == nil && orderstate.ReconciliationRequired(metadata) {
		return nil
	}
	if err != nil {
		return err
	}
	b, err := refunds.OrderBasis(ctx, tx, orderID)
	if err != nil {
		return err
	}
	to := b.State()
	if to == "" {
		return nil
	}
	moves, err := orderstate.CanTransition(orderstate.State(raw), to)
	if err != nil {
		return err
	}
	if moves {
		if to == orderstate.Refunded {
			_, err = tx.Exec(ctx, `UPDATE "order" SET state = 'Refunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
		} else {
			_, err = tx.Exec(ctx, `UPDATE "order" SET state = 'PartiallyRefunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
		}
		if err != nil {
			return err
		}
	}
	if to == orderstate.Refunded {
		if _, _, err := s.Reservations.ReleaseOnFullRefundInSet(ctx, tx, orderID, nil); err != nil {
			return err
		}
		if moves {
			if _, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderRefunded, ID: orderID, OrderID: orderID, Deferred: true,
				Effects: []settlement.EffectRequest{{Payload: settlement.EntitlementReversalPayload{OrderID: orderID, Reason: policy.FullRefund}}}}); err != nil {
				return err
			}
		}
	}
	// Every recorded refund is announced, also one that leaves the order partly refunded as it was.
	return events.Emit(ctx, tx, "order.refunded", map[string]any{"code": code, "amount": b.Refunded, "state": to, "source": "stripe_dashboard"})
}

// quarantine keeps a refund that cannot be bound where staff see it. The event is acknowledged.
func (s *Service) quarantine(ctx context.Context, tx *tenancy.Tx, r refundEvent, p refundedPayment, mode gateway.Mode, reason string) error {
	account := "stripe"
	if p.account != nil {
		account = *p.account
	}
	if p.mode != nil && gateway.Mode(*p.mode).Valid() {
		mode = gateway.Mode(*p.mode)
	}
	var attempt *string
	if r.attemptID != "" {
		attempt = &r.attemptID
	}
	facts := map[string]any{"reason": reason, "amount": r.amount, "status": r.status, "paymentIntent": r.intentID, "attemptId": attempt}
	if err := effects.Audit(ctx, tx, webhookActor, "refund", r.id, "refund_reconcile_quarantined", facts); err != nil {
		return err
	}
	facts["receivedAt"] = effects.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	b, err := jsonx.Marshal(facts)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO gateway_event (store_id, method, account_id, mode, event_id, event_type, provider_ref, status, details, last_error)
		VALUES ($1, 'stripe', $2, $3, $4, 'refund.reconcile', $5, 'manual', $6::text::jsonb, $7) ON CONFLICT DO NOTHING`, tx.StoreID(), account, string(mode), "stripe_refund:"+r.id, r.id, string(b), reason)
	return err
}
