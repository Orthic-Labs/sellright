package credit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/reservation"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Service posts to accounts.
type Service struct {
	locker *locks.Locker
	log    *slog.Logger
	now    func() time.Time
}

func New(locker *locks.Locker, log *slog.Logger) *Service {
	return &Service{locker: locker, log: log, now: time.Now}
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

func required(value string, limit int, label string) error {
	if jsnum.Trim(value) == "" || jsnum.Len(value) > limit {
		return fail(InvalidInput, "%s required within field limits", label)
	}
	return nil
}

// Operator identifies one administrator action. Key makes it safe to repeat.
type Operator struct{ Key, Actor, Reason string }

func (o Operator) check() error {
	if err := required(o.Key, 153, "Operation key"); err != nil {
		return err
	}
	if err := required(o.Actor, 100, "Operator"); err != nil {
		return err
	}
	return required(o.Reason, 255, "Reason")
}

func lockAccount(ctx context.Context, tx *tenancy.Tx, accountID string) (*Account, error) {
	var a Account
	err := tx.QueryRow(ctx, "SELECT "+accountColumns+" FROM account_credit a WHERE a.store_id = $1 AND a.id = $2 FOR UPDATE", tx.StoreID(), accountID).Scan(a.fields()...)
	if tenancy.NoRows(err) {
		return nil, fail(Missing, "Credit account missing in store")
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

type order struct {
	id, code, state, currency string
	promotionID               *string
	grandTotal                int64
}

// lockOrder also refuses an imported order whose money is unreconciled. The marker's presence counts, whatever its value.
func (s *Service) lockOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (*order, error) {
	if err := s.locker.LockOrderRowsInTx(ctx, tx, []string{orderID}); err != nil {
		return nil, err
	}
	var o order
	var metadata []byte
	err := tx.QueryRow(ctx, `SELECT id::text, code, state::text, currency, promotion_id::text, grand_total, metadata FROM "order" WHERE store_id = $1 AND id = $2`,
		tx.StoreID(), orderID).Scan(&o.id, &o.code, &o.state, &o.currency, &o.promotionID, &o.grandTotal, &metadata)
	if tenancy.NoRows(err) {
		return nil, fail(Missing, "Credit order missing in store")
	}
	if err != nil {
		return nil, err
	}
	var top, vendure map[string]json.RawMessage
	if json.Unmarshal(metadata, &top) == nil && json.Unmarshal(top["vendure"], &vendure) == nil {
		if _, marked := vendure["financialReconciliationV1"]; marked {
			return nil, &reservation.ReconciliationRequiredError{}
		}
	}
	return &o, nil
}

func priorOperation(ctx context.Context, tx *tenancy.Tx, key string) (*Entry, error) {
	return oneEntry(ctx, tx, "SELECT "+entryColumns+" FROM account_credit_transaction WHERE store_id = $1 AND idempotency_key = $2", tx.StoreID(), key)
}

func insertEntry(ctx context.Context, tx *tenancy.Tx, e Entry) (*Entry, error) {
	var operational *string
	if e.OperationalAllocation != nil {
		text := string(e.OperationalAllocation)
		operational = &text
	}
	return oneEntry(ctx, tx, `INSERT INTO account_credit_transaction (store_id, account_credit_id, kind, status, amount, delta, balance_after,
		related_transaction_id, idempotency_key, reason, actor, order_id, order_code, allocation, operational_allocation)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15::text::jsonb) RETURNING `+entryColumns,
		tx.StoreID(), e.AccountCreditID, e.Kind, e.Status, e.Amount, e.Delta, e.BalanceAfter, e.RelatedTransactionID, e.IdempotencyKey, e.Reason,
		e.Actor, e.OrderID, e.OrderCode, e.Allocation, operational)
}

func (s *Service) setBalance(ctx context.Context, tx *tenancy.Tx, a *Account, balance int64) (*Account, error) {
	if err := cents(balance, "Balance", false); err != nil {
		return nil, err
	}
	var out Account
	err := tx.QueryRow(ctx, "UPDATE account_credit a SET balance = $3, updated_at = $4 WHERE a.store_id = $1 AND a.id = $2 RETURNING "+accountColumns,
		a.StoreID, a.ID, balance, s.nowMS()).Scan(out.fields()...)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Service) setStatus(ctx context.Context, tx *tenancy.Tx, entryID string, status Status) error {
	_, err := tx.Exec(ctx, "UPDATE account_credit_transaction SET status = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", tx.StoreID(), entryID, status, s.nowMS())
	return err
}

// IssueRequest creates an account and its code. An empty Currency is the store's; a nil Code is generated.
type IssueRequest struct {
	Email       string
	Amount      int64
	IssuanceKey string
	Currency    *string
	Code        *string
}

type Issued struct {
	Account *Account
	Code    string
	Created bool // false: IssuanceKey had already created this account
}

var currencyShape = regexp.MustCompile(`^[A-Z]{3}$`)

// Issue is for new credit only; imports write their rows directly.
func (s *Service) Issue(ctx context.Context, tx *tenancy.Tx, in IssueRequest) (*Issued, error) {
	if err := cents(in.Amount, "Issue amount", true); err != nil {
		return nil, err
	}
	if err := required(in.IssuanceKey, 154, "Issuance key"); err != nil {
		return nil, err
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return nil, err
	}
	// No account row exists yet, so an advisory lock is what stops a retry from creating a second promotion or two codes
	// that differ only in case.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", "account-credit-issue:"+tx.StoreID()); err != nil {
		return nil, err
	}
	// NO KEY UPDATE excludes other writers of the store row without blocking inserts that reference it.
	var storeCurrency string
	err = tx.QueryRow(ctx, "SELECT currency FROM store WHERE id = $1 FOR NO KEY UPDATE", tx.StoreID()).Scan(&storeCurrency)
	if tenancy.NoRows(err) {
		return nil, fail(Missing, "Credit store missing")
	}
	if err != nil {
		return nil, err
	}
	currency := storeCurrency
	if in.Currency != nil {
		currency = *in.Currency
	}
	if err := required(currency, 3, "Currency"); err != nil {
		return nil, err
	}
	if !currencyShape.MatchString(currency) {
		return nil, fail(InvalidInput, "Currency must be an ISO code")
	}
	var existing Account
	err = tx.QueryRow(ctx, "SELECT "+accountColumns+" FROM account_credit a WHERE a.store_id = $1 AND a.issuance_key = $2", tx.StoreID(), in.IssuanceKey).Scan(existing.fields()...)
	if err == nil {
		p, err := promotionOf(ctx, tx, &existing)
		if err != nil {
			return nil, err
		}
		code := ""
		if p.Code != nil {
			code = *p.Code
		}
		if existing.EmailNormalized != email || existing.InitialAmount != in.Amount || existing.Currency != currency ||
			in.Code != nil && (p.Code == nil || code != jsnum.Trim(*in.Code)) {
			return nil, fail(Conflict, "Issuance key conflicts with existing credit")
		}
		return &Issued{Account: &existing, Code: code}, nil
	}
	if !tenancy.NoRows(err) {
		return nil, err
	}
	var code string
	if in.Code != nil {
		code = jsnum.Trim(*in.Code)
	} else {
		b := make([]byte, 12)
		_, _ = rand.Read(b)
		code = "ACC-" + strings.ToUpper(hex.EncodeToString(b))
	}
	if err := required(code, 200, "Coupon code"); err != nil {
		return nil, err
	}
	var taken bool
	var rank int64
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM promotion WHERE store_id = $1 AND lower(code) = lower($2))", tx.StoreID(), code).Scan(&taken); err != nil {
		return nil, err
	}
	if taken {
		return nil, fail(Conflict, "Coupon code already exists")
	}
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(stack_order), 0)::int FROM promotion WHERE store_id = $1", tx.StoreID()).Scan(&rank); err != nil {
		return nil, err
	}
	if rank++; rank > MaxCents {
		return nil, fail(Invariant, "Promotion stack rank exhausted")
	}
	var promotionID string
	if err := tx.QueryRow(ctx, `INSERT INTO promotion (store_id, code, type, value, enabled, stack_order, discount_scope)
		VALUES ($1, $2, 'account_credit', 0, true, $3, 'order') RETURNING id::text`, tx.StoreID(), code, rank).Scan(&promotionID); err != nil {
		return nil, err
	}
	var a Account
	if err := tx.QueryRow(ctx, `INSERT INTO account_credit AS a (store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance)
		VALUES ($1, $2, $3, $4, $5, $6, $6) RETURNING `+accountColumns, tx.StoreID(), promotionID, currency, email, in.IssuanceKey, in.Amount).Scan(a.fields()...); err != nil {
		return nil, err
	}
	reason := "Approved issuance"
	_, err = insertEntry(ctx, tx, Entry{AccountCreditID: a.ID, Kind: KindIssue, Status: StatusPosted, Amount: in.Amount, Delta: in.Amount,
		BalanceAfter: &in.Amount, IdempotencyKey: "issue:" + in.IssuanceKey, Reason: &reason})
	if err != nil {
		return nil, err
	}
	return &Issued{Account: &a, Code: code, Created: true}, nil
}

