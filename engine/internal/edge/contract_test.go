package edge_test

// The public side in front of the engine's real API: what each name answers, with its status, type and shape.

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const (
	adminHost = "admin.example.com"
	shopHost  = "shop.example.com"
	appFile   = "/.well-known/apple-app-site-association"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func engine(t *testing.T, extra map[string]string) http.Handler {
	t.Helper()
	database, _ := testdb.Env(t)
	env := map[string]string{"NODE_ENV": "test", "DATABASE_URL": database, "RATE_LIMIT_BACKEND": "memory"}
	for k, v := range extra {
		env[k] = v
	}
	cfg, err := config.FromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	app, err := compose.New(t.Context(), cfg, testdb.Open(t, "4"), quiet, compose.Extensions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { app.Close(context.Background()) })
	return app.Server.Handler()
}

// front is the edge in front of api, with a storefront that says what reached it.
func front(t *testing.T, api http.Handler, tls bool) http.Handler {
	t.Helper()
	shop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "storefront "+r.Method+" "+r.URL.Path)
	}))
	t.Cleanup(shop.Close)
	upstream, err := url.Parse(shop.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.webp"), []byte("picture"), 0o644); err != nil {
		t.Fatal(err)
	}
	admin := fstest.MapFS{"index.html": {Data: []byte("<html>admin</html>")}}
	e, err := edge.New(edge.Config{Domain: adminHost, Storefronts: []string{shopHost}, Upstream: upstream, TLS: tls, AssetDir: dir}, api, admin, quiet)
	if err != nil {
		t.Fatal(err)
	}
	return e.Handler()
}

type expected struct {
	method, path, body string
	headers            map[string]string
	status             int
	kind               string // the start of Content-Type
	contains           string
}

func check(t *testing.T, h http.Handler, host string, cases []expected) {
	t.Helper()
	for _, c := range cases {
		r := httptest.NewRequest(c.method, "http://"+host+c.path, strings.NewReader(c.body))
		r.RemoteAddr = "198.51.100.7:4000"
		if c.body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		kind, got := w.Header().Get("Content-Type"), w.Body.String()
		if w.Code != c.status || !strings.HasPrefix(kind, c.kind) || !strings.Contains(got, c.contains) {
			t.Errorf("%s %s%s: %d %q %q, want %d %q containing %q", c.method, host, c.path, w.Code, kind, got, c.status, c.kind, c.contains)
		}
		if c.kind == jsonType && c.method != http.MethodHead && !json.Valid(w.Body.Bytes()) {
			t.Errorf("%s %s%s: not JSON: %q", c.method, host, c.path, got)
		}
	}
}

const jsonType, html = "application/json", "text/html"

// ownRoutes are what both names answer: the engine's own results, its refusals included, never a page.
var ownRoutes = []expected{
	{method: "GET", path: "/v1/health", status: 200, kind: jsonType, contains: `"status":"ok"`},
	{method: "GET", path: "/v1/no-such-route", status: 404, kind: "text/plain", contains: "404 Not Found"},
	{method: "POST", path: "/api/licenses/activate", body: `{}`, status: 400, kind: jsonType, contains: `"error"`},
	{method: "POST", path: "/api/licenses/refresh", body: `{}`, status: 400, kind: jsonType, contains: `"error"`},
	{method: "POST", path: "/api/licenses/deactivate", body: `{}`, status: 400, kind: jsonType, contains: `"error"`},
	{method: "POST", path: "/api/licenses/trial", body: `{}`, status: 400, kind: jsonType, contains: `"error"`},
	{method: "GET", path: "/releases/latest.json", status: 401, kind: jsonType, contains: `"message":"Missing activation token"`},
	{method: "HEAD", path: "/releases/latest.json", status: 401, kind: jsonType},
	{method: "GET", path: "/releases/latest.json", headers: map[string]string{"Authorization": "Bearer t"}, status: 400, kind: jsonType, contains: `"message":"Missing app identifier"`},
	{method: "GET", path: appFile, status: 200, kind: jsonType, contains: `{"webcredentials":{"apps":["ABCDE12345.com.example.app"]}}`},
	{method: "HEAD", path: appFile, status: 200, kind: jsonType},
	{method: "GET", path: "/assets/a.webp", status: 200, kind: "image/webp", contains: "picture"},
	{method: "GET", path: "/assets/none.webp", status: 404, kind: "text/plain", contains: "Not found"},
}

