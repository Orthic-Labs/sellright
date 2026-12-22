package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
)

// Surface is what a private build adds to the HTTP surface beside its handlers. The zero value adds nothing.
type Surface struct {
	// Wrap holds middleware that runs after every guard, just before routing; the first is the outermost. It may rewrite
	// the request or the answer. A request that a guard refused never reaches it.
	Wrap []func(http.Handler) http.Handler
	// CORS replaces the engine's CORS answer on exact paths.
	CORS []CORSPolicy
	// BodyLimits raise the body limit of streamed uploads.
	BodyLimits []BodyLimit
	// Cacheable are routes of the plugin that may keep their own Cache-Control.
	Cacheable []httpx.Cacheable
}

// CORSPolicy is the whole CORS answer of one exact path. Credentials are never allowed on such a path.
type CORSPolicy struct {
	Path    string
	Origins []string
	// Loopback also echoes http(s) origins of this machine.
	Loopback bool
	// MissingOrigin and FallbackOrigin are sent for a request without an Origin, and for one that is not listed; "" sends
	// no Access-Control-Allow-Origin.
	MissingOrigin, FallbackOrigin string
	Methods, Headers              []string
	MaxAge                        *int
	// Preflight answers OPTIONS with 204 itself; otherwise the request goes on to the route.
	Preflight bool
}

// BodyLimit raises the limit of PUT <Prefix><digits>. The body is not read before the route reads it.
type BodyLimit struct {
	Prefix string
	Max    int64
}

var (
	literalPath = regexp.MustCompile(`^/[A-Za-z0-9._~-]+(?:/[A-Za-z0-9._~-]+)*/?$`)
	limitPrefix = regexp.MustCompile(`^/(?:[A-Za-z0-9._~-]+/)+$`)
	// The engine's own namespaces cannot be given another CORS policy or body limit.
	ownCORS  = []string{"/v1", "/api/licenses", "/releases", "/.well-known"}
	ownLimit = regexp.MustCompile(`(?i)^/(?:v1/(?:admin|shop|apps|licenses|dl|pro|setup|webhooks|health|readyz|maintenance|openapi\.json)(?:/|$)|api/licenses(?:/|$)|releases(?:/|$)|\.well-known(?:/|$))`)
	digits   = regexp.MustCompile(`^[0-9]+$`)
)

func dotted(path string) bool {
	return slices.ContainsFunc(strings.Split(path, "/"), func(p string) bool { return p == "." || p == ".." })
}

func (s Surface) check() error {
	seen := map[string]bool{}
	for _, p := range s.CORS {
		lower := strings.ToLower(p.Path)
		if !literalPath.MatchString(p.Path) || dotted(p.Path) {
			return errors.New("server: a CORS policy requires an exact literal path")
		}
		for _, own := range ownCORS {
			if lower == own || strings.HasPrefix(lower, own+"/") {
				return fmt.Errorf("server: the CORS policy of %s targets an engine namespace", p.Path)
			}
		}
		if seen[p.Path] {
			return fmt.Errorf("server: two CORS policies for %s", p.Path)
		}
		seen[p.Path] = true
	}
	for _, l := range s.BodyLimits {
		if !limitPrefix.MatchString(l.Prefix) || dotted(l.Prefix) || l.Max <= 0 || ownLimit.MatchString(l.Prefix) || strings.EqualFold(l.Prefix, "/v1/") || seen["limit:"+l.Prefix] {
			return fmt.Errorf("server: the body limit of %q is not allowed", l.Prefix)
		}
		seen["limit:"+l.Prefix] = true
	}
	return nil
}

var loopbackOrigin = regexp.MustCompile(`(?i)^https?://(?:localhost|127\.0\.0\.1|\[::1\])(?::[0-9]+)?$`)

func (p CORSPolicy) apply(h http.Header, origin string, sent bool) {
	allowed := p.MissingOrigin
	if sent && origin != "" {
		if allowed = p.FallbackOrigin; slices.Contains(p.Origins, origin) || p.Loopback && loopbackOrigin.MatchString(origin) {
			allowed = origin
		}
	}
	for name := range h {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			delete(h, name)
		}
	}
	if allowed != "" {
		h.Set("Access-Control-Allow-Origin", allowed)
	}
	if len(p.Methods) > 0 {
		h.Set("Access-Control-Allow-Methods", strings.Join(p.Methods, ", "))
	}
	if len(p.Headers) > 0 {
		h.Set("Access-Control-Allow-Headers", strings.Join(p.Headers, ", "))
	}
	if p.MaxAge != nil {
		h.Set("Access-Control-Max-Age", strconv.Itoa(*p.MaxAge))
	}
	var vary []string
	for _, v := range strings.Split(strings.Join(h.Values("Vary"), ","), ",") {
		if v = strings.TrimSpace(v); v != "" {
			vary = append(vary, v)
		}
	}
	if !slices.ContainsFunc(vary, func(v string) bool { return v == "*" || strings.EqualFold(v, "origin") }) {
		vary = append(vary, "Origin")
	}
	h.Set("Vary", strings.Join(vary, ", "))
}

