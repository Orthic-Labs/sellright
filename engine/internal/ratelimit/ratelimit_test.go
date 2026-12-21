package ratelimit

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// burst consumes one key from many goroutines and returns how many were admitted.
func burst(t *testing.T, workers int, consume func() (int, error)) int64 {
	t.Helper()
	var admitted atomic.Int64
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			retry, err := consume()
			if err != nil {
				t.Error(err)
			} else if retry == 0 {
				admitted.Add(1)
			}
		})
	}
	wg.Wait()
	return admitted.Load()
}

func TestMemoryBurstNeverExceedsTheLimit(t *testing.T) {
	for name, b := range map[string]Backend{"memory": NewMemory(), "fast deny": NewFastDeny(NewMemory())} {
		if n := burst(t, 200, func() (int, error) { return b.Consume(t.Context(), "b", "k", time.Minute, 8) }); n != 8 {
			t.Errorf("%s admitted %d, want 8", name, n)
		}
	}
}

func TestMemoryDropsExpiredKeysByTheirOwnWindow(t *testing.T) {
	m, now := NewMemory(), time.Now()
	m.now = func() time.Time { return now }
	_ = m.RecordFailure(t.Context(), "long", "k", time.Hour)
	for i := range 5000 {
		_ = m.RecordFailure(t.Context(), "short", string(rune(i+0x4e00)), time.Second)
	}
	now = now.Add(time.Minute)
	_ = m.RecordFailure(t.Context(), "short", "last", time.Second)
	if len(m.entries) != 2 {
		t.Errorf("%d entries left, want the long one and the last", len(m.entries))
	}
}

func TestFastDenyIsBounded(t *testing.T) {
	f := NewFastDeny(NewMemory())
	for i := range fastDenyEntries + 10 {
		f.remember(string(rune(i+0x10000)), 5)
	}
	if len(f.entries) != fastDenyEntries || f.order.Len() != fastDenyEntries || f.cached(string(rune(0x10000))) != 0 {
		t.Errorf("%d entries, %d in order", len(f.entries), f.order.Len())
	}
}

// Two backends stand for two processes: they share the rows and the lock, nothing in memory.
func TestPostgresBurstAcrossProcesses(t *testing.T) {
	db := testdb.Open(t, "8")
	a, b := NewPostgres(db), NewFastDeny(NewPostgres(db))
	a.tries = 60 // so that contention itself refuses nobody in this test
	b.inner.(*Postgres).tries = 60
	var turn atomic.Int64
	n := burst(t, 40, func() (int, error) {
		if turn.Add(1)%2 == 0 {
			return a.Consume(t.Context(), "burst", "k", time.Minute, 8)
		}
		return b.Consume(t.Context(), "burst", "k", time.Minute, 8)
	})
	var stored int
	if err := testdb.Owner(t).QueryRow(t.Context(), "SELECT count(*) FROM rate_limit_attempt WHERE bucket = 'burst'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if n != 8 || stored != 8 {
		t.Errorf("admitted %d, stored %d, want 8", n, stored)
	}
}

func TestPostgresWindowAndClear(t *testing.T) {
	db, owner, ctx := testdb.Open(t, "2"), testdb.Owner(t), t.Context()
	p := NewPostgres(db)
	if _, err := owner.Exec(ctx, "INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT 'w', 'k', now() - make_interval(secs => s) FROM unnest(ARRAY[61, 50, 10]) s"); err != nil {
		t.Fatal(err)
	}
	if r, err := p.Check(ctx, "w", "k", time.Minute, 2); err != nil || r < 9 || r > 10 {
		t.Errorf("check %d %v, want the 50 s old attempt to leave in 10 s", r, err)
	}
	if r, err := p.Consume(ctx, "w", "k", time.Minute, 2); err != nil || r < 9 || r > 10 {
		t.Errorf("consume %d %v", r, err)
	}
	if r, err := p.Consume(ctx, "w", "k", time.Minute, 3); err != nil || r != 0 {
		t.Errorf("consume under the limit %d %v", r, err)
	}
	if err := errors.Join(p.RecordFailure(ctx, "w", "k", time.Minute), p.Clear(ctx, "w", "k")); err != nil {
		t.Fatal(err)
	}
	if r, err := p.Check(ctx, "w", "k", time.Minute, 1); err != nil || r != 0 {
		t.Errorf("after clear %d %v", r, err)
	}
}

