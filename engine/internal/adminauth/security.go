package adminauth

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The account routes: second factor, recovery codes, password, and the store's requirement of 2FA. Each re-proves the current
// password in its own request, so a stolen session cookie alone can neither swap in an attacker's authenticator nor lock the
// owner out. The proof goes through the same budgets as sign-in.

// settledLimit bounds the work of a change once the browser can no longer cancel it.
const settledLimit = time.Minute

// settled is r's context for work that must finish although the browser goes away: the TypeScript engine cancels nothing on a
// disconnect, and a change left half done (a row committed without its audit row or its revocation) is worse than a late answer.
func settled(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settledLimit)
}

// call is a request of a signed-in admin whose route needs no store.
type call struct {
	W     http.ResponseWriter
	R     *http.Request
	Admin *auth.AdminPrincipal
	Token string
	Body  *reqin.Object
	ID    string
}

// signed checks the input, then the credential, as the TypeScript engine does.
func (s *Service) signed(body reqin.Type, param string, fn func(c *call) error) adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		c := &call{W: w, R: r}
		var err error
		if param != "" {
			if c.ID, err = reqin.Param(r, param, reqin.String(reqin.UUID())); err != nil {
				return err
			}
		}
		if body != nil {
			if c.Body, err = reqin.Body(r, body); err != nil {
				return err
			}
		}
		if c.Admin, c.Token, err = s.Auth.RequireAdmin(r); err != nil {
			return err
		}
		if r.Method != http.MethodGet {
			ctx, cancel := settled(r.Context())
			defer cancel()
			c.R = r.WithContext(ctx)
		}
		return fn(c)
	})
}

// audit is a best-effort security row in the admin's current (or first) store; an admin with no store has none.
func (s *Service) audit(c *call, action string, data any) error {
	slug := c.R.Header.Get("X-Store-Slug")
	var store string
	for _, st := range c.Admin.Stores {
		if st.Slug == slug {
			store = st.StoreID
			break
		}
	}
	if store == "" {
		if len(c.Admin.Stores) == 0 {
			return nil
		}
		store = c.Admin.Stores[0].StoreID
	}
	return s.DB.WithStore(c.R.Context(), store, func(ctx context.Context, tx *tenancy.Tx) error {
		return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: c.Admin.Email, Entity: "admin_security", EntityID: c.Admin.ID, Action: action, Data: data})
	})
}

// gate reserves one attempt (429 when the budget is spent). ok clears the password budgets and is only called after the
// current password was verified.
type gate struct {
	s         *Service
	ctx       context.Context
	ip, email string
}

func (s *Service) gate(c *call) (*gate, error) {
	g := &gate{s: s, ctx: c.R.Context(), ip: s.ClientIP(c.R), email: c.Admin.Email}
	retry, err := s.Limiter.ReserveAdminAuthAttempt(g.ctx, g.ip, g.email)
	if err != nil {
		return nil, err
	}
	if retry > 0 {
		return nil, tooManyPlain(retry)
	}
	return g, nil
}

func (g *gate) ok() error { return g.s.Limiter.ClearAdminAuthFailures(g.ctx, g.ip, g.email) }

// verifyPassword checks against a stored hash; no hash still costs one verification.
func (s *Service) verifyPassword(ctx context.Context, password string, hash *string) (bool, error) {
	return s.verify(ctx, password, hash)
}

const enrollFresh = 15 * time.Minute

// freshForEnrollment: within this window enrolment needs only the code. A step-up under the current epoch counts, and so does
// the sign-in itself for an account without any second factor yet (that sign-in proved the password).
func (s *Service) freshForEnrollment(a *auth.AdminPrincipal) bool {
	if a.Kind != auth.KindHuman {
		return false
	}
	now := s.now().UnixMilli()
	if a.StepUpAt != nil && now-a.StepUpAt.UnixMilli() <= enrollFresh.Milliseconds() && a.StepUpEpoch != nil && *a.StepUpEpoch == a.SecurityEpoch {
		return true
	}
	return !a.TOTPEnabled && !a.PasskeyEnabled && a.SessionCreatedAt != nil && now-a.SessionCreatedAt.UnixMilli() <= enrollFresh.Milliseconds()
}

