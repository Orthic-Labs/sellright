package ratelimit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Config holds the settings of env.ts the limiter and the client address depend on.
type Config struct {
	Memory            bool     // RATE_LIMIT_BACKEND=memory
	BehindCloudflare  bool     // BEHIND_CLOUDFLARE=1
	TrustedHeader     string   // TRUSTED_PROXY_HEADER; "" trusts none
	TrustedProxies    []string // TRUSTED_PROXY_CIDRS; empty = local ranges
	AdminIPFailures   int
	AdminAcctFailures int
}

// ConfigFromLookup reads the variables with env.ts's names, defaults and validation.
func ConfigFromLookup(get func(string) (string, bool)) (Config, error) {
	c := Config{TrustedHeader: "x-real-ip"}
	var errs []error
	mode, set := get("RATE_LIMIT_BACKEND")
	if !set {
		mode = "postgres"
		if env, _ := get("NODE_ENV"); env == "test" { // unit tests run without a database
			mode = "memory"
		}
	} else if mode != "postgres" && mode != "memory" {
		errs = append(errs, errors.New("RATE_LIMIT_BACKEND must be one of postgres, memory"))
	}
	c.Memory = mode == "memory"
	cf, set := get("BEHIND_CLOUDFLARE")
	if set && cf != "0" && cf != "1" {
		errs = append(errs, errors.New("BEHIND_CLOUDFLARE must be one of 0, 1"))
	}
	c.BehindCloudflare = cf == "1"
	if h, set := get("TRUSTED_PROXY_HEADER"); set {
		c.TrustedHeader = h
	}
	cidrs, _ := get("TRUSTED_PROXY_CIDRS")
	for _, raw := range strings.Split(cidrs, ",") {
		if raw = jsnum.Trim(raw); raw == "" {
			continue
		}
		if _, _, _, ok := parseCIDR(raw); !ok {
			errs = append(errs, errors.New("TRUSTED_PROXY_CIDRS must be comma-separated IPs or CIDRs (e.g. 203.0.113.0/24, 2001:db8::/32)"))
		}
		c.TrustedProxies = append(c.TrustedProxies, raw)
	}
	count := func(name string, def int) int {
		raw, set := get(name)
		if !set {
			return def
		}
		v, ok := jsnum.Number(raw)
		n, whole := jsnum.SafeInteger(v)
		if !ok || !whole || n < 1 || n > math.MaxInt32 {
			errs = append(errs, fmt.Errorf("%s must be a positive integer", name))
		}
		return int(n)
	}
	c.AdminAcctFailures = count("ADMIN_AUTH_ACCOUNT_MAX_FAILURES", 20)
	c.AdminIPFailures = count("ADMIN_AUTH_IP_MAX_FAILURES", 50)
	return c, errors.Join(errs...)
}

// Bucket names, windows and limits. They are stored in shared rows: changing one here alone splits the budget between
// the two engines.
const (
	authBucket  = "auth"
	authWindow  = 15 * time.Minute
	authLimit   = 8
	hour        = time.Hour
	knownBucket = "admin-auth-known"
	knownWindow = 30 * 24 * time.Hour // longer than the general retention; see longRetention
	acctBucket  = "admin-auth-account"
	ipBucket    = "admin-auth-ip"
	resetBucket = "admin-reset"
)

// Limiter holds the budgets of the sign-in, checkout and lookup routes. All results are seconds until a retry; 0 allows.
type Limiter struct {
	cfg Config
	b   Backend
}

// New picks the backend from the configuration.
func New(cfg Config, db Database) *Limiter {
	if cfg.Memory {
		return NewWithBackend(cfg, NewMemory())
	}
	return NewWithBackend(cfg, NewFastDeny(NewPostgres(db)))
}

func NewWithBackend(cfg Config, b Backend) *Limiter { return &Limiter{cfg: cfg, b: b} }

