package adminauth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The second factor: a code from the authenticator, or a recovery code. The table names, the hashes and the lock keys are
// those of the TypeScript engine, so a code spent by one engine is spent for the other.

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

// credentialLock takes the advisory lock that serializes every change of an account's credentials.
func credentialLock(ctx context.Context, tx *tenancy.Tx, adminID string) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "admin-credentials:"+adminID)
	return err
}

// plainRecovery is the normalized form of a recovery code: lower case, letters and 2 to 7 only.
func plainRecovery(code string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '2' && r <= '7' {
			return r
		}
		return -1
	}, jsnum.Lower(code))
}

func recoveryHash(code string) string { return sha256Hex("sellright-recovery:" + plainRecovery(code)) }

const recoveryCodeCount = 10

// newRecoveryCode is 80 random bits as xxxx-xxxx-xxxx-xxxx.
func newRecoveryCode() string {
	const b32 = "abcdefghijklmnopqrstuvwxyz234567"
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	out := make([]byte, 0, 19)
	for i, b := range raw {
		if i > 0 && i%4 == 0 {
			out = append(out, '-')
		}
		out = append(out, b32[b&31])
	}
	return string(out)
}

// replaceRecoveryCodes deletes the account's codes and stores a new set. The caller holds the credential lock.
func replaceRecoveryCodes(ctx context.Context, tx *tenancy.Tx, adminID string) ([]string, error) {
	codes := make([]string, recoveryCodeCount)
	for i := range codes {
		codes[i] = newRecoveryCode()
	}
	if _, err := tx.Exec(ctx, "delete from admin_recovery_code where admin_user_id = $1", adminID); err != nil {
		return nil, err
	}
	for _, c := range codes {
		if _, err := tx.Exec(ctx, "insert into admin_recovery_code (admin_user_id, code_hash) values ($1, $2)", adminID, recoveryHash(c)); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

// consumeRecovery spends a code in the caller's transaction and returns its receipt.
func (s *Service) consumeRecovery(ctx context.Context, tx *tenancy.Tx, adminID, code string) (*auth.RecoveryReceipt, error) {
	if len(plainRecovery(code)) != 16 {
		return nil, nil
	}
	r := &auth.RecoveryReceipt{}
	err := tx.QueryRow(ctx, "update admin_recovery_code set used_at = $3 where admin_user_id = $1 and code_hash = $2 and used_at is null returning id::text, used_at",
		adminID, recoveryHash(code), s.nowMS()).Scan(&r.ID, &r.UsedAt)
	if tenancy.NoRows(err) {
		return nil, nil
	}
	return r, err
}

// matchStep returns the 30 second step of a code (RFC 6238, SHA-1, one step of drift either way), or -1.
func matchStep(secret, code string, now time.Time) int64 {
	if !sixDigits.MatchString(jsnum.Trim(code)) {
		return -1
	}
	code = jsnum.Trim(code)
	var key []byte
	var bits, held uint
	for _, r := range strings.ToUpper(secret) {
		v := strings.IndexRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", r)
		if v < 0 {
			continue
		}
		if bits, held = bits<<5|uint(v), held+5; held >= 8 {
			held -= 8
			key = append(key, byte(bits>>held))
		}
	}
	at := now.Unix() / 30
	for _, step := range []int64{at, at - 1, at + 1} {
		h := hmac.New(sha1.New, key)
		_ = binary.Write(h, binary.BigEndian, step)
		sum := h.Sum(nil)
		n := binary.BigEndian.Uint32(sum[sum[len(sum)-1]&15:]) & 0x7fffffff
		if secrets.Equal(fmt.Sprintf("%06d", n%1_000_000), code) {
			return step
		}
	}
	return -1
}

// spendStep records an accepted time step. A step at or before the last one spent is refused, in every process. The caller
// is in a transaction that holds the account's row.
func spendStep(ctx context.Context, tx *tenancy.Tx, adminID string, step int64) (bool, error) {
	if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "totp-step:"+adminID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, "delete from admin_totp_used_step where admin_user_id = $1 and step < $2", adminID, step-10); err != nil {
		return false, err
	}
	var later int
	err := tx.QueryRow(ctx, "select 1 from admin_totp_used_step where admin_user_id = $1 and step >= $2 limit 1", adminID, step).Scan(&later)
	if err == nil {
		return false, nil
	}
	if !tenancy.NoRows(err) {
		return false, err
	}
	_, err = tx.Exec(ctx, "insert into admin_totp_used_step (admin_user_id, step) values ($1, $2)", adminID, step)
	return err == nil, err
}

// codeInTx accepts a code or a recovery code inside the caller's transaction (verifySecondFactorTx).
func (s *Service) codeInTx(ctx context.Context, tx *tenancy.Tx, adminID, secret, code string) (ok bool, receipt *auth.RecoveryReceipt, err error) {
	c := jsnum.Trim(code)
	if sixDigits.MatchString(c) {
		step := matchStep(secret, c, s.now())
		if step < 0 {
			return false, nil, nil
		}
		ok, err = spendStep(ctx, tx, adminID, step)
		return ok, nil, err
	}
	receipt, err = s.consumeRecovery(ctx, tx, adminID, c)
	return receipt != nil, receipt, err
}

// totpOnce is verifyTotpOnce: the account's row first (a factor change holds it and then waits for the step lock), then
// the step.
func (s *Service) totpOnce(ctx context.Context, adminID, secret, code string) (ok bool, err error) {
	step := matchStep(secret, code, s.now())
	if step < 0 {
		return false, nil
	}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var one int
		if err := tx.QueryRow(ctx, "select 1 from admin_user where id = $1 for share", adminID).Scan(&one); err != nil {
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}
		ok, err = spendStep(ctx, tx, adminID, step)
		return err
	})
	return ok && err == nil, err
}

