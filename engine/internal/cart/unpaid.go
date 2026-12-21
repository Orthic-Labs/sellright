package cart

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// UnpaidCancellable is true for an order that may be cancelled as unpaid: created before cutoff, not imported history,
// and with no payment in flight, authorised or unresolved at Stripe. With requireDiscovery (the store uses Stripe) the
// order's Stripe side must be known: it has tracked intents, or a search found none. Evaluate it under the order's lock
// set, immediately before CancelUnpaid.
func UnpaidCancellable(ctx context.Context, tx *tenancy.Tx, orderID string, cutoff time.Time, requireDiscovery bool) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM "order" o WHERE o.id = $2 AND o.state = 'PendingPayment' AND o.created_at < $3 AND o.store_id = $1
		-- the marker counts whatever its value, JSON null included
		AND (o.metadata #> ARRAY['vendure', 'financialReconciliationV1']) IS NULL
		AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.store_id = o.store_id
		    AND (pa.status IN ('processing', 'unknown', 'pending') OR (pa.operation = 'intent' AND pa.status IN ('open', 'failed', 'action_required'))))
		AND coalesce((o.metadata->'stripeDiscovery'->>'hold')::boolean, false) = false
		AND (NOT $4::boolean
		    OR EXISTS (SELECT 1 FROM payment_attempt pi WHERE pi.order_id = o.id AND pi.store_id = o.store_id AND pi.operation = 'intent')
		    OR (o.metadata->'stripeDiscovery'->>'checkedAt') IS NOT NULL)
		AND NOT EXISTS (SELECT 1 FROM payment p WHERE p.order_id = o.id AND p.store_id = o.store_id AND p.state IN ('Pending', 'Authorized')))`,
		tx.StoreID(), orderID, cutoff, requireDiscovery).Scan(&ok)
	return ok, err
}

// UnpaidCancel is the input of CancelUnpaid.
type UnpaidCancel struct {
	OrderID, Actor string
	Reason         json.RawMessage // an object, stored on the audit row
	// CancelSource is added to the audit row. Leave it empty for a cancel that must never lead to the order being trashed.
	CancelSource       string
	StripeDiscoverable bool
}

// CancelUnpaid cancels an unpaid order and gives back its stock, its points and its payment reservation. It returns the
// units released; the caller regenerates the published availability after the commit when there were any. The job that
// expires stale orders does the same.
func (s *Service) CancelUnpaid(ctx context.Context, tx *tenancy.Tx, held *locks.Held, in UnpaidCancel) (int64, error) {
	if err := held.Check(tx); err != nil {
		return 0, err
	}
	rows, err := tx.Query(ctx, `SELECT variant_id::text, sum(quantity - fulfilled_qty - cancelled_qty) FROM order_line
		WHERE order_id = $1 AND variant_id IS NOT NULL AND quantity - fulfilled_qty - cancelled_qty > 0 GROUP BY variant_id`, in.OrderID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var variants []string
	var amounts []int64
	var released int64
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return 0, err
		}
		variants, amounts, released = append(variants, id), append(amounts, n), released+n
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(variants) > 0 {
		// One UPDATE locks its rows in no particular order, which can deadlock with a checkout reserving the same variants.
		if _, err := locks.StockRowsInOrder(ctx, tx, variants); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE stock SET allocated = greatest(stock.allocated - v.amount, 0)
			FROM unnest($2::text[]::uuid[], $3::int[]) AS v(variant_id, amount) WHERE stock.variant_id = v.variant_id AND stock.store_id = $1`,
			tx.StoreID(), variants, amounts); err != nil {
			return 0, err
		}
	}
	// The released units count as cancelled, so that a later refund of an order paid after all finds none unfulfilled.
	if _, err := tx.Exec(ctx, "UPDATE order_line SET cancelled_qty = quantity - fulfilled_qty WHERE order_id = $1 AND quantity - fulfilled_qty - cancelled_qty > 0", in.OrderID); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `UPDATE "order" SET state = 'Cancelled', updated_at = now() WHERE id = $1`, in.OrderID); err != nil {
		return 0, err
	}
	if _, err := s.Loyalty.ReleaseOrder(ctx, tx, in.OrderID, in.Actor, nil); err != nil {
		return 0, err
	}
	if _, _, err := s.Reservations.Release(ctx, tx, held, in.OrderID, "order_cancelled", in.StripeDiscoverable); err != nil {
		return 0, err
	}
	data := map[string]any{}
	if err := json.Unmarshal(in.Reason, &data); err != nil {
		return 0, err
	}
	if in.CancelSource != "" {
		data["cancelSource"] = in.CancelSource
	}
	b, err := jsonx.Marshal(data)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data)
		VALUES ($1, $2, 'order', $3, 'cancel', 'PendingPayment', 'Cancelled', $4::text::jsonb)`, tx.StoreID(), in.Actor, in.OrderID, string(b))
	return released, err
}
