package adminsystem

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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
		if r.Method == http.MethodGet && r.URL.Path == checklistPath {
			body = gates(body)
		}
		_, _ = io.WriteString(w, body)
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
	out, err := outbound.New(outbound.Options{Env: "test", TestLookup: replay.Lookup, TestDial: w.Dial})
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
		Accounts: gateway.NewAccounts(db, key, w.Managed), SMTPHost: smtp, MasterKey: masterKey, RecoveryKitID: &kit,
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

// gates reduces a checklist to what both engines mean alike: whether each of the four facts holds. This engine's checklist says
// more about them, and decides the other lines by its own rules (readiness_test.go has those).
func gates(body string) string {
	var lines map[string]struct{ OK bool }
	if !strings.Contains(body, `"payments"`) || json.Unmarshal([]byte(body), &lines) != nil {
		return body // a refusal
	}
	out, _ := json.Marshal([]bool{lines["payments"].OK, lines["email"].OK, lines["recoveryKit"].OK, lines["offSiteBackup"].OK})
	return string(out)
}

const checklistPath = "/v1/admin/system/checklist"

// reduceCorpus copies a corpus with its checklists reduced, and points the replay at the copy.
func reduceCorpus(t *testing.T, file, env string) {
	path := os.Getenv(env)
	if path == "" {
		path = "testdata/" + file
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(path)
	must(err)
	defer f.Close()
	var in io.Reader = f
	if strings.HasSuffix(path, ".gz") {
		in, err = gzip.NewReader(f)
		must(err)
	}
	copied := filepath.Join(t.TempDir(), "corpus.jsonl")
	out, err := os.Create(copied)
	must(err)
	defer out.Close()
	lines, write := json.NewDecoder(in), json.NewEncoder(out)
	write.SetEscapeHTML(false)
	for {
		var line struct {
			Steps []map[string]json.RawMessage `json:"steps"`
		}
		if err := lines.Decode(&line); errors.Is(err, io.EOF) {
			break
		} else {
			must(err)
		}
		for _, step := range line.Steps {
			var method, path, body string
			_ = json.Unmarshal(step["m"], &method)
			_ = json.Unmarshal(step["p"], &path)
			_ = json.Unmarshal(step["b"], &body)
			if method == http.MethodGet && path == checklistPath {
				step["b"], err = json.Marshal(gates(body))
				must(err)
			}
		}
		must(write.Encode(line))
	}
	t.Setenv(env, copied)
}

func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	reduceCorpus(t, "adminsystem.jsonl.gz", "ENGINE_ADMINSYSTEM_CORPUS")
	replay.Run(t, "adminsystem.jsonl.gz", "ENGINE_ADMINSYSTEM_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		o := openWorld(t, db, w, true)
		return o.handler, o.wait
	})
}

func TestMatchesTypeScriptWithTheHubOff(t *testing.T) {
	db := testdb.Open(t, "4")
	reduceCorpus(t, "adminsystem-off.jsonl.gz", "ENGINE_ADMINSYSTEM_OFF_CORPUS")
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
