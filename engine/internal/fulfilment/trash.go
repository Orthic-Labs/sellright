package fulfilment

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Trash is POST /v1/admin/orders/bulk-soft-delete: the orders leave the lists. Nothing else changes, and Restore undoes it.
func (s *Service) Trash(w http.ResponseWriter, r *http.Request) error { return s.trash(w, r, true) }

// Restore is POST /v1/admin/orders/bulk-restore.
func (s *Service) Restore(w http.ResponseWriter, r *http.Request) error { return s.trash(w, r, false) }

func (s *Service) trash(w http.ResponseWriter, r *http.Request, away bool) error {
	b, err := body(r, reqin.Shape(field("codes", codes(100))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, write, "")
	if err != nil {
		return err
	}
	action, already := "restore", "not trashed"
	if away {
		action, already = "soft_delete", "already trashed"
	}
	results := []result{}
	for _, code := range distinct(b.List("codes")) {
		out := result{Code: code}
		if err := s.DB.WithStore(r.Context(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
			o, err := lockOrder(ctx, tx, code)
			switch {
			case err != nil:
				return err
			case o == nil:
				out.Error = "order not found"
				return nil
			case o.trashed == away:
				out.Error = already
				return nil
			}
			out.OK = true
			if _, err := tx.Exec(ctx, `UPDATE "order" SET deleted_at = CASE WHEN $3 THEN $4::timestamptz END, updated_at = $4 WHERE id = $1 AND store_id = $2`, o.id, tx.StoreID(), away, effects.Now()); err != nil {
				return err
			}
			return record(ctx, tx, audit{actor: admin.Email, entity: "order", id: o.id, action: action})
		}); err != nil {
			return err
		}
		results = append(results, out)
	}
	return writeResults(w, results)
}

const creditHoldCode = "ACCOUNT_CREDIT_HOLD_UNRESOLVED"

// purgeRefusal says why an order may not be deleted for good, or is nil. A provider that could still move money, or store
// credit held for the order, must be settled first. Ask it under the order's locks.
func purgeRefusal(ctx context.Context, tx *tenancy.Tx, o *order, discoverable, force bool, reason string) (error, error) {
	if orderstate.ReconciliationRequired(o.metadata) {
		no := unreconciled("")
		return &refused{no.ErrorCode, no.Error}, nil
	}
	open, err := orderstate.HasUnresolvedPayment(ctx, tx, o.id)
	if err == nil && !open {
		open, err = reservation.PurgeBlocked(ctx, tx, o.id, discoverable)
	}
	if err != nil {
		return nil, err
	}
	if open {
		return &refused{message: "Resolve the pending payment before purging"}, nil
	}
	var held bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM account_credit_transaction WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING')", tx.StoreID(), o.id).Scan(&held); err != nil {
		return nil, err
	}
	if held {
		return &refused{creditHoldCode, "Resolve the pending account credit hold through cancellation or reconciliation before purging"}, nil
	}
	switch o.state {
	case orderstate.Paid, orderstate.PartiallyRefunded, orderstate.Refunded:
		if !force {
			return &refused{message: "paid order — purge requires force + reason (state " + string(o.state) + ")"}, nil
		}
		if reason == "" {
			return &refused{message: "force-purging a paid order requires a reason"}, nil
		}
	}
	return nil, nil
}

// purged is what the audit row keeps of the order.
type purged struct {
	Code   string  `json:"code"`
	State  string  `json:"state"`
	Force  bool    `json:"force"`
	Reason *string `json:"reason"`
}

// returnUses gives back the discount uses of a cancelled order for good. Until now they were given back by counting its
// usage rows, which go with the order.
func returnUses(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	const used = "SELECT promotion_id FROM promotion_usage WHERE store_id = $1 AND order_id = $2"
	if _, err := tx.Exec(ctx, "SELECT 1 FROM promotion WHERE id IN ("+used+") ORDER BY id FOR UPDATE", tx.StoreID(), orderID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "UPDATE promotion SET used_count = greatest(used_count - 1, 0) WHERE id IN ("+used+")", tx.StoreID(), orderID)
	return err
}

