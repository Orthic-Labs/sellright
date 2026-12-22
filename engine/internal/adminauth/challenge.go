package adminauth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The tokens of the sign-in journey (table admin_auth_challenge): a sign-in challenge between the password and the code, the
// pending authenticator secret of one session, and the mailed reset link. Only sha256 of a token is stored. Each is spent by
// one UPDATE ... WHERE consumed_at IS NULL, so of several uses at once one wins.

const (
	loginChallengeTTL      = 5 * 60
	loginChallengeAttempts = 5
	enrollTTL              = 15 * 60
	enrollAttempts         = 5
	resetTTL               = 30 * 60
)

func base64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// credentialDigest binds a token to the password hash it was issued for; the hash itself is never copied.
func credentialDigest(adminID string, hash *string) string {
	h := ""
	if hash != nil {
		h = *hash
	}
	return sha256Hex("sellright-admin-credential:" + adminID + ":" + h)
}

const live = "token_hash = $1 and kind = $2 and consumed_at is null and expires_at > clock_timestamp()"

func (s *Service) expiry(seconds int) time.Time {
	return s.nowMS().Add(time.Duration(seconds) * time.Second)
}

// issue replaces the account's one live token of a kind.
func (s *Service) issue(ctx context.Context, kind string, adminID string, hash *string, epoch int, seconds int) (string, error) {
	token := randomToken()
	err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "delete from admin_auth_challenge where admin_user_id = $1 and kind = $2", adminID, kind); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into admin_auth_challenge (token_hash, kind, admin_user_id, credential_digest, epoch, expires_at) values ($1, $2, $3, $4, $5, $6)",
			sha256Hex(token), kind, adminID, credentialDigest(adminID, hash), epoch, s.expiry(seconds))
		return err
	})
	return token, err
}

type facts struct {
	id, email, kind string
	hash            *string
	totp            string
	totpVersion     *string
	epoch           int
}

// authFacts is adminAuthFacts: the row with its authenticator secret opened.
func (s *Service) authFacts(ctx context.Context, adminID string) (*facts, error) {
	var f facts
	err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select id::text, email, kind, password_hash, totp_secret, security_epoch from admin_user where id = $1 limit 1", adminID).
			Scan(&f.id, &f.email, &f.kind, &f.hash, &f.totpVersion, &f.epoch)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if f.totpVersion != nil {
		if f.totp, err = auth.OpenTOTPSecret(s.Auth.Config().MasterKey, f.id, *f.totpVersion); err != nil {
			return nil, err
		}
	}
	return &f, nil
}

// peek names the owner of a live token without spending anything; "" when there is none.
func (s *Service) peek(ctx context.Context, kind, token string) (adminID string, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select admin_user_id::text from admin_auth_challenge where "+live+" limit 1", sha256Hex(token), kind).Scan(&adminID)
	})
	if tenancy.NoRows(err) {
		return "", nil
	}
	return adminID, err
}

// attemptLogin counts one code attempt against the token. Why it cannot be used is "expired" or "exhausted".
func (s *Service) attemptLogin(ctx context.Context, token string) (ok bool, reason string, err error) {
	hash := sha256Hex(token)
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var id string
		err := tx.QueryRow(ctx, "update admin_auth_challenge set attempts = attempts + 1 where "+live+" and attempts < $3 returning admin_user_id::text", hash, "login_2fa", loginChallengeAttempts).Scan(&id)
		if err == nil {
			ok = true
			return nil
		}
		if !tenancy.NoRows(err) {
			return err
		}
		var attempts int
		err = tx.QueryRow(ctx, "select attempts from admin_auth_challenge where "+live+" limit 1", hash, "login_2fa").Scan(&attempts)
		reason = "expired"
		if err == nil && attempts >= loginChallengeAttempts {
			reason = "exhausted"
		}
		if tenancy.NoRows(err) {
			err = nil
		}
		return err
	})
	return ok, reason, err
}

var errRollback = errors.New("adminauth: factor refused")

// sessionTTL is adminSessionTtlMs.
func (s *Service) sessionExpiry() time.Time {
	ms := float64(s.nowMS().UnixMilli()) + s.Auth.Config().AdminSessionTTLDays*24*60*60*1000
	return time.UnixMilli(int64(ms)).UTC()
}