// Backend is for routes with a bucket of their own.
func (l *Limiter) Backend() Backend { return l.b }

// boundIdentifier keeps request input from growing a key.
func boundIdentifier(identifier string) string {
	lower := jsnum.Lower(identifier)
	if jsnum.Len(lower) <= 320 {
		return lower
	}
	sum := sha256.Sum256([]byte(lower))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func keyFor(ip, identifier string) string { return IPKey(ip) + "|" + boundIdentifier(identifier) }

// AttemptRetryAfter consumes one attempt: eight in fifteen minutes.
func (l *Limiter) AttemptRetryAfter(ctx context.Context, ip, identifier string) (int, error) {
	return l.b.Consume(ctx, authBucket, keyFor(ip, identifier), authWindow, authLimit)
}

// CheckoutIPRetryAfter consumes from the per-store, per-address checkout ceiling, before any session is looked up.
func (l *Limiter) CheckoutIPRetryAfter(ctx context.Context, ip, storeID string) (int, error) {
	return l.b.Consume(ctx, "checkout-ip", keyFor(ip, storeID), authWindow, 50)
}

// LoginRetryAfter only checks; failures are recorded with RecordLoginFailure. Checkout and pay identifiers have no
// failure signal, so for them the call itself is counted.
func (l *Limiter) LoginRetryAfter(ctx context.Context, ip, identifier string) (int, error) {
	if strings.HasPrefix(identifier, "checkout:") || strings.HasPrefix(identifier, "pay:") {
		return l.AttemptRetryAfter(ctx, ip, identifier)
	}
	return l.b.Check(ctx, authBucket, keyFor(ip, identifier), authWindow, authLimit)
}

func (l *Limiter) RecordLoginFailure(ctx context.Context, ip, identifier string) error {
	return l.b.RecordFailure(ctx, authBucket, keyFor(ip, identifier), authWindow)
}

func (l *Limiter) ClearLoginAttempts(ctx context.Context, ip, identifier string) error {
	return l.b.Clear(ctx, authBucket, keyFor(ip, identifier))
}

// CustomerAuthIPRetryAfter checks one address's failures over all accounts, which stops a spray of few guesses at many.
// It is not keyed by account: that would let anyone lock a customer out.
func (l *Limiter) CustomerAuthIPRetryAfter(ctx context.Context, ip string) (int, error) {
	return l.b.Check(ctx, "auth-ip", IPKey(ip), authWindow, 40)
}

func (l *Limiter) RecordCustomerAuthIPFailure(ctx context.Context, ip string) error {
	return l.b.RecordFailure(ctx, "auth-ip", IPKey(ip), authWindow)
}

// GiftCardLookupRetryAfter consumes one balance lookup and checks the smaller budget of unknown codes.
func (l *Limiter) GiftCardLookupRetryAfter(ctx context.Context, ip, storeID string) (int, error) {
	who := storeID + "|" + IPKey(ip)
	if misses, err := l.b.Check(ctx, "gift-card", "miss:"+who, hour, 10); err != nil || misses > 0 {
		return misses, err
	}
	return l.b.Consume(ctx, "gift-card", "lookup:"+who, hour, 60)
}

func (l *Limiter) RecordGiftCardMiss(ctx context.Context, ip, storeID string) error {
	return l.b.RecordFailure(ctx, "gift-card", "miss:"+storeID+"|"+IPKey(ip), hour)
}

// WebhookSignatureRetryAfter bounds how often one address may make a webhook try every store's secret.
func (l *Limiter) WebhookSignatureRetryAfter(ctx context.Context, provider, ip string) (int, error) {
	return l.b.Check(ctx, "webhook-signature", provider+"|"+IPKey(ip), time.Minute, 20)
}

func (l *Limiter) RecordWebhookSignatureFailure(ctx context.Context, provider, ip string) error {
	return l.b.RecordFailure(ctx, "webhook-signature", provider+"|"+IPKey(ip), time.Minute)
}

// CheckEmailRetryAfter consumes one probe. Over the limit the route answers "does not exist", never 429.
func (l *Limiter) CheckEmailRetryAfter(ctx context.Context, ip string) (int, error) {
	return l.b.Consume(ctx, "check-email", IPKey(ip), time.Minute, 10)
}

// HubSessionRetryAfter bounds the anonymous call that creates a hub session row.
func (l *Limiter) HubSessionRetryAfter(ctx context.Context, ip string) (int, error) {
	return l.b.Consume(ctx, "hub-session", IPKey(ip), authWindow, 30)
}

func adminKey(account string) string     { return "admin:" + boundIdentifier(account) }
func knownKey(ip, account string) string { return adminKey(account) + "|" + IPKey(ip) }

// ReserveAdminAuthAttempt counts one admin credential check before the credential is verified, so a burst cannot pass
// while verification runs. Three budgets apply: the address over all accounts, the account over all addresses, and the
// pair. account is the normalized e-mail on every route.
//
// An address that recently completed a password check for the account is exempt from the account budget; otherwise anyone
// could lock an admin out by spending it.
func (l *Limiter) ReserveAdminAuthAttempt(ctx context.Context, ip, account string) (int, error) {
	if retry, err := l.b.Consume(ctx, ipBucket, IPKey(ip), authWindow, l.cfg.AdminIPFailures); err != nil || retry > 0 {
		return retry, err
	}
	known, err := l.b.Check(ctx, knownBucket, knownKey(ip, account), knownWindow, 1)
	if err != nil {
		return 0, err
	}
	if known == 0 {
		if retry, err := l.b.Consume(ctx, acctBucket, adminKey(account), hour, l.cfg.AdminAcctFailures); err != nil || retry > 0 {
			return retry, err
		}
	}
	return l.b.Consume(ctx, authBucket, keyFor(ip, adminKey(account)), authWindow, authLimit)
}

// ReserveAdminSecondStepAttempt is the same for the second sign-in step. A token that names no live challenge has no
// account ("") and spends only the address budget.
func (l *Limiter) ReserveAdminSecondStepAttempt(ctx context.Context, ip, account string) (int, error) {
	if account != "" {
		return l.ReserveAdminAuthAttempt(ctx, ip, account)
	}
	return l.b.Consume(ctx, ipBucket, IPKey(ip), authWindow, l.cfg.AdminIPFailures)
}

// ReserveAdminResetTokenUse bounds reset-link checks without touching the sign-in budget of a shared address.
func (l *Limiter) ReserveAdminResetTokenUse(ctx context.Context, ip string) (int, error) {
	return l.b.Consume(ctx, resetBucket, "token-ip:"+IPKey(ip), authWindow, 30)
}

// ReserveAdminResetRequest bounds "forgot password" mail. The account is the submitted address, whether or not it exists.
func (l *Limiter) ReserveAdminResetRequest(ctx context.Context, ip, account string) (int, error) {
	if retry, err := l.b.Consume(ctx, resetBucket, "ip:"+IPKey(ip), authWindow, 10); err != nil || retry > 0 {
		return retry, err
	}
	return l.b.Consume(ctx, resetBucket, "acct:"+boundIdentifier(account), hour, 3)
}

// ClearAdminAuthFailures runs after a verified password: it forgets the pair and account budgets and remembers the
// address as one the account signs in from. Never call it after a check that did not include the password.
func (l *Limiter) ClearAdminAuthFailures(ctx context.Context, ip, account string) error {
	known := knownKey(ip, account)
	if err := errors.Join(l.b.Clear(ctx, authBucket, keyFor(ip, adminKey(account))), l.b.Clear(ctx, acctBucket, adminKey(account)),
		l.b.Clear(ctx, knownBucket, known)); err != nil {
		return err
	}
	return l.b.RecordFailure(ctx, knownBucket, known, knownWindow)
}
