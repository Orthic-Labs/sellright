package operator_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/config"
	"github.com/Orthic-Labs/sellright/engine/internal/operator"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

const migrations = "../migrations/sql"

var masterKey = strings.Repeat("ab", 32)

// world is one test's own migrated database and the environment the commands run in.
type world struct {
	t     *testing.T
	env   map[string]string
	query func(string) string
	exec  func(string)
}

type result struct {
	code     int
	out, err string
}

func (w *world) run(extra map[string]string, name string, args ...string) result {
	w.t.Helper()
	var out, errOut bytes.Buffer
	code := operator.Run(w.t.Context(), name, args, operator.Host{Stdout: &out, Stderr: &errOut,
		Env: func(k string) (string, bool) {
			if v, ok := extra[k]; ok {
				return v, true
			}
			v, ok := w.env[k]
			return v, ok
		},
		Build: func(ctx context.Context, c config.Config, db *tenancy.DB, log *slog.Logger) (operator.App, error) {
			app, err := compose.New(ctx, c, db, log, compose.Extensions{})
			if err != nil {
				return operator.App{}, err
			}
			return operator.App{Handler: app.Server.Handler(), Close: func() { app.Close(context.Background()) }}, nil
		}})
	return result{code, out.String(), errOut.String()}
}

func newWorld(t *testing.T) *world {
	t.Helper()
	owner := testdb.Owner(t)
	name := fmt.Sprintf("operator_%d_test", rand.Uint32())
	if _, err := owner.Exec(t.Context(), "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := owner.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)"); err != nil {
			t.Error(err)
		}
	})
	_, raw := testdb.Env(t)
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	w := &world{t: t, env: map[string]string{"NODE_ENV": "test", "DATABASE_URL": u.String(), "MIGRATIONS_DIR": migrations,
		"MAINTENANCE_FLAG_FILE": filepath.Join(t.TempDir(), "state", "MAINTENANCE")}}
	if r := w.run(nil, "migrate"); r.code != 0 || !strings.HasSuffix(r.out, "[migrate] database is up to date\n") {
		t.Fatalf("migrate: %+v", r)
	}
	db, err := tenancy.Open(t.Context(), testdb.Config(t, u.String(), "2"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	w.query = func(sql string) (out string) {
		t.Helper()
		err := db.WithoutStore(t.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "SELECT coalesce(("+sql+")::text, '')").Scan(&out)
		})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	w.exec = func(sql string) {
		t.Helper()
		if err := db.WithoutStore(t.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, sql)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func expect(t *testing.T, r result, code int, out, errOut string) {
	t.Helper()
	if r.code != code || out != "*" && r.out != out || errOut != "*" && r.err != errOut {
		t.Fatalf("got code %d\nstdout %q\nstderr %q\nwant %d\nstdout %q\nstderr %q", r.code, r.out, r.err, code, out, errOut)
	}
}

func TestBootstrapAndAccounts(t *testing.T) {
	w := newWorld(t)
	expect(t, w.run(nil, "bootstrap"), 0, "[bootstrap] BOOTSTRAP_STORE_SLUG not set; skipping first-run bootstrap\n", "")
	env := map[string]string{"BOOTSTRAP_STORE_SLUG": " Acme ", "ADMIN_EMAIL": "Owner@Example.test", "ADMIN_PASSWORD": "synthetic-password-1",
		"BOOTSTRAP_STORE_CURRENCY": "eur", "BOOTSTRAP_STORE_HOSTNAMES": "Shop.Example.TEST., https://b.example.test:8443/x,shop.example.test",
		"BOOTSTRAP_STORE_URL": "https://Shop.Example.test:443/store/"}
	short := map[string]string{"BOOTSTRAP_STORE_SLUG": "acme", "ADMIN_EMAIL": "o@example.test", "ADMIN_PASSWORD": "short"}
	expect(t, w.run(short, "bootstrap"), 1, "", "[bootstrap] failed Error: ADMIN_PASSWORD must be at least 12 characters for first-run bootstrap\n")

	r := w.run(env, "bootstrap")
	store, admin := w.query("SELECT id FROM store"), w.query("SELECT id FROM admin_user")
	expect(t, r, 0, "[bootstrap] created store acme ("+store+")\n[bootstrap] created admin owner@example.test ("+admin+")\n[bootstrap] ensured owner@example.test is owner of acme\n", "")
	if got := w.query("SELECT concat_ws('|', slug, name, currency, config) FROM store"); got != `acme|acme|EUR|{"stripe": {"mode": "test"}, "payments": {"stripe": true}, "hostnames": ["shop.example.test", "b.example.test"], "storefrontUrl": "https://shop.example.test/store"}` {
		t.Fatalf("store %s", got)
	}
	hash := w.query("SELECT password_hash FROM admin_user")
	if !auth.VerifyPassword("synthetic-password-1", hash) {
		t.Fatal("the stored password does not verify")
	}
	expect(t, w.run(env, "bootstrap"), 0, "[bootstrap] store acme already exists; leaving settings unchanged\n[bootstrap] admin owner@example.test already exists; password unchanged\n[bootstrap] ensured owner@example.test is owner of acme\n", "")
	if w.query("SELECT password_hash FROM admin_user") != hash {
		t.Fatal("a rerun changed the password")
	}

	expect(t, w.run(nil, "seed-admin"), 1, "", "usage: ADMIN_PASSWORD=<pw> sellright-engine seed-admin <email>\n")
	expect(t, w.run(nil, "seed-admin", "owner@example.test", "synthetic-password-2"), 0,
		"[seed-admin] updated password for owner@example.test ("+admin+")\n[seed-admin] granted owner on acme\n[seed-admin] done\n", "")
	if !auth.VerifyPassword("synthetic-password-2", w.query("SELECT password_hash FROM admin_user")) {
		t.Fatal("seed-admin did not set the password")
	}

	w.exec("UPDATE admin_user SET kind = 'agent', password_hash = NULL")
	refused := "[script] refusing to touch agent identity owner@example.test\n"
	expect(t, w.run(nil, "seed-admin", "owner@example.test", "synthetic-password-2"), 3, "", refused)
	env["BOOTSTRAP_STORE_SLUG"] = "other"
	expect(t, w.run(env, "bootstrap"), 3, "", refused)
	if w.query("SELECT count(*) FROM store") != "1" {
		t.Fatal("a refused bootstrap wrote a store")
	}
}

// The installer creates the store without an admin: its owner claims it through the setup link.
func TestBootstrapWithoutAdmin(t *testing.T) {
	w := newWorld(t)
	env := map[string]string{"BOOTSTRAP_STORE_SLUG": "shop", "BOOTSTRAP_STORE_URL": "https://shop.example.test", "BOOTSTRAP_STORE_HOSTNAMES": "shop.example.test"}
	r := w.run(env, "bootstrap")
	expect(t, r, 0, "[bootstrap] created store shop ("+w.query("SELECT id FROM store")+")\n", "")
	expect(t, w.run(env, "bootstrap"), 0, "[bootstrap] store shop already exists; leaving settings unchanged\n", "")
	if w.query("SELECT count(*) FROM admin_user") != "0" {
		t.Fatal("an admin was created")
	}
	if got := w.query("SELECT config->>'published' FROM store"); got != "false" {
		t.Fatalf("a shop that nobody owns yet is open to the public: published %q", got)
	}
	env["ADMIN_EMAIL"] = "o@example.test"
	expect(t, w.run(env, "bootstrap"), 1, "", "[bootstrap] failed Error: ADMIN_EMAIL and ADMIN_PASSWORD go together: set both, or neither to claim the store with a setup link\n")
}

func TestSetupLink(t *testing.T) {
	w := newWorld(t)
	first, second := w.run(nil, "setup-link"), w.run(nil, "setup-link")
	for _, r := range []result{first, second} {
		if r.code != 0 || len(r.out) != 33 || !strings.HasPrefix(r.err, "[setup-link] token issued, expires ") || strings.Contains(r.err, strings.TrimSpace(r.out)) {
			t.Fatalf("%+v", r)
		}
	}
	got := w.query("SELECT string_agg(token_hash, ',') FROM setup_claim_token WHERE expires_at BETWEEN now() + interval '6 days 23 hours' AND now() + interval '7 days'")
	if got != auth.HashSetupClaimToken(strings.TrimSpace(second.out)) {
		t.Fatalf("only the newest token is live: %s", got)
	}
	expect(t, w.run(map[string]string{"ADMIN_PASSWORD": "synthetic-password-1"}, "seed-admin", "o@example.test"), 0, "*", "")
	expect(t, w.run(nil, "setup-link"), 1, "", "[setup-link] this installation is already claimed — use reset-admin instead\n")
}

func TestAgentToken(t *testing.T) {
	w := newWorld(t)
	expect(t, w.run(nil, "agent-token", "acme"), 1, "", "usage: sellright-engine agent-token <store-slug> <name> [staff|manager|read_only]\n")
	expect(t, w.run(nil, "agent-token", "acme", "bot", "owner"), 1, "", "*")
	expect(t, w.run(nil, "agent-token", "acme", "bot"), 2, "", "[agent-token] no store with slug acme\n")
	w.exec("INSERT INTO store (slug, name, currency) VALUES ('acme', 'Acme', 'USD')")

	created := w.run(nil, "agent-token", "acme", "bot")
	expect(t, created, 0, "*", "[agent-token] created \"bot\" on acme as staff\n")
	if !auth.IsAgentToken(created.out) || w.query("SELECT count(*) FROM admin_api_token WHERE revoked_at IS NULL AND expires_at > now() + interval '89 days'") != "1" {
		t.Fatalf("%+v", created)
	}
	if link := w.run(nil, "setup-link"); link.code != 0 {
		t.Fatalf("an agent seat is not an owner: %+v", link)
	}
	rotated := w.run(nil, "agent-token", "acme", "bot", "manager")
	expect(t, rotated, 0, "*", "[agent-token] rotated \"bot\" on acme\n")
	if rotated.out == created.out {
		t.Fatal("the token did not change")
	}
	if got := w.query("SELECT concat_ws(' ', count(*), count(revoked_at), count(DISTINCT expires_at)) FROM admin_api_token"); got != "2 1 1" {
		t.Fatalf("tokens %s", got)
	}
	if got := w.query("SELECT string_agg(concat_ws(' ', actor, action, data->>'role', data->>'revoked'), ';' ORDER BY action) FROM audit_log"); got != "agent-token script create staff;agent-token script rotate 1" {
		t.Fatalf("audit %s", got)
	}
}

func TestTOTPSecrets(t *testing.T) {
	w := newWorld(t)
	w.exec("INSERT INTO admin_user (email, totp_secret) VALUES ('t@example.test', 'JBSWY3DPEHPK3PXP')")
	key := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey}
	expect(t, w.run(nil, "totp-secrets"), 1, "", "[totp-secrets] failed SELLRIGHT_MASTER_KEY is not set — nothing to seal with\n")
	expect(t, w.run(key, "totp-secrets"), 0, "[totp-secrets] sealed 1 admin TOTP secret(s)\n", "")
	expect(t, w.run(key, "totp-secrets"), 0, "[totp-secrets] sealed 0 admin TOTP secret(s)\n", "")
	id, stored := w.query("SELECT id FROM admin_user"), w.query("SELECT totp_secret FROM admin_user")
	if got, err := auth.OpenTOTPSecret(masterKey, id, stored); err != nil || got != "JBSWY3DPEHPK3PXP" || !strings.HasPrefix(stored, "enc1:") {
		t.Fatalf("%q %v", got, err)
	}
	expect(t, w.run(nil, "totp-secrets", "--decrypt"), 1, "", "[totp-secrets] failed SELLRIGHT_MASTER_KEY is not configured — refusing to encrypt/decrypt secrets\n")
	expect(t, w.run(map[string]string{"SELLRIGHT_MASTER_KEY": strings.Repeat("cd", 32)}, "totp-secrets", "--decrypt"), 1, "", "[totp-secrets] failed Unsupported state or unable to authenticate data\n")
	expect(t, w.run(key, "totp-secrets", "--decrypt"), 0, "[totp-secrets] unsealed 1 admin TOTP secret(s)\n", "")
	if w.query("SELECT totp_secret FROM admin_user") != "JBSWY3DPEHPK3PXP" {
		t.Fatal("not restored")
	}
}

func TestFunctionalCheck(t *testing.T) {
	w := newWorld(t)
	expect(t, w.run(nil, "functional-check"), 0, "[functional-check] PASS database\n"+
		"[functional-check] PASS catalog — skipped (no BOOTSTRAP_STORE_SLUG/FUNCTIONAL_CHECK_STORE_SLUG configured)\n"+
		"[functional-check] PASS cart — skipped (no store configured)\n[functional-check] PASS queue — skipped (JOBS_ENABLED != 1)\n"+
		"[functional-check] all checks passed\n", "")
	w.exec("INSERT INTO store (slug, name, currency) VALUES ('acme', 'Acme', 'USD')")
	env := map[string]string{"BOOTSTRAP_STORE_SLUG": "acme", "JOBS_ENABLED": "1"}
	r := w.run(env, "functional-check")
	for _, line := range []string{"PASS catalog — 0 product(s) visible\n", "PASS cart — skipped (test store has no products)\n", "PASS queue\n", "all checks passed\n"} {
		if r.code != 0 || !strings.Contains(r.out, "[functional-check] "+line) {
			t.Fatalf("missing %q: %+v", line, r)
		}
	}
	env["FUNCTIONAL_CHECK_FORCE_FAIL"] = "true"
	r = w.run(env, "functional-check")
	if r.code != 1 || !strings.Contains(r.out, "FAIL forced-failure — FUNCTIONAL_CHECK_FORCE_FAIL=true\n") || r.err != "[functional-check] 1 check(s) failed\n" {
		t.Fatalf("%+v", r)
	}
	r = w.run(map[string]string{"BOOTSTRAP_STORE_SLUG": "nope"}, "functional-check")
	if r.code != 1 || !strings.Contains(r.out, "FAIL catalog — GET catalog/products -> 404\n") || !strings.Contains(r.out, "FAIL cart — skipped (catalog check failed)\n") {
		t.Fatalf("%+v", r)
	}
}

// #521, on the real engine under the runtime role: the check buys past what cannot be bought and leaves no cart.
func TestFunctionalCheckBuys(t *testing.T) {
	w := newWorld(t)
	w.exec("INSERT INTO store (slug, name, currency) VALUES ('acme', 'Acme', 'USD')")
	// The database is this test's own; the runtime role needs the grants the deployment gives it.
	app, _ := testdb.Env(t)
	u, err := url.Parse(app)
	if err != nil {
		t.Fatal(err)
	}
	owner, err := url.Parse(w.env["DATABASE_URL"])
	if err != nil {
		t.Fatal(err)
	}
	u.Path = owner.Path
	for _, grant := range []string{"GRANT USAGE ON SCHEMA public TO " + u.User.Username(),
		"GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO " + u.User.Username(),
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO " + u.User.Username()} {
		w.exec(grant)
	}
	env := map[string]string{"FUNCTIONAL_CHECK_STORE_SLUG": "acme", "DATABASE_URL": u.String()}
	product := func(name string, onHand int, enabled bool) {
		w.exec(fmt.Sprintf(`DO $$ DECLARE s uuid; p uuid; v uuid; BEGIN
			SELECT id INTO s FROM store WHERE slug = 'acme';
			PERFORM set_config('app.current_store', s::text, true);
			INSERT INTO product (store_id, slug, name, status) VALUES (s, '%[1]s', '%[1]s', 'active') RETURNING id INTO p;
			INSERT INTO product_variant (store_id, product_id, sku, name, price, enabled) VALUES (s, p, 'SKU-%[1]s', '%[1]s', 1200, %[3]t) RETURNING id INTO v;
			INSERT INTO stock (variant_id, store_id, on_hand) VALUES (v, s, %[2]d);
		END $$`, name, onHand, enabled))
	}
	expectLine := func(line string) {
		t.Helper()
		r := w.run(env, "functional-check")
		if r.code != 0 || !strings.Contains(r.out, "[functional-check] "+line+"\n") {
			t.Fatalf("missing %q: %+v", line, r)
		}
	}
	product("a-sold-out", 0, true)
	product("b-disabled", 5, false)
	expectLine("PASS cart — skipped (test store has no buyable product)")
	product("c-in-stock", 3, true)
	expectLine("PASS cart — created, priced and cleaned up; no checkout/payment call made")
	// An update asks while the shop is closed for it.
	flag := filepath.Join(t.TempDir(), "maintenance")
	if err := os.WriteFile(flag, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	env["MAINTENANCE_FLAG_FILE"] = flag
	expectLine("PASS cart — created, priced and cleaned up; no checkout/payment call made")
	// The owner bypasses row-level security, so these counts see every store.
	if got := w.query("SELECT (SELECT count(*) FROM cart) + (SELECT count(*) FROM cart_line)"); got != "0" {
		t.Fatalf("left behind: %s", got)
	}
	// A shop its owner has not opened yet hides its catalog: nothing to check, and nothing wrong.
	w.exec(`UPDATE store SET config = '{"published": false}' WHERE slug = 'acme'`)
	expectLine("PASS catalog — skipped (the store is not published yet)")
}

// A cart that cannot be made still fails the check.
func TestFunctionalCheckCartFailure(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		status int
		cart   string
		want   string
	}{
		{500, `{}`, "FAIL cart — POST cart -> 500"},
		{200, `{}`, "FAIL cart — cart response missing token"},
		{200, `{"token":"t1","grandTotal":0,"lines":[{"sku":"KNOB-1","available":false}]}`, "FAIL cart — cart did not take KNOB-1"},
		{200, `{"token":"t1","lines":[]}`, "FAIL cart — GET cart -> 200, totals present: false"},
	} {
		var out bytes.Buffer
		code := operator.Run(t.Context(), "functional-check", nil, operator.Host{Stdout: &out, Stderr: &out,
			Env: func(k string) (string, bool) {
				if k == "FUNCTIONAL_CHECK_STORE_SLUG" {
					return "acme", true
				}
				v, ok := w.env[k]
				return v, ok
			},
			Build: func(context.Context, config.Config, *tenancy.DB, *slog.Logger) (operator.App, error) {
				h := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					switch {
					case strings.HasSuffix(r.URL.Path, "/products"):
						_, _ = rw.Write([]byte(`{"total":1,"items":[{"slug":"knob","inStock":true}]}`))
					case strings.Contains(r.URL.Path, "catalog"):
						_, _ = rw.Write([]byte(`{"variants":[{"sku":"KNOB-1","inStock":true,"availableQuantity":null}]}`))
					default:
						rw.WriteHeader(c.status)
						_, _ = rw.Write([]byte(c.cart))
					}
				})
				return operator.App{Handler: h, Close: func() {}}, nil
			}})
		if code != 1 || !strings.Contains(out.String(), c.want) {
			t.Fatalf("want %q: %d %s", c.want, code, out.String())
		}
	}
}

