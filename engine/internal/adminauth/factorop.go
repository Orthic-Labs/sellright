package adminauth

import (
	"context"
	"errors"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

func itoa(i int) string { return strconv.Itoa(i) }

// jsUnits splits a string into its characters, as the keys of {...string}. A character outside the basic plane is one key here
// and two in JavaScript.
func jsUnits(s string) (out []string) {
	for _, r := range s {
		out = append(out, string(r))
	}
	return out
}

var (
	errTOTPRequired  = errors.New("adminauth: TOTP_REQUIRED")
	errInvalidFactor = errors.New("adminauth: INVALID_FACTOR")
)

// factorChange is a verified change of the second factor. The password, the factor and the epoch it was proved against, the
// recovery receipt of a code spent on the way, and the calling session must all still be current when it commits.
type factorChange struct {
	adminID, token string
	creds          *credentials
	receipt        *auth.RecoveryReceipt
	action         string // enable, disable, recovery
	secret, code   string
}

// mutateFactor is mutateAdminSecondFactor. Factor, recovery codes and session revocation share one transaction, serialized per
// account; a slow proof made before it cannot bring back a superseded credential. nil with no error: something changed meanwhile.
func (s *Service) mutateFactor(ctx context.Context, in factorChange) (codes *[]string, err error) {
	var out []string
	committed := false
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := credentialLock(ctx, tx, in.adminID); err != nil {
			return err
		}
		var hash, secret *string
		var kind string
		var installAdmin bool
		var epoch int
		err := tx.QueryRow(ctx, "select password_hash, totp_secret, kind, is_installation_admin, security_epoch from admin_user where id = $1 limit 1 for update", in.adminID).
			Scan(&hash, &secret, &kind, &installAdmin, &epoch)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !same(hash, in.creds.hash) || !same(secret, in.creds.totpVersion) || epoch != in.creds.epoch {
			return nil
		}
		if in.receipt != nil {
			var current *bool
			err := tx.QueryRow(ctx, "select used_at = $2 from admin_recovery_code where id = $1 limit 1", in.receipt.ID, in.receipt.UsedAt).Scan(&current)
			if tenancy.NoRows(err) || err == nil && (current == nil || !*current) {
				return nil
			}
			if err != nil {
				return err
			}
		}
		var sessionID string
		idle := s.Auth.Config().AdminSessionIdleHours
		err = tx.QueryRow(ctx, `select id::text from session where token_hash = $1 and admin_user_id = $2 and expires_at > clock_timestamp()
			and ($3::float8 <= 0 or coalesce(last_seen_at, created_at) > clock_timestamp() - make_interval(secs => $3::float8 * 3600)) limit 1 for update`,
			sha256Hex(in.token), in.adminID, idle).Scan(&sessionID)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		var passkeys int
		if err := tx.QueryRow(ctx, "select count(*)::int from admin_passkey_credential where admin_user_id = $1", in.adminID).Scan(&passkeys); err != nil {
			return err
		}
		carry := func(bumped int) error {
			_, err := tx.Exec(ctx, "update admin_passkey_credential set epoch = $3 where admin_user_id = $1 and epoch = $2", in.adminID, epoch, bumped)
			return err
		}
		switch in.action {
		case "disable":
			required, err := s.requiredFor(ctx, tx, in.adminID, kind, installAdmin)
			if err != nil {
				return err
			}
			if required && passkeys == 0 {
				return errTOTPRequired
			}
			// The proof is spent only after policy allows the change, in this transaction: a refusal consumes no code.
			if in.creds.totp == "" {
				return errInvalidFactor
			}
			if ok, _, err := s.codeInTx(ctx, tx, in.adminID, in.creds.totp, in.code); err != nil {
				return err
			} else if !ok {
				return errInvalidFactor
			}
			var bumped int
			if err := tx.QueryRow(ctx, "update admin_user set totp_secret = null where id = $1 returning security_epoch", in.adminID).Scan(&bumped); err != nil {
				return err
			}
			if passkeys > 0 {
				if err := carry(bumped); err != nil {
					return err
				}
				out, committed = []string{}, true
				return nil
			}
			if _, err := tx.Exec(ctx, "delete from admin_recovery_code where admin_user_id = $1", in.adminID); err != nil {
				return err
			}
			out, committed = []string{}, true
			return nil
		case "enable":
			if in.creds.totp != "" || in.secret == "" {
				return nil
			}
			sealed, err := auth.SealTOTPSecret(s.Auth.Config().MasterKey, in.adminID, in.secret)
			if err != nil {
				return err
			}
			var bumped int
			if err := tx.QueryRow(ctx, "update admin_user set totp_secret = $2 where id = $1 returning security_epoch", in.adminID, sealed).Scan(&bumped); err != nil {
				return err
			}
			if err := carry(bumped); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "delete from session where admin_user_id = $1 and id <> $2", in.adminID, sessionID); err != nil {
				return err
			}
		default:
			if in.creds.totp == "" && passkeys == 0 {
				return nil // recovery codes back up a factor; with none there is nothing to back up
			}
		}
		list, err := replaceRecoveryCodes(ctx, tx, in.adminID)
		if err != nil {
			return err
		}
		out, committed = list, true
		return nil
	})
	if err != nil || !committed {
		return nil, err
	}
	return &out, nil
}

// requiredFor is whether policy demands a second factor of the account. The memberships and the stores are read with a share
// lock in a fixed order, so a membership cannot appear while this decides.
func (s *Service) requiredFor(ctx context.Context, tx *tenancy.Tx, adminID, kind string, installAdmin bool) (bool, error) {
	rows, err := tx.Query(ctx, `select m.role::text, coalesce(jsonb_typeof(st.config -> 'security' -> 'requireTotp') = 'boolean' and (st.config -> 'security' ->> 'requireTotp') = 'true', false)
		from (select store_id, role from admin_user_store where admin_user_id = $1 order by store_id for share) m
		join (select id, config from store where id in (select store_id from admin_user_store where admin_user_id = $1) order by id for share) st on st.id = m.store_id`, adminID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	p := &auth.AdminPrincipal{Kind: auth.KindHuman, IsInstallationAdmin: installAdmin}
	if kind == "agent" {
		p.Kind = auth.KindAgent
	}
	for rows.Next() {
		var st auth.StoreAccess
		if err := rows.Scan(&st.Role, &st.RequireTOTP); err != nil {
			return false, err
		}
		p.Stores = append(p.Stores, st)
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return auth.TOTPRequiredFor(p, s.Auth.Config().AdminRequireTOTP), nil
}

func same(a, b *string) bool { return (a == nil) == (b == nil) && (a == nil || *a == *b) }
