package catalog_test

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func TestGalleries(t *testing.T) {
	owner := testdb.Owner(t)
	id, other := testdb.Store(t, owner, "gallery-shop", "{}"), testdb.Store(t, owner, "gallery-other", "{}")
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	gallery := func(store, slug, parent string, published bool, pictures ...string) {
		t.Helper()
		exec("INSERT INTO collection (store_id, slug, name, published, parent_id) SELECT $1, $2, upper($2), $3, (SELECT id FROM collection WHERE store_id = $1 AND slug = $4)", store, slug, published, parent)
		for i, p := range pictures {
			exec(`WITH a AS (INSERT INTO asset (store_id, path, width, height, alt) VALUES ($1, $3, 1200, 800, 'Alt') RETURNING id)
				INSERT INTO collection_asset (store_id, collection_id, asset_id, position) SELECT $1, c.id, a.id, $4 FROM a, collection c WHERE c.store_id = $1 AND c.slug = $2`, store, slug, p, i)
		}
	}
	gallery(id, "festival", "", true)
	gallery(id, "day-1", "festival", true, "d1a", "d1b", "d1c")
	gallery(id, "day-2", "festival", true, "d2a")
	gallery(id, "day-3", "festival", false, "d3a")
	gallery(id, "night", "day-3", true, "n1")
	gallery(id, "market", "", true, "m1", "m2")
	gallery(id, "clothes", "", true) // a collection of products
	gallery(id, "loop-a", "", true, "la")
	gallery(id, "loop-b", "loop-a", true, "lb")
	exec("UPDATE collection a SET parent_id = b.id FROM collection b WHERE a.store_id = $1 AND a.slug = 'loop-a' AND b.store_id = $1 AND b.slug = 'loop-b'", id)
	exec("UPDATE collection SET image_asset_id = (SELECT id FROM asset WHERE store_id = $1 AND path = 'm2') WHERE store_id = $1 AND slug = 'market'", id)
	gallery(other, "theirs", "", true, "x1")

	h := handler(t)
	get := func(path string) (int, string) {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Store-Slug", "gallery-shop")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	pic := func(p string) string { return `{"path":"` + p + `","width":1200,"height":800,"alt":"Alt"}` }
	tile := func(slug, n, cover string) string {
		return `{"slug":"` + slug + `","name":"` + strings.ToUpper(slug) + `","pictures":` + n + `,"cover":` + pic(cover) + `}`
	}
	// Only an active product stands for its picture, the oldest first, whether it is the main picture or another one.
	exec(`INSERT INTO product (store_id, slug, name, status, featured_asset_id, created_at) SELECT $1, v.slug, v.name, v.status::product_status, a.id, v.at::timestamptz
		FROM (VALUES ('draft', 'Draft', 'draft', 'm1', '2026-01-01'), ('later', 'Later', 'active', 'm1', '2026-01-03'), ('print', 'Print', 'active', NULL, '2026-01-02')) v(slug, name, status, path, at)
		LEFT JOIN asset a ON a.store_id = $1 AND a.path = v.path`, id)
	exec("INSERT INTO product_asset (store_id, product_id, asset_id, position) SELECT $1, p.id, a.id, 3 FROM product p, asset a WHERE p.store_id = $1 AND p.slug = 'print' AND a.store_id = $1 AND a.path = 'm1'", id)
	exec("INSERT INTO product_variant (store_id, product_id, sku, name, price, enabled) SELECT $1, id, 'gal-' || slug, name, 900, slug <> 'print' FROM product WHERE store_id = $1", id)
	market := func(product string) string {
		return `{"slug":"market","name":"MARKET","description":null,"seoTitle":null,"seoDescription":null,"parent":null,"children":[],"pictures":[{"path":"m1","width":1200,"height":800,"alt":"Alt"` + product + `},` + pic("m2") + `],"total":2,"page":1,"pageSize":60}`
	}
	for _, sale := range []struct{ change, product string }{
		{"SELECT 1 WHERE $1::text <> ''", `,"product":{"slug":"later","name":"Later"}`}, // the print has nothing to buy yet
		{"UPDATE product_variant SET enabled = true WHERE store_id = $1::uuid", `,"product":{"slug":"print","name":"Print"}`},
		{"UPDATE product SET deleted_at = now() WHERE store_id = $1::uuid AND slug = 'print'", `,"product":{"slug":"later","name":"Later"}`},
		{"UPDATE store SET config = '{\"selling\":false,\"portfolio\":true}' WHERE id = $1::uuid", ""},
	} {
		exec(sale.change, id)
		if code, got := get("/v1/shop/galleries/market"); code != 200 || got != market(sale.product) {
			t.Errorf("a picture for sale: %d %s, want %s", code, got, market(sale.product))
		}
	}
	exec("UPDATE store SET config = '{}' WHERE id = $1", id)
	exec("DELETE FROM product_asset WHERE store_id = $1", id)
	exec("DELETE FROM product_variant WHERE store_id = $1", id)
	exec("DELETE FROM product WHERE store_id = $1", id)
	for path, want := range map[string]string{
		"/v1/shop/galleries": `{"items":[` + tile("festival", "4", "d1a") + `,` + tile("market", "2", "m2") + `]}`,
		"/v1/shop/galleries/festival": `{"slug":"festival","name":"FESTIVAL","description":null,"seoTitle":null,"seoDescription":null,"parent":null,"children":[` +
			tile("day-1", "3", "d1a") + `,` + tile("day-2", "1", "d2a") + `],"pictures":[],"total":0,"page":1,"pageSize":60}`,
		"/v1/shop/galleries/day-1?page=2&pageSize=2": `{"slug":"day-1","name":"DAY-1","description":null,"seoTitle":null,"seoDescription":null,"parent":{"slug":"festival","name":"FESTIVAL"},"children":[],"pictures":[` +
			pic("d1c") + `],"total":3,"page":2,"pageSize":2}`,
	} {
		if code, got := get(path); code != 200 || got != want {
			t.Errorf("%s: %d\n got %s\nwant %s", path, code, got, want)
		}
	}
	// Placed galleries come first, then the others by name; a cover comes from the first gallery inside.
	exec("UPDATE collection SET position = CASE slug WHEN 'market' THEN 0 WHEN 'day-2' THEN 0 WHEN 'day-1' THEN 1 END WHERE store_id = $1", id)
	if _, got := get("/v1/shop/galleries"); got != `{"items":[`+tile("market", "2", "m2")+`,`+tile("festival", "4", "d2a")+`]}` {
		t.Errorf("placed galleries: %s", got)
	}
	if _, got := get("/v1/shop/galleries/festival"); !strings.Contains(got, `"children":[`+tile("day-2", "1", "d2a")+`,`+tile("day-1", "3", "d1a")+`]`) {
		t.Errorf("placed galleries inside: %s", got)
	}
	for path, want := range map[string]int{"/v1/shop/galleries/day-3": 404, "/v1/shop/galleries/night": 404, "/v1/shop/galleries/theirs": 404, "/v1/shop/galleries/none": 404,
		"/v1/shop/galleries/loop-a": 200, "/v1/shop/galleries/clothes": 200, "/v1/shop/galleries/day-1?page=0": 400, "/v1/shop/galleries/day-1?pageSize=101": 400} {
		if code, got := get(path); code != want {
			t.Errorf("%s: %d %s, want %d", path, code, got, want)
		}
	}
	// A private link shows its own gallery, hidden or not, and nothing about any other; a link of another store is none here.
	key, theirs := strings.Repeat("0a", 16), strings.Repeat("0b", 16)
	exec("UPDATE collection SET share_key = $2, description = 'For you' WHERE store_id = $1 AND slug = 'day-3'", id, key)
	exec("UPDATE collection SET share_key = $2 WHERE store_id = $1 AND slug = 'theirs'", other, theirs)
	want := `{"slug":"day-3","name":"DAY-3","description":"For you","seoTitle":null,"seoDescription":null,"parent":null,"children":[],"pictures":[` + pic("d3a") + `],"total":1,"page":1,"pageSize":60}`
	if code, got := get("/v1/shop/shared-galleries/" + key); code != 200 || got != want {
		t.Errorf("private link: %d\n got %s\nwant %s", code, got, want)
	}
	for path, want := range map[string]int{key + "?page=0": 400, theirs: 404, strings.ToUpper(key): 404, key[:31]: 404, "day-3": 404, strings.Repeat("0c", 16): 404} {
		if code, got := get("/v1/shop/shared-galleries/" + path); code != want {
			t.Errorf("private link %s: %d %s, want %d", path, code, got, want)
		}
	}
	for _, path := range []string{"/v1/shop/galleries", "/v1/shop/galleries/festival", "/v1/shop/galleries/day-3"} {
		if _, got := get(path); strings.Contains(got, "day-3") || strings.Contains(got, key) {
			t.Errorf("%s names a hidden gallery: %s", path, got)
		}
	}
}