// redeemLogin is step 2, atomically: under the account's row lock it claims the challenge (single use), checks that the
// password and security epoch it was issued for are still the account's, spends the code, and makes the session. A wrong
// code rolls all of it back; the attempt counted before stays counted. The result is the session token, or the reason.
func (s *Service) redeemLogin(ctx context.Context, token, adminID, code string) (session, reason string, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var f facts
		err := tx.QueryRow(ctx, "select id::text, kind, password_hash, totp_secret, security_epoch from admin_user where id = $1 limit 1 for update", adminID).
			Scan(&f.id, &f.kind, &f.hash, &f.totpVersion, &f.epoch)
		if tenancy.NoRows(err) || err == nil && f.kind != "human" {
			reason = "expired"
			return nil
		}
		if err != nil {
			return err
		}
		var digest string
		var epoch int
		err = tx.QueryRow(ctx, "update admin_auth_challenge set consumed_at = clock_timestamp() where "+live+" and admin_user_id = $3 returning credential_digest, epoch",
			sha256Hex(token), "login_2fa", f.id).Scan(&digest, &epoch)
		if tenancy.NoRows(err) {
			reason = "expired"
			return nil
		}
		if err != nil {
			return err
		}
		if digest != credentialDigest(f.id, f.hash) || epoch != f.epoch {
			reason = "expired" // the claim stands: the token is dead
			return nil
		}
		secret := ""
		if f.totpVersion != nil {
			if secret, err = auth.OpenTOTPSecret(s.Auth.Config().MasterKey, f.id, *f.totpVersion); err != nil {
				return err
			}
		}
		c := jsnum.Trim(code)
		ok := false
		switch {
		case secret != "" && sixDigits.MatchString(c):
			ok, _, err = s.codeInTx(ctx, tx, f.id, secret, c)
		case sixDigits.MatchString(c):
			ok = false // no authenticator app: six digits are never a factor
		default:
			var r *auth.RecoveryReceipt
			r, err = s.consumeRecovery(ctx, tx, f.id, c)
			ok = r != nil
		}
		if err != nil {
			return err
		}
		if !ok {
			reason = "invalid_code"
			return errRollback // un-claims the token
		}
		raw := make([]byte, 32)
		_, _ = rand.Read(raw)
		session = hexOf(raw)
		_, err = tx.Exec(ctx, "INSERT INTO session (admin_user_id, token_hash, expires_at, last_seen_at) VALUES ($1, $2, $3, $4)", f.id, sha256Hex(session), s.sessionExpiry(), s.nowMS())
		return err
	})
	if errors.Is(err, errRollback) {
		return "", reason, nil
	}
	if err != nil {
		return "", "", err
	}
	if session == "" && reason == "" {
		reason = "expired"
	}
	return session, reason, nil
}

// setPending stores (replaces) the pending authenticator secret of this session, sealed like admin_user.totp_secret.
func (s *Service) setPending(ctx context.Context, adminID, sessionToken string, epoch int, secret string) (setupID string, err error) {
	sealed, err := auth.SealTOTPSecret(s.Auth.Config().MasterKey, adminID, secret)
	if err != nil {
		return "", err
	}
	setupID = randomToken()
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "delete from admin_auth_challenge where admin_user_id = $1 and kind = 'totp_enroll' and (session_hash = $2 or expires_at < clock_timestamp() or consumed_at is not null)",
			adminID, sha256Hex(sessionToken)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "insert into admin_auth_challenge (token_hash, kind, admin_user_id, session_hash, secret, epoch, expires_at) values ($1, 'totp_enroll', $2, $3, $4, $5, $6)",
			sha256Hex(setupID), adminID, sha256Hex(sessionToken), sealed, epoch, s.expiry(enrollTTL))
		return err
	})
	return setupID, err
}

type pending struct {
	hash, secret string
	epoch        int
}

