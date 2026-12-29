// Package content serves the shopper-facing reads that are not products: runtime config, store identity, blog, shipping
// methods, sitemaps, robots.txt, JSON-LD, the cache version and the landing pages of e-mailed links. Product JSON-LD and the
// cache version depend on stock and are computed from the tables on every request.
package content

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
)

type Store = stores.Store

// Published is false only when the owner has explicitly kept the store closed.
func Published(config json.RawMessage) bool {
	return jsval.Get(jsval.Parse(config), "published") != false
}

// Selling reports whether the store sells. Only an explicit false says that it does not.
func Selling(config json.RawMessage) bool { return jsval.Get(jsval.Parse(config), "selling") != false }

// Portfolio reports whether a site is one of galleries: it says so, or it sells nothing. A portfolio may sell prints.
func Portfolio(config json.RawMessage) bool {
	return !Selling(config) || jsval.Get(jsval.Parse(config), "portfolio") == true
}

// CanView reports whether a request may see the store: it is published, or token is its preview token. Only the token's
// SHA-256 is stored.
func CanView(config json.RawMessage, token string) bool {
	if Published(config) {
		return true
	}
	stored, _ := jsval.Text(jsval.Get(jsval.Parse(config), "previewTokenHash"))
	if token == "" || stored == "" {
		return false
	}
	want := make([]byte, 0, sha256.Size) // the source's decoder stops at the first character that is not hexadecimal
	for i := 0; i+1 < len(stored); i += 2 {
		b, err := hex.DecodeString(stored[i : i+2])
		if err != nil {
			break
		}
		want = append(want, b...)
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(want, got[:]) == 1
}

const previewCookie = "sr_preview_token"

func previewCookieValue(r *http.Request) string {
	h, _ := auth.Header(r, "Cookie")
	for part := range strings.SplitSeq(h, ";") {
		name, raw, ok := strings.Cut(part, "=")
		if !ok || jsnum.Trim(name) != previewCookie {
			continue
		}
		raw = jsnum.Trim(raw)
		if v, err := url.PathUnescape(raw); err == nil && utf8.ValidString(v) {
			return v
		}
		return raw
	}
	return ""
}

// linkToken is a preview token named by the request itself; a preview link carries it.
func linkToken(r *http.Request) string {
	if v, _ := auth.Header(r, "X-Preview-Token"); v != "" {
		return v
	}
	return shopreq.ReadQuery(r).First("preview_token")
}

func previewToken(r *http.Request) string {
	if t := linkToken(r); t != "" {
		return t
	}
	return previewCookieValue(r)
}

// errNotPublished reads exactly like an unknown store.
var errNotPublished = &stores.RoutingError{Message: "store not found"}

// PublishGate answers 404 on every /v1/shop route of an unpublished store unless the request carries its preview token. It
// belongs right before routing, inside the CSRF guard. /v1/shop/config is exempt: a closed storefront still reads it. When no
// store matches, the route answers with its own routing error.
func PublishGate(storeFor func(*http.Request) (*Store, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			shop := r.URL.Path == "/v1/shop" || strings.HasPrefix(r.URL.Path, "/v1/shop/")
			if shop && r.Method != http.MethodOptions && r.URL.Path != "/v1/shop/config" {
				if st, err := storeFor(r); err == nil && !Published(st.Config) {
					httpx.KeepPrivate(r) // what a preview shows is for its holder, however the token came
					if !CanView(st.Config, previewToken(r)) {
						httpx.WriteError(w, r, httpx.NewError(http.StatusNotFound, "NOT_FOUND", errNotPublished.Message))
						return
					}
				}
			}
			next.ServeHTTP(w, r)
		})
	}
}
