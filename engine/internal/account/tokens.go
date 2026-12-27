package account

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/locks"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	resetHours       = 2
	emailChangeHours = 24
)

var (
	// The source bounds neither field here.
	forgotBody = reqin.Shape(reqin.Field{Name: "email", Type: reqin.String(reqin.Email())}, reqin.Field{Name: "turnstileToken", Type: reqin.Optional(reqin.String())})
	resetBody  = reqin.Shape(reqin.Field{Name: "token", Type: reqin.String(reqin.Min(20), reqin.Max(512))}, reqin.Field{Name: "password", Type: reqin.String(reqin.Min(8), reqin.Max(1024))})
	verifyBody = reqin.Shape(reqin.Field{Name: "token", Type: reqin.String(reqin.Min(20))})
	changeBody = reqin.Shape(reqin.Field{Name: "newEmail", Type: reqin.String(reqin.Email(), reqin.Max(254))}, reqin.Field{Name: "password", Type: reqin.String(reqin.Min(1), reqin.Max(1024))})
)

func errToken() error {
	return fail(http.StatusConflict, "TOKEN_INVALID", "token is invalid, expired, or already used")
}

// ForgotPassword is POST /v1/shop/auth/forgot-password.
func (s *Service) ForgotPassword(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, forgotBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	return s.mailOnRequest(w, r, st, in, "forgot:", func(ctx context.Context, tx *tenancy.Tx, customerID, email string) error {
		raw := newToken()
		if err := mintToken(ctx, tx, customerID, "password_reset", raw, resetHours*time.Hour); err != nil {
			return err
		}
		from := s.sender(st)
		return from.Send(ctx, tx, "password_reset", email, "", from.PasswordReset(from.StorefrontURL+"/password-reset?token="+raw, resetHours))
	})
}

// ResetPassword is POST /v1/shop/auth/reset-password. A recovery ends every session, passkey and pending link of the
// account: whoever had them before may be the reason for it.
func (s *Service) ResetPassword(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, resetBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, tokenHash := r.Context(), hash(in.Text("token"))
	const live = "token_hash = $1 AND kind = 'password_reset' AND expires_at > $2 AND used_at IS NULL AND store_id = $3"
	var owner string
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error { // an unknown token costs no hash
		return tx.QueryRow(ctx, "SELECT customer_id::text FROM customer_token WHERE "+live+" LIMIT 1", tokenHash, now(), st.ID).Scan(&owner)
	})
	if tenancy.NoRows(err) {
		return errToken()
	}
	if err != nil {
		return err
	}
	hashed, err := s.hashPassword(ctx, in.Text("password"))
	if err != nil {
		return err
	}
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := customer(ctx, tx, true, "id = $2", owner); err != nil {
			return err
		}
		n, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = $2 WHERE "+live+" AND customer_id = $4", tokenHash, now(), st.ID, owner)
		if err != nil {
			return err
		}
		if n == 0 {
			return errToken()
		}
		if err := burnLinks(ctx, tx, owner); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "UPDATE customer SET password_hash = $3, updated_at = $4 WHERE store_id = $1 AND id = $2", st.ID, owner, hashed, now()); err != nil {
			return err
		}
		if err := deletePasskeys(ctx, tx, owner); err != nil {
			return err
		}
		return endSessions(ctx, tx, owner)
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// burnLinks spends every mailed link that signs in or changes who owns the account. Whoever asked for one before the
// password changed may be the reason why it did.
func burnLinks(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = $3 WHERE store_id = $1 AND customer_id = $2 AND kind <> 'email_verify' AND used_at IS NULL",
		tx.StoreID(), customerID, now())
	return err
}

// endSessions signs the customer out everywhere. session has no row-level security, so the store is named.
func endSessions(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, "DELETE FROM session WHERE customer_id = $1 AND store_id = $2", customerID, tx.StoreID())
	return err
}

// linkBudget throttles failed link checks per network.
func (s *Service) linkBudget(ctx context.Context, ip, bucket string) error {
	retry, err := s.Limiter.LoginRetryAfter(ctx, ip, bucket)
	if err == nil && retry > 0 {
		err = limited(retry)
	}
	return err
}

