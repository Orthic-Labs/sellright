package auth

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/stores"
)

const (
	plainPair = "sr_cust=plain; sr_cust_csrf=p"
	hostPair  = "__Host-sr_cust=host; __Host-sr_cust_csrf=h"
)

type seen struct {
	code, lookups int
	token         string
	csrf          bool
	set           []string
}

// through sends one request down the storefront's chain for a store with the given config.
func through(config string, fail error, headers map[string]string) seen {
	out := seen{}
	storeFor := func(*http.Request) (*stores.Store, error) {
		out.lookups++
		return &stores.Store{Config: json.RawMessage(config)}, fail
	}
	h := CustomerCookieScheme(storeFor)(ShopCSRF(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		out.token, out.csrf = CustomerToken(r), CustomerCSRFValid(r)
		Config{}.SetCustomerCookies(w, r, "T", "C", 9)
		ClearCustomerCookies(w, r)
	})))
	r := httptest.NewRequest("POST", "/v1/shop/thing", nil)
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	out.code, out.set = w.Code, w.Header()["Set-Cookie"]
	return out
}

func TestCustomerCookieScheme(t *testing.T) {
	on, off := `{"auth":{"hostCookie":true}}`, `{"auth":{"hostCookie":"true"}}`
	plainSet := []string{"sr_cust=T; HttpOnly; Path=/; Max-Age=9; SameSite=Lax", "sr_cust_csrf=C; Path=/; Max-Age=9; SameSite=Lax",
		"sr_cust=; HttpOnly; Path=/; Max-Age=0; SameSite=Lax", "sr_cust_csrf=; Path=/; Max-Age=0; SameSite=Lax"}
	hostSet := []string{"__Host-sr_cust=T; HttpOnly; Path=/; Max-Age=9; SameSite=Lax; Secure", "__Host-sr_cust_csrf=C; Path=/; Max-Age=9; SameSite=Lax; Secure",
		"__Host-sr_cust=; HttpOnly; Path=/; Max-Age=0; SameSite=Lax; Secure", "__Host-sr_cust_csrf=; Path=/; Max-Age=0; SameSite=Lax; Secure"}
	for _, c := range []struct {
		name, config, cookie, csrf string
		code                       int
		token                      string
		valid                      bool
	}{
		{"off, plain", off, plainPair, "p", 200, "plain", true},
		{"off, no header", off, plainPair, "", 403, "", false},
		{"off ignores host names", off, hostPair, "", 200, "", false},
		{"off, both", off, plainPair + "; " + hostPair, "p", 200, "plain", true},
		{"on, host", on, hostPair, "h", 200, "host", true},
		{"on, no header", on, hostPair, "", 403, "", false},
		{"on, planted plain cookie", on, plainPair, "", 200, "", false},
		{"on, planted plain cookie and its csrf", on, plainPair, "p", 200, "", false},
		{"on, both", on, plainPair + "; " + hostPair, "h", 200, "host", true},
		{"on, plain csrf does not count", on, plainPair + "; " + hostPair, "p", 403, "", false},
		{"on, last of two wins", on, "__Host-sr_cust=first; " + hostPair, "h", 200, "host", true},
		{"on, padded name is another cookie", on, hostPair + "; \u00a0__Host-sr_cust=planted", "h", 200, "host", true},
	} {
		got := through(c.config, nil, map[string]string{"Cookie": c.cookie, "X-Csrf-Token": c.csrf})
		if got.code != c.code || got.token != c.token || got.csrf != c.valid {
			t.Errorf("%s: %+v", c.name, got)
		}
		want := plainSet
		if c.config == on {
			want = hostSet
		}
		if c.code == 200 && (!slices.Equal(got.set, want) || got.lookups != 1) {
			t.Errorf("%s: %d lookups, set %q", c.name, got.lookups, got.set)
		}
	}
	if got := through(on, nil, map[string]string{"Authorization": "Bearer b", "Cookie": plainPair}); got.code != 200 || got.token != "b" || !got.csrf {
		t.Errorf("bearer: %+v", got)
	}
	if got := through(on, errors.New("database"), map[string]string{"Cookie": plainPair + "; " + hostPair}); got.token != "" || got.csrf || got.set != nil {
		t.Errorf("unreadable store: %+v", got)
	}
	if got := through(on, &stores.RoutingError{Message: "x"}, map[string]string{"Cookie": plainPair, "X-Csrf-Token": "p"}); got.token != "plain" {
		t.Errorf("no store: %+v", got)
	}
}
