package auth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// SessionPolicy is one store's customer session policy. store.config.auth wins over the environment.
type SessionPolicy struct {
	TTLMS         float64
	Renewable     bool
	RenewWindowMS float64 // renew when less than this is left
}

// StoreAuthConfig returns the auth section of store.config, or an empty map.
func StoreAuthConfig(config json.RawMessage) map[string]json.RawMessage {
	var outer, auth map[string]json.RawMessage
	if json.Unmarshal(config, &outer) == nil {
		_ = json.Unmarshal(outer["auth"], &auth)
	}
	if auth == nil {
		auth = map[string]json.RawMessage{}
	}
	return auth
}

func (c Config) SessionPolicy(storeConfig json.RawMessage) SessionPolicy {
	auth := StoreAuthConfig(storeConfig)
	days := func(key string, def float64) float64 {
		var v *float64 // a string, null or an out-of-range literal falls back to the default
		if json.Unmarshal(auth[key], &v) == nil && v != nil && *v > 0 {
			return *v
		}
		return def
	}
	p := SessionPolicy{TTLMS: days("sessionTtlDays", c.SessionTTLDays) * dayMS, Renewable: c.SessionRenewable,
		RenewWindowMS: days("sessionRenewWindowDays", c.SessionRenewWindow) * dayMS}
	var renewable *bool
	if json.Unmarshal(auth["renewable"], &renewable) == nil && renewable != nil {
		p.Renewable = *renewable
	}
	return p
}

// renewedExpiry returns the expiry in milliseconds a session slides to. Renewal only ever extends: a session already
// past now+TTL keeps its later expiry.
func renewedExpiry(expiresAt, now int64, p SessionPolicy, force bool) (float64, bool) {
	if !p.Renewable || (!force && float64(expiresAt) > float64(now)+p.RenewWindowMS) {
		return 0, false
	}
	next := float64(now) + p.TTLMS
	return next, next > float64(expiresAt)
}

// CreateSession stores a customer session and returns its raw token. Only the hash is stored. A nil policy is read from
// the store row in the same transaction.
func (s *Service) CreateSession(ctx context.Context, tx *tenancy.Tx, customerID string, policy *SessionPolicy) (string, error) {
	if policy == nil {
		var config json.RawMessage
		err := tx.QueryRow(ctx, "SELECT config FROM store WHERE id = $1 LIMIT 1", tx.StoreID()).Scan(&config)
		if err != nil && !tenancy.NoRows(err) {
			return "", err
		}
		p := s.cfg.SessionPolicy(config)
		policy = &p
	}
	expires, err := dateAt(math.Trunc(float64(millis(s.now())) + policy.TTLMS))
	if err != nil {
		return "", err
	}
	token := randomHex(32)
	_, err = tx.Exec(ctx, "INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ($1, $2, $3, $4)",
		tx.StoreID(), customerID, hashToken(token), expires)
	if err != nil {
		return "", err
	}
	return token, nil
}

// Customer is a signed-in customer.
type Customer struct {
	ID                  string
	Email               string
	Title               *string
	FirstName           *string
	LastName            *string
	Phone               *string
	EmailVerified       bool
	ActiveVerifications []string
	PasswordHash        *string
	// IsMigrated marks a customer imported without a password; the storefront asks them to set one.
	IsMigrated bool
}

// Renewal says what resolving a session may do to its expiry.
type Renewal int

const (
	// RenewInWindow extends a renewable session that is inside its renew window.
	RenewInWindow Renewal = iota
	// RenewForce extends a renewable session now (the explicit account refresh).
	RenewForce
	// RenewNever leaves the row alone. A transaction that later locks the customer row must use it: a renewal would lock
	// the session row first and invert the lock order.
	RenewNever
)

// ResolveCustomer returns the customer of a session token, or nil. The customer row is confined to the store by
// row-level security, so a token of another store resolves to nothing.
func (s *Service) ResolveCustomer(ctx context.Context, tx *tenancy.Tx, token string, renewal Renewal) (*Customer, error) {
	var c Customer
	var sessionID string
	var expires time.Time
	var legacyExpires *time.Time
	var config json.RawMessage
	now := s.nowMS()
	err := tx.QueryRow(ctx, `SELECT c.id::text, c.email, c.title, c.first_name, c.last_name, c.phone, c.email_verified,
	       c.active_verifications, c.password_hash, s.id::text, s.expires_at, st.config, s.legacy_expires_at
	  FROM session s
	  JOIN customer c ON c.id = s.customer_id
	  LEFT JOIN store st ON st.id = s.store_id
	 WHERE s.token_hash = $1 AND s.expires_at > $2 AND (s.legacy_expires_at IS NULL OR s.legacy_expires_at > $2)
	 LIMIT 1`, hashToken(token), now).Scan(&c.ID, &c.Email, &c.Title, &c.FirstName, &c.LastName, &c.Phone, &c.EmailVerified,
		&c.ActiveVerifications, &c.PasswordHash, &sessionID, &expires, &config, &legacyExpires)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	policy := s.cfg.SessionPolicy(config)
	if legacyExpires != nil { // a migrated session ends when the previous platform's would have
		policy.Renewable = false
	}
	if renewal != RenewNever {
		if next, ok := renewedExpiry(millis(expires), millis(now), policy, renewal == RenewForce); ok {
			at, err := dateAt(next)
			if err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, "UPDATE session SET expires_at = $1 WHERE id = $2", at, sessionID); err != nil {
				return nil, err
			}
		}
	}
	if c.ActiveVerifications == nil {
		c.ActiveVerifications = []string{}
	}
	c.IsMigrated = c.PasswordHash == nil
	return &c, nil
}

// DeleteSession signs a token out. The raw token is the authority: there is no other predicate, as in the source.
func (s *Service) DeleteSession(ctx context.Context, tx *tenancy.Tx, token string) error {
	_, err := tx.Exec(ctx, "DELETE FROM session WHERE token_hash = $1", hashToken(token))
	return err
}

// ResolveLegacySession accepts one imported session of the previous platform. Deleting the target session revokes it for
// good.
func (s *Service) ResolveLegacySession(ctx context.Context, tx *tenancy.Tx, token string) (*Customer, time.Time, error) {
	var none time.Time
	var sessionID, customerID *string
	var hash string
	var grantExpires, expires time.Time
	err := tx.QueryRow(ctx, `SELECT session_id::text, customer_id::text, token_hash, expires_at FROM legacy_session_grant
	 WHERE store_id = $1 AND token_hash = $2 AND authenticated = true AND expires_at > $3 LIMIT 1`,
		tx.StoreID(), hashToken(token), s.nowMS()).Scan(&sessionID, &customerID, &hash, &grantExpires)
	if tenancy.NoRows(err) || (err == nil && (sessionID == nil || customerID == nil)) {
		return nil, none, nil
	}
	if err != nil {
		return nil, none, err
	}
	err = tx.QueryRow(ctx, `SELECT expires_at FROM session
	 WHERE id = $1 AND store_id = $2 AND customer_id = $3 AND token_hash = $4 AND expires_at > $5 LIMIT 1`,
		*sessionID, tx.StoreID(), *customerID, hash, s.nowMS()).Scan(&expires)
	if tenancy.NoRows(err) {
		return nil, none, nil
	}
	if err != nil {
		return nil, none, err
	}
	c, err := s.ResolveCustomer(ctx, tx, token, RenewInWindow)
	if err != nil || c == nil || c.ID != *customerID {
		return nil, none, err
	}
	return c, time.UnixMilli(min(millis(expires), millis(grantExpires))).UTC(), nil
}
