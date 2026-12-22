package account

import (
	"context"
	"errors"
	"math"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	verifyLinkLife = 48 * time.Hour
	dayMS          = 24 * 60 * 60 * 1000
)

func address() reqin.Type { return reqin.String(reqin.Max(254), reqin.Email()) }
func botToken() reqin.Field {
	return reqin.Field{Name: "turnstileToken", Type: reqin.Optional(reqin.String(reqin.Max(2048)))}
}

var (
	registerBody = reqin.Shape(reqin.Field{Name: "email", Type: address()}, reqin.Field{Name: "password", Type: reqin.String(reqin.Min(8), reqin.Max(1024))},
		reqin.Field{Name: "firstName", Type: reqin.Optional(reqin.String(reqin.Max(100)))}, reqin.Field{Name: "lastName", Type: reqin.Optional(reqin.String(reqin.Max(100)))}, botToken())
	loginBody = reqin.Shape(reqin.Field{Name: "email", Type: address()}, reqin.Field{Name: "password", Type: reqin.String(reqin.Max(1024))}, botToken(),
		reqin.Field{Name: "rememberMe", Type: reqin.Default(reqin.Bool(), true)})
	addressBody = reqin.Shape(reqin.Field{Name: "email", Type: address()}, botToken())
	probeQuery  = reqin.Shape(reqin.Field{Name: "email", Type: address()}, botToken(), reqin.Field{Name: "honeypot", Type: reqin.Optional(reqin.String(reqin.Max(1024)))})
)

// begin checks the body, then finds the store, in the source's order.
func (s *Service) begin(r *http.Request, body reqin.Type) (*stores.Store, *reqin.Object, error) {
	in, err := reqin.Body(r, body)
	if err != nil {
		return nil, nil, err
	}
	st, err := s.StoreFor(r)
	return st, in, err
}

// mailVerifyLink mints the token that proves the address and queues its mail.
func (s *Service) mailVerifyLink(ctx context.Context, tx *tenancy.Tx, st *stores.Store, customerID, email string) error {
	raw := newToken()
	if err := mintToken(ctx, tx, customerID, "email_verify", raw, verifyLinkLife); err != nil {
		return err
	}
	from := s.sender(st)
	return from.Send(ctx, tx, "email_verify", email, "", from.VerifyEmail(from.StorefrontURL+"/verify?token="+raw))
}

// mintToken stores a one-time token. Only its hash is kept.
func mintToken(ctx context.Context, tx *tenancy.Tx, customerID, kind, raw string, life time.Duration) error {
	_, err := tx.Exec(ctx, "INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at) VALUES ($1, $2, $3, $4, $5)",
		tx.StoreID(), customerID, kind, hash(raw), now().Add(life))
	return err
}

// Register is POST /v1/shop/auth/register. It signs the new customer in at once, before the address is proven; orders that
// match only by address stay hidden until it is.
func (s *Service) Register(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, registerBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, email := r.Context(), s.ClientIP(r), auth.NormalizeEmail(in.Text("email"))
	bucket := "register:" + ip + ":" + email
	retry, err := s.credentialBudget(ctx, ip, bucket)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		if err := s.Limiter.RecordLoginFailure(ctx, ip, bucket); err != nil {
			return err
		}
		return errBot
	}
	hashed, err := s.hashPassword(ctx, in.Text("password"))
	if err != nil {
		return err
	}
	var out *signedIn
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		out = nil
		if taken, err := customer(ctx, tx, false, "email = $2", email); err != nil || taken != nil {
			return err
		}
		c := customerOut{Email: email}
		if err := tx.QueryRow(ctx, `INSERT INTO customer (store_id, email, first_name, last_name, password_hash, email_verified) VALUES ($1, $2, $3, $4, $5, false)
			RETURNING id::text, first_name, last_name`, st.ID, email, in.Ptr("firstName"), in.Ptr("lastName"), hashed).Scan(&c.ID, &c.FirstName, &c.LastName); err != nil {
			return err
		}
		if out, err = s.signIn(ctx, tx, st, c); err != nil {
			return err
		}
		return s.mailVerifyLink(ctx, tx, st, c.ID, email)
	})
	if err != nil {
		return err
	}
	if out == nil {
		if err := s.credentialFailed(ctx, ip, bucket); err != nil {
			return err
		}
		return fail(http.StatusConflict, "EMAIL_TAKEN", "email already registered")
	}
	if err := s.Limiter.ClearLoginAttempts(ctx, ip, bucket); err != nil {
		return err
	}
	return s.welcome(w, r, st, out)
}

