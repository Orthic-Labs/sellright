package cart

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	// MaxLines is the most distinct SKUs a cart may hold.
	MaxLines = 200
	// MaxLineQuantity is the most units one line may ask for, on every route.
	MaxLineQuantity = 9999
)

// tooMuch refuses more than a cart can hold or price. It is the shopper's input error, on every route that prices a cart.
func tooMuch(message string) error {
	return httpx.NewError(http.StatusBadRequest, "VALIDATION_ERROR", message)
}

type Item struct {
	SKU      string
	Quantity int64
}

// Row is a cart row. Token is the only credential of a guest's cart: never log it.
type Row struct {
	ID, Token, Status                   string
	CustomerID, ConvertedOrderID, Email *string
	ExpiresAt                           *time.Time
	Revision                            int64
	CouponCodes                         []string
}

const rowColumns = "id::text, token, status::text, customer_id::text, converted_order_id::text, email, expires_at, revision, coupon_codes"

func (r *Row) fields() []any {
	return []any{&r.ID, &r.Token, &r.Status, &r.CustomerID, &r.ConvertedOrderID, &r.Email, &r.ExpiresAt, &r.Revision, &r.CouponCodes}
}

// readRow returns nil when no row matches.
func readRow(ctx context.Context, tx *tenancy.Tx, sql string, args ...any) (*Row, error) {
	var r Row
	err := tx.QueryRow(ctx, sql, args...).Scan(r.fields()...)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ByToken reads a cart. lock takes its row for the rest of the transaction, which serialises changes against each other
// and against checkout.
func ByToken(ctx context.Context, tx *tenancy.Tx, token string, lock bool) (*Row, error) {
	sql := "SELECT " + rowColumns + " FROM cart WHERE token = $1 LIMIT 1"
	if lock {
		sql += " FOR UPDATE"
	}
	return readRow(ctx, tx, sql, token)
}

// ConflictCode is a closed set.
type ConflictCode string

const (
	Converted        ConflictCode = "converted"         // the cart became an order
	Merged           ConflictCode = "merged"            // its lines moved to another cart
	Stale            ConflictCode = "stale"             // expectedRevision is not the current one
	RevisionRequired ConflictCode = "revision_required" // the change needs an expectedRevision
)

func lineTooLong() error {
	return tooMuch(fmt.Sprintf("a cart line holds at most %d units", MaxLineQuantity))
}

// TooLargeError refuses a cart with more than MaxLines SKUs. It is never priced in part.
type TooLargeError struct {
	Status   string
	Revision int64
	Reason   ConflictCode // set when the cart was read to answer a conflict
}

func (*TooLargeError) Error() string { return fmt.Sprintf("Cart exceeds %d distinct SKUs", MaxLines) }

func tooLarge(r *Row) error { return &TooLargeError{Status: r.Status, Revision: r.Revision} }

// Items returns the lines of a cart in the order they were added.
func Items(ctx context.Context, tx *tenancy.Tx, r *Row) ([]Item, error) { return items(ctx, tx, r, "") }

func items(ctx context.Context, tx *tenancy.Tx, r *Row, reason ConflictCode) ([]Item, error) {
	rows, err := tx.Query(ctx, "SELECT sku, quantity FROM cart_line WHERE cart_id = $1 ORDER BY created_at, id LIMIT $2", r.ID, MaxLines+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Item{}
	for rows.Next() {
		var i Item
		if err := rows.Scan(&i.SKU, &i.Quantity); err != nil {
			return nil, err
		}
		out = append(out, i)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > MaxLines {
		return nil, &TooLargeError{Status: r.Status, Revision: r.Revision, Reason: reason}
	}
	return out, nil
}

type writeMode int

const (
	// setLines writes absolute quantities; 0 deletes the line. The caller has proved its base revision.
	setLines writeMode = iota
	// addLines adds to what is there, so that two clients without a base revision cannot lose each other's lines.
	addLines
	// mergeLines adds quantities only; an existing line keeps the variant it was linked to.
	mergeLines
)

// normalize folds repeated SKUs: the last one wins for setLines, they add up for addLines.
func normalize(lines []Item, mode writeMode) []Item {
	at := map[string]int{}
	out := []Item{}
	for _, l := range lines {
		if mode == addLines && l.Quantity <= 0 {
			continue
		}
		i, seen := at[l.SKU]
		switch {
		case !seen:
			at[l.SKU] = len(out)
			out = append(out, l)
		case mode == addLines:
			out[i].Quantity += l.Quantity
		default:
			out[i].Quantity = l.Quantity
		}
	}
	return out
}

func writeLines(ctx context.Context, tx *tenancy.Tx, cartID string, lines []Item, mode writeMode) error {
	var removed, skus []string
	var quantities []int64
	for _, l := range lines {
		if l.Quantity <= 0 {
			removed = append(removed, l.SKU)
		} else {
			skus, quantities = append(skus, l.SKU), append(quantities, l.Quantity)
		}
	}
	if len(removed) > 0 && mode == setLines {
		if _, err := tx.Exec(ctx, "DELETE FROM cart_line WHERE cart_id = $1 AND sku = ANY($2::text[])", cartID, removed); err != nil {
			return err
		}
	}
	if len(skus) == 0 {
		return nil
	}
	quantity, variant := "cart_line.quantity + excluded.quantity", ", variant_id = excluded.variant_id"
	switch mode {
	case setLines:
		quantity = "excluded.quantity"
	case addLines:
	case mergeLines:
		// What a merge moves was asked for before, so it is never refused. The line stops at the bound.
		quantity, variant = fmt.Sprintf("least(cart_line.quantity::bigint + excluded.quantity, %d)::int", MaxLineQuantity), ""
	}
	// Lines are read by created_at, then id. One microsecond apart keeps the order they were asked for.
	_, err := tx.Exec(ctx, `INSERT INTO cart_line (store_id, cart_id, sku, quantity, variant_id, created_at)
		SELECT $1::uuid, $2::uuid, l.sku, l.quantity, (SELECT v.id FROM product_variant v WHERE v.sku = l.sku AND v.deleted_at IS NULL LIMIT 1),
		       now() + (l.n - 1) * interval '1 microsecond'
		  FROM unnest($3::text[], $4::int[]) WITH ORDINALITY AS l(sku, quantity, n) ORDER BY l.n
		ON CONFLICT (cart_id, sku) DO UPDATE SET quantity = `+quantity+variant, tx.StoreID(), cartID, skus, quantities)
	return err
}

// applyLines writes lines, extends the cart's life, bumps its revision and makes an abandoned cart active again. The
// caller holds the row lock and has checked the cart may change. nil means the cart is converted or merged after all.
func (s *Service) applyLines(ctx context.Context, tx *tenancy.Tx, st *Store, r *Row, lines []Item, mode writeMode) (*Row, error) {
	lines = normalize(lines, mode)
	removed, kept := []string{}, map[string]bool{}
	for _, l := range lines {
		if l.Quantity <= 0 {
			removed = append(removed, l.SKU)
		} else {
			kept[l.SKU] = true
		}
	}
	// The lines being removed are left out in SQL, so that an oversized imported cart can still be made smaller.
	rows, err := tx.Query(ctx, "SELECT sku, quantity FROM cart_line WHERE cart_id = $1 AND NOT (sku = ANY($2::text[])) LIMIT $3", r.ID, removed, MaxLines+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	remaining, held := 0, map[string]int64{}
	for rows.Next() {
		var sku string
		var quantity int64
		if err := rows.Scan(&sku, &quantity); err != nil {
			return nil, err
		}
		remaining++
		kept[sku], held[sku] = true, quantity
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if remaining > MaxLines || len(kept) > MaxLines {
		return nil, tooLarge(r)
	}
	if mode == addLines && slices.ContainsFunc(lines, func(l Item) bool { return held[l.SKU]+l.Quantity > MaxLineQuantity }) {
		return nil, lineTooLong()
	}
	if err := writeLines(ctx, tx, r.ID, lines, mode); err != nil {
		return nil, err
	}
	now := s.nowMS()
	expires, err := s.expiry(st, now)
	if err != nil {
		return nil, err
	}
	return readRow(ctx, tx, `UPDATE cart SET updated_at = $2, expires_at = $3, status = 'active', revision = revision + 1
		WHERE id = $1 AND status IN ('active', 'abandoned') RETURNING `+rowColumns, r.ID, now, expires)
}

func setCoupons(ctx context.Context, tx *tenancy.Tx, cartID string, codes []string) (*Row, error) {
	r, err := readRow(ctx, tx, "UPDATE cart SET coupon_codes = $2::text[] WHERE id = $1 RETURNING "+rowColumns, cartID, codes)
	if err == nil && r == nil {
		err = fmt.Errorf("cart coupon update failed")
	}
	return r, err
}

// blocker says why a cart may not change, or "". Every change except a pure append must name the revision it was based
// on. A finished cart is reported before a stale revision, so that an old client learns the real reason.
func blocker(r *Row, expected *int64, revisionRequired bool) ConflictCode {
	switch {
	case r.Status == string(Converted):
		return Converted
	case r.Status == string(Merged):
		return Merged
	case expected == nil && revisionRequired:
		return RevisionRequired
	case expected != nil && r.Revision != *expected:
		return Stale
	}
	return ""
}

func live(r *Row) bool { return slices.Contains([]string{"active", "abandoned"}, r.Status) }