func newTOTPSecret() string {
	raw := make([]byte, 20)
	_, _ = rand.Read(raw)
	const b32 = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	out := make([]byte, 0, 32)
	var bits, held uint
	for _, b := range raw {
		bits, held = bits<<8|uint(b), held+8
		for held >= 5 {
			held -= 5
			out = append(out, b32[bits>>held&31])
		}
	}
	return string(out)
}

// encodeURIComponent: every byte but A-Z a-z 0-9 - _ . ! ~ * ' ( ) is escaped.
func encodeURIComponent(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-_.!~*'()", c) >= 0 {
			b.WriteByte(c)
		} else {
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

func otpauthURI(secret, account, issuer string) string {
	return "otpauth://totp/" + encodeURIComponent(issuer) + ":" + encodeURIComponent(account) + "?secret=" + secret + "&issuer=" + encodeURIComponent(issuer) + "&algorithm=SHA1&digits=6&period=30"
}

// issuer is the administered store's display name for the authenticator app: the store of X-Store-Slug the admin belongs to,
// else their first.
func (s *Service) issuer(c *call) string {
	slug := c.R.Header.Get("X-Store-Slug")
	var st *auth.StoreAccess
	for i := range c.Admin.Stores {
		if c.Admin.Stores[i].Slug == slug {
			st = &c.Admin.Stores[i]
			break
		}
	}
	if st == nil && len(c.Admin.Stores) > 0 {
		st = &c.Admin.Stores[0]
	}
	if st == nil {
		return "SellRight"
	}
	row, err := s.DB.StoreBySlug(c.R.Context(), st.Slug)
	if err != nil || row == nil {
		if n := jsnum.Trim(st.Name); n != "" {
			return n
		}
		return "SellRight"
	}
	name := row.Name
	if name == "" {
		name = "Storefront Demo"
	}
	if cfg, err := reqin.Decode(row.Config); err == nil {
		if v, ok := adminreq.At(cfg, "identity", "storeName").(string); ok && jsnum.Trim(v) != "" {
			name = jsnum.Trim(v)
		}
	}
	if n := jsnum.Trim(name); n != "" {
		return n
	}
	return st.Name
}

// TwoFactorStatus is GET /v1/admin/2fa.
func (s *Service) TwoFactorStatus() adminreq.Handler {
	return s.signed(nil, "", func(c *call) error {
		ctx := c.R.Context()
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		enabled := creds != nil && creds.totp != ""
		passkeys, err := s.passkeyCount(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		remaining := 0
		if enabled || passkeys > 0 {
			if remaining, err = s.remainingRecovery(ctx, c.Admin.ID); err != nil {
				return err
			}
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("enabled", enabled), kv("required", c.Admin.TOTPRequired), kv("recoveryCodesRemaining", remaining), kv("passkeys", passkeys)})
	})
}

// TwoFactorSetup is POST /v1/admin/2fa/setup: a new pending secret for this session on every call.
func (s *Service) TwoFactorSetup() adminreq.Handler {
	return s.signed(nil, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		ctx := c.R.Context()
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		if creds == nil {
			return httpx.NewError(http.StatusUnauthorized, "NOT_AUTHENTICATED", "not authenticated")
		}
		if creds.totp != "" {
			return httpx.NewError(http.StatusConflict, "", "2FA already enabled — disable it first")
		}
		secret := newTOTPSecret()
		setupID, err := s.setPending(ctx, c.Admin.ID, c.Token, creds.epoch, secret)
		if err != nil {
			return err
		}
		issuer := s.issuer(c)
		uri := otpauthURI(secret, c.Admin.Email, issuer)
		svg, err := qrSVG(uri)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("setupId", setupID), kv("secret", secret), kv("otpauthUri", uri), kv("qrSvg", svg), kv("issuer", issuer),
			kv("account", c.Admin.Email), kv("passwordRequired", !s.freshForEnrollment(c.Admin))})
	})
}

