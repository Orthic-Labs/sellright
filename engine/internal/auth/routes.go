package auth

import (
	"fmt"
	"strings"
)

// Route is one registered route: a method and a template with :param segments. "ALL" matches every method.
type Route struct{ Method, Template string }

// RouteTable finds every template that matches a request, in registration order. The guard needs all of them: a denied
// template must win even when a second template matches the same path, and a router reports only the one it chose.
type RouteTable struct {
	routes []compiledRoute
}

type compiledRoute struct {
	Route
	segments []string
}

// NewRouteTable rejects template syntax it does not know, so no route is silently left unguarded.
func NewRouteTable(routes []Route) (*RouteTable, error) {
	t := &RouteTable{}
	for _, r := range routes {
		segs := strings.Split(strings.TrimPrefix(r.Template, "/"), "/")
		if !strings.HasPrefix(r.Template, "/") {
			return nil, fmt.Errorf("route template %q must start with a slash", r.Template)
		}
		for i, seg := range segs {
			if strings.ContainsAny(seg, "{}?") || seg == ":" || (strings.Contains(seg, "*") && (seg != "*" || i != len(segs)-1)) {
				return nil, fmt.Errorf("route template %q uses syntax the guard does not support", r.Template)
			}
		}
		t.routes = append(t.routes, compiledRoute{r, segs})
	}
	return t, nil
}

func (r *compiledRoute) match(path []string) bool {
	for i, seg := range r.segments {
		if seg == "*" { // the last segment: it also matches the path without it
			return true
		}
		if i >= len(path) || (seg != path[i] && (seg == "" || seg[0] != ':' || path[i] == "")) {
			return false
		}
	}
	return len(path) == len(r.segments)
}

// matches returns the templates without a wildcard. last also counts templates registered for every method.
func (t *RouteTable) matches(method, path string) (concrete []string, last string) {
	if method == "HEAD" { // served by the GET handler
		method = "GET"
	}
	segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
	seen := map[string]bool{}
	for i := range t.routes {
		r := &t.routes[i]
		if (r.Method != method && r.Method != "ALL") || strings.Contains(r.Template, "*") || !r.match(segs) {
			continue
		}
		last = r.Template
		if r.Method != "ALL" && !seen[r.Template] {
			seen[r.Template] = true
			concrete = append(concrete, r.Template)
		}
	}
	return concrete, last
}
