package compose_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/policy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func settings(t *testing.T, extra map[string]string) (config.Config, error) {
	t.Helper()
	url, _ := testdb.Env(t)
	env := map[string]string{"NODE_ENV": "test", "DATABASE_URL": url, "RATE_LIMIT_BACKEND": "memory"}
	for k, v := range extra {
		env[k] = v
	}
	return config.FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
}

func newApp(t *testing.T, extra map[string]string, ext compose.Extensions) *compose.App {
	t.Helper()
	cfg, err := settings(t, extra)
	if err != nil {
		t.Fatal(err)
	}
	app, err := compose.New(t.Context(), cfg, testdb.Open(t, "4"), quiet, ext)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return app
}

func answer(h http.Handler, method, path string, headers map[string]string) (int, string, http.Header) {
	r := httptest.NewRequest(method, "http://shop.invalid"+path, nil)
	r.Header.Set("X-Request-Id", "t")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Header()
}

func post(h http.Handler, path, body string, headers map[string]string) (int, string, http.Header) {
	r := httptest.NewRequest("POST", "http://shop.invalid"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Header()
}

// local asks from the machine itself, without a proxy in between.
func local(h http.Handler, path string) (int, string, http.Header) {
	r := httptest.NewRequest("GET", "http://127.0.0.1"+path, nil)
	r.RemoteAddr = "127.0.0.1:4000"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w.Code, w.Body.String(), w.Header()
}

// Every route of the TypeScript app is there. One that is not ported says so; only a path that never existed is a 404.
func TestEveryRouteAnswers(t *testing.T) {
	app := newApp(t, nil, compose.Extensions{})
	h := app.Server.Handler()
	routes := app.Server.Routes()
	unserved := app.Server.Unserved()
	if len(routes) < 400 {
		t.Fatalf("%d routes, %d not ported", len(routes), len(unserved))
	}
	for _, r := range routes {
		path := strings.NewReplacer("*", "x").Replace(r.Path)
		for _, s := range strings.Split(path, "/") {
			if strings.HasPrefix(s, ":") {
				path = strings.Replace(path, s, "none", 1)
			}
		}
		code, body, _ := answer(h, r.Method, path, nil)
		missing := body == "404 Not Found"
		switch {
		case missing:
			t.Errorf("%s %s is not routed", r.Method, r.Path)
		case strings.HasPrefix(r.Path, "/v1/admin") && !r.Served && code != 401 && code != 501: // the guards come first
			t.Errorf("%s %s: %d %s", r.Method, r.Path, code, body)
		case !strings.HasPrefix(r.Path, "/v1/admin") && r.Served != (code != 501):
			t.Errorf("%s %s: served %t, answered %d %s", r.Method, r.Path, r.Served, code, body)
		}
	}
	code, body, head := answer(h, "GET", "/v1/setup/status", nil)
	if want := `{"error":{"code":"NOT_IMPLEMENTED","message":"this route is not served by this engine yet","requestId":"t"}}`; slices.Contains(unserved, "GET /v1/setup/status") &&
		(code != 501 || body != want || head.Get("Cache-Control") != "private, no-store") {
		t.Errorf("a route that is not ported: %d %s %v", code, body, head)
	}
	if code, body, _ := answer(h, "GET", "/v1/nowhere", nil); code != 404 || body != "404 Not Found" {
		t.Errorf("an unknown path: %d %s", code, body)
	}
	b, _ := json.Marshal(unserved)
	t.Logf("%d routes, %d served, not ported: %s", len(routes), len(routes)-len(unserved), b)
}

func TestGuardsRunBeforeRoutes(t *testing.T) {
	c := testdb.Owner(t)
	testdb.Store(t, c, "closed", `{"published":false}`)
	h := newApp(t, nil, compose.Extensions{}).Server.Handler()
	shop := map[string]string{"X-Store-Slug": "closed"}
	for _, c := range []struct {
		method, path string
		headers      map[string]string
		code         int
		want         string
	}{
		{"GET", "/v1/shop/catalog/products", shop, 404, "store not found"},
		{"GET", "/v1/shop/config", shop, 200, ""},
		{"POST", "/v1/shop/checkout", map[string]string{"X-Store-Slug": "closed", "Cookie": "sr_cust=x"}, 403, "CSRF_INVALID"},
		{"POST", "/v1/admin/orders/1/refund", nil, 401, "NOT_AUTHENTICATED"},
		{"POST", "/v1/admin/orders/1/refund", map[string]string{"Cookie": "sr_admin=x"}, 403, "CSRF_INVALID"},
		{"GET", "/v1/internal/metrics", nil, 404, "NOT_FOUND"},
	} {
		if code, body, _ := answer(h, c.method, c.path, c.headers); code != c.code || !strings.Contains(body, c.want) {
			t.Errorf("%s %s: %d %s, want %d %s", c.method, c.path, code, body, c.code, c.want)
		}
	}
}

// A broken GATEWAY_ACCOUNTS_JSON does not stop the start, as in the TypeScript engine: the engine says so once, without
// the value, and the store answers. Only what needs a configured account fails (gateway.Accounts, on use).
func TestStartsWithBrokenGatewayAccounts(t *testing.T) {
	for name, value := range map[string]string{"not JSON": `[{accountId:do-not-show}]`, "a profile that fails validation": `[{"securityKey":"do-not-show"}]`} {
		cfg, err := settings(t, map[string]string{"GATEWAY_ACCOUNTS_JSON": value})
		if err != nil {
			t.Fatal(err)
		}
		var said strings.Builder
		app, err := compose.New(t.Context(), cfg, testdb.Open(t, "4"), slog.New(slog.NewTextHandler(&said, nil)), compose.Extensions{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if code, body, _ := answer(app.Server.Handler(), "GET", "/v1/health", nil); code != 200 {
			t.Errorf("%s: health %d %s", name, code, body)
		}
		app.Close(context.Background())
		if log := said.String(); strings.Count(log, "GATEWAY_ACCOUNTS_JSON is not valid") != 1 || !strings.Contains(log, "level=WARN") || strings.Contains(log, "do-not-show") {
			t.Errorf("%s: logged %q", name, log)
		}
	}
}

func TestRefusesToStart(t *testing.T) {
	db := testdb.Open(t, "2")
	for name, env := range map[string]map[string]string{
		"JOBS_ENABLED":         {"JOBS_ENABLED": "1"},
		"SELLRIGHT_MASTER_KEY": {"SELLRIGHT_MASTER_KEY": "do-not-show"},
	} {
		cfg, err := settings(t, env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := compose.New(t.Context(), cfg, db, quiet, compose.Extensions{}); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "do-not-show") {
			t.Errorf("%s: %v", name, err)
		}
	}
	twice := compose.Extensions{Payment: []policy.Policy{policy.Default()}}
	cfg, err := settings(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := compose.New(t.Context(), cfg, db, quiet, twice); err == nil {
		t.Error("two policies of one name are accepted")
	}
}
