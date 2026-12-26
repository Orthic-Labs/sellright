// Package accounttest drives the shopper routes of two engines through the same stories and compares everything they answer and
// leave behind. A package with routes of its own adds them through Extra; only tests import this one.
package accounttest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/Orthic-Labs/sellright/engine/internal/account"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/content"
	"github.com/Orthic-Labs/sellright/engine/internal/contract"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/shopper"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// ID is a seeded row's id: both engines and the comparison see the same one.
func ID(kind, n int) string { return fmt.Sprintf("%08x-0000-4000-8000-0000%08x", kind, n) }

const (
	maxStories = 400
	oldKey     = "synthetic-legacy-contact-key"
	cutover    = 4102444800000 // 2100: old links are accepted by age alone
)

func legacyKeys() string {
	keys := map[string]any{}
	for n := 1; n <= maxStories; n++ {
		keys[ID(1, n)] = map[string]any{"secret": fmt.Sprint(oldKey, n), "issuedBefore": int64(cutover)}
	}
	b, _ := json.Marshal(keys)
	return string(b)
}

// Warehouse is the host of the synthetic warehouse system.
const Warehouse = "warehouse.example"

// settings is what both engines run with. Every value is synthetic.
func settings() map[string]string {
	return map[string]string{"NODE_ENV": "test", "HOST": "127.0.0.1", "JOBS_ENABLED": "0", "RATE_LIMIT_BACKEND": "postgres", "PGPOOL_MAX": "6", "PGJOBS_POOL_MAX": "2", "PGLOCKS_POOL_MAX": "1",
		"PGADVISORY_POOL_MAX": "2", "TRUSTED_PROXY_HEADER": "x-real-ip", "COOKIE_SECRET": "synthetic-cookie-secret-of-forty-letters", "STOREFRONT_URL": "https://default.example.com/",
		"SMTP_FROM": "shop@default.example.com", "STOREFRONT_URL_BY_APP": "viewright=https://view.example.com/", "EMAIL_FROM_BY_APP": "viewright=hello@view.example.com", "MAGIC_LINK_ENABLED": "true",
		"GOOGLE_CLIENT_ID": "google-client", "APPLE_CLIENT_IDS": "com.example.app, com.example.web", "CONTACT_EMAIL": "team@default.example.com", "LEGACY_CONTACT_COMPAT_JSON": legacyKeys(), "PASSKEYS_ENABLED": "1",
		"SELLRIGHT_MASTER_KEY": strings.Repeat("ab", 32), "VERACORE_BASE_URL": "https://" + Warehouse, "VERACORE_USERNAME": "synthetic-user", "VERACORE_PASSWORD": "synthetic<&>password", "VERACORE_STORE_SLUG": "warehouse",
		"VERACORE_ORDERS_SINCE": "2026-01-01T00:00:00Z", "VERACORE_STOCK_APPLY": "1", "VERACORE_FREIGHT_CODES": `{"express":"FX2","bad":1}`}
}

// engine answers requests at base, and runs jobs at jobs.
type engine struct{ kind, base, jobs string }

// startTS runs the TypeScript engine until stop is called.
func startTS(dir, databaseURL, fake, logPath string, port, jobs int) (e engine, stop func(), err error) {
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return e, nil, err
	}
	cmd := exec.Command("node", "--import", "tsx", "account-server.vec.ts")
	cmd.Dir, cmd.Stdout, cmd.Stderr = dir, f, f
	for k, v := range settings() {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"), "HOME="+os.Getenv("HOME"), "DATABASE_URL="+databaseURL, "ACCT_FAKE="+fake, fmt.Sprint("PORT=", port), fmt.Sprint("ACCT_JOBS_PORT=", jobs))
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		return e, nil, err
	}
	stop = func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		f.Close()
	}
	e = engine{"ts", fmt.Sprint("http://127.0.0.1:", port), fmt.Sprint("http://127.0.0.1:", jobs)}
	for deadline := time.Now().Add(120 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if res, err := http.Get(e.jobs); err == nil {
			res.Body.Close()
			return e, stop, nil
		}
	}
	stop()
	return e, nil, errors.New("the TypeScript engine did not start; see " + logPath)
}

// redirect sends every request to the fake, keeping the host as the first path element.
type redirect struct{ fake *url.URL }

func (t redirect) RoundTrip(r *http.Request) (*http.Response, error) {
	c := r.Clone(r.Context())
	c.URL.Path, c.URL.RawPath = "/"+r.URL.Host+r.URL.Path, ""
	c.URL.Scheme, c.URL.Host, c.Host = t.fake.Scheme, t.fake.Host, t.fake.Host
	return http.DefaultTransport.RoundTrip(c)
}

