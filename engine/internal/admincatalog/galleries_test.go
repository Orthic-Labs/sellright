package admincatalog

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func pictureID(n int) string { return fmt.Sprintf("0a11e000-0000-4000-8000-%012d", n) }

func picks(ids ...int) string {
	out := make([]string, len(ids))
	for i, n := range ids {
		out[i] = `"` + pictureID(n) + `"`
	}
	return `{"assetIds":[` + strings.Join(out, ",") + `]}`
}

func TestGalleryPictures(t *testing.T) {
	db := testdb.Open(t, "8")
	_, send := staffed(t, db, "gallery-admin")
	_, stranger := staffed(t, db, "gallery-stranger")
	c := testdb.Owner(t)
	const id = "0a11e000-0000-4000-9000-000000000001"
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := c.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO collection (id, store_id, slug, name) SELECT $1, id, 'summer', 'Summer' FROM store WHERE slug = 'gallery-admin'", id)
	exec("INSERT INTO asset (id, store_id, path, width, height, alt) SELECT ('0a11e000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, s.id, 'p' || n || '.webp', 1200, 800, 'Picture ' || n FROM store s, generate_series(1, 40) n WHERE s.slug = 'gallery-admin'")
	exec("INSERT INTO asset (id, store_id, path) SELECT '0a11e000-0000-4000-8000-000000000099', id, 'theirs.webp' FROM store WHERE slug = 'gallery-stranger'")
	base := "/v1/admin/collections/" + id + "/assets"
	call := func(want int, method, path, body string) string {
		t.Helper()
		w := send(method, path, "application/json", body)
		if w.Code != want {
			t.Fatalf("%s %s: %d %s, want %d", method, path, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	order := func() (out []string) {
		t.Helper()
		var got struct {
			Items []struct {
				Path          string
				Position      int
				Width, Height int
				Alt           string
			}
			Total int
		}
		if err := json.Unmarshal([]byte(call(200, "GET", base, "")), &got); err != nil {
			t.Fatal(err)
		}
		if got.Total != len(got.Items) {
			t.Errorf("total %d of %d", got.Total, len(got.Items))
		}
		for i, x := range got.Items {
			if x.Position != i || x.Width != 1200 || x.Height != 800 || x.Alt == "" {
				t.Errorf("picture %d: %+v", i, x)
			}
			out = append(out, strings.TrimSuffix(x.Path, ".webp"))
		}
		return out
	}
	is := func(want ...string) {
		t.Helper()
		if got := order(); !slices.Equal(got, want) {
			t.Fatalf("order %v, want %v", got, want)
		}
	}
	is()
	call(200, "POST", base, picks(3, 1, 3)) // the order given, a repeat counts once
	call(200, "POST", base, picks(1, 2))
	is("p3", "p1", "p2")
	call(200, "PUT", base+"/reorder", picks(2, 3, 1))
	is("p2", "p3", "p1")
	for _, stale := range []string{picks(2, 3), picks(2, 3, 1, 4), picks(2, 3, 3)} {
		call(400, "PUT", base+"/reorder", stale)
	}
	call(404, "POST", base, picks(4, 99)) // another store's picture; nothing of the request is kept
	call(400, "POST", base, `{"assetIds":["x"]}`)
	call(400, "POST", base, `{"assetIds":[]}`)
	call(404, "GET", "/v1/admin/collections/"+pictureID(1)+"/assets", "")
	is("p2", "p3", "p1")
	for method, path := range map[string]string{"GET": base, "POST": base, "PUT": base + "/reorder", "DELETE": base + "/0a11e000-0000-4000-8000-000000000001"} {
		if w := stranger(method, path, "application/json", picks(1)); w.Code != http.StatusNotFound {
			t.Errorf("another store's %s: %d %s", method, w.Code, w.Body)
		}
	}

	if got := call(200, "GET", base, ""); !strings.HasSuffix(strings.TrimSpace(got), `"coverAssetId":null}`) {
		t.Errorf("cover before one is chosen: %s", got)
	}
	call(200, "PATCH", "/v1/admin/collections/"+id, `{"imageAssetId":"`+pictureID(1)+`"}`)
	if got := call(200, "GET", base, ""); !strings.Contains(got, `"coverAssetId":"`+pictureID(1)+`"`) {
		t.Errorf("chosen cover: %s", got)
	}

	picture := "/v1/admin/assets/0a11e000-0000-4000-8000-000000000003"
	call(409, "DELETE", picture, "") // in use
	call(200, "DELETE", base+"/0a11e000-0000-4000-8000-000000000003", "")
	call(200, "DELETE", picture, "")

	// Uploads that finish together: every picture gets a place of its own.
	call(200, "PUT", base+"/reorder", picks(2, 1))
	var all sync.WaitGroup
	for n := 11; n <= 30; n++ {
		all.Go(func() {
			if w := send("POST", base, "application/json", picks(n)); w.Code != 200 {
				t.Errorf("add %d: %d %s", n, w.Code, w.Body)
			}
		})
	}
	all.Wait()
	if got := order(); len(got) != 22 || got[0] != "p2" || got[1] != "p1" {
		t.Errorf("after 20 adds at once: %v", got)
	}

	call(200, "DELETE", "/v1/admin/collections/"+id, "")
	var lists, pictures int
	if err := c.QueryRow(t.Context(), "SELECT (SELECT count(*) FROM collection_asset WHERE collection_id = $1), (SELECT count(*) FROM asset a JOIN store s ON s.id = a.store_id WHERE s.slug = 'gallery-admin')", id).Scan(&lists, &pictures); err != nil {
		t.Fatal(err)
	}
	if lists != 0 || pictures != 39 {
		t.Errorf("after the gallery is deleted: %d places, %d pictures", lists, pictures)
	}
}

func TestOrderOfCollections(t *testing.T) {
	db := testdb.Open(t, "8")
	_, send := staffed(t, db, "order-admin")
	_, stranger := staffed(t, db, "order-stranger")
	c := testdb.Owner(t)
	const path = "/v1/admin/collections/reorder"
	id := func(n int) string { return fmt.Sprintf("0a11e000-0000-4000-a000-%012d", n) }
	list := func(ns ...int) string {
		out := make([]string, len(ns))
		for i, n := range ns {
			out[i] = id(n)
		}
		b, _ := json.Marshal(map[string]any{"collectionIds": out})
		return string(b)
	}
	// 1, 2 and 3 are at the top; 4 and 5 are inside 1.
	if _, err := c.Exec(t.Context(), `INSERT INTO collection (id, store_id, slug, name, parent_id) SELECT ('0a11e000-0000-4000-a000-' || lpad(n::text, 12, '0'))::uuid, s.id, 'c' || n, 'C' || n,
		CASE WHEN n > 3 THEN '0a11e000-0000-4000-a000-000000000001'::uuid END FROM store s, generate_series(1, 5) n WHERE s.slug = 'order-admin'`); err != nil {
		t.Fatal(err)
	}
	call := func(want int, method, path, body string) string {
		t.Helper()
		w := send(method, path, "application/json", body)
		if w.Code != want {
			t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, w.Code, w.Body, want)
		}
		return w.Body.String()
	}
	is := func(want string) {
		t.Helper()
		var got struct {
			Items []struct {
				Slug     string
				Position *int
			}
		}
		if err := json.Unmarshal([]byte(call(200, "GET", "/v1/admin/collections", "")), &got); err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, x := range got.Items {
			if x.Position != nil {
				out = append(out, fmt.Sprintf("%s:%d", x.Slug, *x.Position))
			}
		}
		if s := strings.Join(out, " "); s != want {
			t.Errorf("places %q, want %q", s, want)
		}
	}
	is("")
	call(200, "PUT", path, list(3, 1, 2))
	call(200, "PUT", path, list(5, 4))
	is("c1:1 c2:2 c3:0 c4:1 c5:0")
	for _, wrong := range []string{list(3, 1), list(3, 1, 1), list(3, 1, 4), list(3, 1, 2, 4), list(9), list(), `{"collectionIds":["x"]}`, `{}`} {
		call(400, "PUT", path, wrong)
	}
	if w := stranger("PUT", path, "application/json", list(3, 1, 2)); w.Code != http.StatusBadRequest {
		t.Errorf("another store: %d %s", w.Code, w.Body)
	}
	is("c1:1 c2:2 c3:0 c4:1 c5:0")
	call(200, "PATCH", "/v1/admin/collections/"+id(5), `{"name":"C5","parentId":"`+id(1)+`"}`) // saved where it is
	call(200, "PATCH", "/v1/admin/collections/"+id(2), `{"name":"C2","parentId":null}`)
	is("c1:1 c2:2 c3:0 c4:1 c5:0")
	call(200, "PATCH", "/v1/admin/collections/"+id(5), `{"parentId":"`+id(2)+`"}`) // moved
	call(200, "PATCH", "/v1/admin/collections/"+id(4), `{"parentId":null}`)
	is("c1:1 c2:2 c3:0")
}

// TestAProductClearsTheGalleriesOfItsPictures: a gallery links its pictures to the products that have them, so a change of such a
// product clears its page (#584).
func TestAProductClearsTheGalleriesOfItsPictures(t *testing.T) {
	db := testdb.Open(t, "4")
	s, send := staffed(t, db, "gallery-sale")
	c := testdb.Owner(t)
	var store string
	if err := c.QueryRow(t.Context(), `WITH s AS (SELECT id FROM store WHERE slug = 'gallery-sale'),
		a AS (INSERT INTO asset (id, store_id, path) SELECT ('0a11e000-0000-4000-b000-00000000000' || n)::uuid, id, 'sale' || n FROM s, generate_series(1, 3) n RETURNING id, store_id, path),
		g AS (INSERT INTO collection (id, store_id, slug, name) SELECT ('0a11e000-0000-4000-b100-00000000000' || n)::uuid, id, 'sale-' || n, 'Sale ' || n FROM s, generate_series(1, 3) n RETURNING id)
		SELECT id::text FROM s`).Scan(&store); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Exec(t.Context(), `INSERT INTO collection_asset (store_id, collection_id, asset_id, position) SELECT $1, ('0a11e000-0000-4000-b100-00000000000' || n)::uuid, ('0a11e000-0000-4000-b000-00000000000' || n)::uuid, 0 FROM generate_series(1, 3) n`, store); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string) string {
		t.Helper()
		w := send(method, path, "application/json", body)
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
		}
		return w.Body.String()
	}
	var made struct{ ID string }
	if err := json.Unmarshal([]byte(call("POST", "/v1/admin/products", `{"name":"Print"}`)), &made); err != nil {
		t.Fatal(err)
	}
	call("POST", "/v1/admin/products/"+made.ID+"/assets", `{"assetId":"0a11e000-0000-4000-b000-000000000001"}`)
	call("PATCH", "/v1/admin/products/"+made.ID, `{"featuredAssetId":"0a11e000-0000-4000-b000-000000000002"}`)
	for n, want := range map[string]string{"1": `"productId":"` + made.ID + `"`, "2": `"productId":"` + made.ID + `"`, "3": `"productId":null`} {
		if got := call("GET", "/v1/admin/collections/0a11e000-0000-4000-b100-00000000000"+n+"/assets", ""); !strings.Contains(got, want) {
			t.Errorf("gallery %s: %s, want %s", n, got, want)
		}
	}
	var asked []string // what the edge was told to drop
	var mu sync.Mutex
	edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		asked = append(asked, string(body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(edge.Close)
	var err error
	if s.Cache, err = cache.New(t.Context(), db, cache.Config{StorefrontURL: "https://store.example.com", Token: "synthetic", Zone: "synthetic"}, slog.New(slog.DiscardHandler),
		cache.Options{TestEndpoint: edge.URL, TestBackoff: time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	clears := func(what, method, path, body string, want ...string) string {
		t.Helper()
		answer := call(method, path, body)
		s.Cache.Wait()
		mu.Lock()
		defer mu.Unlock()
		all := strings.Join(asked, " ")
		asked = nil
		for _, n := range []string{"1", "2", "3"} {
			if got := strings.Contains(all, "/galleries/sale-"+n+"/"); got != slices.Contains(want, n) {
				t.Errorf("%s: gallery %s cleared: %t: %s", what, n, got, all)
			}
		}
		return answer
	}
	product := "/v1/admin/products/" + made.ID
	var variant struct{ ID string }
	if err := json.Unmarshal([]byte(clears("a first variant", "POST", product+"/variants", `{"sku":"SALE-1","name":"A3","price":900}`, "1", "2")), &variant); err != nil {
		t.Fatal(err)
	}
	clears("a variant is hidden", "PATCH", "/v1/admin/variants/"+variant.ID, `{"enabled":false}`, "1", "2")
	clears("a picture is taken off", "DELETE", product+"/assets/0a11e000-0000-4000-b000-000000000001", "", "1", "2")
	clears("another main picture", "PATCH", product, `{"featuredAssetId":"0a11e000-0000-4000-b000-000000000003"}`, "2", "3")
	clears("the product is deleted", "DELETE", product, "", "3")
}

func TestPrivateLinkOfAGallery(t *testing.T) {
	db := testdb.Open(t, "8")
	_, send := staffed(t, db, "link-admin")
	_, stranger := staffed(t, db, "link-stranger")
	c := testdb.Owner(t)
	const id = "0a11e000-0000-4000-9000-000000000051"
	if _, err := c.Exec(t.Context(), "INSERT INTO collection (id, store_id, slug, name, published) SELECT $1, id, 'wedding', 'Wedding', false FROM store WHERE slug = 'link-admin'", id); err != nil {
		t.Fatal(err)
	}
	key := func() string {
		t.Helper()
		var got struct{ ShareKey *string }
		w := send("GET", "/v1/admin/collections/"+id, "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
			t.Fatal(w.Code, w.Body, err)
		}
		if got.ShareKey == nil {
			return ""
		}
		return *got.ShareKey
	}
	link := "/v1/admin/collections/" + id + "/link"
	if key() != "" {
		t.Error("a new gallery has a link")
	}
	if w := stranger("POST", link, "application/json", "{}"); w.Code != 404 || key() != "" {
		t.Errorf("another store made a link: %d %s", w.Code, w.Body)
	}
	seen := map[string]bool{}
	for range 2 {
		w := send("POST", link, "application/json", "{}")
		k := key()
		if w.Code != 200 || len(k) != 32 || seen[k] || strings.TrimSpace(w.Body.String()) != `{"shareKey":"`+k+`"}` {
			t.Fatalf("make a link: %d %s, stored %q", w.Code, w.Body, k)
		}
		seen[k] = true
	}
	// Who may only read does not get the key, and the log does not hold it.
	if _, err := c.Exec(t.Context(), "UPDATE admin_user_store SET role = 'read_only' WHERE store_id = (SELECT id FROM store WHERE slug = 'link-admin')"); err != nil {
		t.Fatal(err)
	}
	if k := key(); k != "" {
		t.Errorf("read_only sees the key %s", k)
	}
	if w := send("POST", link, "application/json", "{}"); w.Code != 403 {
		t.Errorf("read_only makes a link: %d", w.Code)
	}
	if _, err := c.Exec(t.Context(), "UPDATE admin_user_store SET role = 'owner' WHERE store_id = (SELECT id FROM store WHERE slug = 'link-admin')"); err != nil {
		t.Fatal(err)
	}
	if w := send("DELETE", link, "", ""); w.Code != 200 || key() != "" {
		t.Errorf("remove the link: %d %s", w.Code, w.Body)
	}
	var logged, leaked int
	if err := c.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE action IN ('share', 'unshare')), count(*) FILTER (WHERE audit_log::text ~ $2) FROM audit_log WHERE entity_id::text = $1`, id, strings.Join(slices.Collect(maps.Keys(seen)), "|")).Scan(&logged, &leaked); err != nil {
		t.Fatal(err)
	}
	if logged != 3 || leaked != 0 {
		t.Errorf("log: %d entries, %d with the key", logged, leaked)
	}
}
