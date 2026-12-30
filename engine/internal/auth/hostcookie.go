package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
)

// A store with auth.hostCookie names its customer cookies __Host-sr_cust and __Host-sr_cust_csrf. A browser accepts that
// prefix only from the store's own host, over HTTPS, so a sibling subdomain cannot plant a session.
const hostPrefix = "__Host-"

type scheme int

const (
	schemePlain scheme = iota
	schemeHost
	schemeUnknown // the store could not be read: no cookie is a credential and none is written
)

type schemeKey struct{}

// CustomerCookieScheme tells the customer cookie functions which names the request's store uses. Without it they use the
// plain names. The store is looked up only when a customer cookie is read or written, and at most once per request.
func CustomerCookieScheme(storeFor func(*http.Request) (*stores.Store, error)) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			lookup := sync.OnceValue(func() scheme {
				st, err := storeFor(r)
				var routing *stores.RoutingError
				switch {
				case errors.As(err, &routing):
					return schemePlain // no store: the route answers that itself
				case err != nil:
					return schemeUnknown
				case hostCookie(st.Config):
					return schemeHost
				}
				return schemePlain
			})
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), schemeKey{}, lookup)))
		})
	}
}

func hostCookie(config json.RawMessage) bool {
	var on bool
	return json.Unmarshal(StoreAuthConfig(config)["hostCookie"], &on) == nil && on
}

func cookieScheme(r *http.Request) scheme {
	if lookup, ok := r.Context().Value(schemeKey{}).(func() scheme); ok {
		return lookup()
	}
	return schemePlain
}

// customerCookie returns the customer cookie called name under the store's scheme, or "".
func customerCookie(r *http.Request, name string) string {
	h, _ := Header(r, "Cookie")
	if !strings.Contains(h, name) {
		return "" // a guest costs no store lookup
	}
	switch cookieScheme(r) {
	case schemePlain:
		return ParseCookies(h)[name]
	case schemeHost:
		return exactCookie(h, hostPrefix+name)
	}
	return ""
}

// exactCookie is ParseCookies for one name, but trims only space and tab from it. A browser lets a sibling subdomain set a
// name that starts with other white space before "__Host-", which the wider trim would take for the real one.
func exactCookie(header, name string) (value string) {
	for _, part := range strings.Split(header, ";") {
		if k, v, ok := strings.Cut(part, "="); ok && strings.Trim(k, " \t") == name {
			if decoded, ok := decodeURIComponent(jsnum.Trim(v)); ok {
				value = decoded
			}
		}
	}
	return value
}
