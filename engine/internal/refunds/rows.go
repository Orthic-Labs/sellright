package refunds

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/orderstate"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type order struct {
	id, code, currency        string
	state                     orderstate.State
	metadata, pricingSnapshot json.RawMessage
	deletedAt                 *time.Time
}

func lockOrder(ctx context.Context, tx *tenancy.Tx, id string) (*order, error) {
	var o order
	var state string
	err := tx.QueryRow(ctx, `SELECT id::text, code, state::text, currency, metadata, pricing_snapshot, deleted_at FROM "order" WHERE id = $1 AND store_id = $2 FOR UPDATE`,
		id, tx.StoreID()).Scan(&o.id, &o.code, &state, &o.currency, &o.metadata, &o.pricingSnapshot, &o.deletedAt)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	o.state, err = orderstate.Parse(state)
	return &o, err
}

// Attempt is one payment_attempt row.
type Attempt struct {
	ID, OrderID, Operation, Method, AccountID, Mode, Currency, IdempotencyKey, Fingerprint, Status string
	Amount                                                                                         int64
	PaymentID, ProviderRef                                                                         *string
	Context, Result                                                                                json.RawMessage
	CreatedAt                                                                                      time.Time
}

const AttemptColumns = `id::text, order_id::text, operation, method, account_id, mode, currency, idempotency_key, fingerprint, status, amount, payment_id::text,
	provider_ref, context, result, created_at`

func (a *Attempt) Fields() []any {
	return []any{&a.ID, &a.OrderID, &a.Operation, &a.Method, &a.AccountID, &a.Mode, &a.Currency, &a.IdempotencyKey, &a.Fingerprint, &a.Status, &a.Amount,
		&a.PaymentID, &a.ProviderRef, &a.Context, &a.Result, &a.CreatedAt}
}

