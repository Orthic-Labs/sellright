package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	touchEveryMS   = 60_000
	stepUpWindowMS = 5 * 60 * 1000
)

func (s *Service) adminExpiry(ttlMS float64) (time.Time, error) {
	return dateAt(float64(millis(s.now())) + ttlMS)
}

func (c Config) adminTTLMS() float64 { return c.AdminSessionTTLDays * 24 * 60 * 60 * 1000 }

const insertAdminSession = "INSERT INTO session (admin_user_id, token_hash, expires_at, last_seen_at) VALUES ($1, $2, $3, $4)"

func (s *Service) insertAdmin(ctx context.Context, tx *tenancy.Tx, adminID string) (string, error) {
	expires, err := s.adminExpiry(s.cfg.adminTTLMS())
	if err != nil {
		return "", err
	}
	token := randomHex(32)
	if _, err = tx.Exec(ctx, insertAdminSession, adminID, hashToken(token), expires, s.nowMS()); err != nil {
		return "", err
	}
	return token, nil
}

// CreateAdminSession stores an admin session and returns its raw token. Admin sessions belong to no store: each request
// names one, and resolving loads only the stores the admin is enrolled in.
func (s *Service) CreateAdminSession(ctx context.Context, adminID string) (token string, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		token, err = s.insertAdmin(ctx, tx, adminID)
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

// RecoveryReceipt is a consumed recovery code. Regenerating the codes deletes the row, so a proof made with a code of a
// replaced set can no longer be committed.
type RecoveryReceipt struct {
	ID     string
	UsedAt time.Time
}

func receiptCurrent(ctx context.Context, tx *tenancy.Tx, r *RecoveryReceipt) (bool, error) {
	if r == nil {
		return true, nil
	}
	var used *time.Time
	err := tx.QueryRow(ctx, "SELECT used_at FROM admin_recovery_code WHERE id = $1 LIMIT 1", r.ID).Scan(&used)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return err == nil && used != nil && millis(*used) == millis(r.UsedAt), err
}

// CredentialSnapshot is read before the password or factor is verified. The proof is committed only while the admin row
// still carries exactly this epoch and these credentials.
type CredentialSnapshot struct {
	Epoch       int
	TOTPVersion *string // the stored representation, not the opened secret
	Receipt     *RecoveryReceipt
}

type lockedAdmin struct {
	hash, totp *string
	epoch      int
}

// lockAdmin takes the admin row first in every transaction that also touches sessions. Any other order can deadlock
// with a factor change.
func lockAdmin(ctx context.Context, tx *tenancy.Tx, adminID string) (*lockedAdmin, error) {
	var a lockedAdmin
	err := tx.QueryRow(ctx, "SELECT password_hash, totp_secret, security_epoch FROM admin_user WHERE id = $1 LIMIT 1 FOR UPDATE", adminID).
		Scan(&a.hash, &a.totp, &a.epoch)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &a, nil
}

func same(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }

func (a *lockedAdmin) matches(ctx context.Context, tx *tenancy.Tx, c *CredentialSnapshot) (bool, error) {
	if a.epoch != c.Epoch || !same(a.totp, c.TOTPVersion) {
		return false, nil
	}
	return receiptCurrent(ctx, tx, c.Receipt)
}

// SignIn is a verified credential to be turned into a session.
type SignIn struct {
	AdminID              string
	VerifiedHash         string // the stored hash the password was checked against
	SecondFactorVerified bool
	Captured             *CredentialSnapshot // nil skips the snapshot check, as in the source
	RehashTo             string              // applied only with Captured
}

// CreateAdminSessionIfCredential creates the session only if the credential just verified is still the stored one. A
// concurrent password change either finishes first, and this sign-in is refused, or waits and then revokes it. An empty
// token means refused.
func (s *Service) CreateAdminSessionIfCredential(ctx context.Context, in SignIn) (token string, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		admin, err := lockAdmin(ctx, tx, in.AdminID)
		if err != nil || admin == nil || admin.hash == nil || *admin.hash != in.VerifiedHash {
			return err
		}
		if !in.SecondFactorVerified {
			// Two-factor sign-in may have been switched on while the password was being checked.
			if admin.totp != nil {
				return nil
			}
			var passkeys int
			if err := tx.QueryRow(ctx, "SELECT count(*)::int FROM admin_passkey_credential WHERE admin_user_id = $1", in.AdminID).Scan(&passkeys); err != nil || passkeys > 0 {
				return err
			}
		}
		if in.Captured != nil {
			if ok, err := admin.matches(ctx, tx, in.Captured); err != nil || !ok {
				return err
			}
			if in.RehashTo != "" {
				if _, err := tx.Exec(ctx, "UPDATE admin_user SET password_hash = $1 WHERE id = $2 AND password_hash = $3", in.RehashTo, in.AdminID, in.VerifiedHash); err != nil {
					return err
				}
			}
		}
		token, err = s.insertAdmin(ctx, tx, in.AdminID)
		return err
	})
	if err != nil {
		return "", err
	}
	return token, nil
}

