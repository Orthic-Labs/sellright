// Package adminauth is the account side of the admin: sign-in in two steps, password reset, the second factor and its
// recovery codes, the password, the store's 2FA requirement, agent seats, the sign-in handoff to a hub, and the session
// routes (who am I, sign out, the branding of the sign-in screens).
//
// Every route answers as the TypeScript engine does and leaves the same rows: a session, a password hash, a sealed
// authenticator secret, a recovery code or an agent token written by one engine works in the other. A one-time item (a
// sign-in challenge, a reset link, a recovery code, a time step, a setup id, a handoff code) is spent by one statement
// that only one caller can win, so several uses at once give one success.
//
// Nothing secret reaches an answer beyond the one the route exists to give (a recovery code, a token shown once), a log
// line or an audit row: tokens are stored as hashes and the audit data names counts and ids only.
package adminauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/cache"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Post sends mail at once. *delivery.Mailer implements it.
type Post interface {
	Send(ctx context.Context, storeID string, mail delivery.Mail) error
}

// Deps is everything the routes need.
type Deps struct {
	DB           *tenancy.DB
	Auth         *auth.Service
	Cache        *cache.Service
	StoreChanged func(slug string) // drops the store from this process's cache
	Limiter      *ratelimit.Limiter
	ClientIP     func(*http.Request) string
	// StoreFor resolves the store of the request's host or X-Store-Slug header (the sign-in screens' branding and the
	// store whose mail carries a reset link).
	StoreFor func(*http.Request) (*stores.Store, error)
	Mail     Post
	Letters  *letters.Mailer

	StorefrontURL string // STOREFRONT_URL
	AdminURL      string // ADMIN_PUBLIC_URL; "" is StorefrontURL + "/admin"
	// PasskeysEnabled is PASSKEYS_ENABLED=1.
	PasskeysEnabled bool
	// HandoffIssuer and HandoffClients are ADMIN_HANDOFF_ISSUER and ADMIN_HANDOFF_CLIENTS as set, "" when not.
	HandoffIssuer, HandoffClients string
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
	now       func() time.Time
	handoff   handoffConfig
	noAccount func() string // a hash nobody has the password of
	detached  sync.WaitGroup
	ending    context.Context // done when detached work has to stop
	end       context.CancelFunc
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Cache == nil || d.StoreChanged == nil || d.Limiter == nil || d.ClientIP == nil || d.StoreFor == nil ||
		d.Mail == nil || d.Letters == nil || d.StorefrontURL == "" || d.Log == nil {
		return nil, errors.New("adminauth: a dependency is missing")
	}
	h, err := parseHandoff(d.HandoffIssuer, d.HandoffClients, d.Auth.Config().Production)
	if err != nil {
		return nil, err
	}
	if d.Gate == nil {
		d.Gate = auth.NewPasswordGate()
	}
	ending, end := context.WithCancel(context.Background())
	return &Service{Deps: d, ending: ending, end: end, noAccount: sync.OnceValue(func() string { return auth.HashPassword(adminreq.RandomHex(16)) }), desk: adminreq.Desk{DB: d.DB, Auth: d.Auth}, configs: adminreq.Configs{DB: d.DB, Cache: d.Cache, Changed: d.StoreChanged, Log: d.Log},
		passwords: d.Gate, now: time.Now, handoff: h}, nil
}

// detachedLimit is the longest a reset mail may take after its request was answered.
const detachedLimit = 30 * time.Second

// Wait returns when the work that answers started in the background (a reset mail) is done.
func (s *Service) Wait() { s.detached.Wait() }

// Close waits for that work while ctx lasts, then cancels it and waits for it to return.
func (s *Service) Close(ctx context.Context) {
	done := make(chan struct{})
	go func() { s.detached.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	s.end()
	<-done
}

// detach runs work that outlives its request. A panic in it is logged: outside a request nothing else would recover it, and
// it would end the process.
func (s *Service) detach(r context.Context, name string, work func(context.Context) error) {
	s.detached.Go(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r), detachedLimit)
		defer cancel()
		defer context.AfterFunc(s.ending, cancel)()
		defer func() {
			if p := recover(); p != nil {
				s.Log.Error(name+"_panicked", "panic", fmt.Sprintf("%T", p), "stack", string(debug.Stack()))
			}
		}()
		if err := work(ctx); err != nil {
			s.Log.Warn(name+"_failed", "error", err.Error())
		}
	})
}

// verify checks a password behind the gate. An account without one costs the same verification, against a hash nobody has,
// through the same gate: a saturated server answers both alike, and neither is unbounded.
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

type obj = adminreq.Obj

var (
	kv    = adminreq.KV
	coded = adminreq.Coded
)

func refuse(status int, message string) error { return adminreq.Refuse(status, message) }

func sha256Hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// tooMany is the 429 of the sign-in routes: the wait is in the message, in Retry-After and in the body, for the screen's
// countdown.
func tooMany(w http.ResponseWriter, retry int, what string) error {
	w.Header().Set("Retry-After", strconv.Itoa(retry))
	return &adminreq.Detailed{Err: httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many "+what+" — try again in "+strconv.Itoa(retry)+"s"),
		Extra: obj{kv("retryAfterSeconds", retry)}}
}

// tooManyPlain is the 429 of the account routes: no header, no extra field.
func tooManyPlain(retry int) error {
	return httpx.NewError(http.StatusTooManyRequests, "RATE_LIMITED", "too many attempts — try again in "+strconv.Itoa(retry)+"s")
}

func (s *Service) adminURL() string {
	if s.AdminURL != "" {
		return strings.TrimRight(s.AdminURL, "/")
	}
	return strings.TrimRight(s.StorefrontURL, "/") + "/admin"
}

// Routes are the patterns this package serves.
func (s *Service) Routes() map[string]adminreq.Handler {
	return map[string]adminreq.Handler{
		"POST /v1/admin/login":                       s.Login(),
		"POST /v1/admin/login/2fa":                   s.LoginSecondStep(),
		"GET /v1/admin/branding":                     s.Branding(),
		"POST /v1/admin/password/forgot":             s.ForgotPassword(),
		"POST /v1/admin/password/reset/check":        s.CheckReset(),
		"POST /v1/admin/password/reset":              s.ResetPassword(),
		"POST /v1/admin/logout":                      s.Logout(),
		"GET /v1/admin/me":                           s.Me(),
		"GET /v1/admin/capabilities":                 s.Capabilities(),
		"GET /v1/admin/2fa":                          s.TwoFactorStatus(),
		"POST /v1/admin/2fa/setup":                   s.TwoFactorSetup(),
		"POST /v1/admin/2fa/enable":                  s.TwoFactorEnable(),
		"POST /v1/admin/2fa/disable":                 s.TwoFactorDisable(),
		"POST /v1/admin/2fa/recovery-codes":          s.RecoveryCodes(),
		"POST /v1/admin/password":                    s.ChangePassword(),
		"GET /v1/admin/settings/security":            s.SecuritySettings(),
		"PATCH /v1/admin/settings/security":          s.EditSecuritySettings(),
		"GET /v1/admin/agents":                       s.Agents(),
		"POST /v1/admin/agents":                      s.CreateAgent(),
		"POST /v1/admin/agents/{adminUserId}/rotate": s.RotateAgent(),
		"DELETE /v1/admin/agents/{adminUserId}":      s.RemoveAgent(),
		"POST /v1/admin/agents/browser-session":      s.AgentBrowserSession(),
		"POST /v1/admin/handoff/authorize":           s.HandoffAuthorize(),
		"POST /v1/admin/handoff/token":               s.HandoffToken(),
	}
}
