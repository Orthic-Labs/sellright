// Package adminsystem is the installation side of the admin: the setup checklist, step-up, the recovery kit, delivery canaries,
// build and configuration reports, the first-run claim, device registration for push, and the saved-account hub.
//
// Secrets stay out of every answer, log line and audit row. The recovery kit is the one answer that carries the master key; it
// is shown once to an installation administrator who stepped up in this session, and nothing about it is stored but the time.
package adminsystem

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps is everything the routes need.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	Key      secrets.Key // opens the stored payment keys
	Stripe   stripe.EnvCreds
	Accounts *gateway.Accounts
	SMTPHost string // SMTP_HOST: with it, mail is the server's to configure
	// MasterKey is SELLRIGHT_MASTER_KEY as the process holds it; RecoveryKitID is RECOVERY_KIT_ID.
	MasterKey     string
	RecoveryKitID *string // RECOVERY_KIT_ID; nil when it is not set (an empty value is a value)
	// Reports describes the running process for build-info and effective-config.
	Reports Reports
	Hub     *Hub // nil: the hub is off
	// PushEnabled is JOBS_PUSH_ENABLED=1; APNSDefault is APNS_DEFAULT_ENVIRONMENT.
	PushEnabled bool
	APNSDefault string
	Canary      Canary
	// Gate bounds password verifications in this process; nil makes one of this service's own.
	Gate *auth.PasswordGate
	Log  *slog.Logger
}

// Service answers the routes.
type Service struct {
	Deps
	desk      adminreq.Desk
	configs   adminreq.Configs
	passwords *auth.PasswordGate
	noAccount func() string // a hash nobody has the password of
	now       func() time.Time
}

// New needs configs for the one route that edits store.config (the checklist).
func New(d Deps, configs adminreq.Configs) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.Accounts == nil || d.Log == nil || d.Reports == nil || d.APNSDefault == "" {
		return nil, errors.New("adminsystem: a dependency is missing")
	}
	if d.Gate == nil {
		d.Gate = auth.NewPasswordGate()
	}
	return &Service{Deps: d, desk: adminreq.Desk{DB: d.DB, Auth: d.Auth}, configs: configs, passwords: d.Gate, now: time.Now,
		noAccount: sync.OnceValue(func() string { return auth.HashPassword(adminreq.RandomHex(16)) })}, nil
}

// verify checks a password behind the gate; an account without one costs the same, through the same gate.
func (s *Service) verify(ctx context.Context, password string, hash *string) (bool, error) {
	known := hash != nil && *hash != ""
	stored := s.noAccount()
	if known {
		stored = *hash
	}
	ok, err := s.passwords.Verify(ctx, password, stored)
	if errors.Is(err, auth.ErrVerifyBusy) {
		return false, &httpx.Error{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "sign-in is busy — try again in a moment", RetryAfter: 2 * time.Second}
	}
	return known && ok, err
}

func (s *Service) nowMS() time.Time { return s.now().UTC().Truncate(time.Millisecond) }

type (
	call = adminreq.Call
	obj  = adminreq.Obj
)

var (
	kv     = adminreq.KV
	field  = adminreq.Field
	refuse = adminreq.Refuse
	coded  = adminreq.Coded
)

// Routes are the patterns this package serves. The hub's are there only when the hub is configured on this server: without
// it every one of them answers 404 FEATURE_DISABLED, and so does the TypeScript engine, so they are always served.
func (s *Service) Routes() map[string]adminreq.Handler {
	r := map[string]adminreq.Handler{
		"GET /v1/admin/system/checklist":                            s.Checklist(),
		"PATCH /v1/admin/system/checklist/offsite-backup-confirmed": s.ConfirmOffsiteBackup(),
		"POST /v1/admin/step-up":                                    s.StepUp(),
		"GET /v1/admin/system/recovery-kit":                         s.RecoveryKit(),
		"POST /v1/admin/system/canary":                              s.EmitCanary(),
		"GET /v1/admin/system/build-info":                           s.BuildInfo(),
		"GET /v1/admin/system/effective-config":                     s.EffectiveConfig(),
		"GET /v1/setup/status":                                      s.SetupStatus(),
		"POST /v1/setup/claim":                                      s.SetupClaim(),
		"POST /v1/admin/devices":                                    s.RegisterDevice(),
		"DELETE /v1/admin/devices/{token}":                          s.UnregisterDevice(),
		"POST /v1/hub/session":                                      s.HubSession(),
		"GET /v1/hub/accounts":                                      s.HubAccounts(),
		"POST /v1/hub/enrol":                                        s.HubEnrol(),
		"GET /v1/hub/callback/{targetId}":                           s.HubCallback(),
		"DELETE /v1/hub/accounts/{slotId}":                          s.HubForget(),
		"POST /v1/hub/signout":                                      s.HubSignOut(),
		"GET /v1/hub/accounts/{slotId}/admin/*":                     s.HubRelay(),
		"POST /v1/hub/accounts/{slotId}/admin/*":                    s.HubRelay(),
		"PUT /v1/hub/accounts/{slotId}/admin/*":                     s.HubRelay(),
		"PATCH /v1/hub/accounts/{slotId}/admin/*":                   s.HubRelay(),
		"DELETE /v1/hub/accounts/{slotId}/admin/*":                  s.HubRelay(),
	}
	return r
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func httpxError(status int, code, message string) *httpx.Error {
	return httpx.NewError(status, code, message)
}

func mustDecode(raw json.RawMessage) any {
	v, _ := reqin.Decode(raw)
	return v
}