// FindAttempt returns nil when where matches no attempt of the store. where starts at $2.
func FindAttempt(ctx context.Context, tx *tenancy.Tx, where string, args ...any) (*Attempt, error) {
	var a Attempt
	err := tx.QueryRow(ctx, "SELECT "+AttemptColumns+" FROM payment_attempt WHERE store_id = $1 AND "+where, append([]any{tx.StoreID()}, args...)...).Scan(a.Fields()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// Refund is one refund row.
type Refund struct {
	ID, OrderID, PaymentID         string
	State                          gateway.State
	Amount                         int64
	ItemsAmount, ShippingAmount    *int64 // nil on a refund made at the provider's dashboard
	AttemptID, ProviderRef, Reason *string
	Metadata                       json.RawMessage
}

const refundColumns = `id::text, order_id::text, payment_id::text, state::text, amount, items_amount, shipping_amount, attempt_id::text, provider_ref, reason, metadata`

func queryRefunds(ctx context.Context, tx *tenancy.Tx, where string, args ...any) ([]Refund, error) {
	rows, err := tx.Query(ctx, "SELECT "+refundColumns+" FROM refund WHERE store_id = $1 AND "+where, append([]any{tx.StoreID()}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Refund
	for rows.Next() {
		var r Refund
		var state string
		if err := rows.Scan(&r.ID, &r.OrderID, &r.PaymentID, &state, &r.Amount, &r.ItemsAmount, &r.ShippingAmount, &r.AttemptID, &r.ProviderRef,
			&r.Reason, &r.Metadata); err != nil {
			return nil, err
		}
		switch r.State = gateway.State(state); r.State {
		case gateway.Settled, gateway.Pending, gateway.Failed:
		default:
			return nil, fmt.Errorf("unknown refund state %q", state)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// FindRefund returns nil when where matches no refund of the store. where starts at $2.
func FindRefund(ctx context.Context, tx *tenancy.Tx, where string, args ...any) (*Refund, error) {
	rows, err := queryRefunds(ctx, tx, where+" LIMIT 1", args...)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

type payment struct {
	id, method                           string
	amount                               int64
	providerRef, account, mode, currency *string
	metadata                             json.RawMessage
}

func settledPayments(ctx context.Context, tx *tenancy.Tx, orderID string, lock bool) ([]payment, error) {
	sql := `SELECT id::text, method, amount, provider_ref, gateway_account, gateway_mode, currency, metadata FROM payment
		WHERE store_id = $1 AND order_id = $2 AND state = 'Settled'`
	if lock {
		sql += " FOR UPDATE"
	}
	return queryPayments(ctx, tx, sql, tx.StoreID(), orderID)
}

func paymentByID(ctx context.Context, tx *tenancy.Tx, id string) (*payment, error) {
	rows, err := queryPayments(ctx, tx, `SELECT id::text, method, amount, provider_ref, gateway_account, gateway_mode, currency, metadata FROM payment
		WHERE store_id = $1 AND id = $2`, tx.StoreID(), id)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func queryPayments(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) ([]payment, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []payment
	for rows.Next() {
		var p payment
		if err := rows.Scan(&p.id, &p.method, &p.amount, &p.providerRef, &p.account, &p.mode, &p.currency, &p.metadata); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// duplicate marks a capture the order never needed. It is refunded as money only and never counts toward the order.
func (p payment) duplicate() bool {
	return string(fields(p.metadata)["duplicate"]) == "true"
}

func (p payment) gateway() json.RawMessage { return fields(p.metadata)["gateway"] }

// line is an order line in its billed view: units an order edit removed are neither owed nor refundable, so they are
// already out of quantity and cancelled.
type line struct {
	id                                      string
	variantID                               *string
	quantity, fulfilled, cancelled          int64
	refunded, editRemoved, unitPrice, total int64
	metadata                                json.RawMessage
}

func orderLines(ctx context.Context, tx *tenancy.Tx, orderID string, lock bool) ([]line, error) {
	sql := `SELECT id::text, variant_id::text, quantity - edit_removed_qty, fulfilled_qty, cancelled_qty - edit_removed_qty, refunded_qty, edit_removed_qty, unit_price,
		line_total, metadata FROM order_line WHERE store_id = $1 AND order_id = $2`
	if lock {
		sql += " FOR UPDATE"
	}
	rows, err := tx.Query(ctx, sql, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []line
	for rows.Next() {
		var l line
		if err := rows.Scan(&l.id, &l.variantID, &l.quantity, &l.fulfilled, &l.cancelled, &l.refunded, &l.editRemoved, &l.unitPrice, &l.total, &l.metadata); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func quantities(lines []line) []money.LineQuantity {
	out := make([]money.LineQuantity, len(lines))
	for i, l := range lines {
		out[i] = money.LineQuantity{ID: l.id, Quantity: l.quantity}
	}
	return out
}

func findLine(lines []line, id string) *line {
	for i := range lines {
		if lines[i].id == id {
			return &lines[i]
		}
	}
	return nil
}

type refundLine struct {
	orderLineID      string
	quantity, amount int64
	restock          bool
}

func refundLines(ctx context.Context, tx *tenancy.Tx, refundID string) ([]refundLine, error) {
	rows, err := tx.Query(ctx, "SELECT order_line_id::text, quantity, amount, restock FROM refund_line WHERE store_id = $1 AND refund_id = $2", tx.StoreID(), refundID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []refundLine
	for rows.Next() {
		var l refundLine
		if err := rows.Scan(&l.orderLineID, &l.quantity, &l.amount, &l.restock); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

// fields reads a JSON object with exact-case keys; anything else has none.
func fields(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || m == nil {
		return map[string]json.RawMessage{}
	}
	return m
}

func text(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// with returns the object raw with the named values set.
func with(raw json.RawMessage, pairs ...any) (json.RawMessage, error) {
	m := fields(raw)
	for i := 0; i < len(pairs); i += 2 {
		b, err := jsonx.Marshal(pairs[i+1])
		if err != nil {
			return nil, err
		}
		m[pairs[i].(string)] = b
	}
	return jsonx.Marshal(m)
}

func (s *Service) setMetadata(ctx context.Context, tx *tenancy.Tx, r *Refund, metadata json.RawMessage) error {
	_, err := tx.Exec(ctx, "UPDATE refund SET metadata = $3::text::jsonb WHERE id = $1 AND store_id = $2", r.ID, tx.StoreID(), string(metadata))
	if err == nil {
		r.Metadata = metadata
	}
	return err
}

func storeSlug(ctx context.Context, tx *tenancy.Tx) (slug string, err error) {
	err = tx.QueryRow(ctx, "SELECT slug FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&slug)
	return slug, err
}

func auditOrder(ctx context.Context, tx *tenancy.Tx, actor, orderID, action string, from orderstate.State, to *orderstate.State, data map[string]any) error {
	b, err := jsonx.Marshal(data)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO audit_log (store_id, actor, entity, entity_id, action, from_state, to_state, data) VALUES ($1, $2, 'order', $3, $4, $5, $6, $7::text::jsonb)`,
		tx.StoreID(), actor, orderID, action, string(from), to, string(b))
	return err
}

// setOrderState moves an order to a state a refund can cause. The statements are spelled out: Paid must not be writable
// from here. nil only touches the row.
func setOrderState(ctx context.Context, tx *tenancy.Tx, orderID string, to *orderstate.State) error {
	if to != nil {
		switch *to {
		case orderstate.Refunded:
			_, err := tx.Exec(ctx, `UPDATE "order" SET state = 'Refunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
			return err
		case orderstate.PartiallyRefunded:
			_, err := tx.Exec(ctx, `UPDATE "order" SET state = 'PartiallyRefunded', updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
			return err
		case orderstate.Cancelled: // it was cancelled before the refund and stays so
		default:
			return fmt.Errorf("a refund cannot move an order to %q", string(*to))
		}
	}
	_, err := tx.Exec(ctx, `UPDATE "order" SET updated_at = $3 WHERE id = $1 AND store_id = $2`, orderID, tx.StoreID(), effects.Now())
	return err
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func null(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