type liveSession struct {
	id          string
	stepUpAt    *time.Time
	stepUpEpoch *int
}

// lockOwnSession locks the calling session if it is still live by the database clock.
func (s *Service) lockOwnSession(ctx context.Context, tx *tenancy.Tx, adminID, token string) (*liveSession, error) {
	var l liveSession
	err := tx.QueryRow(ctx, `SELECT id::text, step_up_at, step_up_epoch FROM session
	 WHERE token_hash = $1 AND admin_user_id = $2 AND expires_at > clock_timestamp()
	   AND ($3::float8 <= 0 OR coalesce(last_seen_at, created_at) > clock_timestamp() - make_interval(secs => $3::float8 * 3600))
	 LIMIT 1 FOR UPDATE`, hashToken(token), adminID, s.cfg.AdminSessionIdleHours).Scan(&l.id, &l.stepUpAt, &l.stepUpEpoch)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &l, nil
}

// AdmittedStepUp is the step-up a request was admitted with.
type AdmittedStepUp struct {
	CredentialSnapshot
	StepUpAt    *time.Time
	StepUpEpoch *int
}

// ChangeAdminPassword replaces the hash and signs out every other session in one transaction. It applies only if the
// stored hash is still the one just verified and the caller's session is still live, so the first of two concurrent
// changes wins. ok is false when refused.
func (s *Service) ChangeAdminPassword(ctx context.Context, adminID, verifiedHash, newHash, keepToken string, captured *AdmittedStepUp) (revoked int64, ok bool, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		admin, err := lockAdmin(ctx, tx, adminID)
		if err != nil || admin == nil || admin.hash == nil || *admin.hash != verifiedHash {
			return err
		}
		if captured != nil {
			if ok, err := admin.matches(ctx, tx, &captured.CredentialSnapshot); err != nil || !ok {
				return err
			}
		}
		own, err := s.lockOwnSession(ctx, tx, adminID, keepToken)
		if err != nil || own == nil {
			return err
		}
		if captured != nil {
			// The admitted step-up must still be this session's live one, fresh, and earned under the current epoch.
			if own.stepUpAt == nil || captured.StepUpAt == nil || own.stepUpEpoch == nil || captured.StepUpEpoch == nil ||
				millis(s.now())-millis(*own.stepUpAt) > stepUpWindowMS || millis(*own.stepUpAt) != millis(*captured.StepUpAt) ||
				*own.stepUpEpoch != *captured.StepUpEpoch || *own.stepUpEpoch != admin.epoch {
				return nil
			}
		}
		n, err := tx.Exec(ctx, "UPDATE admin_user SET password_hash = $1 WHERE id = $2 AND password_hash = $3", newHash, adminID, verifiedHash)
		if err != nil || n != 1 {
			return err
		}
		revoked, err = tx.Exec(ctx, "DELETE FROM session WHERE admin_user_id = $1 AND token_hash <> $2", adminID, hashToken(keepToken))
		ok = err == nil
		return err
	})
	if err != nil {
		return 0, false, err
	}
	return revoked, ok, nil
}

// RehashAdminPasswordIfUnchanged upgrades the stored format at sign-in. It never brings back a replaced password.
func (s *Service) RehashAdminPasswordIfUnchanged(ctx context.Context, adminID, verifiedHash, newHash string) (ok bool, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "UPDATE admin_user SET password_hash = $1 WHERE id = $2 AND password_hash = $3", newHash, adminID, verifiedHash)
		ok = n == 1
		return err
	})
	return ok && err == nil, err
}

// CreateAdminSessionTx inserts an agent's browser session inside the caller's transaction, bound to its token.
func (s *Service) CreateAdminSessionTx(ctx context.Context, tx *tenancy.Tx, adminID string, ttlMS float64, apiTokenID *string) (string, error) {
	expires, err := s.adminExpiry(ttlMS)
	if err != nil {
		return "", err
	}
	token := randomHex(32)
	if _, err = tx.Exec(ctx, "INSERT INTO session (admin_user_id, token_hash, expires_at, api_token_id) VALUES ($1, $2, $3, $4)", adminID, hashToken(token), expires, apiTokenID); err != nil {
		return "", err
	}
	return token, nil
}

