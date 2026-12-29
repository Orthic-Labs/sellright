package httpx

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
)

var requestIDShape = regexp.MustCompile(`^[\w.-]+$`)

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never fails on supported platforms; it aborts the process instead
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// RequestIDs trusts a safe inbound x-request-id, otherwise mints one, and always echoes it.
func RequestIDs(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if id == "" || len(id) > 200 || !requestIDShape.MatchString(id) {
			id = newUUID()
		}
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), requestIDKey, id)))
	})
}

// headerWriter runs before exactly once, immediately before the status line is written.
type headerWriter struct {
	http.ResponseWriter
	before func(status int)
	status int
}

func (w *headerWriter) WriteHeader(status int) {
	if w.status == 0 && status >= 200 {
		w.status = status
		if w.before != nil {
			w.before(status)
		}
	}
	w.ResponseWriter.WriteHeader(status)
}
func (w *headerWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}
func (w *headerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *headerWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		if w.status == 0 {
			w.WriteHeader(http.StatusOK)
		}
		f.Flush()
	}
}
func (w *headerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

const routeKey ctxKey = 2

// RecordRoute runs inside the router and hands the matched template back to AccessLog.
func RecordRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if slot, ok := r.Context().Value(routeKey).(*string); ok {
				if p := chi.RouteContext(r.Context()).RoutePattern(); p != "" {
					*slot = p
				}
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// Recover answers a panicking handler with the 500 envelope. If the response has already started, the connection is
// aborted instead, so a client never takes a cut-off body for a complete one.
func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hw := &headerWriter{ResponseWriter: w}
			defer func() {
				v := recover()
				if v == nil {
					return
				}
				if v == http.ErrAbortHandler || hw.status != 0 {
					panic(http.ErrAbortHandler)
				}
				log.Error("handler panicked", "panic", v, "requestId", RequestID(r.Context()), "stack", string(debug.Stack()))
				WriteError(hw, r, NewError(500, "INTERNAL_ERROR", "internal error"))
			}()
			next.ServeHTTP(hw, r)
		})
	}
}

// AccessLog writes one line per request with the route template, never the raw path: path segments can carry tokens.
func AccessLog(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			hw := &headerWriter{ResponseWriter: w}
			route := "<unmatched>"
			next.ServeHTTP(hw, r.WithContext(context.WithValue(r.Context(), routeKey, &route)))
			log.Info("request", "requestId", RequestID(r.Context()), "method", r.Method, "path", route, "status", hw.status,
				"durationMs", float64(time.Since(start).Microseconds()/100)/10)
		})
	}
}

const NoStore = "private, no-store"

var staticCacheable = []*regexp.Regexp{
	regexp.MustCompile(`^/v1/shop/seo/sitemap(-(main|products|collections|galleries|blog))?\.xml$`),
	regexp.MustCompile(`^/v1/shop/seo/robots\.txt$`),
	regexp.MustCompile(`^/v1/shop/seo/jsonld/organization$`),
	regexp.MustCompile(`^/v1/shop/seo/indexnow-key\.txt$`),
	regexp.MustCompile(`^/v1/pro/revocations$`),
}

// Cacheable is a route of a plugin that may keep the Cache-Control its handler sets.
type Cacheable struct {
	Path    string         // exact; or
	Pattern *regexp.Regexp // anchored at both ends
}

// A plugin can never make these shared: shop reads carry price and stock, the rest is one visitor's own.
var (
	deniedPrefix  = regexp.MustCompile(`^/v1/(shop|checkout)(/|$)|^/v1/openapi\.json$|^/v1/apps/[^/]*/updates(/|$)`)
	deniedSegment = regexp.MustCompile(`(^|/)(stock|stocks|inventory|availability|prices?|pricing|products?|catalog|cart|carts|checkout|feeds?|collections?|jsonld|latest|admin|account|accounts|auth|orders?|customers?|sessions?|me)([/.\-_]|$)`)
	repeatedSlash = regexp.MustCompile(`/{2,}`)
	dotSegment    = regexp.MustCompile(`/\.(/|$)`)
	cacheableSet  = regexp.MustCompile(`(?i)\bpublic\b|\bs-maxage=[1-9]|\bmax-age=[1-9]`)
	uncacheable   = regexp.MustCompile(`(?i)\b(no-store|no-cache|private)\b`)
)

var credentialHeaders = []string{"Authorization", "Proxy-Authorization", "Cookie", "X-Api-Key", "X-Viewright-License", "X-Activation-Token"}