// credentialBudget checks one address over all accounts, then the pair.
func (s *Service) credentialBudget(ctx context.Context, ip, identifier string) (int, error) {
	all, err := s.Limiter.CustomerAuthIPRetryAfter(ctx, ip)
	if err != nil {
		return 0, err
	}
	pair, err := s.Limiter.LoginRetryAfter(ctx, ip, identifier)
	return max(all, pair), err
}

func (s *Service) credentialFailed(ctx context.Context, ip, identifier string) error {
	if err := s.Limiter.RecordLoginFailure(ctx, ip, identifier); err != nil {
		return err
	}
	return s.Limiter.RecordCustomerAuthIPFailure(ctx, ip)
}

func badCredentials() error {
	return fail(http.StatusUnauthorized, "INVALID_CREDENTIALS", "invalid email or password")
}

// Login is POST /v1/shop/auth/login. An account whose address was never proven gets no session, and is told so only after
// the right password.
func (s *Service) Login(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, loginBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, email, password := r.Context(), s.ClientIP(r), auth.NormalizeEmail(in.Text("email")), in.Text("password")
	retry, err := s.credentialBudget(ctx, ip, email)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		if err := s.credentialFailed(ctx, ip, email); err != nil {
			return err
		}
		return errBot
	}
	var candidate *row
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		candidate, err = customer(ctx, tx, false, "email = $2", email)
		return err
	}); err != nil {
		return err
	}
	// Without an account or a password the same work is done against a hash nobody has, so that the response time does not
	// tell which addresses exist.
	known := candidate != nil && candidate.hash != nil && *candidate.hash != ""
	stored := s.noAccount()
	if known {
		stored = *candidate.hash
	}
	verified, err := s.Gate.Verify(ctx, password, stored)
	if errors.Is(err, auth.ErrVerifyBusy) {
		return &httpx.Error{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "sign-in is busy — try again in a moment", RetryAfter: 2 * time.Second}
	}
	if err != nil {
		return err
	}
	if !known || !verified {
		if err := s.credentialFailed(ctx, ip, email); err != nil {
			return err
		}
		return badCredentials()
	}
	rehashed := ""
	if auth.PasswordNeedsRehash(*candidate.hash) {
		if rehashed, err = s.hashPassword(ctx, password); err != nil {
			return err
		}
	}
	policy := s.Auth.Config().SessionPolicy(st.Config)
	if !in.Flag("rememberMe") {
		policy.TTLMS = math.Min(policy.TTLMS, dayMS)
	}
	var out *signedIn
	refused, unproven := false, false
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		out, refused, unproven = nil, false, false
		c, err := customer(ctx, tx, true, "id = $2 AND email = $3", candidate.ID, email)
		if err != nil {
			return err
		}
		if c == nil || c.hash == nil || *c.hash != *candidate.hash { // a reset or change won the lock
			refused = true
			return nil
		}
		if rehashed != "" {
			// The same password in a new form keeps the customer's passkeys: the flag stops the epoch trigger.
			if _, err := tx.Exec(ctx, "SELECT set_config('app.passkey_rehash', '1', true)"); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE customer SET password_hash = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", st.ID, c.ID, rehashed, now()); err != nil {
				return err
			}
		}
		if !c.EmailVerified {
			unproven = true
			return nil
		}
		token, err := s.Auth.CreateSession(ctx, tx, c.ID, &policy)
		out = &signedIn{token, c.customerOut}
		return err
	})
	if err != nil {
		return err
	}
	if refused { // not a guess: no failure is counted
		return badCredentials()
	}
	if err := s.Limiter.ClearLoginAttempts(ctx, ip, email); err != nil {
		return err
	}
	if unproven {
		return httpx.WriteErrorExtra(w, r, httpx.NewError(http.StatusForbidden, "EMAIL_NOT_VERIFIED", "please verify your email before signing in"), "code", "not_verified")
	}
	s.Auth.Config().SetCustomerCookies(w, r, out.Token, auth.NewCSRF(), cookieSeconds(policy.TTLMS))
	return httpx.WriteJSON(w, http.StatusOK, out)
}

