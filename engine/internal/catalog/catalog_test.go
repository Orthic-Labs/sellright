package catalog_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
		"/v1/shop/collections/{slug}": s.Collection, "/v1/shop/galleries": s.Galleries, "/v1/shop/galleries/{slug}": s.Gallery, "/v1/shop/shared-galleries/{key}": s.SharedGallery, "/v1/shop/currencies": s.Currencies, "/v1/shop/feeds/{channel}": s.Feed,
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

// A listing's inStock column answers like the in-stock filter, for every way a product can be sellable or not, and each
// read sees the stock of that moment.
func TestListingInStock(t *testing.T) {
	owner := testdb.Owner(t)
	store := testdb.Store(t, owner, "stock-column", "{}")
	type v struct {
		kind                        string // physical, license or preorder
		onHand, incoming, allocated int    // onHand -1: no stock row
		disabled, archived          bool
	}
	products := []struct { // in the order of their names
		slug     string
		variants []v
		want     bool
	}{
		{"a-available", []v{{kind: "physical", onHand: 2}}, true},
		{"b-sold-out", []v{{kind: "physical", onHand: 2, allocated: 2}}, false},
		{"c-oversold", []v{{kind: "physical", allocated: 1}}, false},
		{"d-no-stock-row", []v{{kind: "physical", onHand: -1}}, false},
		{"e-license", []v{{kind: "license", onHand: -1}}, true},
		{"f-preorder", []v{{kind: "preorder", onHand: -1}}, true},
		{"g-incoming", []v{{kind: "physical", incoming: 3}}, true},
		{"h-incoming-taken", []v{{kind: "physical", incoming: 3, allocated: 3}}, false},
		{"i-archived", []v{{kind: "physical", onHand: 5, archived: true}}, false},
		{"j-disabled", []v{{kind: "license", onHand: -1, disabled: true}}, false},
		{"k-several", []v{{kind: "physical"}, {kind: "physical", onHand: 9, archived: true}, {kind: "physical", onHand: 1}, {kind: "physical", onHand: 4}}, true},
		{"l-several-sold-out", []v{{kind: "physical"}, {kind: "physical", onHand: -1}, {kind: "physical", onHand: 9, disabled: true}}, false},
		{"m-no-variant", nil, false},
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range products {
		var id string
		if err := owner.QueryRow(t.Context(), "INSERT INTO product (store_id, slug, name, status) VALUES ($1, $2, $2, 'active') RETURNING id::text", store, p.slug).Scan(&id); err != nil {
			t.Fatal(err)
		}
		for n, x := range p.variants {
			var variant string
			fulfillment := x.kind
			if x.kind == "preorder" {
				fulfillment = "physical"
			}
			sku := p.slug + string(rune('0'+n))
			if err := owner.QueryRow(t.Context(), `INSERT INTO product_variant (store_id, product_id, sku, name, price, fulfillment_type, is_pre_order, enabled, deleted_at)
				VALUES ($1, $2, $3, $3, 100, $4::text::fulfillment_type, $5, $6, CASE WHEN $7 THEN now() END) RETURNING id::text`,
				store, id, sku, fulfillment, x.kind == "preorder", !x.disabled, x.archived).Scan(&variant); err != nil {
				t.Fatal(err)
			}
			if x.onHand >= 0 {
				exec("INSERT INTO stock (store_id, variant_id, on_hand, incoming, allocated) VALUES ($1, $2, $3, $4, $5)", store, variant, x.onHand, x.incoming, x.allocated)
			}
		}
	}
	h := handler(t)
	read := func(path string) (out []string) {
		t.Helper()
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Store-Slug", "stock-column")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var page struct {
			Items []struct {
				Slug    string
				InStock bool
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		for _, i := range page.Items {
			out = append(out, fmt.Sprint(i.Slug, " ", i.InStock))
		}
		return out
	}
	var all, sellable, paged []string
	for _, p := range products {
		all = append(all, fmt.Sprint(p.slug, " ", p.want))
		if p.want {
			sellable = append(sellable, fmt.Sprint(p.slug, " ", p.want))
		}
	}
	if got := read("/v1/shop/catalog/products?limit=100"); !slices.Equal(got, all) {
		t.Errorf("listing:\n got %v\nwant %v", got, all)
	}
	for offset := 0; offset < len(products); offset += 5 {
		paged = append(paged, read(fmt.Sprint("/v1/shop/catalog/products?limit=5&offset=", offset))...)
	}
	if !slices.Equal(paged, all) {
		t.Errorf("pages:\n got %v\nwant %v", paged, all)
	}
	// the filter keeps the exists form, so it is a second opinion on the column; search takes at most 60 terms a minute
	var found []string
	for _, p := range products {
		found = append(found, read("/v1/shop/catalog/search?inStock=true&term="+p.slug)...)
	}
	if !slices.Equal(found, sellable) {
		t.Errorf("in-stock search:\n got %v\nwant %v", found, sellable)
	}
	exec("UPDATE stock SET allocated = on_hand + incoming WHERE store_id = $1", store)
	if got := read("/v1/shop/catalog/products?limit=1"); !slices.Equal(got, []string{"a-available false"}) {
		t.Error("the next read does not see the new stock:", got)
	}
}
