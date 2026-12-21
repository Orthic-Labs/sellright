package promotions

import (
	"context"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// MatchFacts is what coupon conditions may ask about a product.
type MatchFacts struct {
	Tags          []string
	CollectionIDs []string
}

// LoadMatchFacts reads the tags and collections of products. An unknown product is absent.
func LoadMatchFacts(ctx context.Context, tx *tenancy.Tx, productIDs []string) (map[string]MatchFacts, error) {
	out := map[string]MatchFacts{}
	if len(productIDs) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT p.id::text, p.tags, (SELECT coalesce(array_agg(cp.collection_id::text), '{}') FROM collection_product cp WHERE cp.product_id = p.id)
		FROM product p WHERE p.id = ANY($1::text[]::uuid[])`, productIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var f MatchFacts
		if err := rows.Scan(&id, &f.Tags, &f.CollectionIDs); err != nil {
			return nil, err
		}
		out[id] = f
	}
	return out, rows.Err()
}

// Line is a cart or order line. A line without a product meets no product condition.
type Line struct {
	Quantity  int64
	ProductID *string
}

// CouponItems is the items part of a coupon context. It is never nil: a nil list means "not supplied" to the conditions.
func CouponItems(lines []Line, facts map[string]MatchFacts) []money.CouponItem {
	out := []money.CouponItem{}
	for _, l := range lines {
		if l.ProductID == nil {
			continue
		}
		f := facts[*l.ProductID]
		item := money.CouponItem{Quantity: l.Quantity, ProductID: *l.ProductID, Tags: f.Tags, CollectionIDs: f.CollectionIDs}
		if item.Tags == nil {
			item.Tags = []string{}
		}
		if item.CollectionIDs == nil {
			item.CollectionIDs = []string{}
		}
		out = append(out, item)
	}
	return out
}