func credentialsChanged() error {
	return httpx.NewError(http.StatusConflict, "CREDENTIAL_CHANGED", "your credentials or session changed meanwhile — sign in again")
}

func setupExpired() error {
	return httpx.NewError(http.StatusConflict, "SETUP_EXPIRED", "this setup expired — start again to get a new code")
}

// TwoFactorEnable is POST /v1/admin/2fa/enable.
func (s *Service) TwoFactorEnable() adminreq.Handler {
	body := reqin.Shape(field("code", reqin.String(reqin.Max(16))), field("password", reqin.Optional(reqin.String(reqin.Min(1), reqin.Max(1024)))),
		field("setupId", reqin.Optional(reqin.String(reqin.Min(16), reqin.Max(128)))), field("secret", reqin.Optional(reqin.String(reqin.Min(16), reqin.Max(64)))))
	return s.signed(body, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		ctx := c.R.Context()
		// An existing factor is never overwritten: /disable needs the current code, so replacing 2FA proves the old device.
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		if creds != nil && creds.totp != "" {
			return httpx.NewError(http.StatusConflict, "", "2FA already enabled — disable it first")
		}
		clientSecret, password := c.Body.Text("secret"), c.Body.Text("password")
		// A hijacked old cookie alone cannot enrol an attacker's device: outside the fresh window, and for a secret the client
		// holds itself, the current password is proved again in this request.
		needPassword := c.Body.Has("secret") || !s.freshForEnrollment(c.Admin)
		if needPassword && password == "" {
			return httpx.NewError(http.StatusUnauthorized, "PASSWORD_REQUIRED", "enter your current password to confirm")
		}
		g, err := s.gate(c)
		if err != nil {
			return err
		}
		if needPassword {
			var hash *string
			if creds != nil {
				hash = creds.hash
			}
			ok, err := s.verifyPassword(ctx, password, hash)
			if err != nil {
				return err
			}
			if !ok {
				return httpx.NewError(http.StatusUnauthorized, "", "invalid password")
			}
		}
		secret, pendingHash := clientSecret, ""
		if !c.Body.Has("secret") {
			p, err := s.attemptPending(ctx, c.Admin.ID, c.Token, c.Body.Text("setupId"))
			if err != nil {
				return err
			}
			if p == nil || creds == nil || p.epoch != creds.epoch {
				return setupExpired()
			}
			secret, pendingHash = p.secret, p.hash
		}
		ok, err := s.totpOnce(ctx, c.Admin.ID, secret, c.Body.Text("code"))
		if err != nil {
			return err
		}
		if !ok {
			return httpx.NewError(http.StatusConflict, "", "code did not match — check your authenticator app")
		}
		if needPassword {
			if err := g.ok(); err != nil { // only a verified password resets the password-guessing budgets
				return err
			}
		}
		if pendingHash != "" {
			if spent, err := s.consumePending(ctx, pendingHash); err != nil {
				return err
			} else if !spent {
				return setupExpired()
			}
		}
		codes, err := s.mutateFactor(ctx, factorChange{adminID: c.Admin.ID, token: c.Token, creds: creds, action: "enable", secret: secret})
		if err != nil {
			return err
		}
		if codes == nil {
			return credentialsChanged()
		}
		if err := s.audit(c, "2fa_enable", nil); err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("enabled", true), kv("recoveryCodes", *codes)})
	})
}

