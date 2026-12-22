package server

import (
	_ "embed" // routes.json
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"

	"github.com/go-chi/chi/v5/middleware"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// routes.json lists every route the TypeScript app registers, in its order (scripts/oracle/routes.vec.ts writes it).
//
//go:embed routes.json
var routesJSON []byte

// Route is one route of the API and whether this build serves it. One that it does not answers 501, never 404: a client
// must be able to tell "this engine cannot do it" from "there is no such thing".
type Route struct {
	Method  string `json:"method"`
	Path    string `json:"path"` // :name is a parameter
	OpenAPI bool   `json:"openapi"`
	Served  bool   `json:"served"`
}

// Routes returns the table, in the TypeScript app's order.
func (s *Server) Routes() []Route { return slices.Clone(s.routes) }

var (
	colonParam = regexp.MustCompile(`:([A-Za-z]\w*)`)
	braceParam = regexp.MustCompile(`\{[^/}]*\}`)
)

func shape(pattern string) string { return braceParam.ReplaceAllString(pattern, "{}") }

func notPorted(w http.ResponseWriter, r *http.Request) {
	httpx.WriteError(w, r, httpx.NewError(http.StatusNotImplemented, "NOT_IMPLEMENTED", "this route is not served by this engine yet"))
}

// mount registers every route of the table. A handler for a route the table does not have is an error: it would be one
// the TypeScript engine never served.
func (s *Server) mount() error {
	if err := json.Unmarshal(routesJSON, &s.routes); err != nil {
		return fmt.Errorf("server: routes.json: %w", err)
	}
	type bound struct {
		pattern string
		handler Handler
	}
	ported := map[string]bound{}
	for _, set := range []map[string]Handler{s.own(), s.Handlers} {
		for pattern, h := range set {
			if h == nil {
				return fmt.Errorf("server: %s has no handler", pattern)
			}
			if old, taken := ported[shape(pattern)]; taken {
				return fmt.Errorf("server: %s and %s are the same route", old.pattern, pattern)
			}
			ported[shape(pattern)] = bound{pattern, h}
		}
	}
	// HEAD falls back to GET. An unmatched path and an unmatched method are the same 404.
	s.mux.Use(httpx.RecordRoute, middleware.GetHead)
	missing := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("404 Not Found"))
	}
	s.mux.NotFound(missing)
	s.mux.MethodNotAllowed(missing)
	var builtin []string
	var templates []auth.Route
	for i := range s.routes {
		r := &s.routes[i]
		builtin, templates = append(builtin, r.Method+" "+r.Path), append(templates, auth.Route{Method: r.Method, Template: r.Path})
		pattern := r.Method + " " + colonParam.ReplaceAllString(r.Path, "{$1}")
		b, ok := ported[shape(pattern)]
		if r.Served = ok; !ok {
			s.mux.HandleFunc(pattern, notPorted)
			continue
		}
		delete(ported, shape(pattern))
		s.mux.HandleFunc(b.pattern, s.measured(r.Path, func(w http.ResponseWriter, r *http.Request) {
			if err := b.handler(w, r); err != nil {
				httpx.Fail(w, r, s.Log, s.Config.DebugErrors, err)
				return
			}
			if s.Changed != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
				s.Changed()
			}
		}))
	}
	for _, b := range ported {
		return fmt.Errorf("server: %s is not a route of the API", b.pattern)
	}
	table, err := auth.NewRouteTable(templates)
	if err != nil {
		return err
	}
	agents, err := auth.NewAgentRoutes(builtin, s.Agents)
	if err != nil {
		return err
	}
	s.guard = s.Auth.AgentGuard(table, agents)
	return nil
}

// Unserved lists the routes that answer 501, as "METHOD /path/:param".
func (s *Server) Unserved() (out []string) {
	for _, r := range s.routes {
		if !r.Served {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}
