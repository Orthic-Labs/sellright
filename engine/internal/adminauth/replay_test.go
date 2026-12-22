package adminauth

import (
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const masterKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

var hubSecret = fmt.Sprintf("%x", sha256.Sum256([]byte("hub-secret")))

func lookup(settings map[string]string) func(string) (string, bool) {
	return func(name string) (string, bool) { v, ok := settings[name]; return v, ok }
}

// The same masks as maskBody and maskCookie in scripts/oracle/adminauth.vec.ts: what two runs cannot share.
var answerMasks = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`("csrfToken":")[0-9a-f]{32}"`), `${1}<csrf>"`},
	{regexp.MustCompile(`("token":")[0-9a-f]{64}"`), `${1}<session>"`},
	{regexp.MustCompile(`("token":")sra_[A-Za-z0-9_-]{43}"`), `${1}<agent>"`},
	{regexp.MustCompile(`("challengeToken":")[A-Za-z0-9_-]{43}"`), `${1}<challenge>"`},
	{regexp.MustCompile(`("setupId":")[A-Za-z0-9_-]{43}"`), `${1}<setup>"`},
	{regexp.MustCompile(`("secret":")[A-Z2-7]{32}"`), `${1}<secret>"`},
	{regexp.MustCompile(`("otpauthUri":")(?:[^"\\]|\\.)*"`), `${1}<uri>"`},
	{regexp.MustCompile(`("qrSvg":")(?:[^"\\]|\\.)*"`), `${1}<svg>"`},
	{regexp.MustCompile(`\b[a-z2-7]{4}(?:-[a-z2-7]{4}){3}\b`), `<recovery>`},
	{regexp.MustCompile(`(code=)[A-Za-z0-9_-]{43}`), `${1}<code>`},
	{regexp.MustCompile(`-agent-[0-9a-f]{8}@agents\.invalid`), `-agent-<r>@agents.invalid`},
	{regexp.MustCompile(`("retryAfterSeconds":)\d+`), `${1}<n>`},
	{regexp.MustCompile(`(try again in )\d+s`), `${1}<n>s`},
}

