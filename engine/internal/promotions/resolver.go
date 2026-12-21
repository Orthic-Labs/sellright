// Package promotions turns a store's promotion rows into the facts the pure pricing stack works on: which promotions a
// cart or order may use, how much credit each can pay, and why a code was refused.
//
// Resolving changes nothing. It neither counts a use nor holds credit; checkout does both, in the transaction in which
// it resolved with ModePayment.
package promotions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

type Mode int

const (
	// ModeQuote takes no lock, for the public checkout quote too.
	ModeQuote Mode = iota
	// ModePayment locks the candidate promotion rows in id order until the transaction ends, so that a usage limit read
	// here still holds when the caller counts the use.
	ModePayment
)

// Input is the priced merchandise and who is buying. Stack.Promotions is ignored: it is what Resolve fills in.
type Input struct {
	Stack      money.StackInput
	OrderID    string // empty for a cart
	CustomerID string // empty for a guest
	// CustomerEmail identifies a guest for the per-customer limit.
	CustomerEmail string
	Now           time.Time // zero: the current time
	// SelectedCreditOnly quotes a payment: only the first credit code may pay, because an order can hold only one.
	SelectedCreditOnly bool
	Mode               Mode
}

type row struct {
	id                      string
	code                    *string
	kind, scope             string
	value                   int64
	conditions              json.RawMessage
	startsAt, endsAt        *time.Time
	usageLimit, perCustomer *int64
	usedCount, priority     int64
	enabled, freeShipping   bool
	stackOrder              *int64
}

func (r *row) hasCode(code string) bool { return r.code != nil && lower(*r.code) == lower(code) }

func lower(s string) string { return jsnum.Lower(s) }

