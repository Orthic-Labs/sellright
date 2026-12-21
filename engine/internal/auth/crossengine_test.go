//go:build crossengine

package auth_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

type liveFile struct {
	Store, Customer, Admin, Agent string
	CustomerToken, AdminToken     string
	AgentToken, PasswordHash      string
	GoCustomer, GoAdmin, GoAgent  string
	GoHash, GoTOTP                string
	HammerAt                      int64
	GoAdmitted                    int
}

// Driven together with scripts/oracle/auth-live.vec.ts on one database: this side uses what TypeScript issued and issues
// what TypeScript then uses, and both drain the same rate-limit keys at the same time.
func TestCrossEngine(t *testing.T) {
	path := os.Getenv("ENGINE_AUTH_LIVE")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f liveFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	db, ctx := testdb.Open(t, "8"), t.Context()
	cfg, err := auth.ConfigFromLookup(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	s := auth.New(cfg, db, slog.New(slog.NewTextHandler(io.Discard, nil)))
	limiter := ratelimit.New(ratelimit.Config{AdminIPFailures: 50, AdminAcctFailures: 20}, db)
	time.Sleep(time.Until(time.UnixMilli(f.HammerAt)))
	for i := range 600 { // forty keys, fifteen rounds
		retry, err := limiter.AttemptRetryAfter(ctx, "2001:db8:1:2::9", fmt.Sprintf("cross-%d@example.test", i%40))
		if err != nil {
			t.Fatal(err)
		}
		if retry == 0 {
			f.GoAdmitted++
		}
	}
	if !auth.VerifyPassword("synthetic password", f.PasswordHash) {
		t.Error("the TypeScript password hash does not verify")
	}
	if a, err := s.ResolveAdmin(ctx, f.AdminToken); err != nil || a == nil || a.ID != f.Admin {
		t.Errorf("TypeScript admin session: %v %v", a, err)
	}
	if a, err := s.ResolveAdminToken(ctx, f.AgentToken); err != nil || a == nil || a.ID != f.Agent {
		t.Errorf("TypeScript agent token: %v %v", a, err)
	}
	if f.GoAdmin, err = s.CreateAdminSession(ctx, f.Admin); err != nil {
		t.Fatal(err)
	}
	f.GoHash = auth.HashPassword("synthetic password")
	if f.GoTOTP, err = auth.SealTOTPSecret(os.Getenv("SELLRIGHT_MASTER_KEY"), f.Admin, "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if err = db.WithStore(ctx, f.Store, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		if c, err := s.ResolveCustomer(ctx, tx, f.CustomerToken, auth.RenewInWindow); err != nil || c == nil || c.ID != f.Customer {
			t.Errorf("TypeScript customer session: %v %v", c, err)
		}
		if f.GoCustomer, err = s.CreateSession(ctx, tx, f.Customer, nil); err != nil {
			return err
		}
		_, f.GoAgent, err = s.MintAgentToken(ctx, tx, f.Agent, "go", nil, s.DefaultAgentTokenExpiry())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(f)
	if err := os.WriteFile(path+".go", out, 0o600); err != nil {
		t.Fatal(err)
	}
}