// TwoFactorDisable is POST /v1/admin/2fa/disable.
func (s *Service) TwoFactorDisable() adminreq.Handler {
	body := reqin.Shape(field("code", reqin.String(reqin.Max(64))), field("password", reqin.String(reqin.Min(1), reqin.Max(1024))))
	return s.signed(body, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		ctx := c.R.Context()
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		if creds == nil || creds.totp == "" {
			return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("enabled", false)})
		}
		g, err := s.gate(c)
		if err != nil {
			return err
		}
		ok, err := s.verifyPassword(ctx, c.Body.Text("password"), creds.hash)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.NewError(http.StatusUnauthorized, "", "invalid password")
		}
		codes, err := s.mutateFactor(ctx, factorChange{adminID: c.Admin.ID, token: c.Token, creds: creds, action: "disable", code: c.Body.Text("code")})
		if err == errTOTPRequired {
			return httpx.NewError(http.StatusForbidden, "TOTP_REQUIRED", "2FA is required by security policy — add a passkey before removing your authenticator app")
		}
		if err == errInvalidFactor {
			return httpx.NewError(http.StatusConflict, "", "invalid code")
		}
		if err != nil {
			return err
		}
		if codes == nil {
			return credentialsChanged()
		}
		if err := g.ok(); err != nil {
			return err
		}
		if err := s.audit(c, "2fa_disable", nil); err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("enabled", false)})
	})
}

// RecoveryCodes is POST /v1/admin/2fa/recovery-codes: the new set is shown once.
func (s *Service) RecoveryCodes() adminreq.Handler {
	body := reqin.Shape(field("code", reqin.Optional(reqin.String(reqin.Max(64)))), field("password", reqin.String(reqin.Min(1), reqin.Max(1024))))
	return s.signed(body, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		ctx, code := c.R.Context(), c.Body.Text("code")
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		passkeys := 0
		if creds != nil && creds.totp == "" {
			if passkeys, err = s.passkeyCount(ctx, c.Admin.ID); err != nil {
				return err
			}
		}
		if creds == nil || creds.totp == "" && passkeys == 0 {
			return httpx.NewError(http.StatusConflict, "", "2FA is not enabled")
		}
		// A passkey-only account proves its factor with a current recovery code or a fresh passkey step-up under the current
		// epoch; the password is proved either way.
		if creds.totp == "" && code == "" {
			if err := s.Auth.RequireStepUpEpoch(c.Admin); err != nil {
				return err
			}
		}
		g, err := s.gate(c)
		if err != nil {
			return err
		}
		ok, err := s.verifyPassword(ctx, c.Body.Text("password"), creds.hash)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.NewError(http.StatusUnauthorized, "", "invalid password")
		}
		var receipt *auth.RecoveryReceipt
		if code != "" || creds.totp != "" {
			var good bool
			if creds.totp != "" {
				good, receipt, err = s.secondFactor(ctx, c.Admin.ID, creds.totp, code)
			} else {
				good, receipt, err = s.loginFactor(ctx, c.Admin.ID, "", code)
			}
			if err != nil {
				return err
			}
			if !good {
				return httpx.NewError(http.StatusConflict, "", "invalid code")
			}
		}
		if err := g.ok(); err != nil {
			return err
		}
		codes, err := s.mutateFactor(ctx, factorChange{adminID: c.Admin.ID, token: c.Token, creds: creds, receipt: receipt, action: "recovery"})
		if err != nil {
			return err
		}
		if codes == nil {
			return credentialsChanged()
		}
		if err := s.audit(c, "2fa_recovery_codes_regenerate", nil); err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("recoveryCodes", *codes)})
	})
}

