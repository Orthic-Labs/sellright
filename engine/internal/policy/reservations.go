package policy

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// ReservationsOf returns every reservation of the order, released ones included. A policy needs those to tell "never
// held" from "given back"; reservation.FindOpen leaves them out.
func ReservationsOf(ctx context.Context, tx *tenancy.Tx, orderID string) ([]reservation.Row, error) {
	rows, err := tx.Query(ctx, `SELECT id::text, store_id::text, order_id::text, kind, owner_key, state, holder, release_on_full_refund, created_at,
		updated_at, expires_at, release_requested_at, release_reason, released_at, released_unverified, consumed_at,
		consumed_payment_id::text, consumed_operation_id, provider_terminal_at
		FROM order_reservation WHERE store_id = $1 AND order_id = $2`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []reservation.Row
	for rows.Next() {
		var r reservation.Row
		if err := rows.Scan(&r.ID, &r.StoreID, &r.OrderID, &r.Kind, &r.OwnerKey, &r.State, &r.Holder, &r.ReleaseOnFullRefund, &r.CreatedAt,
			&r.UpdatedAt, &r.ExpiresAt, &r.ReleaseRequestedAt, &r.ReleaseReason, &r.ReleasedAt, &r.ReleasedUnverified, &r.ConsumedAt,
			&r.ConsumedPaymentID, &r.ConsumedOperationID, &r.ProviderTerminalAt); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
