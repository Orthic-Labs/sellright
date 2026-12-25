package admincatalog

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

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
