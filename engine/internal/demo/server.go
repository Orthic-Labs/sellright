package demo

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Demo is the public front of the hosted demo.
type Demo struct {
	db         *tenancy.DB
	api        http.Handler // the engine
	settlement *settlement.Service
	changed    func(slug string) // the engine reads this store's settings again
	log        *slog.Logger

	bindHost, assetDir, adminRoot, demoDir string
	storefront                             string // host:port of the storefront process
	proxy                                  http.RoundTripper
	functions                              map[string]bool // storefront server functions a visitor may call
	now                                    func() time.Time

	cleanupFailed atomic.Bool
	locks         keyLocks
	traffic       traffic
}

// keyLocks serialises work by key: provisioning, and each visitor's requests.
type keyLocks struct {
	mu sync.Mutex
	m  map[string]*keyLock
}

type keyLock struct {
	sync.Mutex
	users int
}

func (k *keyLocks) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.m == nil {
		k.m = map[string]*keyLock{}
	}
	l := k.m[key]
	if l == nil {
		l = &keyLock{}
		k.m[key] = l
	}
	l.users++
	k.mu.Unlock()
	l.Lock()
	return func() {
		l.Unlock()
		k.mu.Lock()
		defer k.mu.Unlock()
		if l.users--; l.users == 0 {
			delete(k.m, key)
		}
	}
}

const (
	perMinute  = 1200
	maxClients = 2000
)

type traffic struct {
	mu sync.Mutex
	m  map[string]struct {
		minute int64
		hits   int
	}
}

func (t *traffic) hit(key string, minute int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil || len(t.m) > maxClients {
		t.m = map[string]struct {
			minute int64
			hits   int
		}{}
	}
	e := t.m[key]
	if e.minute != minute {
		e.minute, e.hits = minute, 0
	}
	e.hits++
	t.m[key] = e
	return e.hits
}

var (
	localProxy = re(`^(::ffff:)?(127\.|172\.(1[6-9]|2[0-9]|3[01])\.)`)
	addressish = re(`^[0-9a-fA-F:.]{3,45}$`)
)

// visitorKey is the address the request cap counts: what the local proxy says, otherwise the peer itself.
func visitorKey(remote string, h headers) string {
	peer, _, err := net.SplitHostPort(remote)
	if err != nil {
		peer = "unknown"
	}
	actual, _ := h("x-real-ip")
	if actual = strings.TrimSpace(actual); localProxy.MatchString(peer) && addressish.MatchString(actual) {
		return actual
	}
	return peer
}

// Node keeps the first value of these headers and joins the values of the others.
var singletons = map[string]bool{"authorization": true, "content-type": true, "host": true, "user-agent": true, "referer": true, "from": true}

func nodeHeaders(r *http.Request) headers {
	return func(name string) (string, bool) {
		values := r.Header.Values(name)
		if len(values) == 0 {
			return "", false
		}
		if singletons[name] {
			return latin1(values[0]), true
		}
		sep := ", "
		if name == "cookie" {
			sep = "; "
		}
		return latin1(strings.Join(values, sep)), true
	}
}

// latin1 reads header bytes as Node does.
func latin1(s string) string {
	out := make([]rune, len(s))
	for i := range len(s) {
		out[i] = rune(s[i])
	}
	return string(out)
}

// cookies follows the original: split at ";", trimmed, name and the text up to a second "="; the last one wins.
func cookies(h string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(h, ";") {
		kv := strings.Split(strings.TrimSpace(part), "=")
		if len(kv) > 1 {
			out[kv[0]] = kv[1]
		} else {
			delete(out, kv[0])
		}
	}
	return out
}

const csp = "default-src 'self'; script-src 'self' https://static.cloudflareinsights.com; style-src 'self' 'unsafe-inline'; img-src 'self' data:; font-src 'self'; connect-src 'self' https://cloudflareinsights.com; frame-ancestors 'none'; base-uri 'none'; form-action 'self'"

var errStarted = errors.New("demo: the answer had begun")

func writeJSON(w http.ResponseWriter, status int, body any) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(stringify(body))
	return nil
}

func fail(w http.ResponseWriter, status int, message string) error {
	return writeJSON(w, status, newObject("error", message))
}

// bare writes a status with no Content-Type, which net/http would otherwise guess.
func bare(w http.ResponseWriter, status int, body string) error {
	w.Header()["Content-Type"] = nil
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
	return nil
}

type tracked struct {
	http.ResponseWriter
	started bool
}

func (t *tracked) WriteHeader(status int) {
	t.started = true
	t.ResponseWriter.WriteHeader(status)
}

