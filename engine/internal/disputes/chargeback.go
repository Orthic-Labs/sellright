package disputes

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Outcome is what an NMI chargeback did to its order (#395). It is stored on the dispute.
type Outcome string

const (
	Cancelled           Outcome = "cancelled"
	NotCancelledShipped Outcome = "not_cancelled_fulfilled"
	AlreadyCancelled    Outcome = "already_cancelled"
	NotCancelledState   Outcome = "not_cancelled_state"
	NeedsReconciliation Outcome = "needs_reconciliation"
	OrderMissing        Outcome = "order_missing"
)

const nmiActor = "nmi:webhook"

type chargeback struct {
	orderID, disputeID, transactionID string
	reason                            *string
}

// applyChargeback cancels an order that has not shipped, without a refund: NMI has already taken the money back. An order
// with a fulfillment is left alone and noted for staff. It runs only for the first sight of a dispute.
func (s *Service) applyChargeback(ctx context.Context, tx *tenancy.Tx, c chargeback) (out Outcome, stock bool, err error) {
	err = s.Locker.WithLockedSetInTx(ctx, tx, []locks.Subject{locks.OrderSubject{OrderID: c.orderID}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) (err error) {
		out, stock, err = s.cancelDisputed(ctx, tx, held, c)
		return err
	})
	if err != nil {
		return "", false, err
	}
	b, err := jsonx.Marshal(map[string]Outcome{"orderOutcome": out})
	if err != nil {
		return "", false, err
	}
	_, err = tx.Exec(ctx, "UPDATE dispute SET details = coalesce(details, '{}'::jsonb) || $3::text::jsonb WHERE id = $1 AND store_id = $2", c.disputeID, tx.StoreID(), string(b))
	return out, stock, err
}

func (s *Service) cancelDisputed(ctx context.Context, tx *tenancy.Tx, held *locks.Held, c chargeback) (Outcome, bool, error) {
	var raw string
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT state::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 LIMIT 1 FOR UPDATE`, c.orderID, tx.StoreID()).Scan(&raw, &metadata)
	if tenancy.NoRows(err) {
		return OrderMissing, false, nil
	}
	if err != nil {
		return "", false, err
	}
	state, err := orderstate.Parse(raw)
	if err != nil {
		return "", false, err
	}
	detail := "NMI chargeback received for transaction " + c.transactionID
	if c.reason != nil && *c.reason != "" {
		detail += " (" + *c.reason + ")"
	}
	note := func(text string) error {
		return effects.Audit(ctx, tx, nmiActor, "order", c.orderID, "nmi_chargeback_note", map[string]any{"note": detail + ". " + text, "transactionId": c.transactionID, "disputeRecordId": c.disputeID})
	}
	quarantined := orderstate.ReconciliationRequired(metadata)
	if !quarantined {
		if err := s.ReverseEntitlement(ctx, tx, "nmi_dispute:"+c.disputeID, c.orderID); err != nil {
			return "", false, err
		}
	}
	var shipped bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM fulfillment WHERE store_id = $1 AND order_id = $2 AND state <> 'Cancelled')", tx.StoreID(), c.orderID).Scan(&shipped); err != nil {
		return "", false, err
	}
	allowed, err := orderstate.CanTransition(state, orderstate.Cancelled)
	switch {
	case err != nil:
		return "", false, err
	case shipped:
		return NotCancelledShipped, false, note("Order was not cancelled because it has a fulfillment; review immediately.")
	case state == orderstate.Cancelled:
		return AlreadyCancelled, false, nil
	case quarantined:
		return NeedsReconciliation, false, note("Order was not cancelled: imported financial reconciliation is required first.")
	case !allowed:
		return NotCancelledState, false, note("Order was not cancelled because it is " + raw + "; review.")
	}
	stock, err := releaseLines(ctx, tx, c.orderID)
	if err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE "order" SET state = 'Cancelled', updated_at = $3 WHERE id = $1 AND store_id = $2`, c.orderID, tx.StoreID(), effects.Now()); err != nil {
		return "", false, err
	}
	if _, err := s.Loyalty.ReleaseOrder(ctx, tx, c.orderID, nmiActor, nil); err != nil {
		return "", false, err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state) VALUES ($1, $2, 'order', $3, 'cancel', $4, 'Cancelled')",
		tx.StoreID(), nmiActor, c.orderID, raw); err != nil {
		return "", false, err
	}
	if _, _, err := s.Reservations.Release(ctx, tx, held, c.orderID, "order_cancelled", false); err != nil {
		return "", false, err
	}
	return Cancelled, stock, note("Cancelled automatically; no NMI refund was issued.")
}

// releaseLines cancels what has not shipped and frees its allocation. Stock rows are locked in variant order, which every
// other path that changes several of them follows.
func releaseLines(ctx context.Context, tx *tenancy.Tx, orderID string) (changed bool, err error) {
	rows, err := tx.Query(ctx, "SELECT id::text, variant_id::text, quantity - fulfilled_qty - cancelled_qty FROM order_line WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	open := map[string]int64{}
	var lines, variants []string
	for rows.Next() {
		var id string
		var variant *string
		var n int64
		if err := rows.Scan(&id, &variant, &n); err != nil {
			return false, err
		}
		if n <= 0 {
			continue
		}
		lines = append(lines, id)
		if variant != nil {
			variants = append(variants, *variant)
			open[*variant] += n
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, id := range lines {
		if _, err := tx.Exec(ctx, "UPDATE order_line SET cancelled_qty = quantity - fulfilled_qty WHERE id = $1 AND store_id = $2", id, tx.StoreID()); err != nil {
			return false, err
		}
	}
	if len(variants) == 0 {
		return false, nil
	}
	if _, err := locks.StockRowsInOrder(ctx, tx, variants); err != nil {
		return false, err
	}
	for v, n := range open {
		if _, err := tx.Exec(ctx, "UPDATE stock SET allocated = greatest(allocated - $3, 0) WHERE variant_id = $1 AND store_id = $2", v, tx.StoreID(), n); err != nil {
			return false, err
		}
	}
	return true, nil
}