// deniedCachePath checks the path as sent and decoded.
func deniedCachePath(forms ...string) bool {
	for _, p := range forms {
		p = dotSegment.ReplaceAllString(repeatedSlash.ReplaceAllString(strings.ToLower(p), "/"), "$1")
		if deniedPrefix.MatchString(p) || deniedSegment.MatchString(p) {
			return true
		}
	}
	return false
}

type privateKey struct{}

// KeepPrivate marks the request's answer as one for this visitor alone: CachePolicy then lets no shared cache keep it, whatever
// the route and its handler say.
func KeepPrivate(r *http.Request) {
	if private, ok := r.Context().Value(privateKey{}).(*atomic.Bool); ok {
		private.Store(true)
	}
}

// CachePolicy forces private, no-store on every response unless the path is on the reviewed list, the request is a
// read, the status is 200, nothing marked the answer private and no x-store-slug header selected another tenant. A new route therefore fails closed.
func CachePolicy(next http.Handler) http.Handler { return CachePolicyWith(nil)(next) }

// CachePolicyWith also keeps a plugin's listed routes cacheable, when the handler said so and the request carried no
// credential; licenseHeaders are further headers that count as one.
func CachePolicyWith(extra []Cacheable, licenseHeaders ...string) func(http.Handler) http.Handler {
	credentials := slices.Clone(credentialHeaders)
	for _, h := range licenseHeaders {
		if h = strings.TrimSpace(h); h != "" {
			credentials = append(credentials, h)
		}
	}
	registered := func(r *http.Request, value string) bool {
		if !slices.ContainsFunc(extra, func(c Cacheable) bool {
			return c.Path == r.URL.Path || c.Pattern != nil && c.Pattern.MatchString(r.URL.Path)
		}) || deniedCachePath(r.URL.Path, r.URL.EscapedPath()) {
			return false
		}
		for name, v := range r.Header {
			if len(v) > 0 && v[0] != "" && slices.ContainsFunc(credentials, func(h string) bool { return strings.EqualFold(h, name) }) {
				return false
			}
		}
		return !uncacheable.MatchString(value) && cacheableSet.MatchString(value)
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, slugged := r.Header["X-Store-Slug"]
			private := new(atomic.Bool)
			r = r.WithContext(context.WithValue(r.Context(), privateKey{}, private))
			next.ServeHTTP(&headerWriter{ResponseWriter: w, before: func(status int) {
				h := w.Header()
				h.Del("Cache-Tag")
				value := strings.Join(h.Values("Cache-Control"), ", ")
				if !slugged && !private.Load() && status == http.StatusOK && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
					for _, p := range staticCacheable {
						if p.MatchString(r.URL.Path) {
							return
						}
					}
					if registered(r, value) {
						return
					}
				}
				if !isNoStoreOnly(value) {
					h.Set("Cache-Control", NoStore)
				}
				for _, name := range []string{"Cdn-Cache-Control", "Cloudflare-Cdn-Cache-Control", "Surrogate-Control", "Expires"} {
					h.Del(name)
				}
			}}, r)
		})
	}
}

var directive = regexp.MustCompile(`^([A-Za-z-]+)(?:=([0-9]+))?$`)

// isNoStoreOnly accepts a handler's own value only when it forbids storing and grants nothing.
func isNoStoreOnly(v string) bool {
	if v == "" {
		return false
	}
	noStore := false
	for _, raw := range strings.Split(v, ",") {
		m := directive.FindStringSubmatch(strings.Trim(raw, " \t"))
		if m == nil {
			return false
		}
		switch name := strings.ToLower(m[1]); {
		case m[2] == "":
			switch name {
			case "no-store":
				noStore = true
			case "no-cache", "must-revalidate", "proxy-revalidate", "private":
			default:
				return false
			}
		case (name == "max-age" || name == "s-maxage") && strings.Trim(m[2], "0") == "":
		default:
			return false
		}
	}
	return noStore
}

// CORS answers preflights and sets the credentialed CORS headers for an allowed origin only; never a wildcard.
func CORS(allowed func(r *http.Request, origin string) bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			if origin := r.Header.Get("Origin"); origin != "" && allowed(r, origin) {
				h.Set("Access-Control-Allow-Origin", origin)
			}
			h.Add("Vary", "Origin")
			h.Set("Access-Control-Allow-Credentials", "true")
			h.Set("Access-Control-Expose-Headers", "x-request-id,retry-after")
			if r.Method == http.MethodOptions {
				h.Set("Access-Control-Allow-Methods", "GET,HEAD,PUT,POST,DELETE,PATCH,QUERY")
				h.Set("Access-Control-Allow-Headers", "Content-Type,Authorization,x-csrf-token,x-store-slug,x-receipt-token,idempotency-key,x-preview-token")
				h.Add("Vary", "Access-Control-Request-Headers")
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
