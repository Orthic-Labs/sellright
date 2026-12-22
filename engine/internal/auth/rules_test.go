package auth

import (
	"log/slog"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// A session lists its stores oldest first, whatever order the stores and memberships were written in.
func TestStoresAreListedOldestFirst(t *testing.T) {
	db, exec := testdb.Open(t, "2"), ownerExec(t)
	admin, newer, older := "0dde0000-0000-4000-8000-000000000001", "0dde0000-0000-4000-8000-000000000002", "0dde0000-0000-4000-8000-000000000003"
	must := func(sql string, args ...any) {
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	must("insert into admin_user (id, email, password_hash) values ($1, 'order-rule@example.com', 'x')", admin)
	for _, s := range [][3]string{{newer, "order-rule-newer", "2026-02-01"}, {older, "order-rule-older", "2026-01-01"}} {
		must("insert into store (id, slug, name, currency, config, created_at) values ($1, $2, 'S', 'USD', '{}', $3::text::timestamptz)", s[0], s[1], s[2])
		must("insert into admin_user_store (admin_user_id, store_id, role) values ($1, $2, 'owner')", admin, s[0])
	}
	must("insert into session (admin_user_id, token_hash, expires_at) values ($1, $2, '2099-01-01')", admin, hashToken("order-rule"))
	p, err := New(envConfig(t, nil), db, slog.New(slog.DiscardHandler)).ResolveAdmin(t.Context(), "order-rule")
	if err != nil || p == nil || len(p.Stores) != 2 {
		t.Fatalf("%v %+v", err, p)
	}
	if p.Stores[0].StoreID != older || p.Stores[1].StoreID != newer {
		t.Fatalf("stores: %s, %s", p.Stores[0].Slug, p.Stores[1].Slug)
	}
}

// A pending passkey review is asked for only while passkeys are on; the stored flag stays.
func TestPasskeyReviewFollowsTheSwitch(t *testing.T) {
	db, exec := testdb.Open(t, "2"), ownerExec(t)
	admin := "0dde0000-0000-4000-8000-000000000004"
	for _, q := range [][]any{
		{"insert into admin_user (id, email, password_hash, passkey_review_required) values ($1, 'review-rule@example.com', 'x', true)", admin},
		{"insert into session (admin_user_id, token_hash, expires_at) values ($1, $2, '2099-01-01')", admin, hashToken("review-rule")},
	} {
		if err := exec(q[0].(string), q[1:]...); err != nil {
			t.Fatal(err)
		}
	}
	for value, asked := range map[string]bool{"1": true, "0": false} {
		p, err := New(envConfig(t, map[string]string{"PASSKEYS_ENABLED": value}), db, slog.New(slog.DiscardHandler)).ResolveAdmin(t.Context(), "review-rule")
		if err != nil || p == nil {
			t.Fatalf("%v %+v", err, p)
		}
		if p.PasskeyReviewRequired != asked {
			t.Errorf("PASSKEYS_ENABLED=%s: review asked %v, want %v", value, p.PasskeyReviewRequired, asked)
		}
	}
}
