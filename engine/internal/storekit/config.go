package storekit

import (
	"context"
	"encoding/json"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Product is what buying an App Store product gives. It comes from the operator's configuration, never from the buyer.
type Product struct {
	Tier  *string
	Seats *int64 // nil, 0 or less: any number of devices, since the purchase is bound to one Apple account
	// Days is how long the licence lasts, nil for good. A subscription ignores it and ends when Apple says.
	Days       *float64
	UpdateDays *float64 // nil: updates end with the licence
}

// App is one store's app in the App Store.
type App struct {
	ID, StoreID, AppKey, BundleID string
	AppleID                       *int64 // App Store Connect's id; nil refuses every real purchase
	AllowSandbox                  bool
	Products                      map[string]Product
}

func (a App) sells(product string) bool { _, ok := a.Products[product]; return ok }

// parseProducts drops an entry it cannot read: that product is then not for sale, which is the safe side.
func parseProducts(raw json.RawMessage) map[string]Product {
	out := map[string]Product{}
	for id, entry := range object(raw) {
		f := object(entry)
		if id == "" || f == nil {
			continue
		}
		p := Product{Days: numberOf(f["licenseDurationDays"]), UpdateDays: numberOf(f["updatesDurationDays"])}
		var tier *string
		if json.Unmarshal(f["tier"], &tier) == nil {
			p.Tier = tier
		}
		if n := numberOf(f["seats"]); n != nil {
			if whole, ok := jsnum.SafeInteger(*n); ok {
				p.Seats = &whole
			}
		}
		out[id] = p
	}
	return out
}

// storeOfBundle finds the store that owns a bundle id, before any store is known. It returns the store's id only, through
// a database function; everything else is read inside that store.
func storeOfBundle(ctx context.Context, db *tenancy.DB, bundleID string) (store string, err error) {
	var id *string
	err = db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT public.resolve_store_for_storekit_bundle($1)::text", bundleID).Scan(&id)
	})
	if err != nil || id == nil {
		return "", err
	}
	return *id, nil
}

// loadApp finds the store's app by column, which must be a literal. nil is none.
func (s *Service) loadApp(ctx context.Context, storeID, column, value string) (*App, error) {
	var a App
	var products json.RawMessage
	err := s.DB.WithStore(ctx, storeID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, store_id::text, app_key, bundle_id, app_apple_id, allow_sandbox, product_map FROM storekit_app WHERE store_id = $1 AND "+column+" = $2 LIMIT 1", storeID, value).
			Scan(&a.ID, &a.StoreID, &a.AppKey, &a.BundleID, &a.AppleID, &a.AllowSandbox, &products)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	a.AllowSandbox = a.AllowSandbox && s.AllowSandbox
	a.Products = parseProducts(products)
	return &a, err
}
