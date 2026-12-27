// Package shopper serves what a visitor can do without an account: the contact form, waiting lists and the newsletter, guest
// order tracking, gift card balances; and the SheerID verification of a signed-in customer, with its webhook and admin
// routes.
//
// The forms are public, so each is throttled per address and checked for bots, and no answer tells whether an address or
// token is known.
package shopper

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/account/turnstile"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/effects"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/outbound"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/storekeys"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Config is the deployment's settings.
type Config struct {
	Mail          effects.Config
	Turnstile     turnstile.Config
	LinkSecret    string // signs the contact form's confirmation links; "" makes them die with the process
	ContactEmail  string // CONTACT_EMAIL: the inbox of stores that name none
	LegacyContact string // LEGACY_CONTACT_COMPAT_JSON: per-store keys of links mailed by the previous platform
}

// ConfigFromLookup reads the variables with env.ts's names. An empty secret is skipped, never used as a key.
func ConfigFromLookup(get func(string) (string, bool), mail effects.Config) Config {
	v := func(name string) string { s, _ := get(name); return s }
	return Config{Mail: mail, Turnstile: turnstile.ConfigFromLookup(get), LinkSecret: cmp.Or(v("CONTACT_FORM_SECRET"), v("LICENSING_HMAC_SECRET"), v("COOKIE_SECRET"), v("DOWNLOAD_URL_SECRET")),
		ContactEmail: v("CONTACT_EMAIL"), LegacyContact: v("LEGACY_CONTACT_COMPAT_JSON")}
}

// Outbound sends to an address an operator typed; *outbound.Client does it safely.
type Outbound interface {
	Do(ctx context.Context, r outbound.Request) (*outbound.Response, error)
}

// Deps is everything the routes need. All of it is required.
type Deps struct {
	DB          *tenancy.DB
	StoreFor    func(*http.Request) (*stores.Store, error)
	StoreBySlug func(ctx context.Context, slug string) (*stores.Store, error)
	Auth        *auth.Service
	Limiter     *ratelimit.Limiter
	ClientIP    func(*http.Request) string
	HTTP        *http.Client // for Cloudflare, whose address is a constant
	SheerID     Outbound
	Log         *slog.Logger
	Key         secrets.Key // seals and opens the store's keys
}

// Service answers the routes.
type Service struct {
	Deps
	cfg    Config
	legacy map[string]legacyKey
}

func New(cfg Config, d Deps) (*Service, error) {
	if d.DB == nil || d.StoreFor == nil || d.StoreBySlug == nil || d.Auth == nil || d.Limiter == nil || d.ClientIP == nil || d.HTTP == nil || d.SheerID == nil || d.Log == nil {
		return nil, errors.New("shopper: a dependency is missing")
	}
	if cfg.LinkSecret == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b) // never fails: the runtime aborts the process instead
		cfg.LinkSecret = hex.EncodeToString(b)
	}
	return &Service{Deps: d, cfg: cfg, legacy: legacyKeys(cfg.LegacyContact)}, nil
}

func (s *Service) keys() storekeys.Reader { return storekeys.Reader{DB: s.DB, Key: s.Key} }

func fail(status int, code, message string) error { return httpx.NewError(status, code, message) }

func now() time.Time { return effects.Now() }

type done struct {
	OK bool `json:"ok"`
}

// throttle counts one use of a public form per address.
func (s *Service) throttle(ctx context.Context, bucket, ip string, limit int, refusal func(seconds int) error) error {
	b, ip := s.Limiter.Backend(), ratelimit.IPKey(ip)
	retry, err := b.Check(ctx, bucket, ip, time.Hour, limit)
	if err != nil {
		return err
	}
	if retry > 0 {
		return refusal(retry)
	}
	return b.RecordFailure(ctx, bucket, ip, time.Hour)
}

func tooMany(what string) func(int) error {
	return func(n int) error {
		return httpx.TooMany(n, fmt.Sprintf("too many %s — try again in %ds", what, n))
	}
}

// botPassed asks for a passed challenge when the store has a secret.
func (s *Service) botPassed(r *http.Request, st *stores.Store, token, ip string) bool {
	secret, err := s.keys().Open(r.Context(), st.ID, storekeys.TurnstileForms, s.cfg.Turnstile.FormSecret(st.Config))
	if err != nil {
		s.Log.Error("the store's Turnstile key could not be read", "err", err, "storeSlug", st.Slug)
		return false
	}
	return s.cfg.Turnstile.Verify(r.Context(), s.HTTP, secret, token, ip)
}

func (s *Service) page(w http.ResponseWriter, status int, title, body string) error {
	w.Header().Set("Content-Type", "text/html; charset=UTF-8")
	w.WriteHeader(status)
	_, err := w.Write([]byte(`<!doctype html><html><head><meta charset="utf-8"><title>` + title + `</title></head>
   <body style="font-family:-apple-system,Segoe UI,Roboto,sans-serif;max-width:480px;margin:48px auto;padding:0 24px;color:#222">
     <h2 style="margin:0 0 12px">` + title + `</h2>
     <p style="line-height:1.5">` + body + `</p>
   </body></html>`))
	return err
}

func collect[T any](ctx context.Context, tx *tenancy.Tx, scan func(scan func(...any) error) (T, error), sql string, args ...any) ([]T, error) {
	out := []T{}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scan(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func text(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// storeRow reads the store afresh, for work that has no request.
func storeRow(ctx context.Context, tx *tenancy.Tx) (*stores.Store, error) {
	st := stores.Store{ID: tx.StoreID()}
	var config json.RawMessage
	err := tx.QueryRow(ctx, "SELECT slug, name, currency, config FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&st.Slug, &st.Name, &st.Currency, &config)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	st.Config = config
	return &st, err
}

func capability(r *http.Request) (string, error) {
	return reqin.Param(r, "token", reqin.String(reqin.UUID()))
}

// trimmedEmail is the address field of the public forms: trimmed before it is checked. A max of 0 is none.
func trimmedEmail(max int64) reqin.Type {
	types := []reqin.Type{reqin.String(reqin.Trim()), reqin.String(reqin.Email())}
	if max > 0 {
		types = append(types, reqin.String(reqin.Max(max)))
	}
	return reqin.Pipe(types...)
}
