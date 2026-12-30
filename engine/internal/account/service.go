// Package account serves the shopper's own routes: registration and sign-in by password, mailed link or code, Google, Apple
// and passkey, the mailed one-time tokens, the profile, addresses, orders, returns, points, and erasure.
//
// Three rules hold everywhere. A transaction that changes what an account can do locks the customer row first, then
// touches tokens and sessions, so that concurrent changes happen one after the other. Slow password work runs outside
// transactions and its result counts only while the stored hash is still the one it was made with. And an answer never tells
// whether an address has an account, except where the source does so on purpose (registration and check-email).
package account

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Config is the deployment's sign-in settings.
type Config struct {
	Mail             effects.Config
	Turnstile        turnstile.Config
	Production       bool
	LinkSecret       string // signs federated confirmation links; at least 32 characters
	GoogleClientID   string
	AppleClientIDs   string // comma-separated
	MagicLink        bool
	MagicLinkMinutes float64
	MagicLinkPath    string
	Passkeys         bool
	ContactEmail     string // CONTACT_EMAIL: the inbox of stores that name none
	AdminURL         string // ADMIN_PUBLIC_URL; "" is the store's address + "/admin"
}

// ConfigFromLookup reads the variables with env.ts's names and defaults. mail is the deployment's mail identity.
func ConfigFromLookup(get func(string) (string, bool), mail effects.Config) (Config, error) {
	v := func(name string) string { s, _ := get(name); return s }
	c := Config{Mail: mail, Turnstile: turnstile.ConfigFromLookup(get), Production: v("NODE_ENV") == "production",
		LinkSecret:     cmp.Or(v("COOKIE_SECRET"), v("LICENSING_HMAC_SECRET"), v("DOWNLOAD_URL_SECRET")),
		GoogleClientID: v("GOOGLE_CLIENT_ID"), AppleClientIDs: v("APPLE_CLIENT_IDS"), MagicLink: v("MAGIC_LINK_ENABLED") == "true", MagicLinkMinutes: 15,
		MagicLinkPath: "/account/magic-link", Passkeys: v("PASSKEYS_ENABLED") != "0", ContactEmail: v("CONTACT_EMAIL"), AdminURL: v("ADMIN_PUBLIC_URL")}
	if raw, set := get("MAGIC_LINK_TTL_MINUTES"); set {
		n, ok := jsnum.Number(raw)
		if !ok || !(n > 0) || math.IsInf(n, 0) {
			return c, errors.New("MAGIC_LINK_TTL_MINUTES must be a positive number")
		}
		c.MagicLinkMinutes = n
	}
	if raw, set := get("MAGIC_LINK_PATH"); set {
		c.MagicLinkPath = raw
	}
	return c, nil
}

// Deps is everything the routes need. All of it is required.
type Deps struct {
	DB       *tenancy.DB
	StoreFor func(*http.Request) (*stores.Store, error)
	Auth     *auth.Service
	Gate     *auth.PasswordGate // the process's one gate
	Limiter  *ratelimit.Limiter
	ClientIP func(*http.Request) string
	Locker   *locks.Locker
	Loyalty  *loyalty.Service
	HTTP     *http.Client // for Google, Apple and Cloudflare, whose addresses are constants
	Log      *slog.Logger
	Keys     storekeys.Reader // opens the store's Turnstile key
}

// Service answers the routes.
type Service struct {
	Deps
	cfg     Config
	apple   keyCache
	google  keyCache
	linkKey []byte // nil: links are unavailable
	hashing chan struct{}
	// noAccount is the hash of a password nobody knows.
	noAccount func() string
}

