// Package server assembles the HTTP surface in the TypeScript engine's middleware order.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/maintenance"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/version"
)

type Server struct {
	cfg       config.Config
	log       *slog.Logger
	db        *tenancy.DB
	stores    *stores.Resolver
	mux       chi.Router
	admitting atomic.Bool
}

func New(cfg config.Config, log *slog.Logger, db *tenancy.DB) *Server {
	s := &Server{cfg: cfg, log: log, db: db, mux: chi.NewRouter(),
		stores: stores.NewResolver(db, cfg.Production(), cfg.DevDefaultStoreSlug, cfg.HostStripPrefixes)}
	s.admitting.Store(true)
	s.routes()
	return s
}

// StopAdmitting is the first shutdown step: every later request is answered 503 while in-flight ones finish.
func (s *Server) StopAdmitting() { s.admitting.Store(false) }

// handler is a route: a returned error becomes the envelope through httpx.Fail.
type handler func(w http.ResponseWriter, r *http.Request) error

func (s *Server) handle(pattern string, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			httpx.Fail(w, r, s.log, s.cfg.DebugErrors, err)
		}
	})
}

func (s *Server) routes() {
	// An unmatched path and an unmatched method are the same 404, as in the TypeScript engine; HEAD falls back to GET.
	s.mux.Use(httpx.RecordRoute, middleware.GetHead)
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 Not Found"))
	}
	s.mux.NotFound(notFound)
	s.mux.MethodNotAllowed(notFound)
	s.handle("GET /v1/health", func(w http.ResponseWriter, _ *http.Request) error {
		return httpx.WriteJSON(w, 200, struct {
			Status  string `json:"status"`
			Version string `json:"version"`
		}{"ok", version.Engine})
	})
	s.handle("GET /v1/maintenance", func(w http.ResponseWriter, _ *http.Request) error {
		return httpx.WriteJSON(w, 200, maintenance.Read(s.cfg.MaintenanceFlagFile))
	})
	s.handle("GET /v1/readyz", s.readyz)
}

type readiness struct {
	Status string `json:"status"`
	DB     string `json:"db"`
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := s.db.Ping(ctx); err != nil {
		s.log.Error("readiness: database ping failed", "err", err)
		return httpx.WriteJSON(w, 503, readiness{"unavailable", "error"})
	}
	return httpx.WriteJSON(w, 200, readiness{"ok", "ok"})
}

// storeFor resolves the request's store.
func (s *Server) storeFor(r *http.Request) (*stores.Store, error) {
	return s.stores.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
}

// Handler is the full stack, outermost first: cache policy, admission, request id, access log, CORS, maintenance, body
// limit, routes.
func (s *Server) Handler() http.Handler {
	var h http.Handler = s.mux
	h = httpx.Recover(s.log)(h)
	h = s.limitBody(h)
	h = s.maintenanceGate(h)
	h = httpx.CORS(s.originAllowed)(h)
	h = httpx.AccessLog(s.log)(h)
	h = httpx.RequestIDs(h)
	h = s.admission(h)
	return httpx.CachePolicy(h)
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
		if !safe && strings.HasPrefix(r.URL.Path, "/v1/") && maintenance.Read(s.cfg.MaintenanceFlagFile).Maintenance {
			_ = httpx.WriteErrorExtra(w, r, httpx.NewError(503, "MAINTENANCE", "The store is temporarily unavailable for maintenance. Please try again shortly."), "maintenance", true)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > s.cfg.BodyLimitBytes {
			httpx.WriteError(w, r, httpx.NewError(413, "PAYLOAD_TOO_LARGE", "request body too large"))
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, s.cfg.BodyLimitBytes) // a chunked body is cut off at the same size
		next.ServeHTTP(w, r)
	})
}

// originAllowed: the credentialed admin API answers exact configured origins only. A shop origin must belong to the
// store the request resolves to; a preflight carries no x-store-slug, so any store's origin may ask.
func (s *Server) originAllowed(r *http.Request, origin string) bool {
	if r.URL.Path == "/v1/admin" || strings.HasPrefix(r.URL.Path, "/v1/admin/") {
		o := bareOrigin(origin)
		if o == "" {
			return false
		}
		if o == originOf(s.cfg.AdminPublicURL) {
			return true
		}
		for _, a := range s.cfg.AdminCORSOrigins {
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
	dev := !s.cfg.Production()
	if (u.Scheme != "https" && !(dev && u.Scheme == "http")) || (!dev && u.Port() != "") {
		return false
	}
	host := stores.NormalizeHost(u.Hostname())
	if dev && (host == "localhost" || host == "127.0.0.1") {
		return true
	}
	st, err := s.stores.ByHost(r.Context(), host)
	if err != nil || st == nil {
		return false
	}
	if r.Method == http.MethodOptions {
		return true
	}
	target, err := s.storeFor(r)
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