// purge deletes the order and what belongs to it alone. What records money or outlives the order (credit and gift card
// movements, imported history, disputes, stock movements, carts, subscriptions) only loses its link. The audit row comes
// first and stays.
func (s *Service) purge(ctx context.Context, tx *tenancy.Tx, held *locks.Held, actor string, o *order, data any) (stockChanged bool, err error) {
	if err := record(ctx, tx, audit{actor: actor, entity: "order", id: o.id, action: "purge", data: data}); err != nil {
		return false, err
	}
	run := func(statements ...string) error {
		for _, sql := range statements {
			if _, err := tx.Exec(ctx, sql, tx.StoreID(), o.id); err != nil {
				return err
			}
		}
		return nil
	}
	if o.state == orderstate.Cancelled {
		if err := returnUses(ctx, tx, o.id); err != nil {
			return false, err
		}
	}
	if err := run(
		"UPDATE imported_order_modification SET order_id = NULL WHERE store_id = $1 AND order_id = $2",
		"UPDATE account_credit_transaction SET order_id = NULL WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM refund_line WHERE store_id = $1 AND refund_id IN (SELECT id FROM refund WHERE store_id = $1 AND order_id = $2)",
		"DELETE FROM refund WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM fulfillment_line WHERE store_id = $1 AND fulfillment_id IN (SELECT id FROM fulfillment WHERE store_id = $1 AND order_id = $2)",
		"DELETE FROM fulfillment WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM return_line WHERE store_id = $1 AND return_id IN (SELECT id FROM return_request WHERE store_id = $1 AND order_id = $2)",
		"DELETE FROM return_request WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM license_activation WHERE store_id = $1 AND license_id IN (SELECT id FROM license WHERE store_id = $1 AND order_id = $2)",
		"DELETE FROM license WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM promotion_usage WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM order_edit WHERE store_id = $1 AND order_id = $2",
		"DELETE FROM order_adjustment WHERE store_id = $1 AND order_id = $2",
	); err != nil {
		return false, err
	}
	if _, err := s.Reservations.Purge(ctx, tx, held, o.id); err != nil {
		return false, err
	}
	if err := run(
		"UPDATE gift_card_transaction SET order_id = NULL WHERE store_id = $1 AND order_id = $2",
		"UPDATE stock_movement SET ref_order_id = NULL WHERE store_id = $1 AND ref_order_id = $2",
		"UPDATE cart SET converted_order_id = NULL WHERE store_id = $1 AND converted_order_id = $2",
		"UPDATE subscription SET order_id = NULL WHERE store_id = $1 AND order_id = $2",
		"UPDATE dispute SET order_id = NULL WHERE store_id = $1 AND order_id = $2",
		"UPDATE dispute SET payment_id = NULL WHERE store_id = $1 AND payment_id IN (SELECT id FROM payment WHERE store_id = $1 AND order_id = $2)",
	); err != nil {
		return false, err
	}
	// The attempts are the only record of what a provider was asked, so they are copied before they go.
	if _, err := tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data)
		SELECT $1, $3, 'order', $2::uuid::text, 'archive_payment_attempts', jsonb_build_object('attempts', jsonb_agg(jsonb_build_object(
			'id', a.id, 'storeId', a.store_id, 'orderId', a.order_id, 'paymentId', a.payment_id, 'operation', a.operation, 'method', a.method, 'accountId', a.account_id, 'mode', a.mode,
			'amount', a.amount, 'currency', a.currency, 'idempotencyKey', a.idempotency_key, 'fingerprint', a.fingerprint, 'status', a.status, 'providerRef', a.provider_ref,
			'context', a.context, 'result', a.result, 'providerStatus', a.provider_status,
			'providerObservedAt', to_char(a.provider_observed_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),
			'createdAt', to_char(a.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'), 'updatedAt', to_char(a.updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'))))
		FROM payment_attempt a WHERE a.store_id = $1 AND a.order_id = $2 HAVING count(*) > 0`, tx.StoreID(), o.id, actor); err != nil {
		return false, err
	}
	if err := run("DELETE FROM payment_attempt WHERE store_id = $1 AND order_id = $2"); err != nil {
		return false, err
	}
	// Units still allocated go back. Shipped units left on_hand long ago, and cancelled ones were released then.
	lines, err := orderLines(ctx, tx, o.id)
	if err != nil {
		return false, err
	}
	if err := lockStock(ctx, tx, lines); err != nil {
		return false, err
	}
	for _, l := range lines {
		if n := l.open(); n > 0 && l.variantID != nil {
			if err := release(ctx, tx, *l.variantID, n); err != nil {
				return false, err
			}
			stockChanged = true
		}
	}
	if err := run("DELETE FROM order_line WHERE store_id = $1 AND order_id = $2"); err != nil {
		return false, err
	}
	// The payments are copied onto the operation, then they and the order go.
	if _, err := s.Settlement.Record(ctx, tx, settlement.Operation{Kind: settlement.OrderPurgeKind, ID: o.id, Mutations: []settlement.Mutation{settlement.PurgeOrder{OrderID: o.id}}}); err != nil {
		return false, err
	}
	return stockChanged, nil
}

// PurgeExpired purges one cancelled order for the job that clears them out. eligible is the job's own check, asked again
// under the order's locks: it locks the row and returns when the order was cancelled, or nil when the order does not
// qualify any more, because it was paid or restored since the job chose it. kept says why the order stays. The caller
// publishes stock, once for all the orders of its pass.
func (s *Service) PurgeExpired(ctx context.Context, storeID, orderID string, eligible func(context.Context, *tenancy.Tx) (cancelledAt *time.Time, err error), hours float64) (code, kept string, stockChanged bool, err error) {
	discoverable, err := s.discoverable(ctx, storeID)
	if err != nil {
		return "", "", false, err
	}
	err = s.Locker.WithLockedSet(ctx, storeID, []locks.Subject{locks.OrderSubject{OrderID: orderID}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
		code, kept, stockChanged = "", "", false // the locker may run this again
		at, err := eligible(ctx, tx)
		if err != nil {
			return err
		}
		if at == nil {
			kept = "no longer eligible"
			return nil
		}
		o := order{id: orderID}
		if err := tx.QueryRow(ctx, `SELECT code, state::text, metadata FROM "order" WHERE id = $1 AND store_id = $2 FOR UPDATE`, orderID, tx.StoreID()).Scan(&o.code, &o.state, &o.metadata); err != nil {
			return err
		}
		code = o.code
		no, err := purgeRefusal(ctx, tx, &o, discoverable, false, "")
		if err != nil {
			return err
		}
		if no != nil {
			kept = no.Error()
			return nil
		}
		stockChanged, err = s.purge(ctx, tx, held, "system:cancelled-order-expiry", &o, struct {
			Code        string  `json:"code"`
			State       string  `json:"state"`
			Reason      string  `json:"reason"`
			CancelledAt string  `json:"cancelledAt"`
			Hours       float64 `json:"hours"`
		}{o.code, string(o.state), "cancelled_expired", iso(*at), hours})
		return err
	})
	if err != nil {
		return code, "", false, err
	}
	return code, kept, stockChanged, nil
}

// Purge is POST /v1/admin/orders/bulk-purge. Only a trashed order can be purged, and a paid one only with a reason.
func (s *Service) Purge(w http.ResponseWriter, r *http.Request) error {
	b, err := body(r, reqin.Shape(field("codes", codes(50)), field("force", reqin.Default(reqin.Bool(), false)), field("reason", reqin.Optional(reqin.String(reqin.Trim(), reqin.Min(1))))))
	if err != nil {
		return err
	}
	admin, st, err := s.staff(r, manage, "")
	if err != nil {
		return err
	}
	discoverable, err := s.discoverable(r.Context(), st.StoreID)
	if err != nil {
		return err
	}
	results := []result{}
	for _, code := range distinct(b.List("codes")) {
		found, err := s.inOrderSet(r.Context(), st.StoreID, code, false, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held, o *order) error {
			if !o.trashed && !orderstate.ReconciliationRequired(o.metadata) {
				return &refused{message: "trash the order first (purge only removes trashed orders)"}
			}
			no, err := purgeRefusal(ctx, tx, o, discoverable, b.Flag("force"), b.Text("reason"))
			if err != nil {
				return err
			}
			if no != nil {
				return no
			}
			changed, err := s.purge(ctx, tx, held, admin.Email, o, purged{o.code, string(o.state), b.Flag("force"), b.Ptr("reason")})
			if changed {
				tx.AfterCommit(func() { s.StockChanged(st.Slug) })
			}
			return err
		})
		var no *refused
		switch {
		case errors.As(err, &no):
			results = append(results, result{Code: code, Error: no.message, ErrorCode: no.code})
		case err != nil:
			return err
		case !found:
			results = append(results, result{Code: code, Error: "order not found"})
		default:
			results = append(results, result{Code: code, OK: true})
		}
	}
	return writeResults(w, results)
}