func (t *tracked) Write(b []byte) (int, error) {
	t.started = true
	return t.ResponseWriter.Write(b)
}

func (t *tracked) Unwrap() http.ResponseWriter { return t.ResponseWriter }

// ServeHTTP sets the demo's headers on every answer and turns any failure into one that says nothing.
func (d *Demo) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	w := &tracked{ResponseWriter: rw}
	h := w.Header()
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	h.Set("Content-Security-Policy", csp)
	failed := func(err any) {
		d.log.Error("Demo request failed", "err", err)
		if !w.started {
			_ = fail(w, 400, "Demo request failed. Reset your session if this persists.")
		}
	}
	defer func() {
		if p := recover(); p != nil {
			if p == http.ErrAbortHandler {
				panic(p)
			}
			failed(p)
		}
	}()
	if err := d.serve(w, r); err != nil {
		failed(err)
	}
}

// readBody reads at most limit bytes; ok is false when there are more.
func readBody(r *http.Request, limit int) (data []byte, ok bool, err error) {
	data, err = io.ReadAll(io.LimitReader(r.Body, int64(limit)+1))
	return data, len(data) <= limit, err
}

func parseBody(data []byte) (any, error) {
	if len(data) == 0 {
		data = []byte("{}")
	}
	return parseJSON(data)
}

func cookieFlags(hostname string) string {
	flags := "; Path=/; Max-Age=3600; SameSite=Strict"
	if hostname == demoHost {
		flags += "; Secure"
	}
	return flags
}

func setVisitorCookies(w http.ResponseWriter, v *visitor, hostname string) {
	flags := cookieFlags(hostname)
	w.Header()["Set-Cookie"] = []string{"sr_demo=" + v.token + "; HttpOnly" + flags, "sr_admin=" + v.token + "; HttpOnly" + flags, "sr_csrf=" + v.csrf + flags}
}

func clearCookies(w http.ResponseWriter) {
	w.Header()["Set-Cookie"] = []string{"sr_demo=; HttpOnly; Path=/; Max-Age=0", "sr_admin=; HttpOnly; Path=/; Max-Age=0", "sr_csrf=; Path=/; Max-Age=0"}
}

func (d *Demo) session(v *visitor) *object {
	return newObject("slug", v.slug, "expiresAt", v.expiresAt, "site", v.site)
}