type done struct {
	OK bool `json:"ok"`
}

// ResendVerification is POST /v1/shop/auth/resend-verification. The answer is the same whether or not a mail went out.
func (s *Service) ResendVerification(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, addressBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, email := r.Context(), s.ClientIP(r), auth.NormalizeEmail(in.Text("email"))
	bucket := "resendverify:" + email
	retry, err := s.Limiter.LoginRetryAfter(ctx, ip, bucket)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	if err := s.Limiter.RecordLoginFailure(ctx, ip, bucket); err != nil {
		return err
	}
	if !s.botPassed(r, st, in.Text("turnstileToken"), ip) {
		return errBot
	}
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		c, err := customer(ctx, tx, false, "email = $2", email)
		if err != nil || c == nil || c.EmailVerified {
			return err
		}
		return s.mailVerifyLink(ctx, tx, st, c.ID, email)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// Me is GET /v1/shop/auth/me. It extends a renewable session, and is the one place where a session of the previous platform
// is taken over: only an imported one, and only until its own expiry.
func (s *Service) Me(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	token, legacy := auth.CustomerToken(r), ""
	if token == "" {
		legacy = auth.LegacyCustomerToken(r)
	}
	var c *auth.Customer
	var expires time.Time
	if token != "" || legacy != "" {
		if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if token != "" {
				c, err = s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewForce)
			} else {
				c, expires, err = s.Auth.ResolveLegacySession(ctx, tx, legacy)
			}
			return err
		}); err != nil {
			return err
		}
	}
	if c == nil {
		return unauthenticated()
	}
	if token == "" {
		cfg := s.Auth.Config()
		cfg.SetCustomerCookies(w, r, legacy, auth.NewCSRF(), math.Max(0, math.Floor(float64(time.Until(expires).Milliseconds())/1000)))
		cfg.ClearReadableLegacyToken(w, r)
		w.Header().Set("Cache-Control", "no-store")
	}
	return httpx.WriteJSON(w, http.StatusOK, customerOut{c.ID, c.Email, c.Title, c.FirstName, c.LastName, c.Phone, c.EmailVerified, c.IsMigrated})
}

// CheckEmail is GET /v1/shop/auth/check-email: whether an address is registered. It is meant to tell, so it is bounded per
// address, and every refusal reads as "no".
func (s *Service) CheckEmail(w http.ResponseWriter, r *http.Request) error {
	q, err := reqin.Query(r, probeQuery)
	if err != nil {
		return reqin.Answer(w, err)
	}
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	type answer struct {
		Exists bool  `json:"exists"`
		Setup  *bool `json:"needsPasswordSetup,omitempty"`
	}
	no := func() error { return httpx.WriteJSON(w, http.StatusOK, answer{}) }
	ip := s.ClientIP(r)
	if q.Text("honeypot") != "" {
		return no()
	}
	retry, err := s.Limiter.CheckEmailRetryAfter(r.Context(), ip)
	if err != nil {
		return err
	}
	if retry > 0 || !s.botPassed(r, st, q.Text("turnstileToken"), ip) {
		return no()
	}
	var c *row
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		c, err = customer(ctx, tx, false, "email = $2", auth.NormalizeEmail(q.Text("email")))
		return err
	}); err != nil {
		return err
	}
	if c == nil {
		return no()
	}
	empty := func(p *string) bool { return p == nil || *p == "" }
	setup := empty(c.hash) && empty(c.google) && empty(c.apple)
	return httpx.WriteJSON(w, http.StatusOK, answer{true, &setup})
}

// Logout is POST /v1/shop/auth/logout.
func (s *Service) Logout(w http.ResponseWriter, r *http.Request) error {
	st, err := s.StoreFor(r)
	if err != nil {
		return err
	}
	if !auth.CustomerCSRFValid(r) {
		return fail(http.StatusForbidden, "CSRF_INVALID", "invalid CSRF token")
	}
	if token := auth.CustomerToken(r); token != "" {
		if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			return s.Auth.DeleteSession(ctx, tx, token)
		}); err != nil {
			return err
		}
	}
	auth.ClearCustomerCookies(w)
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}
