package adminsystem

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	badStepUp      = "invalid password or 2FA code"
	credentialsNow = "your credentials or session changed meanwhile — sign in again"
)

// credentials are what the account holds now: the hash, the authenticator secret opened and as stored, the security epoch.
type credentials struct {
	hash        *string
	secret      string
	version     *string
	epoch       int
	opened      bool
	passkeys    int64
	adminExists bool
}

func (s *Service) credentialsOf(ctx context.Context, adminID string) (cr credentials, err error) {
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		if err := tx.QueryRow(ctx, "select password_hash, totp_secret, security_epoch from admin_user where id = $1", adminID).Scan(&cr.hash, &cr.version, &cr.epoch); err != nil {
			if tenancy.NoRows(err) {
				return nil
			}
			return err
		}
		cr.adminExists = true
		return tx.QueryRow(ctx, "select count(*) from admin_passkey_credential where admin_user_id = $1", adminID).Scan(&cr.passkeys)
	})
	if err == nil && cr.version != nil {
		cr.secret, err = auth.OpenTOTPSecret(s.Auth.Config().MasterKey, adminID, *cr.version)
	}
	return cr, err
}

// signedIn runs a route that needs the admin but no store: the input first, then the credentials.
func (s *Service) signedIn(body reqin.Type, handle func(w http.ResponseWriter, r *http.Request, b *reqin.Object, admin *auth.AdminPrincipal, token string) error) adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		var b *reqin.Object
		var err error
		if body != nil {
			if b, err = reqin.Body(r, body); err != nil {
				return err
			}
		}
		admin, token, err := s.Auth.RequireAdmin(r)
		if err != nil {
			return err
		}
		if r.Method != http.MethodGet {
			ctx, cancel := settled(r.Context())
			defer cancel()
			r = r.WithContext(ctx)
		}
		return handle(w, r, b, admin, token)
	})
}

// installationAudit is the best-effort row about an installation-wide fact. audit_log is per store, so it goes to the first
// store the admin has; one with none records nothing.
func (s *Service) installationAudit(ctx context.Context, admin *auth.AdminPrincipal, action string) error {
	if len(admin.Stores) == 0 {
		return nil
	}
	return s.DB.WithStore(ctx, admin.Stores[0].StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: admin.Email, Entity: "installation", Action: action})
	})
}

// StepUp is POST /v1/admin/step-up: the password again, and the second factor when there is one. It spends the sign-in budgets, so
// it is no way around them.
func (s *Service) StepUp() adminreq.Handler {
	body := reqin.Shape(field("password", adminreq.Text(1, 1024)), field("totp", reqin.Optional(adminreq.Text(0, 64))))
	return s.signedIn(body, func(w http.ResponseWriter, r *http.Request, b *reqin.Object, admin *auth.AdminPrincipal, token string) error {
		if err := auth.RequireHuman(admin); err != nil {
			return err
		}
		ctx, ip := r.Context(), s.ClientIP(r)
		retry, err := s.Limiter.ReserveAdminAuthAttempt(ctx, ip, admin.Email)
		if err != nil {
			return err
		}
		if retry > 0 {
			return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many attempts — try again in " + strconv.Itoa(retry) + "s", RetryAfter: time.Duration(retry) * time.Second}
		}
		cr, err := s.credentialsOf(ctx, admin.ID)
		if err != nil {
			return err
		}
		var stored *string
		if cr.adminExists {
			stored = cr.hash
		}
		right, err := s.verify(ctx, b.Text("password"), stored)
		if err != nil {
			return err
		}
		if !right {
			return refuse(http.StatusUnauthorized, badStepUp)
		}
		var receipt *auth.RecoveryReceipt
		if cr.secret != "" || cr.passkeys > 0 {
			ok, rc, err := s.loginFactor(ctx, admin.ID, cr.secret, b.Text("totp"))
			if err != nil {
				return err
			}
			if !ok {
				return refuse(http.StatusUnauthorized, badStepUp)
			}
			receipt = rc
		}
		if err := s.Limiter.ClearAdminAuthFailures(ctx, ip, admin.Email); err != nil {
			return err
		}
		current, err := s.Auth.MarkStepUpVerifiedIfCurrent(ctx, admin.ID, token, cr.hash, auth.CredentialSnapshot{Epoch: cr.epoch, TOTPVersion: cr.version, Receipt: receipt})
		if err != nil {
			return err
		}
		if !current {
			return coded(http.StatusConflict, "CREDENTIAL_CHANGED", "", credentialsNow)
		}
		if err := s.installationAudit(ctx, admin, "step_up_verify"); err != nil {
			return err
		}
		return writeOK(w)
	})
}
