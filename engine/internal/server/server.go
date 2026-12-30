// Package server assembles the HTTP surface in the TypeScript engine's middleware order.
package server

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/maintenance"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

// Handler answers a route. A returned error becomes the envelope through httpx.Fail.
type Handler = func(http.ResponseWriter, *http.Request) error

// Deps are the collaborators. All are required except Agents, Uploads, Jobs and Changed.
type Deps struct {
	Config config.Config
	Log    *slog.Logger
	DB     *tenancy.DB
	Stores *stores.Resolver
	Auth   *auth.Service
	// Agents holds what private plugins allow and deny to agent tokens; nil: there are none.
	Agents []auth.PluginAgentPolicy
	// Published hides the shop routes of a store that is not open yet.
	Published func(http.Handler) http.Handler
	// Handlers are the ported routes: "METHOD /path/{param}". The server adds its own probes.
	Handlers map[string]Handler
	// Extra are a private build's own routes, "METHOD /path/{param}" or "* /path" for every method. One that the API
	// already has is refused at start.
	Extra map[string]Handler
	// Surface is the rest a private build adds; see Surface.
	Surface Surface
	// Uploads admits the image upload: it checks the credentials, the size and the free slot before a byte is read, and caps the
	// body itself, above the server's own limit. nil: that route has the limit of all others.
	Uploads func(http.Handler) http.Handler
	// Jobs counts the running passes of the worker in this process, and those past their deadline; nil: there is none.
	Jobs func() (active, overdue int64)
	// Changed is called after a request that may have queued mail has been answered; nil: nobody wants to know.
	Changed func()
}

type Server struct {
	Deps
	document  []byte
	metrics   metrics
	mux       chi.Router
	routes    []Route
	guard     func(http.Handler) http.Handler
	admitting atomic.Bool
}

func New(d Deps) (*Server, error) {
	if d.Log == nil || d.DB == nil || d.Stores == nil || d.Auth == nil || d.Published == nil {
		return nil, errors.New("server: a dependency is missing")
	}
	s := &Server{Deps: d, mux: chi.NewRouter(), metrics: metrics{requests: map[series]*histogram{}}}
	var err error
	if err := d.Surface.check(); err != nil {
		return nil, err
	}
	if s.document, err = contract(); err != nil {
		return nil, fmt.Errorf("server: openapi.json: %w", err)
	}
	if err := s.mount(); err != nil {
		return nil, err
	}
	s.admitting.Store(true)
	return s, nil
}

// StopAdmitting is the first shutdown step: every later request is answered 503 while in-flight ones finish.
func (s *Server) StopAdmitting() { s.admitting.Store(false) }

func (s *Server) own() map[string]Handler {
	return map[string]Handler{
		"GET /v1/health": func(w http.ResponseWriter, _ *http.Request) error {
			return httpx.WriteJSON(w, 200, struct {
				Status  string `json:"status"`
				Version string `json:"version"`
			}{"ok", version.Engine})
		},
		"GET /v1/maintenance": func(w http.ResponseWriter, _ *http.Request) error {
			return httpx.WriteJSON(w, 200, maintenance.Read(s.Config.MaintenanceFlagFile))
		},
		"GET /v1/readyz":           s.readyz,
		"GET /v1/internal/metrics": s.metricsPage, // off, the default, this reads as a missing route
		"GET /v1/openapi.json":     s.openapi,
	}
}

// StoreFor resolves the request's store.
func StoreFor(r *stores.Resolver) func(*http.Request) (*stores.Store, error) {
	return func(q *http.Request) (*stores.Store, error) {
		return r.ForRequest(q.Context(), q.Header.Get("X-Store-Slug"), q.Header.Get("X-Forwarded-Host"), q.Host)
	}
}

