package adminsystem

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const (
	masterKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"
	vaultKeys = "1:BwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwcHBwc=,2:CQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQkJCQk="
	hubTarget = `[{"id":"target-one","label":"Target One","origin":"https://one.example.com","clientId":"client-one","clientSecret":"ssssssssssssssssssssssssssssssssssssssss"},` +
		`{"id":"target-two","label":" Two ","origin":"https://two.example.com","clientId":"client-two","clientSecret":"tttttttttttttttttttttttttttttttttttttttt"}]`
)

func owner(t *testing.T) replay.Owner {
	c := testdb.Owner(t)
	return replay.Owner{Exec: func(sql string) error { _, err := c.Exec(context.Background(), sql); return err }, Texts: func(sql string) (out []string, err error) {
		rows, err := c.Query(context.Background(), sql)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, rows.Err()
	}}
}

func lookup(settings map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := settings[name]; return v, ok }
}

// hidden is what two runs cannot share: the values each engine makes up. Its twin is HIDE in scripts/oracle/adminsystem.vec.ts.
var hidden = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`(sr_hub=)[A-Za-z0-9_-]{43}`), "${1}<hub>"}, {regexp.MustCompile(`(sr_hub_csrf=)[0-9a-f]{32}`), "${1}<csrf>"},
	{regexp.MustCompile(`(sr_admin=)[0-9a-f]{64}`), "${1}<session>"}, {regexp.MustCompile(`(sr_csrf=)[0-9a-f]{32}`), "${1}<csrf>"},
	{regexp.MustCompile(`("(?:csrf|csrfToken)":")[0-9a-f]{32}"`), `${1}<csrf>"`}, {regexp.MustCompile(`("token":")[0-9a-f]{64}"`), `${1}<session>"`},
	{regexp.MustCompile(`store-[0-9a-f]{8}\b`), "store-<r>"}, {regexp.MustCompile(`(enrolled=)[0-9a-f-]{36}`), "${1}<id>"},
	{regexp.MustCompile(`(state=)[A-Za-z0-9_-]{43}`), "${1}<state>"}, {regexp.MustCompile(`(code_challenge=)[A-Za-z0-9_-]{43}`), "${1}<challenge>"},
	{regexp.MustCompile(`(try again in )\d+s`), "${1}<n>s"}, {regexp.MustCompile(`TRY_AGAIN_IN_\d+S`), "TRY_AGAIN_IN_<N>S"}, {regexp.MustCompile(`("retryAfterSeconds":)\d+`), "${1}<n>"},
	{regexp.MustCompile(`("codeVerifier":")[A-Za-z0-9_-]{64}"`), `${1}<verifier>"`},
}

func hide(s string) string {
	for _, h := range hidden {
		s = h.re.ReplaceAllString(s, h.to)
	}
	return s
}

// masked answers as the generator's wrapper of the TypeScript app does: random values hidden, every cookie in one header.
func masked(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		for k, v := range rec.Header() {
			if k == "Set-Cookie" {
				for i := range v {
					v[i] = hide(v[i])
				}
				w.Header().Set(k, strings.Join(v, ", "))
				continue
			}
			for _, x := range v {
				w.Header().Add(k, hide(x))
			}
		}
		if rec.Code == http.StatusTooManyRequests { // the replay compares this header only by the value recorded; its presence is compared here
			w.Header().Set("X-Had-Retry-After", map[bool]string{true: "yes", false: "no"}[rec.Header().Get("Retry-After") != ""])
			w.Header().Set("Retry-After", "<n>")
		}
		w.WriteHeader(rec.Code)
		body := hide(rec.Body.String())
		if r.Method == http.MethodGet && r.URL.Path == checklistPath && rec.Code == http.StatusOK {
			if wrong := flaw(body); wrong != "" {
				body = "this engine's checklist: " + wrong
			}
		}
		_, _ = io.WriteString(w, reduced(r.Method, r.URL.Path, body))
	})
}

// toStandIn leads every call to a target to the provider stand-in, which records it. A verifier is random and hidden like on the TypeScript side.
type toStandIn struct{ w *replay.World }

func (t toStandIn) RoundTrip(r *http.Request) (*http.Response, error) {
	body := ""
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		body = hide(string(raw))
	}
	u, _ := url.Parse(t.w.Provider.URL)
	out := r.Clone(r.Context())
	out.URL.Scheme, out.URL.Host, out.Host = u.Scheme, u.Host, r.URL.Host
	out.Body, out.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
	return http.DefaultTransport.RoundTrip(out)
}

// stubReports is Build with the configuration projection the generator also stubs: that body depends on the process.
type stubReports struct{ Build }

func (stubReports) EffectiveConfig(_ context.Context, st *auth.StoreAccess) (any, error) {
	return obj{kv("schema", "config/v1"), kv("store", obj{kv("slug", st.Slug)}), kv("intended", obj{}), kv("deployment", obj{})}, nil
}

type world struct {
	svc      *Service
	sessions *auth.Service
	handler  http.Handler
	raw      http.Handler
	wait     func()
}

