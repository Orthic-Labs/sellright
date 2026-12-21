package events

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// ProductChange is what the catalogue publisher needs once a product edit has committed.
type ProductChange struct {
	StoreSlug, StoreName string
	StoreConfig          json.RawMessage
	ProductID, Slug      string
	// CollectionSlugs are the published collection pages that can show the product, sorted. Every rule-based collection
	// is included: the edit may have moved the product in or out, and its old membership cannot be read after commit.
	CollectionSlugs []string
}

// ProductChanged enqueues catalog.product_changed in the edit's own transaction, soft deletes included, and hands the
// change to publish after commit. publish never runs for an edit that rolled back. An unknown product does nothing.
func ProductChanged(ctx context.Context, tx *tenancy.Tx, productID string, publish func(ProductChange)) error {
	var c ProductChange
	err := tx.QueryRow(ctx, `SELECT p.id::text, p.slug, s.slug, s.name, s.config FROM product p JOIN store s ON s.id = p.store_id
		WHERE p.id = $1 AND p.store_id = $2 LIMIT 1`, productID, tx.StoreID()).Scan(&c.ProductID, &c.Slug, &c.StoreSlug, &c.StoreName, &c.StoreConfig)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := Emit(ctx, tx, "catalog.product_changed", struct {
		StoreID   string `json:"storeId"`
		ProductID string `json:"productId"`
		Slug      string `json:"slug"`
	}{tx.StoreID(), c.ProductID, c.Slug}); err != nil {
		return err
	}
	if c.CollectionSlugs, err = collectionSlugs(ctx, tx, []string{c.ProductID}); err != nil {
		return err
	}
	tx.AfterCommit(func() { publish(c) })
	return nil
}

// VariantProductChanged is ProductChanged for the product a variant belongs to.
func VariantProductChanged(ctx context.Context, tx *tenancy.Tx, variantID string, publish func(ProductChange)) error {
	var productID string
	err := tx.QueryRow(ctx, "SELECT product_id::text FROM product_variant WHERE id = $1 AND store_id = $2 LIMIT 1", variantID, tx.StoreID()).Scan(&productID)
	if tenancy.NoRows(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return ProductChanged(ctx, tx, productID, publish)
}

func collectionSlugs(ctx context.Context, tx *tenancy.Tx, productIDs []string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT c.slug FROM collection_product cp JOIN collection c ON c.id = cp.collection_id
		 WHERE cp.store_id = $1 AND cp.product_id = ANY($2::text[]::uuid[]) AND c.store_id = $1 AND c.published = true
		UNION
		SELECT slug FROM collection WHERE store_id = $1 AND rules IS NOT NULL AND published = true`, tx.StoreID(), productIDs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	slices.Sort(out)
	return out, rows.Err()
}