var cookieMasks = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(sr_admin=)[0-9a-f]{64}`), `${1}<session>`},
	{regexp.MustCompile(`(sr_csrf=)[0-9a-f]{32}`), `${1}<csrf>`},
}

func maskAnswer(s string) string {
	for _, m := range answerMasks {
		s = m.re.ReplaceAllString(s, m.with)
	}
	return s
}

// masked answers with the masked bytes, and one Set-Cookie header holding every cookie, as the generator records it.
//
// before runs ahead of every request: it empties the table of spent time steps, as the generator does (which steps are spent depends on how fast
// the requests come, and a replay is faster than the recording). The replay guard has its own tests.
func masked(next http.Handler, before func()) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		before()
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		if rec.Code == http.StatusTooManyRequests {
			_, has := rec.Header()["Retry-After"]
			w.Header().Set("X-Retry-After-Present", fmt.Sprint(has))
		}
		for k, v := range rec.Header() {
			if k == "Set-Cookie" {
				joined := strings.Join(v, ", ")
				for _, m := range cookieMasks {
					joined = m.re.ReplaceAllString(joined, m.with)
				}
				w.Header().Set(k, joined)
				continue
			}
			w.Header()[k] = v
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write([]byte(maskAnswer(rec.Body.String())))
	})
}

// post stands in for the mailer: a reset link is masked as the generator masks it, then the world records the mail.
type post struct{ w *replay.World }

var resetLink = regexp.MustCompile(`(reset-password\?token=)[A-Za-z0-9_-]{43}`)

func (p post) Send(ctx context.Context, store string, m delivery.Mail) error {
	m.Text, m.HTML = resetLink.ReplaceAllString(m.Text, "${1}<token>"), resetLink.ReplaceAllString(m.HTML, "${1}<token>")
	return p.w.Send(ctx, store, m)
}

type fixture struct {
	db      *tenancy.DB
	service *Service
	handler http.Handler // answers masked as the corpus has them
	raw     http.Handler
	wait    func()
}

func open(t *testing.T, db *tenancy.DB, w *replay.World, extra map[string]string) *fixture {
	return openLogging(t, db, w, extra, slog.New(slog.DiscardHandler))
}

func openLogging(t *testing.T, db *tenancy.DB, w *replay.World, extra map[string]string, quiet *slog.Logger) *fixture {
	t.Helper()
	env := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey, "STOREFRONT_URL": "https://store.example.com", "SMTP_FROM": "shop@default.example.com", "NODE_ENV": "test",
		"ADMIN_AGENT_TOKEN_TTL_DAYS": "30", "ADMIN_REQUIRE_TOTP": "off"}
	for k, v := range extra {
		env[k] = v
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
	edge, err := cache.New(context.Background(), db, cache.Config{StorefrontURL: env["STOREFRONT_URL"], Token: "synthetic", Zone: "synthetic"}, quiet, cache.Options{TestEndpoint: w.Edge.URL + "/client/v4", TestBackoff: time.Millisecond})
	must(err)
	sessions := auth.New(config, db, quiet)
	resolver := stores.NewResolver(db, false, "", nil)
	hub := `[{"id":"hub","redirectUri":"https://hub.example.com/cb","secretSha256":"` + hubSecret + `"}]`
	s, err := New(Deps{DB: db, Auth: sessions, Cache: edge, StoreChanged: w.StoreChanged, Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP,
		StoreFor: func(r *http.Request) (*stores.Store, error) {
			return resolver.ForRequest(r.Context(), r.Header.Get("X-Store-Slug"), r.Header.Get("X-Forwarded-Host"), r.Host)
		},
		Mail: post{w}, Letters: letters.New(effects.Config{StorefrontURL: env["STOREFRONT_URL"], SMTPFrom: env["SMTP_FROM"]}), StorefrontURL: env["STOREFRONT_URL"], AdminURL: env["ADMIN_PUBLIC_URL"],
		PasskeysEnabled: env["PASSKEYS_ENABLED"] != "0", HandoffIssuer: "https://admin.example.com", HandoffClients: hub, Log: quiet})
	must(err)
	h, err := replay.Stack(s.Routes(), sessions, nil)
	must(err)
	spent := owner(t)
	clear := func() {
		if err := spent.Exec("DELETE FROM admin_totp_used_step"); err != nil {
			t.Error(err)
		}
	}
	return &fixture{db: db, service: s, handler: masked(h, clear), raw: h, wait: func() { s.Wait(); edge.Wait() }}
}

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

// dropRecordingTriggers removes, when the test ends, the two triggers the corpus installs to make random agent addresses
// comparable. The test database is shared with other packages, and the one on admin_user draws an id on every insert.
func dropRecordingTriggers(t *testing.T) {
	o := owner(t)
	t.Cleanup(func() {
		for _, sql := range []string{"DROP TRIGGER IF EXISTS adminauth_flatten_user ON admin_user", "DROP TRIGGER IF EXISTS adminauth_flatten_audit ON audit_log"} {
			if err := o.Exec(sql); err != nil {
				t.Error(err)
			}
		}
	})
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	dropRecordingTriggers(t)
	replay.Run(t, "adminauth.jsonl.gz", "ENGINE_ADMINAUTH_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		f := open(t, db, w, nil)
		return f.handler, f.wait
	})
}

// The second corpus runs with ADMIN_REQUIRE_TOTP=privileged and passkeys off (FUZZ_REQUIRE_TOTP=privileged FUZZ_PASSKEYS=0).
func TestMatchesTypeScriptRequiringSecondFactor(t *testing.T) {
	db := testdb.Open(t, "4")
	dropRecordingTriggers(t)
	replay.Run(t, "adminauth-strict.jsonl.gz", "ENGINE_ADMINAUTH_STRICT_CORPUS", owner(t), func(w *replay.World) (http.Handler, func()) {
		f := open(t, db, w, map[string]string{"ADMIN_REQUIRE_TOTP": "privileged", "PASSKEYS_ENABLED": "0"})
		return f.handler, f.wait
	})
}