func ascii(s string) bool {
	for i := range len(s) {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func count(v int64, label string) error {
	if v < 0 || v > math.MaxInt32 {
		return fmt.Errorf("Invalid %s", label)
	}
	return nil
}

func exists(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (found bool, err error) {
	err = tx.QueryRow(ctx, "SELECT EXISTS ("+sql+")", args...).Scan(&found)
	return found, err
}

// candidates reads the automatic promotions and those whose code may match. The filter keeps more than the exact match
// made afterwards: ASCII codes fold the same way in SQL and here, a stored code that is not ASCII is always read, and a
// requested code that is not ASCII turns the filter off. The collation can therefore never hide a match.
func candidates(ctx context.Context, tx *tenancy.Tx, codes []string, lock bool) ([]row, error) {
	sql, args := `SELECT id::text, code, type::text, discount_scope, value, conditions, starts_at, ends_at, usage_limit, per_customer_usage_limit,
		used_count, priority, enabled, free_shipping, stack_order FROM promotion WHERE store_id = $1`, []any{tx.StoreID()}
	if !slices.ContainsFunc(codes, func(c string) bool { return !ascii(c) }) {
		wanted := []string{}
		for _, c := range codes {
			wanted = append(wanted, lower(c), lower(jsnum.Trim(c)))
		}
		sql += " AND (code IS NULL OR lower(code) = ANY($2::text[]) OR code ~ '[^\x01-\x7F]')"
		args = append(args, wanted)
	}
	sql += " ORDER BY id"
	if lock {
		sql += " FOR UPDATE"
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.code, &r.kind, &r.scope, &r.value, &r.conditions, &r.startsAt, &r.endsAt, &r.usageLimit, &r.perCustomer,
			&r.usedCount, &r.priority, &r.enabled, &r.freeShipping, &r.stackOrder); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type account struct{ id, currency string }

func accounts(ctx context.Context, tx *tenancy.Tx, promotionIDs []string) (map[string]account, error) {
	out := map[string]account{}
	if len(promotionIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, "SELECT promotion_id::text, id::text, currency FROM account_credit WHERE store_id = $1 AND promotion_id = ANY($2::text[]::uuid[])", tx.StoreID(), promotionIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var a account
		if err := rows.Scan(&id, &a.id, &a.currency); err != nil {
			return nil, err
		}
		out[id] = a
	}
	return out, rows.Err()
}

// uses counts promotion_usage rows by promotion.
func uses(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (map[string]int64, error) {
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var id string
		var n int64
		if err := rows.Scan(&id, &n); err != nil {
			return nil, err
		}
		out[id] = n
	}
	return out, rows.Err()
}

func idsOf(rows []row, keep func(*row) bool) []string {
	out := []string{}
	for i := range rows {
		if keep(&rows[i]) {
			out = append(out, rows[i].id)
		}
	}
	return out
}

func optional(id string) *string {
	if id == "" {
		return nil
	}
	return &id
}

// verify refuses input that mixes stores or currencies.
func verify(ctx context.Context, tx *tenancy.Tx, in *Input) error {
	var currency string
	err := tx.QueryRow(ctx, "SELECT currency FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&currency)
	if err != nil && !tenancy.NoRows(err) {
		return err
	}
	if err != nil || currency != in.Stack.Currency {
		return errors.New("Pricing currency does not match store")
	}
	if in.OrderID != "" {
		if ok, err := exists(ctx, tx, `SELECT 1 FROM "order" WHERE store_id = $1 AND id = $2 AND currency = $3`, tx.StoreID(), in.OrderID, in.Stack.Currency); err != nil {
			return err
		} else if !ok {
			return errors.New("Pricing order does not match store or currency")
		}
	}
	if in.CustomerID != "" {
		if ok, err := exists(ctx, tx, "SELECT 1 FROM customer WHERE store_id = $1 AND id = $2", tx.StoreID(), in.CustomerID); err != nil {
			return err
		} else if !ok {
			return errors.New("Pricing customer does not match store")
		}
	}
	return nil
}

// Resolve prices in.Stack with the promotions that apply. A *money.StackError is an outcome the shopper can act on.
func Resolve(ctx context.Context, tx *tenancy.Tx, in Input) (*money.StackTotals, error) {
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	codes, err := money.CanonicalCouponCodes(in.Stack.CouponCodes)
	if err != nil {
		return nil, err
	}
	if err := verify(ctx, tx, &in); err != nil {
		return nil, err
	}
	paying := in.Mode == ModePayment || in.SelectedCreditOnly
	all, err := candidates(ctx, tx, codes, in.Mode == ModePayment)
	if err != nil {
		return nil, err
	}
	isCredit := func(r *row) bool { return r.kind == "account_credit" }
	creditOf, err := accounts(ctx, tx, idsOf(all, isCredit))
	if err != nil {
		return nil, err
	}
	if codes, err = trimCreditCodes(codes, all); err != nil {
		return nil, err
	}

	refused := map[string]money.CouponStatus{} // by lower-case code
	byCode := map[string][]*row{}
	for _, code := range codes {
		var matches []*row
		for i := range all {
			if all[i].hasCode(code) {
				matches = append(matches, &all[i])
			}
		}
		byCode[lower(code)] = matches
		if len(matches) != 1 {
			reason := "Coupon unavailable"
			if len(matches) > 1 {
				reason = "Ambiguous coupon code"
			}
			refused[lower(code)] = money.CouponStatus{Code: code, Reason: reason}
		}
	}
	var usable []row
	for _, r := range all {
		if r.code == nil || len(byCode[lower(*r.code)]) == 1 {
			usable = append(usable, r)
		}
	}
	var firstCredit *row
	for _, code := range codes {
		if m := byCode[lower(code)]; firstCredit == nil && len(m) > 0 && isCredit(m[0]) && m[0].enabled {
			if _, ok := creditOf[m[0].id]; ok {
				firstCredit = m[0]
			}
		}
	}
	creditHeld := false
	if paying && in.OrderID != "" {
		var held string
		err := tx.QueryRow(ctx, `SELECT account_credit_id::text FROM account_credit_transaction
			WHERE store_id = $1 AND order_id = $2 AND kind = 'RESERVE' AND status = 'PENDING' LIMIT 1`, tx.StoreID(), in.OrderID).Scan(&held)
		if err != nil && !tenancy.NoRows(err) {
			return nil, err
		}
		if err == nil && (firstCredit == nil || creditOf[firstCredit.id].id != held) {
			return nil, &money.StackError{Code: "CREDIT_AMOUNT_CHANGED", Message: "Credit no longer matches this checkout"}
		}
		creditHeld = err == nil
	}

	usage, err := readUsage(ctx, tx, &in, usable)
	if err != nil {
		return nil, err
	}
	resolved := []money.ResolvedPromotion{} // stored with orders, so never null
	stackOrder := map[string]*int64{}
	for i := range usable {
		p := &usable[i]
		reason, err := usage.refusal(p, now)
		if err != nil {
			return nil, err
		}
		var budget *money.CreditBudget
		if isCredit(p) {
			a, ok := creditOf[p.id]
			if !ok || a.currency != in.Stack.Currency || p.code == nil || *p.code == "" {
				reason = "Credit unavailable"
			} else {
				var cents int64
				if reason == "" && (!paying || firstCredit != nil && p.id == firstCredit.id) {
					if in.Stack.Phase == "AddingItems" || paying {
						cents, err = credit.PreviewAvailable(ctx, tx, *p.code, in.Stack.Currency, in.OrderID, now)
					} else {
						cents, err = credit.CurrentDiscount(ctx, tx, p.id, in.Stack.Currency, in.OrderID, in.Stack.Phase, now)
					}
					if err != nil {
						return nil, err
					}
				}
				budget = &money.CreditBudget{AccountID: a.id, AvailableCents: cents}
				if cents == 0 && reason == "" {
					reason = "Credit unavailable"
				}
			}
		}
		if reason != "" {
			if p.code == nil {
				continue
			}
			st := money.CouponStatus{Code: *p.code, PromotionID: &p.id, Kind: p.kind, AppliedAmount: new(int64), Reason: reason}
			for _, c := range codes {
				if p.hasCode(c) {
					st.Code = c
					break
				}
			}
			if budget != nil {
				st.AvailableAmount, st.RemainingAmount = &budget.AvailableCents, &budget.AvailableCents
			}
			refused[lower(*p.code)] = st
			continue
		}
		scope, sequence := p.scope, int64(i)
		if isCredit(p) {
			scope = "order"
		}
		if p.stackOrder != nil {
			sequence = *p.stackOrder
		}
		stackOrder[p.id] = p.stackOrder
		resolved = append(resolved, money.ResolvedPromotion{ID: p.id, Code: p.code, Kind: p.kind, Scope: scope, Value: float64(p.value), Priority: p.priority,
			Sequence: sequence, FreeShipping: p.freeShipping, Conditions: p.conditions, Credit: budget})
	}
	if err := checkTies(resolved, stackOrder); err != nil {
		return nil, err
	}
	stack := in.Stack
	stack.CouponCodes, stack.Promotions = codes, resolved
	result, err := money.CalculatePromotionStack(stack)
	if err != nil {
		return nil, err
	}
	for i, st := range result.Coupons {
		if r, ok := refused[lower(st.Code)]; ok {
			result.Coupons[i] = r
		}
	}
	// #494: a credit with nothing to pay for is simply unused, unless this order already holds money from it.
	if paying && firstCredit != nil && result.SelectedCredit == nil && (creditHeld || !unusedCredit(result.Coupons, firstCredit.id)) {
		return nil, &money.StackError{Code: "CREDIT_AMOUNT_CHANGED", Message: "Credit amount changed; remove & reapply coupon"}
	}
	return result, nil
}

func unusedCredit(coupons []money.CouponStatus, promotionID string) bool {
	for _, c := range coupons {
		if c.PromotionID != nil && *c.PromotionID == promotionID && c.Reason == money.CreditHasNoBasis {
			return true
		}
	}
	return false
}

// trimCreditCodes strips the spaces around a pasted credit code, but only when it then names exactly one credit and is
// not itself the code of an ordinary promotion, whose spelling is kept exactly.
func trimCreditCodes(codes []string, all []row) ([]string, error) {
	out := make([]string, len(codes))
	for i, code := range codes {
		trimmed := jsnum.Trim(code)
		ordinary, credits := false, 0
		for j := range all {
			if r := &all[j]; r.kind != "account_credit" {
				ordinary = ordinary || r.hasCode(code)
			} else if r.hasCode(trimmed) {
				credits++
			}
		}
		out[i] = code
		if !ordinary && credits == 1 {
			out[i] = trimmed
		}
	}
	return money.CanonicalCouponCodes(out)
}

// usageFacts holds what has been used, by promotion id.
type usageFacts struct {
	own        map[string]int64 // by this order
	released   map[string]int64 // by orders that were cancelled since
	byCustomer map[string]int64
	identified bool // the shopper is known, so byCustomer means something
}

// readUsage takes at most three queries, however many promotions there are.
func readUsage(ctx context.Context, tx *tenancy.Tx, in *Input, usable []row) (*usageFacts, error) {
	u := &usageFacts{}
	order := optional(in.OrderID)
	var err error
	if order != nil && len(usable) > 0 {
		if u.own, err = uses(ctx, tx, `SELECT promotion_id::text, count(*) FROM promotion_usage WHERE store_id = $1 AND promotion_id = ANY($2::text[]::uuid[]) AND order_id = $3
			GROUP BY promotion_id`, tx.StoreID(), idsOf(usable, func(*row) bool { return true }), *order); err != nil {
			return nil, err
		}
	}
	if limited := idsOf(usable, func(r *row) bool { return r.usageLimit != nil && r.usedCount > 0 }); len(limited) > 0 {
		if u.released, err = uses(ctx, tx, `SELECT u.promotion_id::text, count(*) FROM promotion_usage u JOIN "order" o ON o.id = u.order_id
			WHERE u.store_id = $1 AND u.promotion_id = ANY($2::text[]::uuid[]) AND o.state = 'Cancelled' AND ($3::uuid IS NULL OR u.order_id <> $3::uuid)
			GROUP BY u.promotion_id`, tx.StoreID(), limited, order); err != nil {
			return nil, err
		}
	}
	// A registered customer is counted by id. A guest is counted by address, on the order's contact or a linked account.
	who, value := "u.customer_id = $4::uuid", in.CustomerID
	if value == "" {
		who, value = "(lower(c.email) = $4 OR lower(o.metadata->'contact'->>'email') = $4)", lower(jsnum.Trim(in.CustomerEmail))
	}
	u.identified = value != ""
	if limited := idsOf(usable, func(r *row) bool { return r.perCustomer != nil && *r.perCustomer != 0 }); u.identified && len(limited) > 0 {
		if u.byCustomer, err = uses(ctx, tx, `SELECT u.promotion_id::text, count(*) FROM promotion_usage u JOIN "order" o ON o.id = u.order_id
			LEFT JOIN customer c ON c.id = u.customer_id
			WHERE u.store_id = $1 AND u.promotion_id = ANY($2::text[]::uuid[]) AND `+who+` AND o.state <> 'Cancelled' AND ($3::uuid IS NULL OR u.order_id <> $3::uuid)
			GROUP BY u.promotion_id`, tx.StoreID(), limited, order, value); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// refusal returns why the promotion cannot be used, or "". A limit of 0 blocks; it does not mean unlimited. Uses by
// cancelled orders are subtracted here, so cancelling an order frees its use without writing the counter.
func (u *usageFacts) refusal(p *row, now time.Time) (reason string, err error) {
	switch {
	case !p.enabled:
		reason = "Coupon disabled"
	case p.startsAt != nil && p.startsAt.UnixMilli() > now.UnixMilli():
		reason = "Coupon not started"
	case p.endsAt != nil && p.endsAt.UnixMilli() < now.UnixMilli():
		reason = "Coupon expired"
	}
	if err := count(p.usedCount, "promotion usage"); err != nil {
		return "", err
	}
	if p.usageLimit != nil {
		if err := count(*p.usageLimit, "promotion usage limit"); err != nil {
			return "", err
		}
		used := p.usedCount
		if used > 0 {
			used -= u.released[p.id]
		}
		if u.own[p.id] > 0 {
			used--
		}
		if *p.usageLimit <= max(0, used) {
			reason = "Coupon usage limit reached"
		}
	}
	if p.perCustomer != nil {
		if err := count(*p.perCustomer, "customer usage limit"); err != nil {
			return "", err
		}
		if *p.perCustomer == 0 || u.identified && *p.perCustomer <= u.byCustomer[p.id] {
			reason = "Customer coupon usage limit reached"
		}
	}
	return reason, nil
}

// checkTies refuses two order-wide promotions of one priority unless both carry a distinct stack order. The order
// changes the price, and the row id is no evidence of what the merchant meant.
func checkTies(resolved []money.ResolvedPromotion, stackOrder map[string]*int64) error {
	seen := map[[2]int64]bool{}
	peers, unranked := map[int64]int{}, map[int64]bool{}
	tied := errors.New("Promotion stack order is unresolved for tied order actions")
	for _, p := range resolved {
		if p.Scope != "order" {
			continue
		}
		key := [2]int64{p.Priority, p.Sequence}
		if seen[key] {
			return tied
		}
		seen[key] = true
		peers[p.Priority]++
		unranked[p.Priority] = unranked[p.Priority] || stackOrder[p.ID] == nil
		if peers[p.Priority] > 1 && unranked[p.Priority] {
			return tied
		}
	}
	return nil
}