// VerifyEmail is POST /v1/shop/auth/verify-email.
func (s *Service) VerifyEmail(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, verifyBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, tokenHash := r.Context(), s.ClientIP(r), hash(in.Text("token"))
	bucket := "verify:" + ratelimit.IPKey(ip)
	if err := s.linkBudget(ctx, ip, bucket); err != nil {
		return err
	}
	ok := false
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		ok = false
		c, err := ownerOfToken(ctx, tx, tokenHash, "email_verify")
		if err != nil || c == nil {
			return err
		}
		n, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = $4 WHERE token_hash = $1 AND kind = 'email_verify' AND store_id = $2 AND customer_id = $3 AND used_at IS NULL AND expires_at > $4",
			tokenHash, st.ID, c.ID, now())
		if err != nil || n != 1 {
			return err
		}
		if err := setVerified(ctx, tx, c.ID); err != nil {
			return err
		}
		ok = true
		_, err = s.Loyalty.GrantSignup(ctx, tx, c.ID)
		return err
	}); err != nil {
		return err
	}
	if !ok {
		if err := s.Limiter.RecordLoginFailure(ctx, ip, bucket); err != nil {
			return err
		}
		return errToken()
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

func errPassword(message string) error {
	return fail(http.StatusUnauthorized, "PASSWORD_INCORRECT", message)
}

// RequestEmailChange is POST /v1/shop/auth/request-email-change. It needs the password, so that a stolen session cannot
// move the account to another address. The link goes to the new address.
func (s *Service) RequestEmailChange(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, changeBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, email, token := r.Context(), s.ClientIP(r), auth.NormalizeEmail(in.Text("newEmail")), auth.CustomerToken(r)
	// Bounds session lookups before any is made; several customers may share the address.
	retry, err := s.Limiter.Backend().Consume(ctx, "customer-email-change-ip", st.ID+":"+ratelimit.IPKey(ip), 15*time.Minute, 50)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	var probe *auth.Customer
	if token != "" {
		if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			probe, err = s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
			return err
		}); err != nil {
			return err
		}
	}
	if probe == nil {
		return unauthenticated()
	}
	// Counted per customer before the password is looked at: another destination address does not reset it.
	if retry, err = s.Limiter.AttemptRetryAfter(ctx, ip, "emailchange-customer:"+st.ID+":"+probe.ID); err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	bucket := "emailchange:" + email
	if err := s.linkBudget(ctx, ip, bucket); err != nil {
		return err
	}
	right, err := s.verifyPassword(ctx, in.Text("password"), probe.PasswordHash)
	if err != nil {
		return err
	}
	refusal := errPassword("password is incorrect")
	if right {
		refusal = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
			c, err := customer(ctx, tx, true, "id = $2", probe.ID)
			if err != nil {
				return err
			}
			me, err := s.Auth.ResolveCustomer(ctx, tx, token, auth.RenewInWindow)
			if err != nil {
				return err
			}
			if c == nil || me == nil || me.ID != probe.ID {
				return unauthenticated()
			}
			if c.hash == nil || *c.hash != *probe.PasswordHash {
				return errPassword("password is incorrect")
			}
			if auth.NormalizeEmail(c.Email) == email {
				return fail(http.StatusConflict, "EMAIL_SAME", "that is already your email address")
			}
			if clash, err := customer(ctx, tx, false, "email = $2", email); err != nil {
				return err
			} else if clash != nil {
				return fail(http.StatusConflict, "EMAIL_TAKEN", "email address is unavailable")
			}
			if err := burn(ctx, tx, c.ID, "email_change"); err != nil { // only the newest link works
				return err
			}
			raw := newToken()
			payload, err := jsonx.Marshal(struct {
				NewEmail string `json:"newEmail"`
			}{email})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at, payload) VALUES ($1, $2, 'email_change', $3, $4, $5::text::jsonb)",
				st.ID, c.ID, hash(raw), now().Add(emailChangeHours*time.Hour), string(payload)); err != nil {
				return err
			}
			from := s.sender(st)
			if err := from.Send(ctx, tx, "email_change", email, "", from.EmailChange(from.StorefrontURL+"/verify-email-address-change?token="+raw, email, emailChangeHours)); err != nil {
				return err
			}
			return audit(ctx, tx, c.Email, "customer", c.ID, "email_change_requested", nil)
		})
	}
	var known *httpx.Error
	if refusal != nil && !errors.As(refusal, &known) {
		return refusal
	}
	if err := s.Limiter.RecordLoginFailure(ctx, ip, bucket); err != nil { // bounds mail to the target address
		return err
	}
	if refusal != nil {
		return refusal
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

// burn spends the customer's unspent tokens of one kind.
func burn(ctx context.Context, tx *tenancy.Tx, customerID, kind string) error {
	_, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = now() WHERE store_id = $1 AND customer_id = $2 AND kind = $3 AND used_at IS NULL", tx.StoreID(), customerID, kind)
	return err
}

var errMoved = errors.New("account: the token's customer changed")

// VerifyEmailChange is POST /v1/shop/auth/verify-email-change. It ends every session and every token made under the old
// address, and tells the old address.
//
// Guest orders found by the old address stay visible only if that address was proven: proving the new one says nothing
// about the old.
func (s *Service) VerifyEmailChange(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, verifyBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	ctx, ip, tokenHash := r.Context(), s.ClientIP(r), hash(in.Text("token"))
	bucket := "verify-change:" + ratelimit.IPKey(ip)
	if err := s.linkBudget(ctx, ip, bucket); err != nil {
		return err
	}
	const live = "token_hash = $1 AND kind = 'email_change' AND store_id = $2 AND used_at IS NULL AND expires_at > now()"
	var owner string
	err = s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT customer_id::text FROM customer_token WHERE "+live, tokenHash, st.ID).Scan(&owner)
	})
	if err != nil && !tenancy.NoRows(err) {
		return err
	}
	ok := false
	if err == nil {
		err = s.Locker.WithLockedSet(ctx, st.ID, []locks.Subject{locks.CustomerSubject{CustomerID: owner, OrdersOnly: true}}, func(ctx context.Context, tx *tenancy.Tx, held *locks.Held) error {
			ok = false
			before, err := customer(ctx, tx, true, "id = $2", owner)
			if err != nil || before == nil {
				return err
			}
			var tokenID, customerID string
			var payload []byte
			err = tx.QueryRow(ctx, "UPDATE customer_token SET used_at = now() WHERE "+live+" RETURNING id::text, customer_id::text, payload", tokenHash, st.ID).Scan(&tokenID, &customerID, &payload)
			if tenancy.NoRows(err) {
				return nil
			}
			if err != nil {
				return err
			}
			if customerID != owner {
				return errMoved
			}
			target, _ := jsval.Text(jsval.Get(jsval.Parse(payload), "newEmail"))
			email := auth.NormalizeEmail(target)
			if email == "" {
				return nil
			}
			if clash, err := customer(ctx, tx, false, "email = $2", email); err != nil || clash != nil { // claimed since the request
				return err
			}
			if orders := held.Plan().OrderIDs; before.EmailVerified && len(orders) > 0 {
				proof, args := auth.OrderProvenanceSQL("o", 4, &auth.Customer{ID: owner, Email: before.Email, EmailVerified: true})
				if _, err := tx.Exec(ctx, `UPDATE "order" o SET metadata = coalesce(o.metadata, '{}'::jsonb) || '{"linked_via":"verified_email"}'::jsonb
					WHERE o.store_id = $1 AND o.id = ANY($2::text[]::uuid[]) AND o.customer_id = $3 AND o.metadata ->> 'linked_via' = 'email_match' AND `+proof, append([]any{st.ID, orders, owner}, args...)...); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, "UPDATE customer_token SET used_at = now() WHERE store_id = $1 AND customer_id = $2 AND used_at IS NULL", st.ID, owner); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "UPDATE customer SET email = $3, email_verified = true, updated_at = $4 WHERE store_id = $1 AND id = $2", st.ID, owner, email, now()); err != nil {
				return err
			}
			if err := endSessions(ctx, tx, owner); err != nil {
				return err
			}
			if err := audit(ctx, tx, "customer:"+owner, "customer", owner, "email_changed", struct {
				Email    string `json:"email"`
				Previous string `json:"previousEmail"`
			}{email, before.Email}); err != nil {
				return err
			}
			ok = true
			if before.Email == "" || before.Email == email {
				return nil
			}
			from := s.sender(st)
			return from.Send(ctx, tx, "email_changed_notice", before.Email, "email-changed-notice:"+tokenID, from.EmailChanged(email))
		})
		if err != nil && !errors.Is(err, errMoved) {
			return err
		}
		ok = ok && err == nil
	}
	if !ok {
		if err := s.Limiter.RecordLoginFailure(ctx, ip, bucket); err != nil {
			return err
		}
		return errToken()
	}
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}