// Do makes redirect a guarded client that has no guard: the guard has its own tests.
func (t redirect) Do(ctx context.Context, q outbound.Request) (*outbound.Response, error) {
	method := q.Method
	if method == "" {
		method = http.MethodGet
	}
	r, err := http.NewRequestWithContext(ctx, method, q.URL, strings.NewReader(string(q.Body)))
	if err != nil {
		return nil, err
	}
	r.Header = q.Header.Clone()
	res, err := t.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	return &outbound.Response{Status: res.StatusCode, Header: res.Header, Body: b}, err
}

var parameter = regexp.MustCompile(`\{([A-Za-z]+)\}`)

// Route is a handler of the Go engine; Job one of its background jobs.
type (
	Route = func(http.ResponseWriter, *http.Request) error
	Job   = func(ctx context.Context, q url.Values) (any, error)
)

// Parts are the pieces of the Go engine that every package's routes share.
type Parts struct {
	DB       *tenancy.DB
	Stores   *stores.Resolver
	StoreFor func(*http.Request) (*stores.Store, error)
	Locker   *locks.Locker
	Sessions *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	HTTP     *http.Client // every request goes to the arm's fake
	Mail     effects.Config
	Setting  func(string) (string, bool)
	Log      *slog.Logger
}

// Extra makes more routes and jobs of the Go engine. The TypeScript server has all of its routes anyway.
type Extra func(Parts) (map[string]Route, map[string]Job, error)

// handler assembles the Go routes behind the engine's middleware, in the server's order.
func handler(db *tenancy.DB, fake string, log *slog.Logger, extra Extra) (http.Handler, error) {
	values := settings()
	get := func(k string) (string, bool) { v, ok := values[k]; return v, ok }
	at, err := url.Parse(fake)
	if err != nil {
		return nil, err
	}
	mails := effects.Config{StorefrontURL: values["STOREFRONT_URL"], SMTPFrom: values["SMTP_FROM"], StorefrontBy: values["STOREFRONT_URL_BY_APP"], FromByApp: values["EMAIL_FROM_BY_APP"]}
	authConfig, err := auth.ConfigFromLookup(get)
	if err != nil {
		return nil, err
	}
	limits, err := ratelimit.ConfigFromLookup(get)
	if err != nil {
		return nil, err
	}
	config, err := account.ConfigFromLookup(get, mails)
	if err != nil {
		return nil, err
	}
	resolver := stores.NewResolver(db, false, "damned", nil) // env.ts's default slug
	storeFor := func(r *http.Request) (*stores.Store, error) {
		return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
	}
	locker, sessions, limiter, client := locks.New(db), auth.New(authConfig, db, log), ratelimit.New(limits, db), &http.Client{Transport: redirect{at}}
	master, _ := get("SELLRIGHT_MASTER_KEY")
	key, err := secrets.ParseKey(master)
	if err != nil {
		return nil, err
	}
	points := loyalty.New(locker, func(context.Context, *tenancy.Tx, loyalty.PointsMail) error { return nil })
	a, err := account.New(config, account.Deps{DB: db, StoreFor: storeFor, Auth: sessions, Gate: auth.NewPasswordGate(), Limiter: limiter, ClientIP: limits.ClientIP, Locker: locker, Loyalty: points, HTTP: client, Log: log, Keys: storekeys.Reader{DB: db, Key: key}})
	if err != nil {
		return nil, err
	}
	s, err := shopper.New(shopper.ConfigFromLookup(get, mails), shopper.Deps{DB: db, StoreFor: storeFor, StoreBySlug: resolver.BySlug, Auth: sessions, Limiter: limiter, ClientIP: limits.ClientIP, HTTP: client,
		SheerID: redirect{at}, Log: log, Key: key})
	if err != nil {
		return nil, err
	}
	routes, jobs := map[string]Route{}, map[string]Job{}
	if extra != nil {
		if routes, jobs, err = extra(Parts{db, resolver, storeFor, locker, sessions, limiter, limits.ClientIP, client, mails, get, log}); err != nil {
			return nil, err
		}
	}
	for pattern, h := range a.Routes() {
		routes[pattern] = h
	}
	for pattern, h := range s.Routes() {
		routes[pattern] = h
	}
	mux := chi.NewRouter()
	mux.Use(httpx.RecordRoute, middleware.GetHead)
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, "404 Not Found")
	}
	mux.NotFound(notFound)
	mux.MethodNotAllowed(notFound)
	for pattern, h := range routes {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := h(w, r); err != nil {
				httpx.Fail(w, r, log, false, err)
			}
		})
	}
	var h http.Handler = content.PublishGate(storeFor)(mux)
	var table []auth.Route
	var builtin []string
	for pattern := range routes {
		method, path, _ := strings.Cut(pattern, " ")
		path = parameter.ReplaceAllString(path, ":$1")
		table, builtin = append(table, auth.Route{Method: method, Template: path}), append(builtin, method+" "+path)
	}
	known, err := auth.NewRouteTable(table)
	if err != nil {
		return nil, err
	}
	agents, err := auth.NewAgentRoutes(builtin, nil)
	if err != nil {
		return nil, err
	}
	h = auth.RequireAdminCredential(auth.AdminCSRF(sessions.AgentGuard(known, agents)(auth.ShopCSRF(h))))
	h = httpx.Recover(log)(h)
	h = httpx.CORS(func(*http.Request, string) bool { return false })(h)
	h = contract.Checked(httpx.CachePolicy(httpx.RequestIDs(h)))
	all := http.NewServeMux()
	all.Handle("/", h)
	job := func(path string, run Job) {
		all.HandleFunc("/__job"+path, func(w http.ResponseWriter, r *http.Request) {
			out, err := run(r.Context(), r.URL.Query())
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			e := json.NewEncoder(w)
			e.SetEscapeHTML(false)
			_ = e.Encode(out)
		})
	}
	job("/restock", func(ctx context.Context, q url.Values) (any, error) {
		events, notified, err := s.SweepRestock(ctx, q.Get("store"), 200)
		return map[string]int{"events": events, "notified": notified}, err
	})
	job("/notify", func(ctx context.Context, q url.Values) (any, error) {
		n, err := s.NotifyRestock(ctx, q.Get("store"), q.Get("variant"))
		return map[string]int{"notified": n}, err
	})
	job("/verifications", func(ctx context.Context, q url.Values) (any, error) {
		n, err := s.SweepVerifications(ctx, q.Get("store"))
		return map[string]int{"expired": n}, err
	})
	for path, run := range jobs {
		job(path, run)
	}
	return all, nil
}

