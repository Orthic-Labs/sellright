package server

import (
	_ "embed" // routes.json
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"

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
	extra, err := s.mountExtra()
	if err != nil {
		return err
	}
	templates = append(templates, extra...)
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

// mountExtra mounts a private build's own routes after the API's, and returns their templates for the agent guard.
func (s *Server) mountExtra() (templates []auth.Route, err error) {
	own := map[string]bool{}
	paths := map[string]bool{}
	for _, r := range s.routes {
		p := shape(colonParam.ReplaceAllString(r.Path, "{$1}"))
		own[r.Method+" "+p], paths[p] = true, true
	}
	for pattern := range s.own() {
		own[shape(pattern)] = true
		_, p, _ := strings.Cut(shape(pattern), " ")
		paths[p] = true
	}
	mounted := map[string]string{}
	for _, pattern := range slices.Sorted(maps.Keys(s.Extra)) {
		h := s.Extra[pattern]
		method, path, ok := strings.Cut(pattern, " ")
		if !ok || h == nil || !strings.HasPrefix(path, "/") || strings.Contains(strings.TrimSuffix(path, "/*"), "*") {
			return nil, fmt.Errorf("server: the plugin route %q is not \"METHOD /path\" with a handler", pattern)
		}
		key := shape(path)
		if own[method+" "+key] || method == "*" && paths[key] {
			return nil, fmt.Errorf("server: the plugin route %s is a route of the API", pattern)
		}
		other, taken := mounted[method+" "+key]
		if !taken {
			other, taken = mounted["* "+key]
		}
		if taken {
			return nil, fmt.Errorf("server: %s and %s are the same route", other, pattern)
		}
		mounted[method+" "+key] = pattern
		label := braceParam.ReplaceAllStringFunc(path, func(p string) string {
			name, _, _ := strings.Cut(p[1:len(p)-1], ":") // {n:[0-9]+} is :n
			return ":" + name
		})
		served := s.measured(label, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, s.Log, s.Config.DebugErrors, err)
				return
			}
			if s.Changed != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
				s.Changed()
			}
		})
		if method == "*" {
			s.mux.HandleFunc(path, served)
			method = "ALL"
		} else {
			s.mux.HandleFunc(pattern, served)
		}
		templates = append(templates, auth.Route{Method: method, Template: label})
	}
	return templates, nil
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
