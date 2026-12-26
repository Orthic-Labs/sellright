package admincatalog

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A save over somebody else's is refused and leaves theirs; one over what the editor loaded goes through (#647).
func TestASaveDoesNotUndoSomebodyElses(t *testing.T) {
	db := testdb.Open(t, "8")
	_, send := staffed(t, db, "catalog-loaded")
	const id = "0a11e000-0000-4000-9000-000000000647"
	if _, err := testdb.Owner(t).Exec(t.Context(), "INSERT INTO collection (id, store_id, slug, name, description) SELECT $1, id, 'summer', 'Summer', 'Warm' FROM store WHERE slug = 'catalog-loaded'", id); err != nil {
		t.Fatal(err)
	}
	call := func(want int, in, method, path, body string) string {
		t.Helper()
		w := send(method, path, "application/json", body)
		if w.Code != want || !strings.Contains(w.Body.String(), in) {
			t.Fatalf("%s %s %s: %d %s, want %d with %q", method, path, body, w.Code, w.Body, want, in)
		}
		return w.Body.String()
	}
	const path = "/v1/admin/collections/" + id
	loaded := func() string {
		var all map[string]json.RawMessage
		if err := json.Unmarshal([]byte(call(200, "Warm", "GET", path, "")), &all); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"id", "slug", "rules", "smart", "products"} {
			delete(all, k)
		}
		b, _ := json.Marshal(all)
		return string(b)
	}
	call(200, id, "PATCH", path, `{"expected":{"name":"Not looked at: nothing is saved"}}`)
	call(200, id, "PATCH", path, `{"name":"Mine","expected":`+loaded()+"}")
	stale := `{"name":"Again","expected":` + loaded() + "}"
	call(200, id, "PATCH", path, `{"published":false}`)
	call(409, "CHANGED_SINCE_OPENED", "PATCH", path, stale)
	call(200, `"name":"Mine"`, "GET", path, "")

	const reviews = "/v1/admin/reviews-settings"
	first := call(200, "autoApprove", "GET", reviews, "")
	call(200, `"allowGuests":true`, "PUT", reviews, `{"allowGuests":true,"expected":`+first+"}")
	call(409, "CHANGED_SINCE_OPENED", "PUT", reviews, `{"autoApprove":true,"expected":`+first+"}")
	if now := call(200, `"allowGuests":true`, "GET", reviews, ""); strings.Contains(now, "expected") {
		t.Errorf("the settings keep what the editor loaded: %s", now)
	}
}
