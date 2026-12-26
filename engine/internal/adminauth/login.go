package adminauth

import (
	"context"
	"net/http"
	"net/url"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/delivery"
	letters "github.com/Orthic-Labs/sellright/engine/internal/delivery/mail"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	badLogin         = "invalid email or password"
	badLoginWithCode = "invalid email, password, or 2FA code"
	challengeDead    = "your sign-in expired — enter your password again"
)

func field(name string, t reqin.Type) reqin.Field { return reqin.Field{Name: name, Type: t} }

func invalidCredentials(message string) error {
	return httpx.NewError(http.StatusUnauthorized, "INVALID_CREDENTIALS", message)
}

// storesOf is the stores of an admin as the answers show them. A direct agent token never carried the store's policy.
func storesOf(p *auth.AdminPrincipal) []obj {
	out := make([]obj, len(p.Stores))
	for i, st := range p.Stores {
		var perms any
		if st.Permissions != nil {
			if v, err := reqin.Decode(st.Permissions); err == nil {
				if _, isObject := v.(*reqin.Object); isObject {
					perms = adminreq.Object(v)
				} else {
					perms = v
				}
			}
		}
		o := obj{kv("storeId", st.StoreID), kv("slug", st.Slug), kv("name", st.Name), kv("currency", st.Currency), kv("taxRate", st.TaxRate),
			kv("shippingTaxable", st.ShippingTaxable), kv("role", string(st.Role)), kv("permissions", perms)}
		if !p.APIToken {
			o.Add("requireTotp", st.RequireTOTP)
		}
		if st.SellsNothing {
			o.Add("selling", false)
		}
		if st.Portfolio {
			o.Add("portfolio", true)
		}
		out[i] = o
	}
	return out
}

// signedIn ends every sign-in: the session cookie and the CSRF cookie, the account's stores. The token itself is in the body
// only for a client that asked for it, so page script never sees it.
func (s *Service) signedIn(w http.ResponseWriter, r *http.Request, token, email string, returnToken bool) error {
	csrf := auth.NewCSRF()
	s.Auth.Config().SetAuthCookies(w, r, token, csrf)
	principal, err := s.Auth.ResolveAdmin(r.Context(), token)
	if err != nil {
		return err
	}
	out := obj{}
	if returnToken {
		out.Add("token", token)
	}
	out.Add("csrfToken", csrf)
	out.Add("admin", obj{kv("email", email)})
	stores := []obj{}
	if principal != nil {
		stores = storesOf(principal)
	}
	out.Add("stores", stores)
	if auth.SecondFactorEnrollmentRequired(principal) {
		out.Add("totpEnrollmentRequired", true)
	}
	return httpx.WriteJSON(w, http.StatusOK, out)
}

// Login is POST /v1/admin/login. An account with a second factor gets a single-use challenge, never a session, once its
// password is right.
func (s *Service) Login() adminreq.Handler {
	body := reqin.Shape(field("email", reqin.String(reqin.Email())), field("password", reqin.String(reqin.Max(1024))),
		field("totp", reqin.Optional(reqin.String(reqin.Max(64)))), field("returnToken", reqin.Optional(reqin.Bool())))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		ctx, password, totp := r.Context(), b.Text("password"), b.Text("totp")
		email, ip := auth.NormalizeEmail(b.Text("email")), s.ClientIP(r)
		bad := badLogin
		if totp != "" {
			bad = badLoginWithCode // depends only on the request, never on the account
		}
		retry, err := s.Limiter.ReserveAdminAuthAttempt(ctx, ip, email)
		if err != nil {
			return err
		}
		if retry > 0 {
			return tooMany(w, retry, "attempts")
		}
		u, err := s.Auth.FindAdminByEmail(ctx, email)
		if err != nil {
			return err
		}
		// An unknown address, or an agent, still pays one full verification, so timing does not tell which addresses exist.
		var stored *string
		if u != nil && u.Kind != auth.KindAgent {
			stored = u.PasswordHash
		}
		passwordOK, err := s.verify(ctx, password, stored)
		if err != nil {
			return err
		}
		if u == nil || !passwordOK {
			return invalidCredentials(bad)
		}
		passkeys, err := s.passkeyCount(ctx, u.ID)
		if err != nil {
			return err
		}
		hasSecond := u.TOTPSecret != "" || passkeys > 0
		if hasSecond && totp == "" {
			verified := *u.PasswordHash
			if auth.PasswordNeedsRehash(verified) {
				// Best effort, and only while the hash is still the one just verified; the challenge binds the result.
				next := auth.HashPassword(password)
				if ok, err := s.Auth.RehashAdminPasswordIfUnchanged(ctx, u.ID, verified, next); err == nil && ok {
					verified = next
				}
			}
			token, err := s.issue(ctx, "login_2fa", u.ID, &verified, u.SecurityEpoch, loginChallengeTTL)
			if err != nil {
				return err
			}
			methods := []string{}
			if u.TOTPSecret != "" {
				methods = append(methods, "totp")
			}
			if passkeys > 0 {
				methods = append(methods, "passkey")
			}
			methods = append(methods, "recovery_code")
			return httpx.WriteJSON(w, http.StatusOK, obj{kv("twoFactorRequired", true), kv("challengeToken", token), kv("expiresInSeconds", loginChallengeTTL), kv("methods", methods)})
		}
		var receipt *auth.RecoveryReceipt
		if hasSecond {
			ok, rc, err := s.loginFactor(ctx, u.ID, u.TOTPSecret, totp)
			if err != nil {
				return err
			}
			if !ok {
				return invalidCredentials(bad)
			}
			receipt = rc
		}
		if err := s.Limiter.ClearAdminAuthFailures(ctx, ip, email); err != nil {
			return err
		}
		rehashTo := ""
		if auth.PasswordNeedsRehash(*u.PasswordHash) {
			rehashTo = auth.HashPassword(password) // applied inside the session transaction, after the snapshot is checked again
		}
		token, err := s.Auth.CreateAdminSessionIfCredential(ctx, auth.SignIn{AdminID: u.ID, VerifiedHash: *u.PasswordHash, SecondFactorVerified: hasSecond,
			Captured: &auth.CredentialSnapshot{Epoch: u.SecurityEpoch, TOTPVersion: u.TOTPVersion, Receipt: receipt}, RehashTo: rehashTo})
		if err != nil {
			return err
		}
		if token == "" {
			return invalidCredentials(bad)
		}
		return s.signedIn(w, r, token, u.Email, b.Flag("returnToken"))
	})
}