// serve is the original's request handler, in its order; the order is part of the protection.
func (d *Demo) serve(w *tracked, r *http.Request) error {
	ctx := context.WithoutCancel(r.Context()) // the original finishes what it began
	h := nodeHeaders(r)
	u, ok := parseTarget(r.Host, r.RequestURI)
	if !ok {
		return errors.New("Invalid URL")
	}
	if !allowedDemoHost(u.hostname, d.bindHost) {
		return fail(w, 403, "Unknown demo host")
	}
	method := r.Method
	mutation := method != "GET" && method != "HEAD"
	if d.traffic.hit(visitorKey(r.RemoteAddr, h), d.now().UnixMilli()/60000) > perMinute {
		return fail(w, 429, "Demo is busy. Please retry shortly.")
	}
	same := sameOriginMutation(h, u.host)
	_, hasOrigin := h("origin")
	// A hostile or malformed Origin is never a native client's exemption.
	if mutation && hasOrigin && !same {
		return fail(w, 403, "Same-origin request required")
	}
	if u.path == "/robots.txt" {
		return bare(w, 200, "User-agent: *\nDisallow: /\n")
	}
	if u.path == "/v1/readyz" {
		stores, err := d.assertDatabase(ctx)
		if err != nil {
			return err
		}
		status, state := 200, "ok"
		if d.cleanupFailed.Load() {
			status, state = 503, "error"
		}
		return writeJSON(w, status, newObject("status", state, "synthetic", true, "interactiveAdmin", true, "isolatedVisitors", true, "activeVisitors", float64(len(stores)-1)))
	}
	cookieHeader, _ := h("cookie")
	own := cookies(cookieHeader)
	bearer, v, err := d.resolveAuth(ctx, h, own["sr_demo"])
	if err != nil {
		return err
	}
	if bearer && v == nil {
		return fail(w, 401, "Invalid or expired demo bearer token")
	}
	native := nativeDemoLogin(h, u.path, method)
	if mutation && !same && !bearer && !native {
		return fail(w, 403, "Same-origin request required")
	}
	if u.path == "/demo/session" && method == "POST" {
		if v == nil {
			if v, err = d.provision(ctx, kindOf(siteFor(own))); err != nil {
				return err
			}
		}
		if v.csrf != "" { // only a sandbox made just now knows its CSRF token
			setVisitorCookies(w, v, u.hostname)
		}
		return writeJSON(w, 200, d.session(v))
	}
	if u.path == "/demo/session" && method == "GET" {
		if v == nil {
			return fail(w, 401, "Start a demo session")
		}
		return writeJSON(w, 200, d.session(v))
	}
	// admin/admin only ever makes or reuses the caller's own sandbox. A login without an Origin always makes a new one.
	if u.path == "/v1/admin/login" && method == "POST" {
		return d.login(ctx, w, r, u, same, native, v, own)
	}
	// The postcode lookup cannot carry the CSRF header, so it is admitted here by its exact build hash; it never
	// reaches the API or the store.
	if storefrontFunctionAllowed(method, u.query, h, d.functions) && demoRouteTarget(u.path) == "storefront" {
		if !same || v == nil {
			return fail(w, 403, "Same-origin demo session required")
		}
		body, small, err := readBody(r, 2000)
		if err != nil {
			return err
		}
		if !small {
			return fail(w, 413, "Request too large")
		}
		return d.forward(w, r, visitorCookie(v), body)
	}
	csrf := own["sr_csrf"]
	if mutation && !interactiveMutationAllowed(h, u.host, bearer, v, csrf) {
		return fail(w, 403, "Demo session or CSRF token is invalid")
	}
	if (u.path == "/demo/reset" || u.path == "/v1/admin/logout") && method == "POST" {
		unlock := d.locks.lock(v.id)
		answer := newObject("reset", true)
		if u.path == "/demo/reset" {
			err = d.remove(ctx, v.id)
		} else {
			answer = newObject("ok", true)
			err = d.revoke(ctx, v)
		}
		unlock()
		if err != nil {
			return err
		}
		if !bearer {
			clearCookies(w)
		}
		return writeJSON(w, 200, answer)
	}
	if u.path == "/enter" && method == "GET" {
		w.Header().Set("Location", "/admin")
		return bare(w, 303, "")
	}
	if strings.HasPrefix(u.path, "/v1/") {
		return d.apiRequest(ctx, w, r, u, h, v, bearer, csrf)
	}
	if mutation {
		return fail(w, 405, "Method not allowed")
	}
	if strings.HasPrefix(u.path, "/assets/") {
		return d.asset(w, r, u.path)
	}
	if site, rest := siteAsked(u); site != "" && !bearer && extname(u.path) == "" && !probeRequest(method, h) {
		had := v != nil
		if v, err = d.become(ctx, w, u.hostname, site, v, own); err != nil {
			return d.notStarted(w, err)
		}
		// Only a visitor who has cookies is sent on: a browser that came from another site would not send the new ones.
		if had {
			w.Header().Set("Location", rest)
			return bare(w, 303, "")
		}
	}
	if demoRouteTarget(u.path) == "storefront" {
		return d.document(ctx, w, r, u, h, v, own)
	}
	return d.static(w, r, u.path)
}

func (d *Demo) login(ctx context.Context, w http.ResponseWriter, r *http.Request, u target, same, native bool, v *visitor, own map[string]string) error {
	data, small, err := readBody(r, 2000)
	if err != nil {
		return err
	}
	if !small {
		return fail(w, 413, "Request too large")
	}
	body, err := parseBody(data)
	if err != nil {
		return fail(w, 400, "Invalid request body")
	}
	if !demoAdminCredentials(body) {
		return fail(w, 401, "invalid email or password")
	}
	returnToken := get(body, "returnToken") == true
	if !same && (!native || !returnToken) {
		return fail(w, 403, "Native demo login requires JSON and returnToken: true")
	}
	if !same || v == nil {
		site := shopSite
		if same {
			site = kindOf(siteFor(own))
		}
		if v, err = d.provision(ctx, site); err != nil {
			return err
		}
		if same {
			setVisitorCookies(w, v, u.hostname)
		}
	}
	answer := newObject()
	if returnToken {
		answer.set("token", v.token)
	}
	if v.csrf != "" {
		answer.set("csrfToken", v.csrf)
	}
	answer.set("admin", newObject("email", "admin"))
	store := newObject("storeId", v.id, "slug", v.slug, "name", sampleName(v.site), "currency", "USD", "role", "manager")
	if v.site != shopSite {
		store.set("portfolio", true)
	}
	if v.site == portfolioSite {
		store.set("selling", false)
	}
	answer.set("stores", []any{store})
	return writeJSON(w, 200, answer)
}