// DeleteAdminSession signs a token out.
func (s *Service) DeleteAdminSession(ctx context.Context, token string) error {
	return s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "DELETE FROM session WHERE token_hash = $1", hashToken(token))
		return err
	})
}

const resolveAdminSQL = `SELECT au.id::text, au.email, au.is_installation_admin, au.kind, au.totp_secret IS NOT NULL,
       EXISTS (SELECT 1 FROM admin_passkey_credential pk WHERE pk.admin_user_id = au.id), au.passkey_review_required,
       coalesce((st.config -> 'security' ->> 'requireTotp') = 'true', false),
       s.step_up_at, s.step_up_epoch, au.security_epoch, s.id::text, s.created_at, s.handoff_client_id,
       coalesce(s.last_seen_at, s.created_at), s.api_token_id::text,
       t.admin_user_id::text, t.store_id::text, t.revoked_at, t.expires_at,
       st.id::text, st.slug, st.name, st.currency, st.tax_rate, st.shipping_taxable, aus.role::text, aus.permissions, coalesce(st.config->'selling' = 'false', false),
       coalesce(st.config->'portfolio' = 'true' or st.config->'selling' = 'false', false)
  FROM session s
  JOIN admin_user au ON au.id = s.admin_user_id
  LEFT JOIN admin_api_token t ON t.id = s.api_token_id
  LEFT JOIN admin_user_store aus ON aus.admin_user_id = au.id
  LEFT JOIN store st ON st.id = aus.store_id
 WHERE s.token_hash = $1 AND s.admin_user_id IS NOT NULL AND s.expires_at > $2
 ORDER BY st.created_at, st.id` // the stores are listed oldest first: the first is the default where a request names none

// ResolveAdmin returns the admin of a session token, or nil when the session is absent, expired, idle, or in a state no
// valid flow creates. One query loads the session, the admin and every store grant. An idle session is deleted; a used
// one is touched at most once a minute.
func (s *Service) ResolveAdmin(ctx context.Context, token string) (*AdminPrincipal, error) {
	var out *AdminPrincipal
	err := s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		out, err = s.resolveAdmin(ctx, tx, token)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) resolveAdmin(ctx context.Context, tx *tenancy.Tx, token string) (*AdminPrincipal, error) {
	rows, err := tx.Query(ctx, resolveAdminSQL, hashToken(token), s.nowMS())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var p *AdminPrincipal
	var lastSeen, created time.Time
	var tokenAdmin, tokenStore *string
	var tokenRevoked, tokenExpires *time.Time
	for rows.Next() {
		var row AdminPrincipal
		var stepUp *time.Time
		var requireTOTP, sellsNothing, portfolio bool
		var storeID, slug, name, currency, role *string
		var taxRate *int
		var shippingTaxable *bool
		var permissions json.RawMessage
		if err := rows.Scan(&row.ID, &row.Email, &row.IsInstallationAdmin, &row.Kind, &row.TOTPEnabled, &row.PasskeyEnabled, &row.PasskeyReviewRequired,
			&requireTOTP, &stepUp, &row.StepUpEpoch, &row.SecurityEpoch, &row.SessionID, &created, &row.HandoffClientID, &lastSeen, &row.APITokenID,
			&tokenAdmin, &tokenStore, &tokenRevoked, &tokenExpires,
			&storeID, &slug, &name, &currency, &taxRate, &shippingTaxable, &role, &permissions, &sellsNothing, &portfolio); err != nil {
			return nil, err
		}
		if p == nil {
			row.StepUpAt = stepUp
			p = &row
		}
		if storeID == nil || slug == nil || *slug == "" {
			continue
		}
		p.Stores = append(p.Stores, StoreAccess{StoreID: *storeID, Slug: *slug, Name: *name, Currency: *currency, TaxRate: *taxRate,
			ShippingTaxable: *shippingTaxable, Role: Role(*role), Permissions: notNull(permissions), RequireTOTP: requireTOTP, SellsNothing: sellsNothing, Portfolio: portfolio})
	}
	if err := rows.Err(); err != nil || p == nil {
		return nil, err
	}
	rows.Close()

	now := millis(s.now())
	age := now - millis(lastSeen)
	if idle := s.cfg.AdminSessionIdleHours * 60 * 60 * 1000; idle > 0 && float64(age) > idle {
		_, err := tx.Exec(ctx, "DELETE FROM session WHERE id = $1", p.SessionID)
		return nil, err
	}
	if age > touchEveryMS {
		if _, err := tx.Exec(ctx, "UPDATE session SET last_seen_at = $1 WHERE id = $2", s.nowMS(), p.SessionID); err != nil {
			return nil, err
		}
	}

	switch p.Kind {
	case KindAgent:
		// An agent only ever holds a token-bound session, on exactly one store, never as owner; the token must be live and
		// belong to this agent and that store.
		if p.APITokenID == nil || len(p.Stores) != 1 || p.Stores[0].Role == RoleOwner ||
			tokenRevoked != nil || (tokenExpires != nil && millis(*tokenExpires) <= now) ||
			tokenAdmin == nil || *tokenAdmin != p.ID || tokenStore == nil || *tokenStore != p.Stores[0].StoreID {
			return nil, nil
		}
		p.TOTPEnabled, p.PasskeyEnabled, p.PasskeyReviewRequired = false, false, false
	case KindHuman:
		if p.APITokenID != nil { // a human must never inherit a token binding
			return nil, nil
		}
		p.TOTPRequired = TOTPRequiredFor(p, s.cfg.AdminRequireTOTP)
		// With passkeys off no passkey can sign in and the review route does not exist, so no review is asked for; the
		// stored flag stays and applies again when they are switched on.
		p.PasskeyReviewRequired = p.PasskeyReviewRequired && !s.cfg.PasskeysOff
	default: // the kind column has a CHECK constraint
		return nil, errors.New("admin_user.kind is not known")
	}
	if p.HandoffClientID == nil || *p.HandoffClientID == "" {
		p.SessionCreatedAt = &created
	}
	return p, nil
}

