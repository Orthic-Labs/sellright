package compose_test

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// signIn makes an owner of the store, whose requests carry the token.
func signIn(t *testing.T, store, token string) map[string]string {
	t.Helper()
	if _, err := testdb.Owner(t).Exec(t.Context(), `WITH u AS (INSERT INTO admin_user (email) VALUES ('`+token+`@example.com') RETURNING id), m AS (INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT id, '`+store+`', 'owner' FROM u)
		INSERT INTO session (admin_user_id, token_hash, expires_at) SELECT id, encode(sha256('`+token+`'), 'hex'), '2099-01-01' FROM u`); err != nil {
		t.Fatal(err)
	}
	return map[string]string{"Authorization": "Bearer " + token}
}

func image(t *testing.T, size int) (body []byte, kind string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	f, err := w.CreateFormFile("file", "a.png")
	if err == nil {
		_, err = f.Write(make([]byte, size))
	}
	if err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	return b.Bytes(), w.FormDataContentType()
}

// An upload may be larger than every other body, and nobody is let in to send one who may not.
func TestUploadsHaveTheirOwnDoor(t *testing.T) {
	testdb.Reset(t)
	owner := signIn(t, testdb.Store(t, testdb.Owner(t), "uploads", "{}"), "synthetic-uploads")
	h := newApp(t, map[string]string{"ASSET_DIR": t.TempDir()}, compose.Extensions{}).Server.Handler()
	for _, c := range []struct {
		name, path string
		size       int
		headers    map[string]string
		code       int
		want       string
	}{
		{"nobody", "/v1/admin/assets", 10, nil, 401, "NOT_AUTHENTICATED"},
		{"a cookie without its token", "/v1/admin/assets", 10, map[string]string{"Cookie": "sr_admin=synthetic-uploads"}, 403, "CSRF_INVALID"},
		{"larger than the common limit", "/v1/admin/assets", 3 << 20, owner, 415, "could not decode image"}, // past every check, and through the image program: it is no picture
		{"too large", "/v1/admin/assets", 11 << 20, owner, 413, "max 10MB"},
		{"another route", "/v1/admin/products", 3 << 20, owner, 413, "PAYLOAD_TOO_LARGE"},
	} {
		body, kind := image(t, c.size)
		r := httptest.NewRequest(http.MethodPost, "http://shop.invalid"+c.path, bytes.NewReader(body))
		r.Header.Set("Content-Type", kind)
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.code || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s: %d %s, want %d %s", c.name, w.Code, w.Body, c.code, c.want)
		}
	}
}

// A change by staff shows in the shop with the next request, although stores are cached.
func TestSettingsShowAtOnce(t *testing.T) {
	testdb.Reset(t)
	owner := signIn(t, testdb.Store(t, testdb.Owner(t), "shown", `{"published":true}`), "synthetic-shown")
	h, shop := newApp(t, nil, compose.Extensions{}).Server.Handler(), map[string]string{"X-Store-Slug": "shown"}
	if code, body, _ := answer(h, "GET", "/v1/shop/config", shop); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	r := httptest.NewRequest("PATCH", "http://shop.invalid/v1/admin/settings/google", strings.NewReader(`{"clientId":"just-set"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", owner["Authorization"])
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if _, body, _ := answer(h, "GET", "/v1/shop/config", shop); !strings.Contains(body, "just-set") {
		t.Errorf("the shop still shows %s", body)
	}
}
