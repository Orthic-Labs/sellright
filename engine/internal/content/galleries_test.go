package content_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func TestGallerySitemap(t *testing.T) {
	owner, db := testdb.Owner(t), testdb.Open(t, "2")
	id := testdb.Store(t, owner, "gallery-map", `{"seo":{"siteUrl":"https://photos.example"}}`)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := owner.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	resolver := stores.NewResolver(db, false, "gallery-map", nil)
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), "", r.Host)
	}
	key, err := secrets.ParseKey(strings.Repeat("k", 43))
	if err != nil {
		t.Fatal(err)
	}
	stripes, err := stripe.New(db, key, stripe.CredsFromEnv(func(string) (string, bool) { return "", false }), gateway.TestEndpoint{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := content.New(content.Deps{DB: db, StoreFor: storeFor, Stripe: stripes, Accounts: gateway.NewAccounts(db, key, "")})
	if err != nil {
		t.Fatal(err)
	}
	h := replay.Stack(replay.Routes{"/v1/shop/seo/sitemap.xml": s.Sitemap, "/v1/shop/seo/sitemap-galleries.xml": s.SitemapGalleries, "/v1/shop/seo/sitemap-collections.xml": s.SitemapCollections, "/v1/shop/identity": s.Identity}, content.PublishGate(storeFor))
	get := func(name string) string {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/shop/"+name, nil)
		r.Header.Set("X-Store-Slug", "gallery-map")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", name, w.Code, w.Body)
		}
		return w.Body.String()
	}
	gallery := func(slug, parent string, published bool, pictures ...string) {
		t.Helper()
		exec("INSERT INTO collection (store_id, slug, name, published, parent_id) SELECT $1, $2, $2, $3, (SELECT id FROM collection WHERE store_id = $1 AND slug = $4)", id, slug, published, parent)
		for i, p := range pictures {
			exec(`WITH a AS (INSERT INTO asset (store_id, path) VALUES ($1, $3) RETURNING id)
				INSERT INTO collection_asset (store_id, collection_id, asset_id, position) SELECT $1, c.id, a.id, $4 FROM a, collection c WHERE c.store_id = $1 AND c.slug = $2`, id, slug, p, i)
		}
	}
	gallery("clothes", "", true)
	if strings.Contains(get("seo/sitemap.xml"), "galleries") || strings.Contains(get("identity"), "galleries") {
		t.Error("a shop without pictures lists a gallery sitemap")
	}
	gallery("festival", "", true)
	gallery("day-1", "festival", true, "s/b&b.webp", "s/a.webp")
	gallery("secret", "", false, "s/x.webp")
	gallery("inside", "secret", true, "s/y.webp")
	if m := get("seo/sitemap-collections.xml"); strings.Contains(m, "inside") || strings.Contains(m, "secret") || !strings.Contains(m, "clothes") {
		t.Errorf("the collections sitemap names a gallery that is not published, or lacks a collection: %s", m)
	}
	if !strings.Contains(get("identity"), `"galleries":true`) {
		t.Error("the storefront is not told of the galleries")
	}
	if !strings.Contains(get("seo/sitemap.xml"), "<loc>https://photos.example/sitemap-galleries.xml</loc>") {
		t.Error("the gallery sitemap is not listed")
	}
	xml := get("seo/sitemap-galleries.xml")
	for _, want := range []string{`xmlns:image="`, "<loc>https://photos.example/galleries/festival/</loc>", "<loc>https://photos.example/galleries/day-1/</loc>",
		"<image:loc>https://photos.example/assets/s/b&amp;b.webp</image:loc></image:image><image:image><image:loc>https://photos.example/assets/s/a.webp</image:loc>"} {
		if !strings.Contains(xml, want) {
			t.Errorf("no %s in %s", want, xml)
		}
	}
	if strings.Contains(xml, "secret") || strings.Contains(xml, "inside") || strings.Contains(xml, "clothes") || strings.Contains(xml, "s/y.webp") {
		t.Errorf("a hidden gallery or a product collection is listed: %s", xml)
	}
	if xml := get("seo/sitemap-collections.xml"); !strings.Contains(xml, "/collections/clothes/") || strings.Contains(xml, "day-1") || strings.Contains(xml, "festival") {
		t.Errorf("collections: %s", xml)
	}
	if strings.Contains(get("identity"), "selling") || strings.Contains(get("identity"), "portfolio") {
		t.Error("a shop that sells says so")
	}
	exec(`UPDATE store SET config = config || '{"portfolio":true}' WHERE id = $1`, id)
	resolver.Invalidate("gallery-map", "")
	if site := get("identity"); !strings.Contains(site, `"portfolio":true`) || strings.Contains(site, "selling") || !strings.Contains(site, `"tagline":"Galleries and pictures."`) ||
		!strings.Contains(get("seo/sitemap-collections.xml"), "clothes") {
		t.Errorf("a portfolio that sells: %s", site)
	}
	exec(`UPDATE store SET config = config - 'portfolio' WHERE id = $1`, id)
	exec(`UPDATE store SET config = config || '{"selling":false}' WHERE id = $1`, id)
	resolver.Invalidate("gallery-map", "")
	if !strings.Contains(get("identity"), `"tagline":"Galleries and pictures."`) {
		t.Errorf("a shop's tagline: %s", get("identity"))
	}
	if !strings.Contains(get("identity"), `"selling":false,"portfolio":true`) || strings.Contains(get("seo/sitemap-collections.xml"), "clothes") || !strings.Contains(get("seo/sitemap-galleries.xml"), "day-1") {
		t.Errorf("a site that does not sell: %s", get("seo/sitemap.xml"))
	}
}
