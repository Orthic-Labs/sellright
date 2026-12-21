package credit

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const accountColumns = `a.id::text, a.store_id::text, a.promotion_id::text, a.currency, a.email_normalized, a.issuance_key, a.initial_amount, a.balance,
	a.disabled, a.source_key, a.source_id, a.source_digest, a.source_record, a.source_promotion_record, a.source_created_at, a.source_updated_at,
	a.created_at, a.updated_at`

func (a *Account) fields() []any {
	return []any{&a.ID, &a.StoreID, &a.PromotionID, &a.Currency, &a.EmailNormalized, &a.IssuanceKey, &a.InitialAmount, &a.Balance, &a.Disabled,
		&a.SourceKey, &a.SourceID, &a.SourceDigest, &a.SourceRecord, &a.SourcePromotionRecord, &a.SourceCreatedAt, &a.SourceUpdatedAt, &a.CreatedAt, &a.UpdatedAt}
}

const entryColumns = `id::text, store_id::text, account_credit_id::text, kind, status, amount, delta, balance_after, related_transaction_id::text,
	idempotency_key, reason, actor, order_id::text, order_code, refund_id::text, order_line_id::text, source_order_id, source_refund_id,
	source_order_line_id, quantity, allocation, operational_allocation, source_key, source_id, source_digest, source_record, source_created_at,
	source_updated_at, created_at, updated_at`

func (e *Entry) fields() []any {
	return []any{&e.ID, &e.StoreID, &e.AccountCreditID, &e.Kind, &e.Status, &e.Amount, &e.Delta, &e.BalanceAfter, &e.RelatedTransactionID,
		&e.IdempotencyKey, &e.Reason, &e.Actor, &e.OrderID, &e.OrderCode, &e.RefundID, &e.OrderLineID, &e.SourceOrderID, &e.SourceRefundID,
		&e.SourceOrderLineID, &e.Quantity, &e.Allocation, &e.OperationalAllocation, &e.SourceKey, &e.SourceID, &e.SourceDigest, &e.SourceRecord,
		&e.SourceCreatedAt, &e.SourceUpdatedAt, &e.CreatedAt, &e.UpdatedAt}
}

// Promotion is the part of the credit's promotion row that decides whether its code can be used.
type Promotion struct {
	ID               string
	Code             *string
	Type             string
	Enabled          bool
	StartsAt, EndsAt *time.Time
}

const promotionColumns = "p.id::text, p.code, p.type::text, p.enabled, p.starts_at, p.ends_at"

func (p *Promotion) fields() []any {
	return []any{&p.ID, &p.Code, &p.Type, &p.Enabled, &p.StartsAt, &p.EndsAt}
}

// sourceLive reads the imported promotion: one deleted on the previous platform stays unusable, and so does one whose
// record cannot be read.
func sourceLive(record *string) bool {
	if record == nil {
		return true
	}
	var v map[string]json.RawMessage
	if json.Unmarshal([]byte(*record), &v) != nil || v == nil {
		return false
	}
	deleted, present := v["deletedAt"]
	return !present || string(deleted) == "null"
}

// live compares in milliseconds, as the TypeScript engine reads timestamps.
func live(p *Promotion, a *Account, now time.Time) bool {
	return p.Type == "account_credit" && p.Enabled && sourceLive(a.SourcePromotionRecord) &&
		(p.StartsAt == nil || p.StartsAt.UnixMilli() <= now.UnixMilli()) && (p.EndsAt == nil || p.EndsAt.UnixMilli() >= now.UnixMilli())
}

func pendingForOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (*Entry, error) {
	return oneEntry(ctx, tx, "SELECT "+entryColumns+` FROM account_credit_transaction
		WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING'`, tx.StoreID(), orderID)
}