func same(p *string, v string) bool { return p != nil && *p == v }

// Adjust changes the balance by delta. It never takes credit an open order holds.
func (s *Service) Adjust(ctx context.Context, tx *tenancy.Tx, accountID string, delta int64, op Operator) (*Account, error) {
	if err := op.check(); err != nil {
		return nil, err
	}
	size := max(delta, -delta)
	if err := cents(size, "Adjustment", true); err != nil {
		return nil, err
	}
	a, err := lockAccount(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	key := "adjust:" + op.Key
	prior, err := priorOperation(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if prior.Kind != KindAdjust || prior.Status != StatusPosted || prior.AccountCreditID != a.ID || prior.Delta != delta || !same(prior.Actor, op.Actor) || !same(prior.Reason, op.Reason) {
			return nil, fail(Conflict, "Adjustment key conflicts with existing operation")
		}
		return a, nil
	}
	next := a.Balance + delta
	refused := next < 0 || next > MaxCents
	if !refused {
		free, err := available(ctx, tx, a, "")
		if err != nil {
			return nil, err
		}
		refused = free+delta < 0
	}
	if refused {
		return nil, fail(Unavailable, "Adjustment exceeds available credit or storage limit")
	}
	updated, err := s.setBalance(ctx, tx, a, next)
	if err != nil {
		return nil, err
	}
	_, err = insertEntry(ctx, tx, Entry{AccountCreditID: a.ID, Kind: KindAdjust, Status: StatusPosted, Amount: size, Delta: delta,
		BalanceAfter: &updated.Balance, IdempotencyKey: key, Actor: &op.Actor, Reason: &op.Reason})
	return updated, err
}

// SetDisabled blocks or allows new uses of the account. An order that already holds credit keeps it.
func (s *Service) SetDisabled(ctx context.Context, tx *tenancy.Tx, accountID string, disabled bool, op Operator) (*Account, error) {
	if err := op.check(); err != nil {
		return nil, err
	}
	a, err := lockAccount(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	key, kind := "status:"+op.Key, KindEnable
	if disabled {
		kind = KindDisable
	}
	prior, err := priorOperation(ctx, tx, key)
	if err != nil {
		return nil, err
	}
	if prior != nil {
		if prior.Kind != kind || prior.Status != StatusPosted || prior.AccountCreditID != a.ID || !same(prior.Actor, op.Actor) || !same(prior.Reason, op.Reason) {
			return nil, fail(Conflict, "Status key conflicts with existing operation")
		}
		return a, nil
	}
	var updated Account
	if err := tx.QueryRow(ctx, "UPDATE account_credit a SET disabled = $3, updated_at = $4 WHERE a.store_id = $1 AND a.id = $2 RETURNING "+accountColumns,
		tx.StoreID(), a.ID, disabled, s.nowMS()).Scan(updated.fields()...); err != nil {
		return nil, err
	}
	_, err = insertEntry(ctx, tx, Entry{AccountCreditID: a.ID, Kind: kind, Status: StatusPosted, BalanceAfter: &a.Balance, IdempotencyKey: key, Actor: &op.Actor, Reason: &op.Reason})
	return &updated, err
}

// Reserve holds applied cents of the account for an order that is about to be paid. Call it at payment preparation
// only, never while a cart is being filled. Repeating it with another amount replaces the order's hold. A zero now is
// the current time.
func (s *Service) Reserve(ctx context.Context, tx *tenancy.Tx, orderID, accountID string, applied int64, now time.Time) (*Entry, error) {
	if err := cents(applied, "Applied amount", true); err != nil {
		return nil, err
	}
	o, err := s.lockOrder(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if o.state != "PendingPayment" {
		return nil, fail(Unavailable, "Credit order is not awaiting payment")
	}
	a, err := lockAccount(ctx, tx, accountID)
	if err != nil {
		return nil, err
	}
	held, err := pendingForOrder(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	p, err := promotionOf(ctx, tx, a)
	if err != nil {
		return nil, err
	}
	if now.IsZero() {
		now = s.nowMS()
	}
	if o.currency != a.Currency || !same(o.promotionID, a.PromotionID) || !live(p, a, now) || a.Disabled && held == nil || held != nil && held.AccountCreditID != a.ID {
		return nil, fail(Unavailable, "Credit unavailable for this checkout")
	}
	if o.grandTotal <= 0 {
		return nil, fail(Unavailable, "Credit checkout needs a payable shipping or tax balance")
	}
	free, err := available(ctx, tx, a, o.id)
	if err != nil {
		return nil, err
	}
	if applied > free {
		return nil, fail(Unavailable, "Credit amount changed; reapply coupon")
	}
	var replaced *string
	if held != nil {
		if held.Amount == applied {
			return held, nil
		}
		if err := s.setStatus(ctx, tx, held.ID, StatusVoid); err != nil {
			return nil, err
		}
		replaced = &held.ID
	}
	return insertEntry(ctx, tx, Entry{AccountCreditID: a.ID, OrderID: &o.id, OrderCode: &o.code, Kind: KindReserve, Status: StatusPending, Amount: applied,
		RelatedTransactionID: replaced, IdempotencyKey: "hold:" + newID()})
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

func redemptionForOrder(ctx context.Context, tx *tenancy.Tx, orderID string) (*Entry, error) {
	rows, err := tx.Query(ctx, "SELECT "+entryColumns+` FROM account_credit_transaction
		WHERE store_id = $1 AND order_id = $2 AND kind = 'REDEEM' AND status = 'POSTED'`, tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []*Entry
	for rows.Next() {
		var e Entry
		if err := rows.Scan(e.fields()...); err != nil {
			return nil, err
		}
		found = append(found, &e)
	}
	switch err := rows.Err(); {
	case err != nil:
		return nil, err
	case len(found) > 1:
		return nil, fail(Conflict, "Multiple redemptions require explicit reconciliation")
	case len(found) == 0:
		return nil, nil
	}
	return found[0], nil
}

// Redeem spends an order's hold. The settled payment must already be recorded on tx. It returns nil when there was
// nothing to redeem; replaying it with the same input returns the posted redemption.
func (s *Service) Redeem(ctx context.Context, tx *tenancy.Tx, orderID string, applied int64, allocation Allocation) (*Entry, error) {
	if err := cents(applied, "Applied amount", false); err != nil {
		return nil, err
	}
	o, err := s.lockOrder(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	held, err := pendingForOrder(ctx, tx, orderID)
	if err != nil {
		return nil, err
	}
	if held == nil {
		prior, err := redemptionForOrder(ctx, tx, orderID)
		if err != nil {
			return nil, err
		}
		if prior != nil && (prior.Amount != applied || !equalAllocation(prior.OperationalAllocation, allocation)) {
			return nil, fail(Conflict, "Settlement replay differs from posted redemption")
		}
		return prior, nil
	}
	a, err := lockAccount(ctx, tx, held.AccountCreditID)
	if err != nil {
		return nil, err
	}
	var paid bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM payment WHERE store_id = $1 AND order_id = $2 AND state = 'Settled')", tx.StoreID(), o.id).Scan(&paid); err != nil {
		return nil, err
	}
	if !paid {
		return nil, fail(Unavailable, "Credit redemption requires settled payment")
	}
	if o.currency != a.Currency || applied > 0 && !same(o.promotionID, a.PromotionID) || applied > held.Amount {
		return nil, fail(Invariant, "Settled credit does not match hold")
	}
	if applied == 0 {
		return nil, s.returnHold(ctx, tx, held, "No credit applied at settlement")
	}
	lines, err := billedLines(ctx, tx, o.id)
	if err != nil {
		return nil, err
	}
	if err := validateAllocation(allocation, lines, applied); err != nil {
		return nil, err
	}
	if a.Balance < applied {
		return nil, fail(Invariant, "Credit balance invariant broken")
	}
	updated, err := s.setBalance(ctx, tx, a, a.Balance-applied)
	if err != nil {
		return nil, err
	}
	if err := s.setStatus(ctx, tx, held.ID, StatusPosted); err != nil {
		return nil, err
	}
	raw, err := jsonx.Marshal(allocation)
	if err != nil {
		return nil, err
	}
	text, reason := string(raw), "Payment settled"
	entry, err := insertEntry(ctx, tx, Entry{AccountCreditID: a.ID, OrderID: &o.id, OrderCode: &o.code, Kind: KindRedeem, Status: StatusPosted, Amount: applied,
		Delta: -applied, BalanceAfter: &updated.Balance, RelatedTransactionID: &held.ID, IdempotencyKey: "redeem:" + held.ID, Reason: &reason,
		Allocation: &text, OperationalAllocation: raw})
	if err != nil {
		return nil, err
	}
	if applied < held.Amount {
		err = postRelease(ctx, tx, held, held.Amount-applied, "Unused reserved credit")
	}
	return entry, err
}

func billedLines(ctx context.Context, tx *tenancy.Tx, orderID string) ([]billedLine, error) {
	rows, err := tx.Query(ctx, "SELECT id::text, (quantity - edit_removed_qty)::int FROM order_line WHERE store_id = $1 AND order_id = $2", tx.StoreID(), orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []billedLine
	for rows.Next() {
		var l billedLine
		if err := rows.Scan(&l.id, &l.quantity); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func (s *Service) returnHold(ctx context.Context, tx *tenancy.Tx, held *Entry, reason string) error {
	if err := s.setStatus(ctx, tx, held.ID, StatusVoid); err != nil {
		return err
	}
	return postRelease(ctx, tx, held, held.Amount, reason)
}

func postRelease(ctx context.Context, tx *tenancy.Tx, held *Entry, amount int64, reason string) error {
	_, err := insertEntry(ctx, tx, Entry{AccountCreditID: held.AccountCreditID, OrderID: held.OrderID, OrderCode: held.OrderCode, Kind: KindRelease,
		Status: StatusPosted, Amount: amount, IdempotencyKey: "release:" + held.ID, RelatedTransactionID: &held.ID, Reason: &reason})
	return err
}

func (s *Service) release(ctx context.Context, tx *tenancy.Tx, orderID, reason string, allowed func(*order, *Account) (bool, error)) (bool, error) {
	o, err := s.lockOrder(ctx, tx, orderID)
	if err != nil {
		return false, err
	}
	if ok, err := allowed(o, nil); err != nil || !ok {
		return false, err
	}
	held, err := pendingForOrder(ctx, tx, orderID)
	if err != nil || held == nil {
		return false, err
	}
	a, err := lockAccount(ctx, tx, held.AccountCreditID)
	if err != nil {
		return false, err
	}
	if ok, err := allowed(o, a); err != nil || !ok {
		return false, err
	}
	return true, s.returnHold(ctx, tx, held, reason)
}

// ReleaseCancelled returns the hold of a Cancelled order. It reports whether there was one.
func (s *Service) ReleaseCancelled(ctx context.Context, tx *tenancy.Tx, orderID string) (bool, error) {
	return s.release(ctx, tx, orderID, "Order cancelled", func(o *order, _ *Account) (bool, error) {
		if o.state != "Cancelled" {
			return false, fail(Unavailable, "Credit cancellation requires cancelled order")
		}
		return true, nil
	})
}

// ReleaseCancelledOrder is ReleaseCancelled in the form reservation.New takes.
func (s *Service) ReleaseCancelledOrder(ctx context.Context, tx *tenancy.Tx, orderID string) error {
	_, err := s.ReleaseCancelled(ctx, tx, orderID)
	return err
}

// ReleaseRemovedCoupon returns the hold when the shopper removed code from the order. Another code releases nothing.
func (s *Service) ReleaseRemovedCoupon(ctx context.Context, tx *tenancy.Tx, orderID, code string) (bool, error) {
	return s.release(ctx, tx, orderID, "Coupon removed", func(_ *order, a *Account) (bool, error) {
		if a == nil {
			return true, nil
		}
		p, err := promotionOf(ctx, tx, a)
		if err != nil {
			return false, err
		}
		return p.Code != nil && jsnum.Lower(*p.Code) == jsnum.Lower(jsnum.Trim(code)), nil
	})
}

// Reconciliation reports credit that could not be posted beside money a provider has already moved. Every field is safe
// to log and to store.
type Reconciliation struct {
	OK        bool   `json:"ok"` // always false
	Event     string `json:"event"`
	Operation string `json:"operation"`
	StoreID   string `json:"storeId"`
	OrderID   string `json:"orderId"`
	ErrorCode string `json:"errorCode"`
}

// RedeemAfterSettlement is Redeem beside a payment that is already recorded: the posting may fail, the payment may not.
// A failure is undone on its own, leaves the hold pending so that the credit cannot be spent twice, and is reported.
func (s *Service) RedeemAfterSettlement(ctx context.Context, tx *tenancy.Tx, orderID string, applied int64, allocation Allocation) (*Entry, *Reconciliation) {
	var entry *Entry
	err := locks.Savepoint(ctx, tx, func(ctx context.Context, sp *tenancy.Tx) (err error) {
		entry, err = s.Redeem(ctx, sp, orderID, applied, allocation)
		return err
	})
	if err == nil {
		return entry, nil
	}
	r := &Reconciliation{Event: "account_credit.reconciliation_required", Operation: "redeem", StoreID: tx.StoreID(), OrderID: orderID, ErrorCode: "posting_failed"}
	var known *Error
	if errors.As(err, &known) {
		r.ErrorCode = string(known.Code)
	}
	s.log.Error("Account credit requires reconciliation", "event", r.Event, "operation", r.Operation, "storeId", r.StoreID, "orderId", r.OrderID, "errorCode", r.ErrorCode)
	return nil, r
}
