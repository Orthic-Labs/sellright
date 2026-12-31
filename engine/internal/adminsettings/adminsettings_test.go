package adminsettings

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const masterKey = "kkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkkk"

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

// open builds the service around one scenario's stand-ins.
func open(t *testing.T, db *tenancy.DB, w *replay.World) (*Service, http.Handler, func()) {
	quiet := slog.New(slog.DiscardHandler)
	env := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey, "STOREFRONT_URL": "https://store.example.com"}
	if w.Managed != "" {
		env["SMTP_HOST"], env["ADMIN_PUBLIC_URL"] = "relay.example.com", "https://admin.example.com/"
		env["STRIPE_SECRET_KEY_TEST"], env["STRIPE_WEBHOOK_SECRET"], env["STRIPE_SECRET_KEY_LIVE"] = "sk_test_managed0001", "whsec_managed", "sk_live_managed0002"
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
	s, err := New(Deps{DB: db, Auth: sessions, Cache: edge, Key: key, Accounts: gateway.NewAccounts(db, key, w.Managed), Stripe: stripe.CredsFromEnv(lookup(env)),
		Endpoint: gateway.TestEndpoint{Env: "test", BaseURL: w.Provider.URL}, Outbound: out, Mail: w, Letters: letters.New(effects.Config{StorefrontURL: env["STOREFRONT_URL"], SMTPFrom: "shop@default.example.com"}),
		Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, StoreChanged: w.StoreChanged, StorefrontURL: env["STOREFRONT_URL"], AdminURL: env["ADMIN_PUBLIC_URL"],
		SMTPHost: env["SMTP_HOST"], Log: quiet})
	must(err)
	h, err := replay.Stack(s.Routes(), sessions, nil)
	must(err)
	return s, h, edge.Wait
}

var (
	storefrontPart = regexp.MustCompile(`,"storefront":\{[^}]*\}`)
	updatedPart    = regexp.MustCompile(`,"updatedAt":(?:null|"[^"]*")`)
	previewPart    = regexp.MustCompile(`"token":"([^"]*)","previewUrl":(?:null|"[^"]*")`)
)

// asRecorded takes away what this engine tells beyond the TypeScript one: where a store's shop is, where a customer goes after signing in, and when a key changed. Its
// preview link leads to the store's own shop, not always to the installation's. safety_test.go and readiness_test.go check these.
func asRecorded(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		body := rec.Body.String()
		switch r.URL.Path {
		case "/v1/admin/settings/store":
			body = strings.Replace(body, `,"afterSignInUrl":null`, "", 1)
		case "/v1/admin/settings/identity":
			body = storefrontPart.ReplaceAllString(body, "")
		case "/v1/admin/payments/settings":
			body = updatedPart.ReplaceAllString(body, "")
		case publishPath:
			body = withoutStrict(r.Method, publishPath, body)
		case "/v1/admin/settings/preview-token":
			body = previewPart.ReplaceAllString(body, `"token":"$1","previewUrl":"https://store.example.com/?preview_token=$1"`)
		}
		maps.Copy(w.Header(), rec.Header())
		w.WriteHeader(rec.Code)
		_, _ = io.WriteString(w, body)
	})
}

// lettingMailPasswordsMove hides the saved mail password from a change of the relay that does not bring it. The TypeScript engine let
// the old one follow to any server; this one asks for it again (TestMailPasswordStaysWithItsServer).
func lettingMailPasswordsMove(t *testing.T, rows replay.Owner, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/v1/admin/email/settings" {
			next.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var aside []string
		if !bytes.Contains(body, []byte(`"credential"`)) {
			if aside, err = rows.Texts("delete from store_secret s where provider = 'smtp' returning to_jsonb(s)::text"); err != nil {
				t.Error(err)
			}
		}
		next.ServeHTTP(w, r)
		for _, row := range aside {
			if err := rows.Exec("insert into store_secret select * from jsonb_populate_record(null::store_secret, '" + strings.ReplaceAll(row, "'", "''") + "')"); err != nil {
				t.Error(err)
			}
		}
	})
}

const publishPath = "/v1/admin/settings/publish"

var strict = regexp.MustCompile(`"(?:payments|email)",?`)

// withoutStrict leaves payments and email out of what a refused publish names: the TypeScript engine let a store open whose
// checkout ran on test keys, or whose keys or mail settings changed after their test. This one does not (readiness_test.go).
func withoutStrict(_, path, body string) string {
	if path != publishPath {
		return body
	}
	named, rest, refused := strings.Cut(body, "]")
	if !refused || !strings.HasPrefix(named, `{"failing":[`) {
		return body
	}
	return strings.TrimSuffix(strict.ReplaceAllString(named, ""), ",") + "]" + rest
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	rows := owner(t)
	// The scenarios claim hostnames, and one store holds a hostname at a time: none of another suite's is kept.
	if err := rows.Exec("UPDATE store SET config = config - 'hostnames' WHERE config ? 'hostnames'"); err != nil {
		t.Fatal(err)
	}
	replay.Reduce(t, "adminsettings.jsonl.gz", "ENGINE_ADMINSETTINGS_CORPUS", withoutStrict)
	replay.Run(t, "adminsettings.jsonl.gz", "ENGINE_ADMINSETTINGS_CORPUS", rows, func(w *replay.World) (http.Handler, func()) {
		_, h, wait := open(t, db, w)
		return asRecorded(lettingMailPasswordsMove(t, rows, h)), wait
	})
}

func TestMatchesTypeScriptOnAManagedServer(t *testing.T) {
	db := testdb.Open(t, "4")
	rows := owner(t)
	if err := rows.Exec("UPDATE store SET config = config - 'hostnames' WHERE config ? 'hostnames'"); err != nil {
		t.Fatal(err)
	}
	replay.Reduce(t, "adminsettings-managed.jsonl.gz", "ENGINE_ADMINSETTINGS_MANAGED_CORPUS", withoutStrict)
	replay.Run(t, "adminsettings-managed.jsonl.gz", "ENGINE_ADMINSETTINGS_MANAGED_CORPUS", rows, func(w *replay.World) (http.Handler, func()) {
		_, h, wait := open(t, db, w)
		return asRecorded(lettingMailPasswordsMove(t, rows, h)), wait
	})
}
