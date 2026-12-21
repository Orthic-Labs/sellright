// Package loyalty is the points ledger and the only writer of loyalty_ledger.
//
//   - The ledger is append-only. A balance is the sum of a customer's rows, never a stored counter.
//   - Every posting that depends on a balance runs under a per-customer advisory lock held to the end of the
//     transaction, so two concurrent checkouts of one customer cannot spend the same points.
//   - System postings carry a deterministic source_ref, unique per store, so replaying a settlement, refund or
//     cancellation posts nothing.
//   - A reversal never makes a balance negative: what cannot be taken back is recorded as shortfall on its row.
//
// Order rows are locked before the customer's advisory lock, everywhere.
package loyalty

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Points is a customer's balance.
type Points struct {
	Balance       int64 `json:"balance"`       // the sum of every row
	PendingExpiry int64 `json:"pendingExpiry"` // expired, not yet written off by an expire row
	Available     int64 `json:"available"`     // what can be spent now
}

func mailbox(ctx context.Context, tx *tenancy.Tx, customerID string) (*auth.Customer, error) {
	c := auth.Customer{}
	err := tx.QueryRow(ctx, "SELECT id::text, email, email_verified FROM customer WHERE id = $1 LIMIT 1", customerID).Scan(&c.ID, &c.Email, &c.EmailVerified)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// owned selects the rows that count for a customer: those without an order, and those of orders the customer provably
// owns. An order that was only matched by e-mail counts once that address is verified. $1 is the customer.
func owned(c *auth.Customer, param int) (from string, args []any) {
	proof, args := auth.OrderProvenanceSQL("o", param, c)
	return ` FROM loyalty_ledger l LEFT JOIN "order" o ON o.id = l.order_id
		WHERE l.customer_id = $1 AND (l.order_id IS NULL OR (o.customer_id = $1 AND ` + proof + `))`, args
}

// Balance reads a customer's points as of now.
func Balance(ctx context.Context, tx *tenancy.Tx, customerID string, now time.Time) (Points, error) {
	c, err := mailbox(ctx, tx, customerID)
	if err != nil || c == nil {
		return Points{}, err
	}
	now = now.Truncate(time.Millisecond)
	// The order in which lots are consumed matters only once a lot has expired. Until then the sum is the whole answer,
	// and no ledger row has to be read.
	from, args := owned(c, 3)
	var sum float64
	var expired int64
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(l.points), 0)::float8,
		(count(*) FILTER (WHERE l.points > 0 AND l.expires_at IS NOT NULL AND l.expires_at <= $2))::int`+from,
		append([]any{customerID, now}, args...)...).Scan(&sum, &expired); err != nil {
		return Points{}, err
	}
	if expired == 0 {
		return Points{Balance: int64(sum), Available: max(0, int64(sum))}, nil
	}
	entries, err := postingOrder(ctx, tx, c)
	if err != nil {
		return Points{}, err
	}
	p := Points{}
	for _, e := range entries {
		p.Balance += e.Points
	}
	p.PendingExpiry = min(max(0, p.Balance), money.UnpostedExpiredPoints(entries, now))
	p.Available = max(0, p.Balance-p.PendingExpiry)
	return p, nil
}

// postingOrder lists credits before debits on equal times: a debit never precedes the credit it spends.
func postingOrder(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) ([]money.LoyaltyEntry, error) {
	from, args := owned(c, 2)
	rows, err := tx.Query(ctx, "SELECT l.kind, l.points, l.expires_at, l.created_at"+from+" ORDER BY l.created_at, (l.points < 0), l.id", append([]any{c.ID}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []money.LoyaltyEntry
	for rows.Next() {
		var e money.LoyaltyEntry
		if err := rows.Scan(&e.Kind, &e.Points, &e.ExpiresAt, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Snapshot is order.metadata.loyalty: what the checkout agreed with the shopper.
type Snapshot struct {
	RedeemPoints   int64  `json:"redeemPoints"`
	PointsDiscount int64  `json:"pointsDiscount"`
	EarnPoints     int64  `json:"earnPoints"`
	ExpiryDays     *int64 `json:"expiryDays"`
	// The terms at checkout, so that an order edit earns by the order's own rules. Zero on older snapshots.
	EarnRatePerDollar  int64                      `json:"earnRatePerDollar,omitempty"`
	ProductMultipliers *[]money.ProductMultiplier `json:"productMultipliers,omitempty"`
}

type anyObject = map[string]any

// loyaltyOf returns metadata.loyalty. ok is false unless it is an object; a list reads as an empty one.
func loyaltyOf(metadata json.RawMessage) (o anyObject, ok bool) {
	var top struct{ v any }
	if json.Unmarshal(metadata, &top.v) != nil {
		return nil, false
	}
	m, _ := top.v.(anyObject)
	switch l := m["loyalty"].(type) {
	case anyObject:
		return l, true
	case []any:
		return anyObject{}, true
	}
	return nil, false
}

func whole(v any) (int64, bool) {
	f, ok := v.(float64)
	if !ok {
		return 0, false
	}
	return jsnum.SafeInteger(f)
}

// OrderSnapshot reads the snapshot, or nil for an order without one. A field that is not a usable number is 0.
func OrderSnapshot(metadata json.RawMessage) *Snapshot {
	raw, ok := loyaltyOf(metadata)
	if !ok {
		return nil
	}
	count := func(key string) int64 {
		n, ok := whole(raw[key])
		if !ok || n < 0 {
			return 0
		}
		return n
	}
	s := &Snapshot{RedeemPoints: count("redeemPoints"), PointsDiscount: count("pointsDiscount"), EarnPoints: count("earnPoints"), EarnRatePerDollar: count("earnRatePerDollar")}
	if days := count("expiryDays"); days > 0 {
		s.ExpiryDays = &days
	}
	if list, ok := raw["productMultipliers"].([]any); ok {
		kept := []money.ProductMultiplier{}
		for _, v := range list {
			m, _ := v.(anyObject)
			id, isText := m["productId"].(string)
			by := math.NaN()
			switch x := m["multiplier"].(type) {
			case float64:
				by = x
			case string:
				if n, ok := jsnum.Number(x); ok {
					by = n
				}
			}
			if isText && by > 1 {
				kept = append(kept, money.ProductMultiplier{ProductID: id, Multiplier: by})
			}
		}
		s.ProductMultipliers = &kept
	}
	return s
}

// EditedMerchandise is an order's merchandise after an edit.
type EditedMerchandise struct {
	Subtotal, DiscountTotal, TaxRate int64
	TaxInclusive                     bool
	Lines                            []money.EarningLine
}

// EditedEarnTarget is what the edited order should have earned on its own terms. ok is false when the snapshot predates
// the recorded rate: nothing can then be computed exactly.
func EditedEarnTarget(s *Snapshot, m EditedMerchandise) (points int64, ok bool) {
	if s.EarnRatePerDollar == 0 {
		return 0, false
	}
	base := money.EarnableCents(m.Subtotal, m.DiscountTotal, m.TaxRate, m.TaxInclusive)
	var multipliers []money.ProductMultiplier
	if s.ProductMultipliers != nil {
		multipliers = *s.ProductMultipliers
	}
	return money.PointsEarned(base, s.EarnRatePerDollar) + money.MultiplierBonusPoints(m.Lines, m.Subtotal, base, s.EarnRatePerDollar, multipliers), true
}

// PageRow is one row of a customer's history.
type PageRow struct {
	ID        string          `json:"id"`
	Kind      string          `json:"kind"`
	Points    int64           `json:"points"`
	Shortfall int64           `json:"shortfall"`
	Reason    *string         `json:"reason"`
	Actor     *string         `json:"actor"`
	ExpiresAt *time.Time      `json:"expiresAt"`
	CreatedAt time.Time       `json:"createdAt"`
	OrderCode *string         `json:"orderCode"`
	Metadata  json.RawMessage `json:"metadata"`
}

// Page lists the newest rows first. With viewer it holds only what that customer may see; without, every row.
func Page(ctx context.Context, tx *tenancy.Tx, customerID string, limit int, viewer *auth.Customer) ([]PageRow, error) {
	from, args := ` FROM loyalty_ledger l LEFT JOIN "order" o ON o.id = l.order_id WHERE l.customer_id = $1`, []any(nil)
	if viewer != nil {
		from, args = owned(viewer, 3)
	}
	rows, err := tx.Query(ctx, "SELECT l.id::text, l.kind, l.points, l.shortfall, l.reason, l.actor, l.expires_at, l.created_at, o.code, l.metadata"+from+
		" ORDER BY l.created_at DESC, l.id DESC LIMIT $2", append([]any{customerID, limit}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PageRow{}
	for rows.Next() {
		var r PageRow
		if err := rows.Scan(&r.ID, &r.Kind, &r.Points, &r.Shortfall, &r.Reason, &r.Actor, &r.ExpiresAt, &r.CreatedAt, &r.OrderCode, &r.Metadata); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