// others are paths beside the engine's own, and methods its routes do not have.
var others = []struct{ method, path string }{
	{"GET", "/"},
	{"GET", "/api/session/"},
	{"GET", "/api/live/shop-catalog/"},
	{"POST", "/api/newsletter-signup/"},
	{"POST", "/api/analytics/events/"},
	{"GET", "/api/licenses/activate"},
	{"POST", "/api/licenses/activate/"},
	{"POST", "/api/licenses"},
	{"GET", "/releases/"},
	{"GET", "/releases/patches.json"},
	{"POST", "/releases/latest.json"},
	{"GET", "/.well-known/apple-developer-merchantid-domain-association"},
	{"GET", "/.well-known/security.txt"},
	{"POST", appFile},
}

func TestContract(t *testing.T) {
	api := engine(t, map[string]string{"AASA_APP_IDS": "ABCDE12345.com.example.app"})
	for name, tls := range map[string]bool{"https here": true, "behind a proxy": false} {
		t.Run(name, func(t *testing.T) {
			h := front(t, api, tls)
			check(t, h, adminHost, ownRoutes)
			check(t, h, shopHost, ownRoutes)
			for _, o := range others {
				check(t, h, shopHost, []expected{{method: o.method, path: o.path, status: 200, kind: html, contains: "storefront " + o.method + " " + o.path}})
				admin := expected{method: o.method, path: o.path, status: 200, kind: html, contains: "<html>admin</html>"}
				if o.method != "GET" {
					admin.status, admin.kind, admin.contains = 405, "text/plain", "Method not allowed"
				}
				check(t, h, adminHost, []expected{admin})
			}
		})
	}
	// A proxy that does not pass the name on, and the machine itself, are not a storefront: the engine's routes still answer.
	check(t, front(t, api, false), "127.0.0.1:3300", ownRoutes)
}

// Without an app id there is no file to serve, and that is said as the API says it, on both names.
func TestNoAppFile(t *testing.T) {
	h := front(t, engine(t, nil), false)
	for _, host := range []string{adminHost, shopHost} {
		check(t, h, host, []expected{{method: "GET", path: appFile, status: 404, kind: jsonType, contains: `"code":"NOT_FOUND"`}})
	}
}

// A route added to the engine outside /v1 must be given to the edge as well, or an installation would answer it with a page.
func TestEveryPublicRouteOfTheAPIReachesIt(t *testing.T) {
	raw, err := os.ReadFile("../server/routes.json")
	if err != nil {
		t.Fatal(err)
	}
	var table []struct{ Method, Path string }
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	var outside []string
	for _, r := range table {
		if !strings.HasPrefix(r.Path, "/v1/") {
			outside = append(outside, r.Method+" "+r.Path)
		}
	}
	reached := ""
	h := front(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = r.Method + " " + r.URL.Path }), false)
	for _, route := range outside {
		method, path, _ := strings.Cut(route, " ")
		for _, host := range []string{adminHost, shopHost} {
			reached = ""
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "http://"+host+path, nil))
			if reached != route {
				t.Errorf("%s on %s does not reach the API", route, host)
			}
		}
	}
	if !slices.Contains(outside, "GET /releases/latest.json") {
		t.Fatal("the route table was not read")
	}
}

// A browser's preflight goes to the API, which owns the CORS answer of these paths.
func TestPreflightGoesWithItsRoute(t *testing.T) {
	reached := false
	h := front(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reached = true }), false)
	for method, want := range map[string]bool{"POST": true, "PUT": false} {
		reached = false
		r := httptest.NewRequest("OPTIONS", "http://"+shopHost+"/api/licenses/activate", nil)
		r.Header.Set("Access-Control-Request-Method", method)
		h.ServeHTTP(httptest.NewRecorder(), r)
		if reached != want {
			t.Errorf("preflight for %s reached the API: %v", method, reached)
		}
	}
}