// oneEntry returns nil when no row matches.
func oneEntry(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (*Entry, error) {
	var e Entry
	err := tx.QueryRow(ctx, sql, args...).Scan(e.fields()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &e, nil
}

func available(ctx context.Context, tx *tenancy.Tx, a *Account, exceptOrder string) (int64, error) {
	rows, err := tx.Query(ctx, `SELECT amount, order_id::text FROM account_credit_transaction
		WHERE store_id = $1 AND account_credit_id = $2 AND kind = 'RESERVE' AND status = 'PENDING'`, a.StoreID, a.ID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var holds []hold
	for rows.Next() {
		var h hold
		if err := rows.Scan(&h.amount, &h.orderID); err != nil {
			return 0, err
		}
		holds = append(holds, h)
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return availableCredit(a.Balance, holds, exceptOrder)
}

func promotionOf(ctx context.Context, tx *tenancy.Tx, a *Account) (*Promotion, error) {
	var p Promotion
	err := tx.QueryRow(ctx, "SELECT "+promotionColumns+" FROM promotion p WHERE p.id = $1 AND p.store_id = $2", a.PromotionID, a.StoreID).Scan(p.fields()...)
	if tenancy.NoRows(err) {
		return nil, fail(Missing, "Credit promotion missing in store")
	}
	if err != nil {
		return nil, err
	}
	return &p, nil
}

// FindByCode returns the account a code spends, or nil. Codes are not unique without regard to case, and an ambiguous
// one finds nothing: it must never pick somebody's credit at random. A disabled account is found, because its own order
// may still release the hold it has. includeInactive skips the promotion's own checks.
func FindByCode(ctx context.Context, tx *tenancy.Tx, code string, now time.Time, includeInactive bool) (*Account, *Promotion, error) {
	var a Account
	var p Promotion
	err := tx.QueryRow(ctx, "SELECT "+accountColumns+", "+promotionColumns+` FROM promotion p
		JOIN account_credit a ON p.id = a.promotion_id AND p.store_id = a.store_id
		WHERE p.store_id = $1 AND lower(p.code) = lower($2)
		  AND (SELECT count(*) FROM promotion q WHERE q.store_id = $1 AND lower(q.code) = lower($2)) = 1`,
		tx.StoreID(), jsnum.Trim(code)).Scan(append(a.fields(), p.fields()...)...)
	if tenancy.NoRows(err) || err == nil && !includeInactive && !live(&p, &a, now) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	return &a, &p, nil
}

func accountOfPromotion(ctx context.Context, tx *tenancy.Tx, promotionID string) (*Account, error) {
	var a Account
	err := tx.QueryRow(ctx, "SELECT "+accountColumns+" FROM account_credit a WHERE a.store_id = $1 AND a.promotion_id = $2", tx.StoreID(), promotionID).Scan(a.fields()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

// PreviewAvailable is what a code can still pay, without any lock. An order's own hold counts as available to it.
// Whoever has the code may spend it; the shopper's identity plays no part. orderID may be empty.
func PreviewAvailable(ctx context.Context, tx *tenancy.Tx, code, currency, orderID string, now time.Time) (int64, error) {
	a, _, err := FindByCode(ctx, tx, code, now, false)
	if err != nil || a == nil || a.Currency != currency {
		return 0, err
	}
	own := ""
	if orderID != "" {
		h, err := pendingForOrder(ctx, tx, orderID)
		if err != nil {
			return 0, err
		}
		if h != nil && h.AccountCreditID == a.ID {
			own = orderID
		}
	}
	if a.Disabled && own == "" {
		return 0, nil
	}
	return available(ctx, tx, a, own)
}

// CurrentDiscount is the credit an order may use in a pricing phase: live credit while items are added, exactly its own
// hold afterwards.
func CurrentDiscount(ctx context.Context, tx *tenancy.Tx, promotionID, currency, orderID, phase string, now time.Time) (int64, error) {
	a, err := accountOfPromotion(ctx, tx, promotionID)
	if err != nil || a == nil || a.Currency != currency {
		return 0, err
	}
	p, err := promotionOf(ctx, tx, a)
	if err != nil || !live(p, a, now) {
		return 0, err
	}
	var h *Entry
	if orderID != "" {
		if h, err = pendingForOrder(ctx, tx, orderID); err != nil {
			return 0, err
		}
	}
	switch {
	case h != nil && h.AccountCreditID != a.ID:
		return 0, nil
	case phase != "AddingItems":
		if h == nil {
			return 0, nil
		}
		return h.Amount, nil
	case a.Disabled && h == nil:
		return 0, nil
	}
	return available(ctx, tx, a, orderID)
}