// secondFactor is verifySecondFactorDetailed: an authenticator code, or a recovery code whose receipt the committing
// transaction checks again. An empty code is refused.
func (s *Service) secondFactor(ctx context.Context, adminID, secret, code string) (ok bool, receipt *auth.RecoveryReceipt, err error) {
	if code == "" {
		return false, nil, nil
	}
	c := jsnum.Trim(code)
	if sixDigits.MatchString(c) {
		ok, err = s.totpOnce(ctx, adminID, secret, c)
		return ok, nil, err
	}
	if len(plainRecovery(c)) != 16 {
		return false, nil, nil
	}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		receipt, err = s.consumeRecovery(ctx, tx, adminID, c)
		return err
	})
	return receipt != nil && err == nil, receipt, err
}

// loginFactor is verifyLoginFactor: with an authenticator, a code or a recovery code; without one (a passkey-only account)
// a recovery code only, never six digits.
func (s *Service) loginFactor(ctx context.Context, adminID, secret, code string) (bool, *auth.RecoveryReceipt, error) {
	if secret != "" {
		return s.secondFactor(ctx, adminID, secret, code)
	}
	if code == "" || sixDigits.MatchString(jsnum.Trim(code)) {
		return false, nil, nil
	}
	return s.secondFactor(ctx, adminID, "", code)
}

// credentials is getAdminCredentialsById.
type credentials struct {
	hash        *string
	totp        string  // opened; "" when none
	totpVersion *string // as stored
	epoch       int
}

func (s *Service) credentials(ctx context.Context, adminID string) (*credentials, error) {
	var c credentials
	err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select password_hash, totp_secret, security_epoch from admin_user where id = $1 limit 1", adminID).Scan(&c.hash, &c.totpVersion, &c.epoch)
	})
	if tenancy.NoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if c.totpVersion != nil {
		if c.totp, err = auth.OpenTOTPSecret(s.Auth.Config().MasterKey, adminID, *c.totpVersion); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// passkeyCount is how many passkeys the account has; each is a second factor of its own.
func (s *Service) passkeyCount(ctx context.Context, adminID string) (n int, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select count(*)::int from admin_passkey_credential where admin_user_id = $1", adminID).Scan(&n)
	})
	return n, err
}

func (s *Service) remainingRecovery(ctx context.Context, adminID string) (n int, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select count(*)::int from admin_recovery_code where admin_user_id = $1 and used_at is null", adminID).Scan(&n)
	})
	return n, err
}

// randomToken is 32 random bytes as base64url, the form of every challenge, reset and setup token.
func randomToken() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return base64URL(raw)
}

func hexOf(b []byte) string { return hex.EncodeToString(b) }
