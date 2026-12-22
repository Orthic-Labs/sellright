package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestHashRoundTrip(t *testing.T) {
	h := HashPassword("correct horse")
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") || !VerifyPassword("correct horse", h) || VerifyPassword("correct horsf", h) || PasswordNeedsRehash(h) {
		t.Errorf("hash %s", h)
	}
	if HashPassword("x") == HashPassword("x") {
		t.Error("the salt repeats")
	}
}

func FuzzVerifyPassword(f *testing.F) {
	for _, s := range []string{"$argon2id$v=19$m=8,t=1,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA", "scrypt$00$00", "$2b$04$" + strings.Repeat("a", 53), "$$$", ""} {
		f.Add("pw", s)
	}
	f.Fuzz(func(_ *testing.T, p, stored string) { // must not panic
		PasswordNeedsRehash(stored)
		VerifyPassword(p, stored)
	})
}

// The gate admits four at once and queues sixty-four; the rest are told it is busy, not that the password is wrong.
func TestPasswordGate(t *testing.T) {
	g := NewPasswordGate()
	for range verifyMaxConcurrent {
		if err := g.enter(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	results := make(chan error, verifyMaxQueued)
	for i := range verifyMaxQueued {
		c := t.Context()
		if i%2 == 0 {
			c = ctx
		}
		wg.Go(func() {
			err := g.enter(c)
			if err == nil {
				g.leave()
			}
			results <- err
		})
	}
	queued := func() int { g.mu.Lock(); defer g.mu.Unlock(); return len(g.waiters) }
	for deadline := time.Now().Add(5 * time.Second); queued() < verifyMaxQueued; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the queue did not fill")
		}
	}
	if _, err := g.Verify(t.Context(), "x", "$2b$04$"+strings.Repeat("a", 53)); !errors.Is(err, ErrVerifyBusy) {
		t.Errorf("over the queue: %v", err)
	}
	cancel()
	for range verifyMaxConcurrent {
		g.leave()
	}
	wg.Wait()
	cancelled := 0
	for range verifyMaxQueued {
		if err := <-results; err != nil {
			cancelled++
		}
	}
	if g.active != 0 || len(g.waiters) != 0 || cancelled > verifyMaxQueued/2 {
		t.Errorf("active %d, queued %d, cancelled %d", g.active, len(g.waiters), cancelled)
	}
	if ok, err := g.Verify(t.Context(), "x", ""); ok || err != nil {
		t.Error("an account without a password must fail")
	}
	if err := g.VerifyDummy(t.Context(), "x"); err != nil {
		t.Error(err)
	}
}

func TestConfigValidation(t *testing.T) {
	for k, v := range map[string]string{"SESSION_TTL_DAYS": "0", "SESSION_RENEWABLE": "yes", "ADMIN_SESSION_TTL_DAYS": "", "ADMIN_SESSION_IDLE_HOURS": "-1", "ADMIN_REQUIRE_TOTP": "some", "ADMIN_AGENT_TOKEN_TTL_DAYS": "1.5", "NODE_ENV": "prod", "SESSION_RENEW_WINDOW_DAYS": "Infinity"} {
		if _, err := ConfigFromLookup(func(n string) (string, bool) { return v, n == k }); err == nil {
			t.Errorf("%s=%q was accepted", k, v)
		}
	}
}

func TestRouteTableRejectsUnknownSyntax(t *testing.T) {
	for _, bad := range []string{"v1/admin/x", "/v1/admin/{id}", "/v1/admin/:id{[0-9]+}", "/v1/admin/:id?", "/v1/*/x"} {
		if _, err := NewRouteTable([]Route{{"GET", bad}}); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}