// lateWriter runs before once, just before the status line.
type lateWriter struct {
	http.ResponseWriter
	before func()
	done   bool
}

func (w *lateWriter) WriteHeader(status int) {
	if !w.done && status >= 200 {
		w.done = true
		w.before()
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *lateWriter) Write(b []byte) (int, error) {
	if !w.done {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(b)
}

func (w *lateWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// cors answers with the plugin's policy on its paths and with the engine's everywhere else.
func (s *Server) cors(next http.Handler) http.Handler {
	engine := httpx.CORS(s.originAllowed)(next)
	if len(s.Surface.CORS) == 0 {
		return engine
	}
	policies := map[string]CORSPolicy{}
	for _, p := range s.Surface.CORS {
		policies[p.Path] = p
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := policies[r.URL.EscapedPath()]
		if !ok {
			engine.ServeHTTP(w, r)
			return
		}
		origin, sent := auth.Header(r, "Origin")
		lw := &lateWriter{ResponseWriter: w, before: func() { p.apply(w.Header(), origin, sent) }}
		if r.Method == http.MethodOptions && p.Preflight {
			lw.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(lw, r)
		if !lw.done {
			lw.WriteHeader(http.StatusOK)
		}
	})
}

// streamed returns the limit of a request that has its own.
func (s *Server) streamed(r *http.Request) (int64, bool) {
	if r.Method != http.MethodPut {
		return 0, false
	}
	for _, l := range s.Surface.BodyLimits {
		if rest, ok := strings.CutPrefix(r.URL.EscapedPath(), l.Prefix); ok && digits.MatchString(rest) {
			return l.Max, true
		}
	}
	return 0, false
}

// countedBody remembers whether the route read the whole body, and whether it was too long or short.
type countedBody struct {
	io.ReadCloser
	declared, max, read int64
	complete            bool
	failure             int
}

func (b *countedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.read += int64(n); b.read > b.max {
		b.failure = http.StatusRequestEntityTooLarge
		return 0, &http.MaxBytesError{Limit: b.max}
	}
	switch {
	case errors.Is(err, io.EOF) && b.declared >= 0 && b.declared != b.read, err != nil && !errors.Is(err, io.EOF):
		b.failure = http.StatusBadRequest
	case errors.Is(err, io.EOF):
		b.complete = true
	}
	return n, err
}

// verdictWriter replaces the route's answer when its body was refused: a route cannot turn an overflow into another
// answer, nor acknowledge a part it did not read to the end.
type verdictWriter struct {
	http.ResponseWriter
	r        *http.Request
	body     *countedBody
	done     bool
	replaced bool
}

func refuseBody(w http.ResponseWriter, r *http.Request, status int) {
	w.Header().Del("Content-Length")
	w.Header().Del("Content-Encoding")
	if status == http.StatusRequestEntityTooLarge {
		httpx.WriteError(w, r, httpx.NewError(status, "PAYLOAD_TOO_LARGE", "request body too large"))
		return
	}
	httpx.WriteError(w, r, httpx.NewError(status, "BAD_REQUEST", "invalid request body length"))
}

func (w *verdictWriter) WriteHeader(status int) {
	if w.done || status < 200 {
		return
	}
	w.done = true
	failure := w.body.failure
	if failure == 0 && !w.body.complete && status < 300 {
		failure = http.StatusBadRequest
	}
	if failure == 0 {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	w.replaced = true
	refuseBody(w.ResponseWriter, w.r, failure)
}

func (w *verdictWriter) Write(b []byte) (int, error) {
	if !w.done {
		w.WriteHeader(http.StatusOK)
	}
	if w.replaced {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

func (w *verdictWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (s *Server) stream(w http.ResponseWriter, r *http.Request, next http.Handler, max int64) {
	if r.ContentLength > max {
		refuseBody(w, r, http.StatusRequestEntityTooLarge)
		return
	}
	body := &countedBody{ReadCloser: r.Body, declared: r.ContentLength, max: max, complete: r.ContentLength == 0}
	r.Body = body
	vw := &verdictWriter{ResponseWriter: w, r: r, body: body}
	next.ServeHTTP(vw, r)
	if !vw.done {
		vw.WriteHeader(http.StatusOK)
	}
}