func New(cfg Config, d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.Auth == nil || d.Gate == nil || d.Limiter == nil || d.ClientIP == nil || d.Locker == nil || d.Loyalty == nil || d.HTTP == nil || d.Log == nil {
		return nil, errors.New("account: a dependency is missing")
	}
	s := &Service{Deps: d, cfg: cfg, hashing: make(chan struct{}, 4), google: keyCache{careful: true}, noAccount: sync.OnceValue(func() string { return auth.HashPassword(newToken()) })}
	secret := []byte(cfg.LinkSecret)
	if jsnum.Len(cfg.LinkSecret) < 32 {
		if secret = nil; !cfg.Production { // links then die with the process
			secret = random(32)
		}
	}
	if secret != nil {
		m := hmac.New(sha256.New, secret)
		m.Write([]byte("sellright/federated-link/v1"))
		s.linkKey = m.Sum(nil)
	}
	return s, nil
}

func random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails: the runtime aborts the process instead
	return b
}

func newToken() string { return base64.RawURLEncoding.EncodeToString(random(32)) }

func hash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func now() time.Time { return effects.Now() }

// slow runs password hashing. Each hash takes 19 MiB, so a flood of them waits here instead of exhausting memory.
func (s *Service) slow(ctx context.Context, fn func()) error {
	select {
	case s.hashing <- struct{}{}:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	defer func() { <-s.hashing }()
	fn()
	return nil
}

func (s *Service) hashPassword(ctx context.Context, password string) (h string, err error) {
	err = s.slow(ctx, func() { h = auth.HashPassword(password) })
	return h, err
}

// verifyPassword checks a password at the process's gate. A full queue is 503 BUSY, which is not a wrong password.
func (s *Service) verifyPassword(ctx context.Context, password string, stored *string) (bool, error) {
	if stored == nil || *stored == "" {
		return false, nil
	}
	return s.atGate(ctx, password, *stored)
}

func (s *Service) atGate(ctx context.Context, password, stored string) (bool, error) {
	ok, err := s.Gate.Verify(ctx, password, stored)
	if errors.Is(err, auth.ErrVerifyBusy) {
		return false, &httpx.Error{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "sign-in is busy — try again in a moment", RetryAfter: 2 * time.Second}
	}
	return ok, err
}

func fail(status int, code, message string) error { return httpx.NewError(status, code, message) }

func unauthenticated() error {
	return fail(http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
}

func limited(seconds int) error {
	return httpx.TooMany(seconds, fmt.Sprintf("too many attempts — try again in %ds", seconds))
}

func (s *Service) sender(st *stores.Store) mail.Sender {
	return mail.ForStore(s.cfg.Mail, st.Name, st.Config)
}

func (s *Service) botPassed(r *http.Request, st *stores.Store, token, ip string) bool {
	secret, err := s.Keys.Open(r.Context(), st.ID, storekeys.TurnstileSignIn, s.cfg.Turnstile.AccountSecret(st.Config))
	if err != nil {
		s.Log.Error("the store's Turnstile key could not be read", "err", err, "storeSlug", st.Slug)
		return false
	}
	return s.cfg.Turnstile.Verify(r.Context(), s.HTTP, secret, token, ip)
}

var errBot = httpx.NewError(http.StatusForbidden, "BOT_CHECK_FAILED", "verification failed")

// customerOut is what the sign-in routes say about a customer.
type customerOut struct {
	ID            string  `json:"id"`
	Email         string  `json:"email"`
	Title         *string `json:"title"`
	FirstName     *string `json:"firstName"`
	LastName      *string `json:"lastName"`
	Phone         *string `json:"phone"`
	EmailVerified bool    `json:"emailVerified"`
	IsMigrated    bool    `json:"isMigrated"` // has no password: the storefront offers to set one
}

type signedIn struct {
	Token    string      `json:"token"`
	Customer customerOut `json:"customer"`
	// PasskeyProof lets this sign-in add the account's first passkey. See offerProof.
	PasskeyProof string `json:"passkeyProof,omitempty"`
}

// row is a customer as the sign-in transactions read it.
type row struct {
	customerOut
	hash, google, apple *string
	epoch               int64
}

const rowColumns = "id::text, email, title, first_name, last_name, phone, email_verified, password_hash, google_sub, apple_user_id, security_epoch"

// customer reads one customer of the transaction's store, or nil. where names its arguments from $2 on.
func customer(ctx context.Context, tx *tenancy.Tx, lock bool, where string, args ...any) (*row, error) {
	sql := "SELECT " + rowColumns + " FROM customer WHERE store_id = $1 AND " + where + " LIMIT 1"
	if lock {
		sql += " FOR UPDATE"
	}
	return scanCustomer(tx.QueryRow(ctx, sql, append([]any{tx.StoreID()}, args...)...))
}

func scanCustomer(r interface{ Scan(...any) error }) (*row, error) {
	var c row
	err := r.Scan(&c.ID, &c.Email, &c.Title, &c.FirstName, &c.LastName, &c.Phone, &c.EmailVerified, &c.hash, &c.google, &c.apple, &c.epoch)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	c.IsMigrated = c.hash == nil
	return &c, err
}

// signIn stores a session under the store's policy, or under a shorter one.
func (s *Service) signIn(ctx context.Context, tx *tenancy.Tx, st *stores.Store, c customerOut) (*signedIn, error) {
	policy := s.Auth.Config().SessionPolicy(st.Config)
	token, err := s.Auth.CreateSession(ctx, tx, c.ID, &policy)
	if err != nil {
		return nil, err
	}
	return &signedIn{Token: token, Customer: c}, nil
}

func cookieSeconds(ttlMS float64) float64 { return math.Ceil(ttlMS / 1000) }

// welcome answers a sign-in: the token for apps, the cookies for browsers. The cookies live as long as the session.
func (s *Service) welcome(w http.ResponseWriter, r *http.Request, st *stores.Store, in *signedIn) error {
	cfg := s.Auth.Config()
	cfg.SetCustomerCookies(w, r, in.Token, auth.NewCSRF(), cookieSeconds(cfg.SessionPolicy(st.Config).TTLMS))
	return httpx.WriteJSON(w, http.StatusOK, in)
}

// me resolves the caller inside a transaction. It never renews the session: that would lock the session row before the
// customer row and invert the lock order.
func (s *Service) me(ctx context.Context, tx *tenancy.Tx, r *http.Request) (*auth.Customer, error) {
	token := auth.CustomerToken(r)
	if token == "" {
		return nil, nil
	}
	return s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewNever)
}

// asCustomer runs fn in one transaction for the signed-in customer; without one the answer is 401.
func (s *Service) asCustomer(r *http.Request, st *stores.Store, fn func(ctx context.Context, tx *tenancy.Tx, c *auth.Customer) error) error {
	return s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := s.me(ctx, tx, r)
		if err != nil {
			return err
		}
		if c == nil {
			return unauthenticated()
		}
		return fn(ctx, tx, c)
	})
}

// liveSession re-reads the caller's session under the customer lock, without locking it.
func liveSession(ctx context.Context, tx *tenancy.Tx, customerID, sessionHash string) (bool, error) {
	var live bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM session WHERE token_hash = $1 AND customer_id = $2 AND store_id = $3 AND expires_at > clock_timestamp()
		AND (legacy_expires_at IS NULL OR legacy_expires_at > clock_timestamp()))`, sessionHash, customerID, tx.StoreID()).Scan(&live)
	return live, err
}

func audit(ctx context.Context, tx *tenancy.Tx, actor, entity, id, action string, data any) error {
	var raw *string
	if data != nil {
		b, err := jsonx.Marshal(data)
		if err != nil {
			return err
		}
		text := string(b)
		raw = &text
	}
	_, err := tx.Exec(ctx, "INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ($1, $2, $3, $4, $5, $6::text::jsonb)", tx.StoreID(), actor, entity, id, action, raw)
	return err
}

// storeAuth reads a text setting of store.config.auth.
func storeAuth(config json.RawMessage, key string) any {
	return jsval.Get(jsval.Parse(config), "auth", key)
}

func splitList(s string) (out []string) {
	for part := range strings.SplitSeq(s, ",") {
		if part = jsnum.Trim(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