func openWorld(t *testing.T, db *tenancy.DB, w *replay.World, hub bool) *world {
	quiet := slog.New(slog.DiscardHandler)
	managed := w.Managed != ""
	env := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey, "STOREFRONT_URL": "https://store.example.com"}
	if managed {
		env["STRIPE_SECRET_KEY_LIVE"] = "sk_live_managed0002"
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	config, err := auth.ConfigFromLookup(lookup(env))
	must(err)
	limits, err := ratelimit.ConfigFromLookup(lookup(env))
	must(err)
	key, err := secrets.ParseKey(masterKey)
	must(err)
	out, err := outbound.New(outbound.Options{Env: "test", TestLookup: replay.Lookup, TestDial: w.Dial, TestPlain: true})
	must(err)
	edge, err := cache.New(context.Background(), db, cache.Config{StorefrontURL: env["STOREFRONT_URL"], Token: "synthetic", Zone: "synthetic"}, quiet, cache.Options{TestEndpoint: w.Edge.URL + "/client/v4", TestBackoff: time.Millisecond})
	must(err)
	sessions := auth.New(config, db, quiet)
	var h *Hub
	if hub {
		h, err = ParseHub("https://hub.example.com", hubTarget, vaultKeys, false, &http.Client{Transport: toStandIn{w}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
		must(err)
	}
	kit := "kit-synthetic"
	smtp := ""
	if managed {
		smtp = "relay.example.com"
	}
	s, err := New(Deps{DB: db, Auth: sessions, Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, Stripe: stripe.CredsFromEnv(lookup(env)),
		Key: key, Accounts: gateway.NewAccounts(db, key, w.Managed), SMTPHost: smtp, MasterKey: masterKey, RecoveryKitID: &kit,
		Reports: stubReports{Build{Root: "testdata/build", EngineVersion: "0.1.0", Node: "v26.15.0"}}, Hub: h, PushEnabled: !managed, APNSDefault: "production",
		Canary: Canary{Outbound: out, Email: canaryMails(t, env)}, Log: quiet},
		adminreq.Configs{DB: db, Cache: edge, Changed: w.StoreChanged, Log: quiet})
	must(err)
	table := s.Routes()
	for pattern, handle := range table {
		table[pattern] = func(w http.ResponseWriter, r *http.Request) error { // what the server's own logger shows for a failure
			err := handle(w, r)
			if _, known := err.(interface{ Error() string }); err != nil && known {
				s.Log.Debug("route failed", "route", pattern, "err", err.Error())
			}
			return err
		}
	}
	routes, err := replay.Stack(table, sessions, nil)
	must(err)
	return &world{s, sessions, masked(routes), routes, edge.Wait}
}

// gates reduces a checklist to what both engines mean alike: whether each of these facts holds. This engine's checklist says more
// about them, tells shipping and tax apart, and decides products, domain, payments and email by its own rules (readiness_test.go
// has those): the TypeScript engine counted products that nobody can buy, took test keys for live ones, and trusted a test email
// after its relay was gone.
func gates(body string) string {
	var lines map[string]struct{ OK bool }
	if !strings.Contains(body, `"payments"`) || json.Unmarshal([]byte(body), &lines) != nil {
		return body // a refusal
	}
	var out []bool
	for _, key := range []string{"shippingAndTax", "recoveryKit", "offSiteBackup"} {
		out = append(out, lines[key].OK)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

// flaw names what is wrong with a checklist of this engine, whatever the TypeScript engine had recorded.
func flaw(body string) string {
	var lines map[string]struct {
		OK, BlocksPublish          *bool
		Detail, Requirement, State string
		CheckedAt                  *string
	}
	if err := json.Unmarshal([]byte(body), &lines); err != nil {
		return err.Error()
	}
	for _, key := range []string{"products", "domain", "payments", "email", "shipping", "tax", "shippingAndTax", "recoveryKit", "offSiteBackup"} {
		x := lines[key]
		if x.OK == nil || x.Detail == "" {
			return key + " is missing or says nothing"
		}
		if key == "shippingAndTax" { // the older form of the two lines before it
			continue
		}
		switch {
		case !slices.Contains([]string{"required", "recommended", "manual", "not_applicable"}, x.Requirement), !slices.Contains([]string{"verified", "configured", "missing", "unavailable"}, x.State):
			return key + " has an unknown requirement or state"
		case x.BlocksPublish == nil || *x.BlocksPublish != (x.Requirement == "required" && !*x.OK):
			return key + " is wrong about publishing"
		case x.State == "verified" && !*x.OK, x.State == "missing" && *x.OK && x.Requirement == "required", x.CheckedAt != nil && x.State != "verified":
			return key + " contradicts itself"
		}
	}
	if len(lines) != 9 {
		return "there is a line that this test does not know"
	}
	return ""
}

const checklistPath = "/v1/admin/system/checklist"

func reduced(method, path, body string) string {
	if method == http.MethodGet && path == checklistPath {
		return gates(body)
	}
	return body
}

func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Reduce(t, "adminsystem.jsonl.gz", "ENGINE_ADMINSYSTEM_CORPUS", reduced)
	replay.Run(t, "adminsystem.jsonl.gz", "ENGINE_ADMINSYSTEM_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		o := openWorld(t, db, w, true)
		return o.handler, o.wait
	})
}

func TestMatchesTypeScriptWithTheHubOff(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Reduce(t, "adminsystem-off.jsonl.gz", "ENGINE_ADMINSYSTEM_OFF_CORPUS", reduced)
	replay.Run(t, "adminsystem-off.jsonl.gz", "ENGINE_ADMINSYSTEM_OFF_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		o := openWorld(t, db, w, false)
		return o.handler, o.wait
	})
}

func canaryMails(t *testing.T, env map[string]string) func(context.Context, *tenancy.Tx, CanaryStore, string, string) (string, error) {
	send, err := CanaryMail(effects.Config{StorefrontURL: env["STOREFRONT_URL"], SMTPFrom: "shop@default.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	return send
}