// Handler is the full stack in the TypeScript engine's order, outermost first: cache policy, admission, request id,
// access log, CORS, maintenance, admin credential, body limit, CSRF, upload admission, agent guard, publish gate, routes. An anonymous
// admin request is refused before its body is read, and nothing past the guards runs for a request they refuse.
func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	for _, wrap := range slices.Backward(s.Surface.Wrap) {
		h = wrap(h)
	}
	h = s.Published(h)
	h = auth.ShopCSRF(h)
	h = auth.CustomerCookieScheme(StoreFor(s.Stores))(h)
	h = s.guard(h)
	if s.Uploads != nil {
		h = s.Uploads(h)
	}
	h = auth.AdminCSRF(h)
	h = s.limitBody(h)
	h = auth.RequireAdminCredential(h)
	h = s.maintenanceGate(h)
	h = httpx.Recover(s.Log)(h)
	h = s.cors(h)
	h = httpx.AccessLog(s.Log)(h)
	h = httpx.RequestIDs(h)
	h = s.admission(h)
	return httpx.CachePolicyWith(s.Surface.Cacheable, s.licenseHeaders()...)(h)
}

func (s *Server) admission(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.admitting.Load() {
			w.Header().Set("Connection", "close")
			httpx.WriteError(w, r, &httpx.Error{Status: 503, Code: "SHUTTING_DOWN",
				Message: "The server is shutting down. Please retry shortly.", RetryAfter: 5 * time.Second})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) maintenanceGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		safe := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
		if !safe && strings.HasPrefix(r.URL.Path, "/v1/") && maintenance.Read(s.Config.MaintenanceFlagFile).Maintenance {
			_ = httpx.WriteErrorExtra(w, r, httpx.NewError(503, "MAINTENANCE", "The store is temporarily unavailable for maintenance. Please try again shortly."), "maintenance", true)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.Uploads != nil && r.Method == http.MethodPost && auth.RequestPath(r) == "/v1/admin/assets" {
			next.ServeHTTP(w, r) // nothing before Uploads reads the body
			return
		}
		if max, ok := s.streamed(r); ok {
			s.stream(w, r, next, max)
			return
		}
		if r.ContentLength > s.Config.BodyLimitBytes {
			httpx.WriteError(w, r, httpx.NewError(413, "PAYLOAD_TOO_LARGE", "request body too large"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.Config.BodyLimitBytes) // a chunked body is cut off at the same size
		next.ServeHTTP(w, r)
	})
}

// licenseHeaders names the header a licence travels in; an answer to such a request is never shared.
func (s *Server) licenseHeaders() []string {
	if s.Config.Lookup == nil {
		return nil
	}
	v, _ := s.Config.Lookup("APPS_LICENSE_HEADER")
	return []string{v}
}

// originAllowed: the credentialed admin API answers exact configured origins only. A shop origin must belong to the
// store the request resolves to; a preflight carries no x-store-slug, so any store's origin may ask.
func (s *Server) originAllowed(r *http.Request, origin string) bool {
	if r.URL.Path == "/v1/admin" || strings.HasPrefix(r.URL.Path, "/v1/admin/") {
		o := bareOrigin(origin)
		if o == "" {
			return false
		}
		if o == originOf(s.Config.AdminPublicURL) {
			return true
		}
		for _, a := range s.Config.AdminCORSOrigins {
			if o == originOf(a) {
				return true
			}
		}
		return false
	}
	o := bareOrigin(origin)
	u, err := url.Parse(o)
	if o == "" || err != nil {
		return false
	}
	dev := !s.Config.Production()
	if (u.Scheme != "https" && !(dev && u.Scheme == "http")) || (!dev && u.Port() != "") {
		return false
	}
	host := stores.NormalizeHost(u.Hostname())
	if dev && (host == "localhost" || host == "127.0.0.1") {
		return true
	}
	st, err := s.Stores.ByHost(r.Context(), host)
	if err != nil || st == nil {
		return false
	}
	if r.Method == http.MethodOptions {
		return true
	}
	target, err := StoreFor(s.Stores)(r)
	return err != nil || target.ID == st.ID // an unresolvable request store is refused by the route itself
}

// originOf returns scheme://host[:port] with the default port dropped, or "".
func originOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Host)
	if (u.Scheme == "https" && u.Port() == "443") || (u.Scheme == "http" && u.Port() == "80") {
		host = host[:strings.LastIndex(host, ":")]
	}
	return u.Scheme + "://" + host
}

// bareOrigin returns the normalised origin only when raw is nothing but an origin.
func bareOrigin(raw string) string {
	o := originOf(raw)
	if o == "" || o != strings.ToLower(strings.TrimRight(raw, "/")) {
		return ""
	}
	return o
}