func startGo(db *tenancy.DB, fake string, log *slog.Logger, extra Extra) (engine, func(), error) {
	h, err := handler(db, fake, log, extra)
	if err != nil {
		return engine{}, nil, err
	}
	s := httptest.NewServer(h)
	return engine{"go", s.URL, s.URL + "/__job"}, s.Close, nil
}

// Fake plays the outside services and remembers what it was asked.
type Fake struct {
	*httptest.Server
	mu      sync.Mutex
	calls   []string
	details map[string]string // SheerID's answer per verification id
	hosts   map[string]Host
}

// Host plays one more outside service. It is called with a lock held, one request at a time.
type Host func(w http.ResponseWriter, r *http.Request, body string)

// Host lets the story answer for a host. What it is asked is recorded with its body.
func (r *R) Host(name string, h Host) {
	r.arm.fake.mu.Lock()
	defer r.arm.fake.mu.Unlock()
	r.arm.fake.hosts[name] = h
}

// ForgetCalls drops what the outside services were asked so far.
func (r *R) ForgetCalls() {
	r.arm.fake.mu.Lock()
	defer r.arm.fake.mu.Unlock()
	r.arm.fake.calls = nil
}

func newFake() *Fake {
	f := &Fake{details: map[string]string{}, hosts: map[string]Host{}}
	f.Server = httptest.NewServer(f)
	return f
}

func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	host, path, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	form, _ := url.ParseQuery(string(body))
	f.mu.Lock()
	defer f.mu.Unlock()
	if h := f.hosts[host]; h != nil {
		f.calls = append(f.calls, fmt.Sprintf("%s %s/%s %s %s\n%s", r.Method, host, path, r.Header.Get("Content-Type"), r.Header.Get("Soapaction"), body))
		h(w, r, string(body))
		return
	}
	if host != "appleid.apple.com" { // its keys are cached for an hour by either engine
		f.calls = append(f.calls, fmt.Sprintf("%s %s/%s?%s %s %s", r.Method, host, path, r.URL.Query().Encode(), form.Encode(), r.Header.Get("Authorization")))
	}
	w.Header().Set("Content-Type", "application/json")
	switch host {
	case "oauth2.googleapis.com": // the credential is the answer
		var a struct {
			Status int
			Body   string
		}
		if json.Unmarshal([]byte(r.URL.Query().Get("id_token")), &a) != nil || a.Status == 0 {
			a.Status = 400
		}
		w.WriteHeader(a.Status)
		_, _ = io.WriteString(w, a.Body)
	case "appleid.apple.com":
		_, _ = io.WriteString(w, appleKeySet())
	case "challenges.cloudflare.com":
		_, _ = fmt.Fprintf(w, `{"success":%t}`, form.Get("response") == "pass")
	case "auth.sheerid.com":
		if form.Get("client_secret") == "wrong" {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = io.WriteString(w, `{"access_token":"synthetic","expires_in":3600}`)
	case "services.sheerid.com":
		id := strings.TrimSuffix(strings.TrimPrefix(path, "rest/v2/verification/"), "/details")
		if f.details[id] == "" {
			w.WriteHeader(http.StatusNotFound)
		}
		_, _ = io.WriteString(w, f.details[id])
	default:
		w.WriteHeader(http.StatusTeapot)
	}
}

func (f *Fake) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls, f.details, f.hosts = nil, map[string]string{}, map[string]Host{}
}
