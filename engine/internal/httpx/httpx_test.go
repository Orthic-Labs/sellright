package httpx

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestPanicBecomesTheErrorEnvelope(t *testing.T) {
	h := RequestIDs(Recover(quiet)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic("secret detail") })))
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Set("X-Request-Id", "abc")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 500 || w.Body.String() != `{"error":{"code":"INTERNAL_ERROR","message":"internal error","requestId":"abc"}}` {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

func TestPanicAfterTheResponseStartedAborts(t *testing.T) {
	h := Recover(quiet)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("half")); panic("x") }))
	defer func() {
		if recover() != http.ErrAbortHandler {
			t.Fatal("a half-written response must abort the connection")
		}
	}()
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
}

func TestFailMapsErrors(t *testing.T) {
	cases := []struct {
		name, method string
		err          error
		status       int
		code, retry  string
	}{
		{"known", "POST", NewError(409, "BUSY", "busy"), 409, "BUSY", ""},
		{"derived code", "GET", NewError(400, "", "Order is not refundable!"), 400, "ORDER_IS_NOT_REFUNDABLE", ""},
		{"routing", "GET", &stores.RoutingError{Message: "unknown store: x"}, 404, "NOT_FOUND", ""},
		{"busy read may retry", "GET", tenancy.ErrPoolBusy, 503, "SERVICE_BUSY", "2"},
		{"busy write must not", "POST", tenancy.ErrPoolBusy, 503, "SERVICE_BUSY", ""},
		{"unknown is hidden", "GET", errors.New("password=hunter2"), 500, "INTERNAL_ERROR", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			Fail(w, httptest.NewRequest(c.method, "/", nil), quiet, false, c.err)
			if w.Code != c.status || !strings.Contains(w.Body.String(), `"code":"`+c.code+`"`) || w.Header().Get("Retry-After") != c.retry || strings.Contains(w.Body.String(), "hunter2") {
				t.Fatalf("%d retry=%q %s", w.Code, w.Header().Get("Retry-After"), w.Body)
			}
		})
	}
}

func TestCachePolicyFailsClosed(t *testing.T) {
	cases := []struct {
		name, method, path, slug, set, want string
		status                              int
	}{
		{"no header", "GET", "/v1/shop/cart", "", "", NoStore, 200},
		{"public is overridden", "GET", "/v1/shop/products", "", "public, max-age=60", NoStore, 200},
		{"reviewed path keeps its value", "GET", "/v1/shop/seo/robots.txt", "", "public, max-age=60", "public, max-age=60", 200},
		{"reviewed path, error status", "GET", "/v1/shop/seo/robots.txt", "", "public, max-age=60", NoStore, 404},
		{"reviewed path, POST", "POST", "/v1/shop/seo/robots.txt", "", "public, max-age=60", NoStore, 200},
		{"reviewed path, tenant header", "GET", "/v1/shop/seo/robots.txt", "x", "public, max-age=60", NoStore, 200},
		{"strict no-store is kept verbatim", "GET", "/x", "", "no-cache, no-store, must-revalidate", "no-cache, no-store, must-revalidate", 200},
		{"no-store with a grant is replaced", "GET", "/x", "", "no-store, max-age=5", NoStore, 200},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := CachePolicy(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if c.set != "" {
					w.Header().Set("Cache-Control", c.set)
				}
				w.Header().Set("Cache-Tag", "t")
				w.WriteHeader(c.status)
			}))
			r := httptest.NewRequest(c.method, c.path, nil)
			if c.slug != "" {
				r.Header.Set("X-Store-Slug", c.slug)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if got := w.Header().Get("Cache-Control"); got != c.want || w.Header().Get("Cache-Tag") != "" {
				t.Fatalf("cache-control %q (want %q), cache-tag %q", got, c.want, w.Header().Get("Cache-Tag"))
			}
		})
	}
}

func TestNoSharedCacheKeepsAPrivateAnswer(t *testing.T) {
	w := httptest.NewRecorder()
	CachePolicy(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		KeepPrivate(r)
		w.Header().Set("Cache-Control", "public, max-age=300")
		w.Header().Set("Cdn-Cache-Control", "max-age=300")
		_, _ = w.Write([]byte("a preview"))
	})).ServeHTTP(w, httptest.NewRequest("GET", "/v1/shop/seo/robots.txt", nil))
	if h := w.Header(); h.Get("Cache-Control") != NoStore || h.Get("Cdn-Cache-Control") != "" {
		t.Fatalf("%v", h)
	}
	KeepPrivate(httptest.NewRequest("GET", "/", nil)) // without the policy around it: nothing to mark
}

func TestTooManyNamesTheWaitInTheHeader(t *testing.T) {
	w := httptest.NewRecorder()
	WriteError(w, httptest.NewRequest("GET", "/", nil), TooMany(42, "too many attempts — try again in 42s"))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "42" || !strings.Contains(w.Body.String(), `"RATE_LIMITED"`) {
		t.Errorf("%d, Retry-After %q, %s", w.Code, w.Header().Get("Retry-After"), w.Body)
	}
}