// ChangePassword is POST /v1/admin/password: a recent step-up and the current password, and every other session ends.
func (s *Service) ChangePassword() adminreq.Handler {
	body := reqin.Shape(field("currentPassword", reqin.String(reqin.Min(1))), field("newPassword", reqin.String(reqin.Min(10), reqin.Max(256))))
	return s.signed(body, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		if err := s.Auth.RequireStepUpEpoch(c.Admin); err != nil { // earned under the current epoch; the locked session row is checked again below
			return err
		}
		ctx, current, next := c.R.Context(), c.Body.Text("currentPassword"), c.Body.Text("newPassword")
		if next == current {
			return coded(http.StatusBadRequest, "PASSWORD_UNCHANGED", "newPassword", "the new password must differ from the current one")
		}
		creds, err := s.credentials(ctx, c.Admin.ID)
		if err != nil {
			return err
		}
		g, err := s.gate(c)
		if err != nil {
			return err
		}
		var hash *string
		if creds != nil {
			hash = creds.hash
		}
		ok, err := s.verifyPassword(ctx, current, hash)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.NewError(http.StatusUnauthorized, "", "invalid password")
		}
		if err := g.ok(); err != nil {
			return err
		}
		revoked, changed, err := s.Auth.ChangeAdminPassword(ctx, c.Admin.ID, *creds.hash, auth.HashPassword(next), c.Token, &auth.AdmittedStepUp{
			CredentialSnapshot: auth.CredentialSnapshot{Epoch: creds.epoch, TOTPVersion: creds.totpVersion}, StepUpAt: c.Admin.StepUpAt, StepUpEpoch: c.Admin.StepUpEpoch})
		if err != nil {
			return err
		}
		if !changed {
			return httpx.NewError(http.StatusConflict, "CREDENTIAL_CHANGED", "your password or session changed meanwhile — sign in again")
		}
		if err := s.audit(c, "password_change", obj{kv("revokedSessions", revoked)}); err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("ok", true), kv("revokedSessions", revoked)})
	})
}

// SecuritySettings is GET /v1/admin/settings/security.
func (s *Service) SecuritySettings() adminreq.Handler {
	return s.signed(nil, "", func(c *call) error {
		st, err := auth.RequireStore(c.Admin, c.R)
		if err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("requireTotp", st.RequireTOTP), kv("installRequireTotp", string(s.Auth.Config().AdminRequireTOTP))})
	})
}

// spread is {...value} for the one place where a stored value is spread into a new object.
func spread(v any) adminreq.Obj {
	switch v := v.(type) {
	case *reqin.Object, adminreq.Obj:
		return adminreq.Object(v)
	case []any:
		o := adminreq.Obj{}
		for i, x := range v {
			o.Add(itoa(i), x)
		}
		return o
	case string:
		o := adminreq.Obj{}
		for i, u := range jsUnits(v) {
			o.Add(itoa(i), u)
		}
		return o
	}
	return adminreq.Obj{}
}

// EditSecuritySettings is PATCH /v1/admin/settings/security: owners only, after a recent step-up.
func (s *Service) EditSecuritySettings() adminreq.Handler {
	body := reqin.Shape(field("requireTotp", reqin.Bool()))
	return s.signed(body, "", func(c *call) error {
		if err := auth.RequireHuman(c.Admin); err != nil {
			return err
		}
		st, err := auth.RequireStore(c.Admin, c.R)
		if err != nil {
			return err
		}
		if err := auth.RequireOwner(st); err != nil {
			return err
		}
		if err := s.Auth.RequireStepUpEpoch(c.Admin); err != nil {
			return err
		}
		require := c.Body.Flag("requireTotp")
		_, err = s.configs.Edit(c.R.Context(), st.StoreID, adminreq.Edit{
			Change: func(config adminreq.Obj) adminreq.Obj {
				security := adminreq.Set(spread(adminreq.Value(config, "security")), "requireTotp", require)
				return adminreq.Set(config, "security", security)
			},
			Record: func(ctx context.Context, tx *tenancy.Tx, before, _ adminreq.Obj) error {
				was, _ := adminreq.At(before, "security", "requireTotp").(bool)
				return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: c.Admin.Email, Entity: "store", EntityID: tx.StoreID(), Action: "security-require-totp",
					Data: obj{kv("before", obj{kv("requireTotp", was)}), kv("after", obj{kv("requireTotp", require)})}})
			},
		})
		if err != nil {
			return err
		}
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("requireTotp", require), kv("installRequireTotp", string(s.Auth.Config().AdminRequireTOTP))})
	})
}
