package sezzle

import (
	"context"
	"errors"
	"net/http"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/events"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	client "github.com/Orthic-Labs/sellright/engine/internal/gateway/sezzle"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/refunds"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type refundCounts struct{ Recorded, Finalized, Ambiguous int }

// reconcileRefunds brings every refund Sezzle reports for an order into the ledger, whoever made it. Each belongs to, in
// this order: the row that has its id; or the only reservation of exactly its amount that still waits for a reference.
// Several such reservations are left to a person, because binding the wrong one would move another refund's stock. What
// is left was made at Sezzle's dashboard and is recorded as money only.
func (s *Service) reconcileRefunds(ctx context.Context, storeID string, e event) (out refundCounts, err error) {
	var paymentID, orderID string
	var currency *string
	err = s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, `SELECT id::text, order_id::text, currency FROM payment WHERE store_id = $1 AND provider_ref = $2 AND method = 'sezzle'
			AND coalesce(gateway_account, $3) = $3 AND coalesce(gateway_mode, $4) = $4 LIMIT 1`, storeID, e.ref, e.accountID, string(e.mode)).Scan(&paymentID, &orderID, &currency)
	})
	if tenancy.NoRows(err) { // events come in any order
		return out, errors.New("Sezzle payment is not recorded yet")
	}
	if err != nil {
		return out, err
	}
	if !e.mode.Valid() {
		return out, errors.New("Invalid Sezzle mode")
	}
	account, err := s.Accounts.Named(ctx, storeID, gateway.Sezzle, e.accountID, e.mode)
	if err != nil {
		return out, err
	}
	o, err := s.Client.GetOrder(ctx, account, e.ref)
	if err != nil {
		return out, err
	}
	if string(o.UUID) != e.ref {
		return out, errors.New("Sezzle order identity mismatch")
	}
	stock, slug := false, ""
	err = s.DB.WithAdvisoryLocks(ctx, []string{refunds.LockKey(storeID, orderID)}, func(ctx context.Context) error {
		return s.Locker.WithLockedSet(ctx, storeID, orderSubject(orderID), func(ctx context.Context, tx *tenancy.Tx, _ *locks.Held) error {
			out, stock = refundCounts{}, false
			if err := tx.QueryRow(ctx, "SELECT slug FROM store WHERE id = $1", storeID).Scan(&slug); err != nil {
				return err
			}
			for _, r := range o.Refunds(deref(currency)) {
				settled, err := s.applyRefund(ctx, tx, paymentID, orderID, r, &out)
				if err != nil {
					return err
				}
				stock = stock || settled
			}
			return nil
		}, locks.MustCommit()) // the money is gone already
	})
	if err != nil {
		return refundCounts{}, err
	}
	if stock && s.StockChanged != nil {
		s.StockChanged(slug)
	}
	return out, nil
}

// applyRefund records one refund. settled reports a reservation that settled, which can move stock.
func (s *Service) applyRefund(ctx context.Context, tx *tenancy.Tx, paymentID, orderID string, r client.Refund, out *refundCounts) (settled bool, err error) {
	finalize := func(attemptID string) (bool, error) {
		v, err := s.Refunds.Finalize(ctx, tx, attemptID, gateway.RefundResult{State: gateway.Settled, ProviderRef: &r.ID})
		if err != nil || v.RefundState != gateway.Settled {
			return false, err
		}
		out.Finalized++
		return true, nil
	}
	known, err := refunds.FindRefund(ctx, tx, "payment_id = $2 AND provider_ref = $3", paymentID, r.ID)
	if err != nil {
		return false, err
	}
	if known != nil {
		if known.State == gateway.Settled {
			return false, nil
		}
		if known.AttemptID != nil {
			return finalize(*known.AttemptID)
		}
		if _, err := tx.Exec(ctx, "UPDATE refund SET state = 'Settled' WHERE id = $1 AND store_id = $2", known.ID, tx.StoreID()); err != nil {
			return false, err
		}
		out.Recorded++
		return false, s.announce(ctx, tx, known)
	}
	waiting, err := waitingFor(ctx, tx, paymentID, r.Cents)
	if err != nil {
		return false, err
	}
	if len(waiting) == 1 {
		settled, err := finalize(waiting[0])
		var refused *refunds.Error
		if errors.As(err, &refused) && refused.Status == http.StatusConflict {
			out.Ambiguous++
			return false, nil
		}
		return settled, err
	}
	if len(waiting) > 1 {
		out.Ambiguous++
		return false, nil
	}
	n, err := tx.Exec(ctx, `INSERT INTO refund (store_id, payment_id, order_id, amount, reason, state, provider_ref, metadata)
		VALUES ($1, $2, $3, $4, 'sezzle_dashboard', 'Settled', $5, '{"source": "sezzle_reconcile"}'::jsonb) ON CONFLICT DO NOTHING`, tx.StoreID(), paymentID, orderID, r.Cents, r.ID)
	if err != nil || n == 0 {
		return false, err
	}
	made, err := refunds.FindRefund(ctx, tx, "payment_id = $2 AND provider_ref = $3", paymentID, r.ID)
	if err != nil {
		return false, err
	}
	if made == nil {
		return false, errors.New("the refund just recorded is missing")
	}
	if err := effects.Audit(ctx, tx, webhookActor, "order", orderID, "refund_reconciled", map[string]any{"refundId": r.ID, "amount": r.Cents, "provider": "sezzle"}); err != nil {
		return false, err
	}
	out.Recorded++
	return false, s.announce(ctx, tx, made)
}

// waitingFor lists the attempts of the reservations of exactly this amount that have no provider reference.
func waitingFor(ctx context.Context, tx *tenancy.Tx, paymentID string, amount int64) (ids []string, err error) {
	rows, err := tx.Query(ctx, `SELECT attempt_id::text FROM refund WHERE store_id = $1 AND payment_id = $2 AND state = 'Pending' AND provider_ref IS NULL AND attempt_id IS NOT NULL AND amount = $3`,
		tx.StoreID(), paymentID, amount)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Service) announce(ctx context.Context, tx *tenancy.Tx, r *refunds.Refund) error {
	if err := s.recomputeOrder(ctx, tx, r.OrderID); err != nil {
		return err
	}
	return s.Mail.SendRefundConfirmation(ctx, tx, r.OrderID, r.ID, r.Amount)
}

// recomputeOrder moves the order to what its refunds make of it. A full refund gives consumed holds back and, the first
// time only, queues taking back what the order granted.
func (s *Service) recomputeOrder(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	var raw, code string
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT state::text, code, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, orderID, tx.StoreID()).Scan(&raw, &code, &metadata)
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
	switch {
	case moves && to == orderstate.Refunded:
		_, err = tx.Exec(ctx, `UPDATE "order" SET state = 'Refunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
	case moves:
		_, err = tx.Exec(ctx, `UPDATE "order" SET state = 'PartiallyRefunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
	}
	if err != nil {
		return err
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
	return events.Emit(ctx, tx, "order.refunded", map[string]any{"code": code, "amount": b.Refunded, "state": to, "source": "sezzle_dashboard"})
}