// LoginSecondStep is POST /v1/admin/login/2fa.
func (s *Service) LoginSecondStep() adminreq.Handler {
	body := reqin.Shape(field("challengeToken", reqin.String(reqin.Min(16), reqin.Max(128))), field("code", reqin.String(reqin.Min(1), reqin.Max(64))),
		field("returnToken", reqin.Optional(reqin.Bool())))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		ctx, token, ip := r.Context(), b.Text("challengeToken"), s.ClientIP(r)
		ownerID, err := s.peek(ctx, "login_2fa", token)
		if err != nil {
			return err
		}
		var owner *facts
		if ownerID != "" {
			if owner, err = s.authFacts(ctx, ownerID); err != nil {
				return err
			}
		}
		account := ""
		if owner != nil {
			account = owner.email
		}
		// The same three budgets as step 1; a dead token spends only the address budget.
		retry, err := s.Limiter.ReserveAdminSecondStepAttempt(ctx, ip, account)
		if err != nil {
			return err
		}
		if retry > 0 {
			return tooMany(w, retry, "attempts")
		}
		if owner == nil || owner.kind != "human" {
			return httpx.NewError(http.StatusUnauthorized, "LOGIN_CHALLENGE_EXPIRED", challengeDead)
		}
		ok, reason, err := s.attemptLogin(ctx, token)
		if err != nil {
			return err
		}
		if !ok {
			if reason == "exhausted" {
				return httpx.NewError(http.StatusUnauthorized, "LOGIN_CHALLENGE_EXHAUSTED", "too many incorrect codes — enter your password again")
			}
			return httpx.NewError(http.StatusUnauthorized, "LOGIN_CHALLENGE_EXPIRED", challengeDead)
		}
		session, why, err := s.redeemLogin(ctx, token, owner.id, b.Text("code"))
		if err != nil {
			return err
		}
		if session == "" {
			if why == "invalid_code" {
				return httpx.NewError(http.StatusUnauthorized, "INVALID_CODE", "that code didn't work — check your authenticator app and try again")
			}
			return httpx.NewError(http.StatusUnauthorized, "LOGIN_CHALLENGE_EXPIRED", challengeDead)
		}
		if err := s.Limiter.ClearAdminAuthFailures(ctx, ip, owner.email); err != nil {
			return err
		}
		return s.signedIn(w, r, session, owner.email, b.Flag("returnToken"))
	})
}

