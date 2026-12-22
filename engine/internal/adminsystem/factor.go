package adminsystem

import (
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The second factor of a signed-in admin: a code from the authenticator, or one of the recovery codes. The tables, the hashing
// and the lock key are those of sign-in, so a code spent here is spent there too.

var sixDigits = regexp.MustCompile(`^[0-9]{6}$`)

func hashed(v string) string { h := sha256.Sum256([]byte(v)); return hex.EncodeToString(h[:]) }

// loginFactor is verifyLoginFactor: with an authenticator, a code from it or a recovery code; without one (a passkey-only
// account) only a recovery code, since a six-digit code means nothing there.
func (s *Service) loginFactor(ctx context.Context, adminID, secret, code string) (ok bool, receipt *auth.RecoveryReceipt, err error) {
	code = jsnum.Trim(code)
	if code == "" {
		return false, nil, nil
	}
	if sixDigits.MatchString(code) {
		if secret == "" {
			return false, nil, nil
		}
		ok, err = s.oneTimeCode(ctx, adminID, secret, code)
		return ok, nil, err
	}
	plain := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '2' && r <= '7' {
			return r
		}
		return -1
	}, jsnum.Lower(code))
	if len(plain) != 16 {
		return false, nil, nil
	}
	receipt = &auth.RecoveryReceipt{}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "update admin_recovery_code set used_at = $3 where admin_user_id = $1 and code_hash = $2 and used_at is null returning id::text, used_at", adminID,
			hashed("sellright-recovery:"+plain), s.nowMS()).Scan(&receipt.ID, &receipt.UsedAt)
	})
	if tenancy.NoRows(err) {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, receipt, nil
}

// oneTimeCode accepts a code once: a step at or before the last accepted one is refused, in every process.
func (s *Service) oneTimeCode(ctx context.Context, adminID, secret, code string) (ok bool, err error) {
	step := matchStep(secret, code, s.now())
	if step < 0 {
		return false, nil
	}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		// The account's row before the lock on its steps: a change of the factor takes them in this order.
		known, err := adminreq.Exists(ctx, tx, "select 1 from admin_user where id = $1 for share", adminID)
		if err != nil || !known {
			return err
		}
		if _, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "totp-step:"+adminID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "delete from admin_totp_used_step where admin_user_id = $1 and step < $2", adminID, step-10); err != nil {
			return err
		}
		later, err := adminreq.Exists(ctx, tx, "select 1 from admin_totp_used_step where admin_user_id = $1 and step >= $2 limit 1", adminID, step)
		if err != nil || later {
			return err
		}
		if _, err := tx.Exec(ctx, "insert into admin_totp_used_step (admin_user_id, step) values ($1, $2)", adminID, step); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return ok && err == nil, err
}

// matchStep returns the 30 second step a code matches (RFC 6238, SHA-1, one step of drift), or -1.
func matchStep(secret, code string, now time.Time) int64 {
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
