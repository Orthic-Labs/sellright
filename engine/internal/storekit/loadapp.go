package storekit

import (
	"context"
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// LoadApp is the store's app as configured, for a private build's own purchase routes; nil is none. AllowSandbox is the
// row's own: the caller applies STOREKIT_ALLOW_SANDBOX.
func LoadApp(ctx context.Context, db *tenancy.DB, storeID, appKey string) (*App, error) {
	var a App
	var products json.RawMessage
	err := db.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, store_id::text, app_key, bundle_id, app_apple_id, allow_sandbox, product_map FROM storekit_app WHERE store_id = $1 AND app_key = $2 LIMIT 1", storeID, appKey).
			Scan(&a.ID, &a.StoreID, &a.AppKey, &a.BundleID, &a.AppleID, &a.AllowSandbox, &products)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	a.Products = parseProducts(products)
	return &a, err
}
