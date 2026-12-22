package catalog_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func handler(t *testing.T) http.Handler {
	t.Helper()
	db := testdb.Open(t, "4")
	resolver := stores.NewResolver(db, false, "damned", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	limits, err := ratelimit.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	s, err := catalog.New(catalog.Deps{DB: db, StoreFor: storeFor, Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP,
		StorefrontURL: "https://store.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return replay.Stack(replay.Routes{
		"/v1/shop/catalog/products": s.Products, "/v1/shop/catalog/products/{slug}": s.Product, "/v1/shop/catalog/products/{slug}/stock": s.Stock,
		"/v1/shop/catalog/products/{slug}/reviews": s.Reviews, "/v1/shop/catalog/search": s.Search, "/v1/shop/catalog/collections": s.Collections,
		"/v1/shop/collections/{slug}": s.Collection, "/v1/shop/currencies": s.Currencies, "/v1/shop/feeds/{channel}": s.Feed,
	}, content.PublishGate(storeFor))
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md). ENGINE_CATALOG_CORPUS points
// at a larger generated file.
func TestMatchesTypeScriptResponses(t *testing.T) {
	owner := testdb.Owner(t)
	replay.Run(t, "catalog.jsonl.gz", "ENGINE_CATALOG_CORPUS", func(sql string) error { _, err := owner.Exec(context.Background(), sql); return err }, handler(t), nil)
}

func TestRuleBasedCollectionShowsLivePriceAndStock(t *testing.T) {
	owner := testdb.Owner(t)
	id := testdb.Store(t, owner, "smart-page", "{}")
	if _, err := owner.Exec(t.Context(), `WITH p AS (INSERT INTO product (store_id, slug, name, status, tags) VALUES ('`+id+`', 'tee', 'Tee', 'active', '{New}') RETURNING id),
		v AS (INSERT INTO product_variant (store_id, product_id, sku, name, price) SELECT '`+id+`', id, 'T', 'T', 2500 FROM p RETURNING id),
		k AS (INSERT INTO stock (store_id, variant_id, on_hand) SELECT '`+id+`', id, 1 FROM v)
		INSERT INTO collection (store_id, slug, name, rules) VALUES ('`+id+`', 'new', 'New', '{"match":"all","conditions":[{"field":"tag","op":"equals","value":"new"},{"field":"price","op":"gt","value":"2499"}]}')`); err != nil {
		t.Fatal(err)
	}
	h := handler(t)
	page := func() string {
		r := httptest.NewRequest("GET", "/v1/shop/collections/new", nil)
		r.Header.Set("X-Store-Slug", "smart-page")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Body.String()
	}
	if got := page(); !strings.Contains(got, `"minPrice":2500,"pricingVariant":{"sku":"T"`) || !strings.Contains(got, `"inStock":true`) {
		t.Fatal(got)
	}
	// The next read sees the sale: nothing is remembered between requests.
	if _, err := owner.Exec(t.Context(), "UPDATE stock SET allocated = 1 WHERE store_id = $1", id); err != nil {
		t.Fatal(err)
	}
	if got := page(); !strings.Contains(got, `"inStock":false`) {
		t.Fatal(got)
	}
}
