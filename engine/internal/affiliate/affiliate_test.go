package affiliate

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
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

func none(string) (string, bool) { return "", false }

func service(t *testing.T, db *tenancy.DB) (*Service, *auth.Service) {
	config, err := auth.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	limits, err := ratelimit.ConfigFromLookup(none)
	if err != nil {
		t.Fatal(err)
	}
	sessions := auth.New(config, db, slog.New(slog.DiscardHandler))
	s, err := New(Deps{DB: db, Auth: sessions, Limiter: ratelimit.NewWithBackend(limits, ratelimit.NewMemory()), ClientIP: limits.ClientIP, StoreBySlug: stores.NewResolver(db, false, "none", nil).BySlug,
		DefaultSlug: "none", Mail: effects.Config{StorefrontURL: "https://store.example.com", SMTPFrom: "shop@default.example.com"}})
	if err != nil {
		t.Fatal(err)
	}
	return s, sessions
}

// Every request was answered by the TypeScript engine over the same rows (testdata/README.md).
func TestMatchesTypeScript(t *testing.T) {
	db := testdb.Open(t, "4")
	replay.Run(t, "affiliate.jsonl.gz", "ENGINE_AFFILIATE_CORPUS", owner(t), func(*replay.World) (http.Handler, func()) {
		s, sessions := service(t, db)
		h, err := replay.Stack(s.Routes(), sessions, nil)
		if err != nil {
			t.Fatal(err)
		}
		return h, func() {}
	})
}

// Two people who record the same payout at once must not pay it twice.
func TestPayoutsOfOneAffiliateWait(t *testing.T) {
	db, c := testdb.Open(t, "6"), testdb.Owner(t)
	store := testdb.Store(t, c, "payout-race", "{}")
	const id = "affa0000-0000-4000-8000-000000000001"
	if _, err := c.Exec(t.Context(), `WITH u AS (INSERT INTO admin_user (email) VALUES ('payout@example.com') RETURNING id), a AS (INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT id, '`+store+`', 'owner' FROM u),
		s AS (INSERT INTO session (admin_user_id, token_hash, expires_at) SELECT id, encode(sha256('payout-race'), 'hex'), '2099-01-01' FROM u),
		p AS (INSERT INTO promotion (store_id, code, type, value) VALUES ('`+store+`', 'RACE', 'percentage', 10) RETURNING id), o AS (INSERT INTO "order" (store_id, code, state, subtotal, promotion_id) SELECT '`+store+`', 'PAYOUT-RACE', 'Paid', 10000, id FROM p)
		INSERT INTO affiliate (id, store_id, promotion_id, email, access_token) SELECT '`+id+`', '`+store+`', id, 'a@example.com', 'synthetic-payout-race' FROM p`); err != nil {
		t.Fatal(err)
	}
	s, sessions := service(t, db)
	h, err := replay.Stack(s.Routes(), sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	codes := make(chan int)
	for range 8 {
		go func() {
			r := httptest.NewRequest("POST", "/v1/admin/affiliates/"+id+"/settle", strings.NewReader("{}"))
			r.Header.Set("Authorization", "Bearer payout-race")
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			codes <- w.Code
		}()
	}
	paid := 0
	for range 8 {
		if code := <-codes; code == http.StatusOK {
			paid++
		} else if code != http.StatusConflict {
			t.Errorf("status %d", code)
		}
	}
	var cents int64
	if err := c.QueryRow(t.Context(), "SELECT sum(amount_cents) FROM affiliate_settle WHERE store_id = $1", store).Scan(&cents); err != nil {
		t.Fatal(err)
	}
	if paid != 1 || cents != 1000 {
		t.Errorf("%d payouts, %d cents, want one of 1000", paid, cents)
	}
}