func TestMaintenance(t *testing.T) {
	w := newWorld(t)
	w.env["DATABASE_URL"] = "" // the flag must not need a database
	expect(t, w.run(nil, "maintenance"), 1, "", "usage: sellright-engine maintenance <on|off|status> [reason]\n")
	expect(t, w.run(nil, "maintenance", "status"), 0, "{\"maintenance\":false}\n", "")
	// Only the database knows whether an owner connected Cloudflare, so the purge is skipped with a warning.
	skipped := func(turn string) {
		t.Helper()
		r := w.run(map[string]string{"STORE_SLUG": "acme"}, "maintenance", turn)
		if r.code != 0 || r.err != "" || !strings.HasSuffix(r.out, "maintenance: "+turn+"\nmaintenance: edge purge skipped\n") || !strings.Contains(r.out, "the edge cache was not cleared") || strings.Contains(r.out, "cache_purge_failed") {
			t.Fatalf("%+v", r)
		}
	}
	skipped("on")
	var r = w.run(nil, "maintenance", "status")
	if !strings.HasSuffix(r.out, "\",\"reason\":\"update\"}\n") || !strings.HasPrefix(r.out, `{"maintenance":true,"since":"`) {
		t.Fatalf("%+v", r)
	}
	r = w.run(nil, "maintenance", "on", `db "work" <x>`)
	if r.code != 0 || !strings.Contains(r.out, "cache_purge_failed") || !strings.HasSuffix(r.out, "maintenance: on\nmaintenance: edge purge failed\n") {
		t.Fatalf("%+v", r)
	}
	if raw, err := os.ReadFile(w.env["MAINTENANCE_FLAG_FILE"]); err != nil || !strings.HasSuffix(string(raw), `"reason":"db \"work\" <x>"}`) {
		t.Fatalf("%s %v", raw, err)
	}
	for range 2 {
		skipped("off")
	}
}