// A key whose lock stays taken is refused after bounded retries, and no connection is held meanwhile.
func TestPostgresContentionRefuses(t *testing.T) {
	db, owner, ctx := testdb.Open(t, "1"), testdb.Owner(t), t.Context()
	if _, err := owner.Exec(ctx, "SELECT pg_advisory_lock(hashtextextended('rate:c:k', 0))"); err != nil {
		t.Fatal(err)
	}
	if r, err := NewPostgres(db).Consume(ctx, "c", "k", time.Minute, 8); err != nil || r != 1 {
		t.Errorf("contended consume %d %v, want 1", r, err)
	}
}

func TestBackendErrorsAreNotAllowances(t *testing.T) {
	db := testdb.Open(t, "1")
	l := New(Config{AdminIPFailures: 50, AdminAcctFailures: 20}, db)
	db.Close()
	for _, fn := range []string{"attemptRetryAfter", "loginRetryAfter", "customerAuthIpRetryAfter", "giftCardLookupRetryAfter", "webhookSignatureRetryAfter", "checkEmailRetryAfter", "reserveAdminAuthAttempt", "reserveAdminResetRequest", "clearAdminAuthFailures"} {
		if _, err := callLimiter(t.Context(), l, fn, "203.0.113.1", "a"); err == nil {
			t.Errorf("%s hid a database error", fn)
		}
	}
}

func TestReap(t *testing.T) {
	db, owner, ctx := testdb.Open(t, "2"), testdb.Owner(t), t.Context()
	if _, err := owner.Exec(ctx, `DELETE FROM rate_limit_attempt`); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, `INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT b, 'k' || i, now() - make_interval(hours => h)
	  FROM (VALUES ('auth', 25), ('auth', 23), ('admin-auth-known', 100), ('admin-auth-known', 721)) v(b, h), generate_series(1, 5) i`); err != nil {
		t.Fatal(err)
	}
	if n, complete, err := Reap(ctx, db, 24, 2, 2); err != nil || n != 4 || complete {
		t.Errorf("bounded pass: %d %v %v", n, complete, err)
	}
	if n, complete, err := Reap(ctx, db, 24, 5000, 20); err != nil || n != 6 || !complete {
		t.Errorf("full pass: %d %v %v", n, complete, err)
	}
	var left int
	if err := owner.QueryRow(ctx, "SELECT count(*) FROM rate_limit_attempt").Scan(&left); err != nil || left != 10 {
		t.Errorf("%d rows left, want 10 (%v)", left, err)
	}
}

func TestConfig(t *testing.T) {
	read := func(env map[string]string) (Config, error) {
		return ConfigFromLookup(func(k string) (string, bool) { v, ok := env[k]; return v, ok })
	}
	if c, err := read(nil); err != nil || c.Memory || c.TrustedHeader != "x-real-ip" || c.AdminIPFailures != 50 || c.AdminAcctFailures != 20 {
		t.Errorf("defaults %+v %v", c, err)
	}
	if c, err := read(map[string]string{"NODE_ENV": "test", "TRUSTED_PROXY_HEADER": "", "TRUSTED_PROXY_CIDRS": " 203.0.113.0/24, 2001:db8::/32 ,"}); err != nil || !c.Memory || c.TrustedHeader != "" || len(c.TrustedProxies) != 2 {
		t.Errorf("%+v %v", c, err)
	}
	for k, v := range map[string]string{"RATE_LIMIT_BACKEND": "redis", "BEHIND_CLOUDFLARE": "yes", "TRUSTED_PROXY_CIDRS": "10.0.0.0/33", "ADMIN_AUTH_IP_MAX_FAILURES": "0", "ADMIN_AUTH_ACCOUNT_MAX_FAILURES": ""} {
		if _, err := read(map[string]string{k: v}); err == nil {
			t.Errorf("%s=%q was accepted", k, v)
		}
	}
}
