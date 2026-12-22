package compose_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jobs"
	"github.com/Orthic-Labs/sellright/engine/internal/migrations"
	"github.com/Orthic-Labs/sellright/engine/internal/operator"
	"github.com/Orthic-Labs/sellright/engine/internal/server"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func reply(body string) server.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		w.Header().Set("Cache-Control", "public, max-age=60")
		w.Header().Set("Access-Control-Allow-Origin", "https://route.example")
		_, err := io.WriteString(w, body)
		return err
	}
}

func mounting(m compose.Mounted) compose.Extensions {
	return compose.Extensions{Mount: func(context.Context, compose.Parts) (compose.Mounted, error) { return m, nil }}
}

func send(h http.Handler, method, path string, body io.Reader, head ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, body)
	for i := 0; i+1 < len(head); i += 2 {
		r.Header.Set(head[i], head[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestAPluginAddsRoutes(t *testing.T) {
	var parts compose.Parts
	app := newApp(t, nil, compose.Extensions{Mount: func(_ context.Context, p compose.Parts) (compose.Mounted, error) {
		parts = p
		return compose.Mounted{Routes: map[string]server.Handler{
			"GET /v1/thing/{id}": func(w http.ResponseWriter, r *http.Request) error {
				_, err := io.WriteString(w, "thing "+r.PathValue("id"))
				return err
			},
			"* /outside/path": reply("any method"),
			"GET /v1/refused": func(http.ResponseWriter, *http.Request) error { return httpx.NewError(418, "", "no tea") },
			"GET /v1/catalog": reply("cached"),
		}}, nil
	}})
	h := app.Server.Handler()
	for _, c := range []struct {
		method, path string
		status       int
		body         string
	}{{"GET", "/v1/thing/7", 200, "thing 7"}, {"DELETE", "/outside/path", 200, "any method"}, {"PATCH", "/outside/path", 200, "any method"}, {"GET", "/v1/refused", 418, `"message":"no tea"`}} {
		if w := send(h, c.method, c.path, nil); w.Code != c.status || !strings.Contains(w.Body.String(), c.body) {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
	// The parts are those of the server, and Self answers as the server does from outside.
	if w := send(parts.Self, "GET", "/v1/thing/8", nil); w.Body.String() != "thing 8" || w.Header().Get("X-Request-Id") == "" || parts.Licences == nil || parts.Shopper == nil || parts.Config.Lookup == nil {
		t.Errorf("self: %d %s", w.Code, w.Body)
	}
}

func TestAPluginCannotTakeARoute(t *testing.T) {
	for _, routes := range []map[string]server.Handler{
		{"GET /v1/health": reply("")},
		{"* /v1/shop/checkout": reply("")},
		{"POST /v1/shop/orders/{other}/pay": reply("")},
		{"GET /v1/thing/{a}": reply(""), "GET /v1/thing/{b}": reply("")},
		{"* /v1/thing": reply(""), "GET /v1/thing": reply("")},
		{"/v1/thing": reply("")},
		{"GET /v1/thing": nil},
	} {
		cfg, err := settings(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		app, err := compose.New(t.Context(), cfg, testdb.Open(t, "4"), quiet, mounting(compose.Mounted{Routes: routes}))
		if err == nil {
			app.Close(context.Background())
			t.Errorf("%v was mounted", slices.Collect(func(yield func(string) bool) {
				for k := range routes {
					yield(k)
				}
			}))
		}
	}
}

func TestAPluginsMiddlewareRunsAfterTheGuards(t *testing.T) {
	var order []string
	mark := func(name string) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	h := newApp(t, nil, mounting(compose.Mounted{Surface: server.Surface{Wrap: []func(http.Handler) http.Handler{mark("first"), mark("second")}},
		Routes: map[string]server.Handler{"POST /v1/shop/thing": reply("ok")}})).Server.Handler()
	send(h, "GET", "/nowhere", nil)
	if !slices.Equal(order, []string{"first", "second"}) {
		t.Errorf("order %v", order)
	}
	order = nil
	// A browser request with the customer's cookie and no CSRF token is refused before the plugin sees it.
	if w := send(h, "POST", "/v1/shop/thing", nil, "Cookie", "sr_cust=x", "Origin", "https://elsewhere.example"); w.Code != 403 || len(order) != 0 {
		t.Errorf("refused request reached the plugin: %d %v", w.Code, order)
	}
}

func TestAPluginsCORSAnswerReplacesTheEngines(t *testing.T) {
	age := 600
	h := newApp(t, nil, mounting(compose.Mounted{Routes: map[string]server.Handler{"* /feed/latest.json": reply("feed")},
		Surface: server.Surface{CORS: []server.CORSPolicy{{Path: "/feed/latest.json", Origins: []string{"https://a.example", "app://localhost"}, Loopback: true, MissingOrigin: "*",
			FallbackOrigin: "https://a.example", Methods: []string{"GET", "OPTIONS"}, Headers: []string{"Content-Type", "Authorization"}, MaxAge: &age, Preflight: true}}}})).Server.Handler()
	for _, c := range []struct{ origin, allowed string }{{"", "*"}, {"app://localhost", "app://localhost"}, {"http://127.0.0.1:5173", "http://127.0.0.1:5173"}, {"https://b.example", "https://a.example"}} {
		for method, status := range map[string]int{"GET": 200, "OPTIONS": 204} {
			var head []string
			if c.origin != "" {
				head = []string{"Origin", c.origin}
			}
			w := send(h, method, "/feed/latest.json", nil, head...)
			got := w.Header()
			if w.Code != status || got.Get("Access-Control-Allow-Origin") != c.allowed || got.Get("Access-Control-Allow-Methods") != "GET, OPTIONS" ||
				got.Get("Access-Control-Max-Age") != "600" || got.Get("Vary") != "Origin" || got.Get("Access-Control-Allow-Credentials") != "" {
				t.Errorf("%s from %q: %d %v", method, c.origin, w.Code, got)
			}
		}
	}
}

func TestAPluginsStreamedUpload(t *testing.T) {
	read := func(all bool) server.Handler {
		return func(w http.ResponseWriter, r *http.Request) error {
			var n int64
			if all {
				var err error
				if n, err = io.Copy(io.Discard, r.Body); err != nil {
					w.WriteHeader(599) // a route cannot answer an overflow with anything else
					return nil
				}
			}
			_, err := io.WriteString(w, strconv.FormatInt(n, 10))
			return err
		}
	}
	h := newApp(t, map[string]string{"API_BODY_LIMIT_BYTES": "1024"}, mounting(compose.Mounted{Routes: map[string]server.Handler{"PUT /up/part/{n}": read(true), "PUT /up/skip/{n}": read(false)},
		Surface: server.Surface{BodyLimits: []server.BodyLimit{{Prefix: "/up/part/", Max: 4096}, {Prefix: "/up/skip/", Max: 4096}}}})).Server.Handler()
	big := func(n int) io.Reader { return strings.NewReader(strings.Repeat("x", n)) }
	for _, c := range []struct {
		method, path string
		body         io.Reader
		status       int
		want         string
	}{
		{"PUT", "/up/part/1", big(4096), 200, "4096"},
		{"PUT", "/up/part/1", big(4097), 413, "PAYLOAD_TOO_LARGE"},
		{"PUT", "/up/part/1", io.MultiReader(big(5000)), 413, "request body too large"}, // no Content-Length
		{"PUT", "/up/skip/1", big(10), 400, "invalid request body length"},
		{"POST", "/up/part/1", big(2000), 413, ""},
		{"PUT", "/up/part/x", big(2000), 413, ""},
	} {
		if w := send(h, c.method, c.path, c.body, "Content-Type", "application/octet-stream"); w.Code != c.status || !strings.Contains(w.Body.String(), c.want) {
			t.Errorf("%s %s: %d %s", c.method, c.path, w.Code, w.Body)
		}
	}
}

func TestAPluginsCacheableRoute(t *testing.T) {
	h := newApp(t, map[string]string{"APPS_LICENSE_HEADER": "X-Seat"}, mounting(compose.Mounted{
		Routes:  map[string]server.Handler{"GET /v1/releases/channel.json": reply("a"), "GET /v1/releases/other.json": reply("b"), "GET /v1/releases/prices": reply("c")},
		Surface: server.Surface{Cacheable: []httpx.Cacheable{{Path: "/v1/releases/channel.json"}, {Path: "/v1/releases/prices"}}}})).Server.Handler()
	const private = "private, no-store"
	for _, c := range []struct {
		path, header, want string
	}{{"/v1/releases/channel.json", "", "public, max-age=60"}, {"/v1/releases/channel.json", "Cookie", private}, {"/v1/releases/channel.json", "X-Seat", private},
		{"/v1/releases/channel.json", "X-Store-Slug", private}, {"/v1/releases/other.json", "", private}, {"/v1/releases/prices", "", private}} {
		var head []string
		if c.header != "" {
			head = []string{c.header, "v"}
		}
		if got := send(h, "GET", c.path, nil, head...).Header().Get("Cache-Control"); got != c.want {
			t.Errorf("%s with %q: %q", c.path, c.header, got)
		}
	}
}

func TestAPluginsSurfaceIsChecked(t *testing.T) {
	for _, s := range []server.Surface{
		{CORS: []server.CORSPolicy{{Path: "/v1/shop/checkout"}}},
		{CORS: []server.CORSPolicy{{Path: "/a/*"}}},
		{CORS: []server.CORSPolicy{{Path: "/a"}, {Path: "/a"}}},
		{BodyLimits: []server.BodyLimit{{Prefix: "/v1/admin/x/", Max: 1}}},
		{BodyLimits: []server.BodyLimit{{Prefix: "/up", Max: 1}}},
		{BodyLimits: []server.BodyLimit{{Prefix: "/up/", Max: 0}}},
	} {
		cfg, err := settings(t, nil)
		if err != nil {
			t.Fatal(err)
		}
		if app, err := compose.New(t.Context(), cfg, testdb.Open(t, "4"), quiet, mounting(compose.Mounted{Surface: s})); err == nil {
			app.Close(context.Background())
			t.Errorf("accepted %+v", s)
		}
	}
}

func TestAPluginsJobsRunInTheWorker(t *testing.T) {
	testdb.Reset(t)
	cfg, err := settings(t, map[string]string{"JOBS_ENABLED": "1"})
	if err != nil {
		t.Fatal(err)
	}
	w, err := compose.NewWorker(t.Context(), cfg, testdb.Open(t, "4"), quiet, mounting(compose.Mounted{Jobs: []jobs.Job{{Name: "synthetic:pass", Lease: "plugin:synthetic:pass", Every: 3600e9, Run: func(context.Context) error { return nil }}}}))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { w.Stop(context.Background()); w.Close(context.Background()) }()
	if names := w.Scheduler.Names(); names[len(names)-1] != "synthetic:pass" {
		t.Errorf("jobs %v", names)
	}
}

func TestAPluginsMigrationTrack(t *testing.T) {
	_, ownerURL := testdb.Env(t)
	owner, ctx := testdb.Owner(t), t.Context()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"meta/_journal.json": `{"entries":[{"tag":"0000_a","when":1},{"tag":"0001_b","when":2}]}`,
		"0000_a.sql":         "CREATE TABLE synthetic_plugin.thing (n int);",
		"0001_b.sql":         "ALTER TABLE synthetic_plugin.thing ADD COLUMN m int;\n--> statement-breakpoint\nGRANT USAGE ON SCHEMA synthetic_plugin TO sellright_app; GRANT SELECT ON synthetic_plugin.__journal TO sellright_app;",
	} {
		if err := os.MkdirAll(dir+"/meta", 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dir+"/"+name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	track := migrations.Track{Name: "synthetic", Dir: dir, Schema: "synthetic_plugin", Table: "__journal"}
	drop := func() { _, _ = owner.Exec(context.Background(), "DROP SCHEMA IF EXISTS synthetic_plugin CASCADE") }
	drop()
	t.Cleanup(drop)
	cfg, err := settings(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	start := func() error {
		app, err := compose.New(ctx, cfg, testdb.Open(t, "4"), quiet, compose.Extensions{Tracks: []migrations.Track{track}})
		if err == nil {
			app.Close(context.Background())
		}
		return err
	}
	if err := start(); err == nil || !strings.Contains(err.Error(), "synthetic") {
		t.Fatalf("served an unmigrated track: %v", err)
	}
	for _, want := range []int{2, 0} {
		done, err := operator.MigrateTracks(ctx, ownerURL, []migrations.Track{track}, func(string) {})
		if err != nil || len(done) != 1 || len(done[0].Pending) != want {
			t.Fatalf("%v %v", done, err)
		}
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	other := migrations.Track{Schema: "synthetic_plugin", Table: "__absent"}
	for _, c := range []struct {
		expected, other migrations.Track
		rows            int64
	}{{other, track, 2}, {track, other, 0}, {other, other, 0}} {
		if n, err := operator.LedgerRows(ctx, ownerURL, c.expected, c.other); err != nil || n != c.rows {
			t.Errorf("%s without %s: %d %v", c.other.Table, c.expected.Table, n, err)
		}
	}
}