// attemptPending counts one confirmation against this session's pending secret and returns it opened; nil when there is none,
// it expired, or its attempts are spent.
func (s *Service) attemptPending(ctx context.Context, adminID, sessionToken, setupID string) (p *pending, err error) {
	var stored *string
	var row pending
	query := "update admin_auth_challenge set attempts = attempts + 1 where admin_user_id = $1 and kind = 'totp_enroll' and session_hash = $2 and consumed_at is null and expires_at > clock_timestamp() and attempts < $3"
	args := []any{adminID, sha256Hex(sessionToken), enrollAttempts}
	if setupID != "" {
		query += " and token_hash = $4"
		args = append(args, sha256Hex(setupID))
	}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, query+" returning token_hash, secret, epoch", args...).Scan(&row.hash, &stored, &row.epoch)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if stored == nil {
		return nil, nil
	}
	if row.secret, err = auth.OpenTOTPSecret(s.Auth.Config().MasterKey, adminID, *stored); err != nil {
		return nil, err
	}
	if row.secret == "" {
		return nil, nil
	}
	return &row, nil
}

func (s *Service) consumePending(ctx context.Context, tokenHash string) (ok bool, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "update admin_auth_challenge set consumed_at = clock_timestamp() where token_hash = $1 and kind = 'totp_enroll' and consumed_at is null", tokenHash)
		ok = n == 1
		return err
	})
	return ok && err == nil, err
}

type resetPeek struct {
	adminID, digest string
	epoch           int
}

func (s *Service) peekReset(ctx context.Context, token string) (p *resetPeek, err error) {
	var r resetPeek
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select admin_user_id::text, credential_digest, epoch from admin_auth_challenge where "+live+" limit 1", sha256Hex(token), "password_reset").Scan(&r.adminID, &r.digest, &r.epoch)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return &r, err
}

// redeemReset consumes a reset token and sets the new password in one transaction: lock the owner, consume the token, require
// the password and epoch it was issued for to be unchanged, set the hash, raise the epoch, sign out every session. The second
// factor is untouched. Passkeys survive but go under review. nil: the token or what it was bound to is no longer current.
func (s *Service) redeemReset(ctx context.Context, token, newHash string) (adminID string, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var peeked string
		err := tx.QueryRow(ctx, "select admin_user_id::text from admin_auth_challenge where "+live+" limit 1", sha256Hex(token), "password_reset").Scan(&peeked)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		var f facts
		err = tx.QueryRow(ctx, "select id::text, email, kind, password_hash, security_epoch from admin_user where id = $1 limit 1 for update", peeked).Scan(&f.id, &f.email, &f.kind, &f.hash, &f.epoch)
		if tenancy.NoRows(err) || err == nil && f.kind != "human" {
			return nil
		}
		if err != nil {
			return err
		}
		var digest string
		var epoch int
		err = tx.QueryRow(ctx, "update admin_auth_challenge set consumed_at = clock_timestamp() where "+live+" returning credential_digest, epoch", sha256Hex(token), "password_reset").Scan(&digest, &epoch)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if digest != credentialDigest(f.id, f.hash) || epoch != f.epoch {
			return nil
		}
		var keys int
		if err := tx.QueryRow(ctx, "select count(*)::int from admin_passkey_credential where admin_user_id = $1", f.id).Scan(&keys); err != nil {
			return err
		}
		next := f.epoch + 1
		if _, err := tx.Exec(ctx, "update admin_user set password_hash = $2, security_epoch = $3, passkey_review_required = $4 where id = $1", f.id, newHash, next, keys > 0); err != nil {
			return err
		}
		if keys > 0 {
			if _, err := tx.Exec(ctx, "update admin_passkey_credential set epoch = $3 where admin_user_id = $1 and epoch = $2", f.id, f.epoch, next); err != nil {
				return err
			}
		}
		for _, q := range []string{
			"delete from session where admin_user_id = $1",
			"delete from admin_auth_challenge where admin_user_id = $1 and consumed_at is null",
			"delete from admin_passkey_challenge where admin_user_id = $1 and consumed_at is null",
		} {
			if _, err := tx.Exec(ctx, q, f.id); err != nil {
				return err
			}
		}
		adminID = f.id
		return nil
	})
	return adminID, err
}
