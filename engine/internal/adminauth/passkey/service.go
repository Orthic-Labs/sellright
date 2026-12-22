// Package passkey is the passkey side of the admin sign-in: discoverable sign-in, adding and removing passkeys, the review after a
// password reset, and the passkey step-up.
//
// Every artifact (challenge, credential, step-up) carries the admin's security epoch and is valid while it equals the account's.
// Every transaction takes the locks in one order: the account's credential advisory lock where the TypeScript engine takes it, the
// admin_user row, the calling session, the challenge claim, then the credential. A refusal inside a transaction commits: a
// challenge that was claimed stays spent whatever came after.
//
// Nothing secret is returned, logged or audited: a challenge, a nonce or a recovery code appears only in the answer that is
// meant to carry it.
package passkey

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Deps is everything the routes need.
type Deps struct {
	DB       *tenancy.DB
	Auth     *auth.Service
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	// PasskeysEnabled is PASSKEYS_ENABLED=1. Off, every route answers 404 FEATURE_DISABLED before any work.
	PasskeysEnabled bool
	AdminURL        string // ADMIN_PUBLIC_URL; "" falls back to StorefrontURL
	StorefrontURL   string // STOREFRONT_URL
	Log             *slog.Logger
	// Random returns n random bytes for a purpose ("challenge", "nonce", "session", "recovery"). nil is crypto/rand. Tests that
	// replay recorded requests need challenges and nonces they can predict.
	Random func(ctx context.Context, purpose string, n int) []byte
	// Gate bounds password verifications in this process; nil makes one of this service's own.
	Gate *auth.PasswordGate
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Service answers the routes.
type Service struct {
	Deps
	passwords *auth.PasswordGate
}

func New(d Deps) (*Service, error) {
	if d.DB == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.StorefrontURL == "" || d.Log == nil {
		return nil, errors.New("passkey: a dependency is missing")
	}
	if d.Random == nil {
		d.Random = func(_ context.Context, _ string, n int) []byte { return Random(n) }
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Gate == nil {
		d.Gate = auth.NewPasswordGate()
	}
	return &Service{Deps: d, passwords: d.Gate}, nil
}

func (s *Service) now() time.Time { return s.Now().UTC().Truncate(time.Millisecond) }

// Routes are the patterns this package serves.
func (s *Service) Routes() map[string]adminreq.Handler {
	return map[string]adminreq.Handler{
		"POST /v1/admin/passkeys/login/options":    s.LoginOptions,
		"POST /v1/admin/passkeys/login/verify":     s.LoginVerify,
		"GET /v1/admin/passkeys":                   s.List,
		"POST /v1/admin/passkeys/register/options": s.RegisterOptions,
		"POST /v1/admin/passkeys/register/verify":  s.RegisterVerify,
		"DELETE /v1/admin/passkeys/{id}":           s.Delete,
		"POST /v1/admin/passkeys/review":           s.Review,
		"PATCH /v1/admin/passkeys/{id}":            s.Rename,
		"POST /v1/admin/step-up/passkey/options":   s.StepUpOptions,
		"POST /v1/admin/step-up/passkey/verify":    s.StepUpVerify,
	}
}