// ForgotPassword is POST /v1/admin/password/forgot. The answer is the same for every address and comes before any lookup,
// so neither its content nor its timing says whether there is an account.
func (s *Service) ForgotPassword() adminreq.Handler {
	body := reqin.Shape(field("email", reqin.String(reqin.Email(), reqin.Max(320))))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		email := auth.NormalizeEmail(b.Text("email"))
		retry, err := s.Limiter.ReserveAdminResetRequest(r.Context(), s.ClientIP(r), email)
		if err != nil {
			return err
		}
		if retry > 0 {
			return tooMany(w, retry, "requests")
		}
		hostStore := ""
		if st, err := s.StoreFor(r); err == nil && st != nil {
			hostStore = st.ID // an unknown host: the account's own store mails it
		}
		s.detach(r.Context(), "admin_password_reset", func(ctx context.Context) error { return s.mailReset(ctx, email, hostStore) })
		return httpx.WriteJSON(w, http.StatusOK, done())
	})
}

func done() obj { return obj{kv("ok", true)} }

// mailReset looks the account up, issues the link and mails it. Nothing here is shown to the caller.
func (s *Service) mailReset(ctx context.Context, email, hostStore string) error {
	u, err := s.Auth.FindAdminByEmail(ctx, email)
	if err != nil || u == nil || u.Kind == auth.KindAgent {
		return err
	}
	type storeRow struct {
		id, name string
		config   []byte
	}
	var rows []storeRow
	var keys []letters.Passkey
	if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		list, err := tx.Query(ctx, "select st.id::text, st.name, st.config from admin_user_store aus join store st on st.id = aus.store_id where aus.admin_user_id = $1 order by st.created_at", u.ID)
		if err != nil {
			return err
		}
		defer list.Close()
		for list.Next() {
			var r storeRow
			if err := list.Scan(&r.id, &r.name, &r.config); err != nil {
				return err
			}
			rows = append(rows, r)
		}
		return list.Err()
	}); err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	store := rows[0]
	for _, r := range rows {
		if r.id == hostStore {
			store = r
			break
		}
	}
	token, err := s.issue(ctx, "password_reset", u.ID, u.PasswordHash, u.SecurityEpoch, resetTTL)
	if err != nil {
		return err
	}
	if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		list, err := tx.Query(ctx, "select label, created_at from admin_passkey_credential where admin_user_id = $1 order by created_at, id", u.ID)
		if err != nil {
			return err
		}
		defer list.Close()
		for list.Next() {
			var k letters.Passkey
			if err := list.Scan(&k.Label, &k.Created); err != nil {
				return err
			}
			keys = append(keys, k)
		}
		return list.Err()
	}); err != nil {
		return err
	}
	from := s.Letters.For(store.name, store.config)
	m := from.AdminReset(s.adminURL()+"/reset-password?token="+url.QueryEscape(token), resetTTL/60, keys)
	if err := s.Mail.Send(ctx, store.id, delivery.Mail{To: u.Email, From: from.Address(), Subject: m.Subject, Text: m.Text, HTML: m.HTML}); err != nil {
		s.Log.Warn("admin_password_reset_not_delivered", "adminId", u.ID, "reason", "send failed")
	}
	return nil
}

// CheckReset is POST /v1/admin/password/reset/check: is this link still usable.
func (s *Service) CheckReset() adminreq.Handler {
	body := reqin.Shape(field("token", reqin.String(reqin.Min(1), reqin.Max(128))))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		retry, err := s.Limiter.ReserveAdminResetTokenUse(r.Context(), s.ClientIP(r))
		if err != nil {
			return err
		}
		if retry > 0 {
			return tooMany(w, retry, "attempts")
		}
		p, err := s.peekReset(r.Context(), b.Text("token"))
		if err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("valid", p != nil)})
	})
}

// ResetPassword is POST /v1/admin/password/reset.
func (s *Service) ResetPassword() adminreq.Handler {
	body := reqin.Shape(field("token", reqin.String(reqin.Min(16), reqin.Max(128))), field("password", reqin.String(reqin.Min(10), reqin.Max(256))))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		ctx := r.Context()
		retry, err := s.Limiter.ReserveAdminResetTokenUse(ctx, s.ClientIP(r))
		if err != nil {
			return err
		}
		if retry > 0 {
			return tooMany(w, retry, "attempts")
		}
		invalid := httpx.NewError(http.StatusBadRequest, "RESET_INVALID", "this reset link is invalid or has expired — ask for a new one")
		p, err := s.peekReset(ctx, b.Text("token"))
		if err != nil {
			return err
		}
		if p == nil {
			return invalid
		}
		adminID, err := s.redeemReset(ctx, b.Text("token"), auth.HashPassword(b.Text("password")))
		if err != nil {
			return err
		}
		if adminID == "" {
			return invalid
		}
		s.Log.Info("admin_password_reset", "adminId", adminID)
		return httpx.WriteJSON(w, http.StatusOK, done())
	})
}