func notNull(v json.RawMessage) json.RawMessage {
	if string(v) == "null" {
		return nil
	}
	return v
}

// RevokeOtherAdminSessions signs out every session of the admin except keepToken's.
func (s *Service) RevokeOtherAdminSessions(ctx context.Context, adminID, keepToken string) (n int64, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := lockAdmin(ctx, tx, adminID); err != nil {
			return err
		}
		n, err = tx.Exec(ctx, "DELETE FROM session WHERE admin_user_id = $1 AND token_hash <> $2", adminID, hashToken(keepToken))
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// MarkStepUpVerified records that this session re-verified its admin. A nil epoch does not satisfy RequireStepUpEpoch.
func (s *Service) MarkStepUpVerified(ctx context.Context, token string, epoch *int) error {
	return s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "UPDATE session SET step_up_at = $1, step_up_epoch = $2 WHERE token_hash = $3", s.nowMS(), epoch, hashToken(token))
		return err
	})
}

// MarkStepUpVerifiedIfCurrent records the step-up only while the credentials read before verification are still stored
// and the session is still live. False means refused.
func (s *Service) MarkStepUpVerifiedIfCurrent(ctx context.Context, adminID, token string, passwordHash *string, captured CredentialSnapshot) (ok bool, err error) {
	err = s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		admin, err := lockAdmin(ctx, tx, adminID)
		if err != nil || admin == nil || !same(admin.hash, passwordHash) {
			return err
		}
		if current, err := admin.matches(ctx, tx, &captured); err != nil || !current {
			return err
		}
		own, err := s.lockOwnSession(ctx, tx, adminID, token)
		if err != nil || own == nil {
			return err
		}
		_, err = tx.Exec(ctx, "UPDATE session SET step_up_at = $1, step_up_epoch = $2 WHERE id = $3", s.nowMS(), captured.Epoch, own.id)
		ok = err == nil
		return err
	})
	return ok && err == nil, err
}

// AdminAccount is a row of the admin registry, for sign-in.
type AdminAccount struct {
	ID            string
	Email         string
	Kind          Kind
	PasswordHash  *string
	TOTPVersion   *string // as stored; compared under the lock
	TOTPSecret    string  // opened; empty when none is enrolled
	SecurityEpoch int
}

// FindAdminByEmail returns nil for an unknown address. A sealed TOTP secret that cannot be opened is an error, never an
// account without a second factor.
func (s *Service) FindAdminByEmail(ctx context.Context, email string) (*AdminAccount, error) {
	var a AdminAccount
	err := s.db.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, email, kind, password_hash, totp_secret, security_epoch FROM admin_user WHERE email = $1 LIMIT 1",
			NormalizeEmail(email)).Scan(&a.ID, &a.Email, &a.Kind, &a.PasswordHash, &a.TOTPVersion, &a.SecurityEpoch)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if a.TOTPVersion != nil {
		if a.TOTPSecret, err = OpenTOTPSecret(s.cfg.MasterKey, a.ID, *a.TOTPVersion); err != nil {
			return nil, err
		}
	}
	return &a, nil
}
