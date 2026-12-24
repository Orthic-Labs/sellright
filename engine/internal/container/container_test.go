package container

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/dbroles"
	"github.com/Orthic-Labs/sellright/engine/internal/edge"
)

func TestInit(t *testing.T) {
	dir := t.TempDir()
	var out bytes.Buffer
	if err := initialize([]string{"--domain", "admin.shop.io", "--storefront", "shop.io"}, dir, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	read := func(name string) map[string]string {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return config.ParseEnvFile(string(raw))
	}
	values := read("sellright.env")
	get := func(name string) (string, bool) { v, set := values[name]; return v, set }
	if c, err := config.FromLookup(get); err != nil || !c.Production() {
		t.Fatal(err)
	}
	if front, on, err := edge.ConfigFrom(get); err != nil || !on || front.TLS || len(front.Storefronts) != 1 {
		t.Fatal(front, on, err)
	}
	database := read("database.env")
	for _, address := range []string{values["DATABASE_URL"], database["OWNER_DATABASE_URL"]} {
		if _, err := dbroles.Password("x", address); err != nil {
			t.Fatal(err)
		}
	}
	for name := range database {
		if _, leaked := values[name]; leaked {
			t.Fatalf("the service sees %s", name)
		}
	}
	if err := initialize([]string{"--domain", "admin.shop.io"}, dir, &out, io.Discard); err == nil || !strings.Contains(err.Error(), "already there") {
		t.Fatalf("a second run: %v", err)
	}
}

// The example has a proxy in front of the engine and the storefront beside it: the engine's own public routes answer on both
// domains there too, and every other path of the shop's domain is the storefront's.
func TestInitRoutesBothDomains(t *testing.T) {
	dir := t.TempDir()
	if err := initialize([]string{"--domain", "admin.shop.io", "--storefront", "shop.io"}, dir, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "sellright.env"))
	if err != nil {
		t.Fatal(err)
	}
	values := config.ParseEnvFile(string(raw))
	front, on, err := edge.ConfigFrom(func(name string) (string, bool) { v, set := values[name]; return v, set })
	if err != nil || !on {
		t.Fatal(on, err)
	}
	says := func(who string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, who) })
	}
	shop := httptest.NewServer(says("storefront"))
	defer shop.Close()
	if front.Upstream, err = url.Parse(shop.URL); err != nil { // in the example it is the storefront service
		t.Fatal(err)
	}
	e, err := edge.New(front, says("engine"), nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ask := func(method, host, path string) string {
		w := httptest.NewRecorder()
		e.Handler().ServeHTTP(w, httptest.NewRequest(method, "http://"+host+path, nil))
		return w.Body.String()
	}
	for _, host := range []string{"admin.shop.io", "shop.io"} {
		for _, route := range [][2]string{{"GET", "/releases/latest.json"}, {"GET", "/.well-known/apple-app-site-association"}, {"POST", "/api/licenses/activate"}, {"GET", "/v1/health"}} {
			if got := ask(route[0], host, route[1]); got != "engine" {
				t.Errorf("%s %s%s: %q", route[0], host, route[1], got)
			}
		}
	}
	if got := ask("GET", "shop.io", "/api/session/"); got != "storefront" {
		t.Errorf("the storefront's own path: %q", got)
	}
}
