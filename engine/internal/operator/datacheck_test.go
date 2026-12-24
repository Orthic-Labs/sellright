package operator_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

// The check opens every stored secret of every store and every sealed authenticator, and names what another key leaves shut.
func TestDataCheckSealed(t *testing.T) {
	w := newWorld(t)
	right, wrong := map[string]string{"SELLRIGHT_MASTER_KEY": masterKey}, map[string]string{"SELLRIGHT_MASTER_KEY": strings.Repeat("cd", 32)}
	r := w.run(right, "data-check", "sealed")
	if r.code != 0 || !strings.HasPrefix(r.out, "[data-check] SKIP sealed — no stored secrets") {
		t.Fatalf("an empty database: %+v", r)
	}
	key, err := secrets.ParseKey(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	for _, slug := range []string{"one", "two"} {
		w.exec("INSERT INTO store (slug, name, currency) VALUES ('" + slug + "', 'x', 'USD')")
		store := w.query("SELECT id FROM store WHERE slug = '" + slug + "'")
		e, err := key.Seal("synthetic-value", "store:"+store+":stripe:live:secretKey")
		if err != nil {
			t.Fatal(err)
		}
		w.exec(fmt.Sprintf(`DO $$ BEGIN PERFORM set_config('app.current_store', '%[1]s', true);
			INSERT INTO store_secret (store_id, provider, mode, field, key_version, iv, ciphertext, auth_tag) VALUES ('%[1]s', 'stripe', 'live', 'secretKey', %[2]d, '%[3]s', '%[4]s', '%[5]s'); END $$`,
			store, e.V, e.IV, e.CT, e.Tag))
	}
	w.exec("INSERT INTO admin_user (email, password_hash) VALUES ('o@example.test', 'x')")
	id := w.query("SELECT id FROM admin_user")
	totp, err := auth.SealTOTPSecret(masterKey, id, "JBSWY3DPEHPK3PXP")
	if err != nil {
		t.Fatal(err)
	}
	w.exec("UPDATE admin_user SET totp_secret = '" + totp + "'")

	expect(t, w.run(right, "data-check", "sealed"), 0, "[data-check] PASS sealed — 3 stored secret(s) open with this master key\n[data-check] all checks passed\n", "")
	r = w.run(wrong, "data-check", "sealed")
	if r.code != 1 || !strings.Contains(r.out, "FAIL sealed — 3 of 3 stored secrets do not open") || !strings.Contains(r.out, "stripe live secretKey") || !strings.Contains(r.out, "authenticator of admin "+id) {
		t.Fatalf("another key: %+v", r)
	}
	if r := w.run(nil, "data-check", "sealed"); r.code != 1 || !strings.Contains(r.out, "FAIL sealed") {
		t.Fatalf("no key: %+v", r)
	}
	for _, value := range []string{"synthetic-value", "JBSWY3DPEHPK3PXP", masterKey} {
		if strings.Contains(r.out+r.err, value) {
			t.Fatal("a value was printed")
		}
	}
}

func TestDataCheckJournal(t *testing.T) {
	w := newWorld(t)
	journal := func(code int, want string) {
		t.Helper()
		r := w.run(nil, "data-check", "journal")
		if r.code != code || !strings.Contains(r.out, want) {
			t.Fatalf("want %d %q: %+v", code, want, r)
		}
	}
	journal(0, "PASS journal — ")
	w.exec("INSERT INTO drizzle.__drizzle_migrations (hash, created_at) VALUES ('later', 99999999999999)")
	journal(0, "and 1 of a later release")
	w.exec("INSERT INTO drizzle.__drizzle_migrations (hash, created_at) VALUES ('odd', 5)")
	journal(1, "unknown: the migration of 5")
	w.exec("DELETE FROM drizzle.__drizzle_migrations WHERE hash = 'odd'")
	// The newest applied migration alone would not show either of these.
	w.exec("UPDATE drizzle.__drizzle_migrations SET hash = 'changed' WHERE id = 3")
	journal(1, "applied from another file: 0002_harden_rls_nullif")
	w.exec("DELETE FROM drizzle.__drizzle_migrations WHERE id = 3")
	journal(1, "not applied: 0002_harden_rls_nullif")
	expect(t, w.run(nil, "data-check", "other"), 1, "", "usage: sellright-engine data-check [sealed|journal]\n")
}