func TestSigningKey(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := operator.Run(t.Context(), "gen-signing-key", nil, operator.Host{Stdout: &out, Stderr: &errOut, Env: func(string) (string, bool) { return "", false }}); code != 0 {
		t.Fatal(code, errOut.String())
	}
	block, rest := pem.Decode(out.Bytes())
	if block == nil || len(rest) != 0 || block.Type != "PRIVATE KEY" {
		t.Fatal("stdout is not one PEM key")
	}
	key, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	public := key.(ed25519.PrivateKey).Public().(ed25519.PublicKey)
	if !strings.Contains(errOut.String(), "hex:        "+hex.EncodeToString(public)+"\n") || strings.Contains(errOut.String(), "BEGIN") {
		t.Fatal(errOut.String())
	}
}

// The keys in the settings move to store_secret, and everything else in the settings stays (#685).
func TestStoreKeys(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO store (slug, name, currency, config) VALUES
		('a', 'A', 'USD', '{"keep": 1.10, "listmonk": {"url": "https://lists.example.test", "apiUser": "u", "apiToken": "list-key", "listId": 7},
			"sheerid": {"programId": "p", "clientId": "c", "webhookSecret": "hook-key", "clientSecret": "client-key"}, "turnstile": {"siteKey": "public", "secretKey": "bot-key"}}'),
		('b', 'B', 'USD', '{"turnstileSecret": "one-form", "turnstile": {"secretKey": 5}}'), ('c', 'C', 'USD', NULL)`)
	key := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey}
	if r := w.run(nil, "store-keys", "--apply"); r.code != 1 || !strings.Contains(r.err, "SELLRIGHT_MASTER_KEY is not configured") {
		t.Fatalf("without a master key: %+v", r)
	}
	const found = "[store-keys] a: listmonk.apiToken, sheerid.webhookSecret, sheerid.clientSecret, turnstile.signInSecret, turnstile.formSecret\n[store-keys] b: turnstile.signInSecret, turnstile.formSecret\n"
	before := w.query("SELECT string_agg(config::text, ' ' ORDER BY slug) FROM store")
	expect(t, w.run(key, "store-keys"), 0, found+"[store-keys] dry run: 7 key(s) to seal; run again with --apply\n", "")
	if w.query("SELECT string_agg(config::text, ' ' ORDER BY slug) FROM store") != before {
		t.Fatal("the dry run changed something")
	}
	expect(t, w.run(key, "store-keys", "--apply"), 0, found+"[store-keys] sealed 7 key(s)\n", "")
	expect(t, w.run(key, "store-keys", "--apply"), 0, "[store-keys] sealed 0 key(s)\n", "")
	if got := w.query("SELECT config FROM store WHERE slug = 'a'"); got != `{"keep": 1.10, "sheerid": {"clientId": "c", "programId": "p"}, "listmonk": {"url": "https://lists.example.test", "listId": 7, "apiUser": "u"}, "turnstile": {"siteKey": "public"}}` {
		t.Fatalf("the settings are now %s", got)
	}
	k, err := secrets.ParseKey(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	db, err := tenancy.Open(t.Context(), testdb.Config(t, w.env["DATABASE_URL"], "2"), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for n, want := range map[storekeys.Name]string{storekeys.Listmonk: "list-key", storekeys.SheerIDWebhook: "hook-key", storekeys.SheerIDClient: "client-key", storekeys.TurnstileSignIn: "bot-key", storekeys.TurnstileForms: "bot-key"} {
		got, err := storekeys.Reader{DB: db, Key: k}.Open(t.Context(), w.query("SELECT id FROM store WHERE slug = 'a'"), n, "")
		if err != nil || got != want {
			t.Errorf("%v: %q %v", n, got, err)
		}
	}
}
