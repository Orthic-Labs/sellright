package licensing_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/licensing/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A key activates the app for whoever holds it: the list shows its end to every member of the store, and the whole key goes
// to somebody who may issue licences, with a record.
func TestALicenceKeyIsShownOnRequestOnly(t *testing.T) {
	const long, short = "SR-ACME-0123456789ABCDEF0123456789ABWXYZ", "GIFT-2026"
	pem, _ := replay.Key()
	app, err := replay.New(replay.Options{DB: testdb.Open(t, "4"), SigningKey: pem})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	c := testdb.Owner(t)
	store, other := testdb.Store(t, c, "keys-a", `{}`), testdb.Store(t, c, "keys-b", `{}`)
	insert := func(store, key string) (id string) {
		if err := c.QueryRow(t.Context(), "INSERT INTO license (store_id, app_key, license_key, source) VALUES ($1, 'acme', $2, 'admin') RETURNING id::text", store, key).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	one, brief, foreign := insert(store, long), insert(store, short), insert(other, "SR-ACME-OF-THE-OTHER-STORE")
	member := func(n int, role, permissions string) string {
		token, user := strings.Repeat(fmt.Sprint(n), 64), fmt.Sprintf("99999999-0000-4000-8000-00000000000%d", n)
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{"INSERT INTO admin_user (id, email, password_hash) VALUES ($1, $2, 'x')", []any{user, role + "@keys.example.com"}},
			{"INSERT INTO admin_user_store (admin_user_id, store_id, role, permissions) VALUES ($1, $2, $3, $4::text::jsonb)", []any{user, store, role, permissions}},
			{"INSERT INTO session (admin_user_id, token_hash, expires_at) VALUES ($1, $2, now() + interval '1 hour')", []any{user, fmt.Sprintf("%x", sha256.Sum256([]byte(token)))}},
		} {
			if _, err := c.Exec(t.Context(), q.sql, q.args...); err != nil {
				t.Fatal(err)
			}
		}
		return token
	}
	ask := func(token, method, path string) (int, string) {
		r, w := httptest.NewRequest(method, path, nil), httptest.NewRecorder()
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Store-Id", store)
		app.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	owner, staff, reader := member(1, "owner", `{}`), member(2, "staff", `{}`), member(3, "read_only", `{"licenses":true}`)
	for _, token := range []string{owner, staff, reader} {
		code, body := ask(token, "GET", "/v1/admin/licenses")
		var list struct {
			Items []struct {
				ID  string `json:"id"`
				End string `json:"licenseKeyEnd"`
			}
		}
		if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 || len(list.Items) != 2 {
			t.Fatalf("the list: %d %s", code, body)
		}
		ends := map[string]string{}
		for _, x := range list.Items {
			ends[x.ID] = x.End
		}
		if ends[one] != "WXYZ" || ends[brief] != "" || strings.Contains(body, long[:20]) || strings.Contains(body, short) {
			t.Errorf("the list shows more or less than the ends: %s", body)
		}
	}
	records := func() (n int) {
		if err := c.QueryRow(t.Context(), "SELECT count(*) FROM audit_log WHERE store_id = $1 AND action = 'reveal_key' AND entity_id = $2 AND actor = 'owner@keys.example.com'", store, one).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, x := range []struct {
		who, token, id string
		want           int
	}{{"staff", staff, one, 403}, {"a reader", reader, one, 403}, {"nobody", strings.Repeat("0", 64), one, 401}, {"the owner, another store's", owner, foreign, 404}, {"the owner, no id", owner, "x", 400}} {
		if code, body := ask(x.token, "POST", "/v1/admin/licenses/"+x.id+"/key"); code != x.want || strings.Contains(body, "SR-ACME") {
			t.Errorf("%s: %d %s, want %d", x.who, code, body, x.want)
		}
	}
	if n := records(); n != 0 {
		t.Errorf("%d records before anybody read a key", n)
	}
	if code, body := ask(owner, "POST", "/v1/admin/licenses/"+one+"/key"); code != 200 || body != `{"licenseId":"`+one+`","licenseKey":"`+long+`"}` {
		t.Errorf("the owner: %d %s", code, body)
	}
	if n := records(); n != 1 {
		t.Errorf("%d records of the owner's read", n)
	}
	var detail string
	if err := c.QueryRow(t.Context(), "SELECT coalesce(string_agg(to_jsonb(a)::text, ''), '') FROM audit_log a WHERE store_id = $1", store).Scan(&detail); err != nil || strings.Contains(detail, long) {
		t.Errorf("the record holds the key itself (%v)", err)
	}
}
