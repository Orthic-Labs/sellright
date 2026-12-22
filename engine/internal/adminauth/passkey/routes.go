package passkey

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/account/webauthn"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// call is a request of a signed-in person, past its input checks.
type call struct {
	w     http.ResponseWriter
	r     *http.Request
	admin *auth.AdminPrincipal
	token string
	in    *reqin.Object
	id    string
}

func (c *call) ctx() context.Context { return c.r.Context() }

// signedIn checks the input first, then that passkeys are on, then who the caller is: the order the TypeScript engine answers in. No
// store is required; the routes belong to the account, not to a store.
func (s *Service) signedIn(param string, body reqin.Type, human bool, handle func(c *call) error) adminreq.Handler {
	return s.signed(param, body, human, true, handle)
}

// signed is signedIn; gated false is for the one route the switch does not close: the review after a password reset.
func (s *Service) signed(param string, body reqin.Type, human, gated bool, handle func(c *call) error) adminreq.Handler {
	return func(w http.ResponseWriter, r *http.Request) error {
		c := &call{w: w, r: r}
		var err error
		if param != "" {
			if c.id, err = reqin.Param(r, param, uuidParam); err != nil {
				return reqin.AdminError(err)
			}
		}
		if body != nil {
			if c.in, err = reqin.Body(r, body); err != nil {
				return reqin.AdminError(err)
			}
		}
		if gated {
			if err := s.disabled(); err != nil {
				return err
			}
		}
		if c.admin, c.token, err = s.Auth.RequireAdmin(r); err != nil {
			return err
		}
		if human {
			if err := auth.RequireHuman(c.admin); err != nil {
				return err
			}
		}
		if r.Method != http.MethodGet {
			ctx, cancel := settled(r.Context())
			defer cancel()
			c.r = r.WithContext(ctx)
		}
		return handle(c)
	}
}

// open is a route before any session: the ceremony decides.
func (s *Service) open(body reqin.Type, handle func(c *call) error) adminreq.Handler {
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		c := &call{w: w, r: r}
		var err error
		if c.in, err = reqin.Body(r, body); err != nil {
			return err
		}
		if err := s.disabled(); err != nil {
			return err
		}
		return handle(c)
	})
}

// settledLimit bounds the work of a change once the browser can no longer cancel it.
const settledLimit = time.Minute

// settled is r's context for work that must finish although the browser goes away: the TypeScript engine cancels nothing on a
// disconnect, and a change left half done (a row committed without its audit row or its revocation) is worse than a late answer.
func settled(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settledLimit)
}

// audit writes a security row in the admin's current store (the one x-store-slug names, else the first). An admin with no store has
// none.
func (s *Service) audit(c *call, action string, data any) error {
	slug := c.r.Header.Get("X-Store-Slug")
	var st *auth.StoreAccess
	for i := range c.admin.Stores {
		if c.admin.Stores[i].Slug == slug {
			st = &c.admin.Stores[i]
			break
		}
	}
	if st == nil && len(c.admin.Stores) > 0 {
		st = &c.admin.Stores[0]
	}
	if st == nil {
		return nil
	}
	return s.DB.WithStore(c.ctx(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return adminreq.Audit(ctx, tx, adminreq.Entry{Actor: c.admin.Email, Entity: "admin_security", EntityID: c.admin.ID, Action: action, Data: data})
	})
}

func (s *Service) insertChallenge(ctx context.Context, tx *tenancy.Tx, kind, challenge, rpID, nonce string, adminID, sessionHash *string, epoch *int) error {
	_, err := tx.Exec(ctx, `insert into admin_passkey_challenge (challenge_hash, kind, rp_id, admin_user_id, session_hash, nonce_hash, epoch, expires_at) values ($1, $2, $3, $4, $5, $6, $7, $8)`,
		sha256hex(challenge), kind, rpID, adminID, sessionHash, sha256hex(nonce), epoch, s.now().Add(challengeLife))
	return err
}

func (s *Service) keepNonce(c *call, nonce string) {
	s.Auth.Config().SetPasskeyNonce(c.w, c.r, nonce, challengeLife.Seconds())
}

func (s *Service) dropNonce(c *call) { s.Auth.Config().ClearPasskeyNonce(c.w, c.r) }

// sessionBudget is the budget of one session's ceremonies.
func (s *Service) sessionBudget(c *call, sessionHash string) (*refusal, error) {
	retry, err := s.budget(c.ctx(), "pk-admin-session", sessionHash, quarter, 20)
	if err != nil || retry > 0 {
		return &refusal{code: "RATE_LIMITED", retry: retry}, err
	}
	return nil, nil
}

// LoginOptions is POST /v1/admin/passkeys/login/options.
func (s *Service) LoginOptions(w http.ResponseWriter, r *http.Request) error {
	return s.open(anyObject, func(c *call) error {
		retry, err := s.budget(c.ctx(), "pk-admin-options", s.ClientIP(r), quarter, 60)
		if err != nil {
			return err
		}
		if retry > 0 {
			return rateLimited(retry)
		}
		rp, err := s.relying("SellRight Admin")
		if err != nil {
			return err
		}
		options := s.requestOptions(c.ctx(), rp, nil)
		nonce := s.b64(c.ctx(), "nonce", 32)
		if err := s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) error {
			return s.insertChallenge(ctx, tx, "login", options.Challenge, rp.ID, nonce, nil, nil, nil)
		}); err != nil {
			return err
		}
		s.keepNonce(c, nonce)
		return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
	})(w, r)
}

// LoginVerify is POST /v1/admin/passkeys/login/verify. Every refusal reads the same.
func (s *Service) LoginVerify(w http.ResponseWriter, r *http.Request) error {
	return s.open(loginBody, func(c *call) error {
		token, refused, err := s.verifyLogin(c)
		if err != nil {
			return err
		}
		s.dropNonce(c)
		if refused != nil {
			return raise(refused, http.StatusUnauthorized)
		}
		csrf := auth.NewCSRF()
		s.Auth.Config().SetAuthCookies(w, r, token, csrf)
		admin, err := s.Auth.ResolveAdmin(c.ctx(), token)
		if err != nil {
			return err
		}
		out := obj{}
		if c.in.Value("returnToken") == true {
			out.Add("token", token)
		}
		email, stores := "", []obj{}
		if admin != nil {
			email = admin.Email
			for _, st := range admin.Stores {
				stores = append(stores, storeJSON(st))
			}
		}
		out.Add("csrfToken", csrf)
		out.Add("admin", obj{kv("email", email)})
		out.Add("stores", stores)
		if auth.SecondFactorEnrollmentRequired(admin) {
			out.Add("totpEnrollmentRequired", true)
		}
		return httpx.WriteJSON(w, http.StatusOK, out)
	})(w, r)
}

func storeJSON(st auth.StoreAccess) obj {
	var permissions any
	if len(st.Permissions) > 0 && string(st.Permissions) != "null" {
		permissions = st.Permissions
	}
	return obj{kv("storeId", st.StoreID), kv("slug", st.Slug), kv("name", st.Name), kv("currency", st.Currency), kv("taxRate", st.TaxRate), kv("shippingTaxable", st.ShippingTaxable),
		kv("role", string(st.Role)), kv("permissions", permissions), kv("requireTotp", st.RequireTOTP)}
}

func (s *Service) verifyLogin(c *call) (token string, refused *refusal, err error) {
	ctx := c.ctx()
	retry, err := s.budget(ctx, "pk-admin-verify", s.ClientIP(c.r), quarter, 30)
	if err != nil || retry > 0 {
		return "", &refusal{code: "RATE_LIMITED", retry: retry}, err
	}
	rp, err := s.relying("SellRight Admin")
	if err != nil {
		return "", nil, err
	}
	challenge, nonce, id := challengeOf(c.in), auth.Cookie(c.r, auth.PasskeyNonceCookie), c.in.Object("response").Text("id")
	if challenge == "" || nonce == "" {
		return "", refusedAs("PASSKEY_INVALID"), nil
	}
	var rowID, ownerID string
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select id::text, admin_user_id::text from admin_passkey_credential where rp_id = $1 and credential_id = $2 limit 1", rp.ID, id).Scan(&rowID, &ownerID)
	})
	if tenancy.NoRows(err) {
		return "", refusedAs("PASSKEY_INVALID"), nil
	}
	if err != nil {
		return "", nil, err
	}
	if retry, err = s.budget(ctx, "pk-admin-cred", sha256hex(id), time.Hour, 10); err != nil || retry > 0 {
		return "", &refusal{code: "RATE_LIMITED", retry: retry}, err
	}
	refused = refusedAs("PASSKEY_INVALID")
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		refused = refusedAs("PASSKEY_INVALID")
		o, err := lockOwner(ctx, tx, ownerID)
		if err != nil || o == nil {
			return err
		}
		if ok, err := s.claim(ctx, tx, "login", challenge, rp.ID, nonce, "", "", 0); err != nil || !ok {
			return err
		}
		cred, err := s.lockCredential(ctx, tx, rowID, o.id, o.epoch)
		if err != nil || cred == nil {
			return err
		}
		if c.in.Object("response").Object("response").Text("userHandle") != adminHandle(o.id) {
			return nil
		}
		if ok, err := s.verifyAssertion(ctx, tx, rp, c.in, challenge, cred); err != nil || !ok {
			return err
		}
		token = hex.EncodeToString(s.Random(ctx, "session", 32))
		ttl := int64(s.Auth.Config().AdminSessionTTLDays * 24 * 60 * 60 * 1000)
		now := s.now()
		if _, err := tx.Exec(ctx, "insert into session (admin_user_id, token_hash, expires_at, last_seen_at) values ($1, $2, $3, $4)", o.id, sha256hex(token), now.Add(msDuration(ttl)), now); err != nil {
			return err
		}
		refused = nil
		return nil
	})
	return token, refused, err
}

// List is GET /v1/admin/passkeys.
func (s *Service) List(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("", nil, true, func(c *call) error {
		var rows []summary
		err := s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, func(m *summary) []any { return m.fields() }, "select "+summaryColumns+" from admin_passkey_credential where admin_user_id = $1 order by created_at", c.admin.ID)
			return err
		})
		if err != nil {
			return err
		}
		items := make([]obj, len(rows))
		for i, m := range rows {
			items[i] = m.json()
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("items", items)})
	})(w, r)
}

// storeRelying carries the administered store's name, which is what the system's passkey prompt shows.
func (s *Service) storeRelying(c *call) (webauthn.RelyingParty, error) {
	rp, err := s.relying("SellRight Admin")
	if err != nil {
		return rp, err
	}
	slug := c.r.Header.Get("X-Store-Slug")
	var st *auth.StoreAccess
	for i := range c.admin.Stores {
		if c.admin.Stores[i].Slug == slug {
			st = &c.admin.Stores[i]
			break
		}
	}
	if st == nil && len(c.admin.Stores) > 0 {
		st = &c.admin.Stores[0]
	}
	if st == nil {
		return rp, nil
	}
	var name string
	var config []byte
	if err := s.DB.WithStore(c.ctx(), st.StoreID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select name, coalesce(config, '{}')::text from store where id = $1", st.StoreID).Scan(&name, &config)
	}); err != nil {
		return rp, nil // the store cannot be read: the installation's name stands
	}
	v, _ := reqin.Decode(config)
	shown := strings.TrimSpace(adminreq.TextAt(v, "identity", "storeName"))
	if shown == "" {
		shown = name
		if shown == "" {
			shown = "Storefront Demo"
		}
	}
	if shown = jsSlice(strings.TrimSpace(shown), 64); shown != "" {
		rp.Name = shown
	}
	return rp, nil
}

// RegisterOptions is POST /v1/admin/passkeys/register/options.
func (s *Service) RegisterOptions(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("", anyObject, true, func(c *call) error {
		rp, err := s.storeRelying(c)
		if err != nil {
			return err
		}
		sessionHash := sha256hex(c.token)
		if refused, err := s.sessionBudget(c, sessionHash); err != nil || refused != nil {
			return orRaise(err, refused, http.StatusConflict)
		}
		var options creationOptions
		var nonce string
		var refused *refusal
		err = s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) error {
			refused = nil
			o, err := lockOwner(ctx, tx, c.admin.ID)
			if err != nil {
				return err
			}
			if o == nil {
				refused = refusedAs("CEREMONY_INVALID")
				return nil
			}
			ok, err := s.lockEnrollSession(ctx, tx, o, sessionHash)
			if err != nil {
				return err
			}
			if !ok {
				refused = refusedAs("STEP_UP_REQUIRED")
				return nil
			}
			exclude, err := ownCredentials(ctx, tx, o.id)
			if err != nil {
				return err
			}
			if len(exclude) >= maxPasskeys {
				refused = refusedAs("TOO_MANY_PASSKEYS")
				return nil
			}
			options = s.creationOptions(ctx, rp, o.id, o.email, descriptors(exclude))
			nonce = s.b64(ctx, "nonce", 32)
			epoch := o.epoch
			return s.insertChallenge(ctx, tx, "register", options.Challenge, rp.ID, nonce, &o.id, &sessionHash, &epoch)
		})
		if err != nil {
			return err
		}
		if refused != nil {
			return raise(refused, http.StatusConflict)
		}
		s.keepNonce(c, nonce)
		return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
	})(w, r)
}

func orRaise(err error, refused *refusal, generic int) error {
	if err != nil {
		return err
	}
	return raise(refused, generic)
}

// RegisterVerify is POST /v1/admin/passkeys/register/verify.
func (s *Service) RegisterVerify(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("", attestBody, true, func(c *call) error {
		rp, err := s.relying("SellRight Admin")
		if err != nil {
			return err
		}
		sessionHash := sha256hex(c.token)
		var out summary
		var codes []string
		var refused *refusal
		ctx := c.ctx()
		if refused, err = s.sessionBudget(c, sessionHash); err != nil {
			return err
		}
		challenge, nonce := challengeOf(c.in), auth.Cookie(r, auth.PasskeyNonceCookie)
		if refused == nil && (challenge == "" || nonce == "") {
			refused = refusedAs("CEREMONY_INVALID")
		}
		if refused == nil {
			err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
				refused, codes = nil, nil
				if err := lockCredentials(ctx, tx, c.admin.ID); err != nil {
					return err
				}
				o, err := lockOwner(ctx, tx, c.admin.ID)
				if err != nil {
					return err
				}
				if o == nil {
					refused = refusedAs("CEREMONY_INVALID")
					return nil
				}
				ok, err := s.lockEnrollSession(ctx, tx, o, sessionHash)
				if err != nil {
					return err
				}
				if !ok {
					refused = refusedAs("STEP_UP_REQUIRED")
					return nil
				}
				refused = refusedAs("CEREMONY_INVALID")
				if ok, err := s.claim(ctx, tx, "register", challenge, rp.ID, nonce, o.id, sessionHash, o.epoch); err != nil || !ok {
					return err
				}
				a := c.in.Object("response")
				body := a.Object("response")
				v, err := webauthn.VerifyRegistration(rp, webauthn.Registration{ID: a.Text("id"), RawID: a.Text("rawId"), ClientDataJSON: body.Text("clientDataJSON"), AttestationObject: body.Text("attestationObject")}, challenge)
				if err != nil {
					return nil
				}
				n, err := countCredentials(ctx, tx, o.id)
				if err != nil {
					return err
				}
				if n >= maxPasskeys {
					refused = refusedAs("TOO_MANY_PASSKEYS")
					return nil
				}
				known, err := adminreq.Exists(ctx, tx, "select 1 from admin_passkey_credential where rp_id = $1 and credential_id = $2 limit 1", rp.ID, v.ID)
				if err != nil {
					return err
				}
				if known {
					refused = refusedAs("CREDENTIAL_EXISTS")
					return nil
				}
				transports, device := []string{}, "singleDevice"
				for _, t := range body.List("transports") {
					transports = append(transports, t.(string))
				}
				if v.MultiDevice {
					device = "multiDevice"
				}
				if err := tx.QueryRow(ctx, `insert into admin_passkey_credential (admin_user_id, rp_id, credential_id, public_key, counter, transports, device_type, backed_up, aaguid, label, epoch)
				 values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11) returning `+summaryColumns, o.id, rp.ID, v.ID, v.PublicKey, v.Counter, transports, device, v.BackedUp, v.AAGUID, c.in.Text("label"), o.epoch).Scan(out.fields()...); err != nil {
					return err
				}
				refused = nil
				// The first strong factor of an account gets its one-time recovery codes now, and every other session is signed out.
				if !o.hasTOTP && n == 0 {
					if codes, err = s.newRecoveryCodes(ctx, tx, o.id); err != nil {
						return err
					}
					_, err = tx.Exec(ctx, "delete from session where admin_user_id = $1 and token_hash <> $2", o.id, sessionHash)
				}
				return err
			})
			if err != nil {
				return err
			}
		}
		s.dropNonce(c)
		if refused != nil {
			return raise(refused, http.StatusConflict)
		}
		if err := s.audit(c, "passkey_add", obj{kv("credential", out.ID), kv("label", c.in.Text("label"))}); err != nil {
			return err
		}
		j := out.json()
		if codes != nil {
			j.Add("recoveryCodes", codes)
		}
		return httpx.WriteJSON(w, http.StatusOK, j)
	})(w, r)
}

const recoveryAlphabet = "abcdefghijklmnopqrstuvwxyz234567"

// newRecoveryCodes replaces the account's recovery codes with ten new ones. Only a digest is kept. The caller holds the credential lock.
func (s *Service) newRecoveryCodes(ctx context.Context, tx *tenancy.Tx, adminID string) ([]string, error) {
	codes := make([]string, 10)
	for i := range codes {
		b := s.Random(ctx, "recovery", 16)
		var sb strings.Builder
		for j := 0; j < 16; j++ {
			sb.WriteByte(recoveryAlphabet[b[j]&31])
			if j%4 == 3 && j < 15 {
				sb.WriteByte('-')
			}
		}
		codes[i] = sb.String()
	}
	if _, err := tx.Exec(ctx, "delete from admin_recovery_code where admin_user_id = $1", adminID); err != nil {
		return nil, err
	}
	for _, code := range codes {
		plain := strings.ReplaceAll(code, "-", "")
		if _, err := tx.Exec(ctx, "insert into admin_recovery_code (admin_user_id, code_hash) values ($1, $2)", adminID, sha256hex("sellright-recovery:"+plain)); err != nil {
			return nil, err
		}
	}
	return codes, nil
}

var errLastFactor = errors.New("last second factor")

// Delete is DELETE /v1/admin/passkeys/{id}. It ends every unspent challenge and the step-up of every session of the account: a
// step-up earned with the removed passkey cannot enrol a successor.
func (s *Service) Delete(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("id", nil, true, func(c *call) error {
		if err := s.Auth.RequireStepUpEpoch(c.admin); err != nil {
			return err
		}
		found := false
		err := s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) error {
			found = false
			if err := lockCredentials(ctx, tx, c.admin.ID); err != nil {
				return err
			}
			o, err := lockOwner(ctx, tx, c.admin.ID)
			if err != nil || o == nil {
				return err
			}
			n, err := tx.Exec(ctx, "delete from admin_passkey_credential where id = $1 and admin_user_id = $2", c.id, o.id)
			if err != nil || n != 1 {
				return err
			}
			left, err := countCredentials(ctx, tx, o.id)
			if err != nil {
				return err
			}
			if !o.hasTOTP && left == 0 {
				if c.admin.TOTPRequired {
					return errLastFactor // the refusal rolls the deletion back
				}
				if _, err := tx.Exec(ctx, "delete from admin_recovery_code where admin_user_id = $1", o.id); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(ctx, "delete from admin_passkey_challenge where admin_user_id = $1 and consumed_at is null", o.id); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update session set step_up_at = null, step_up_epoch = null where admin_user_id = $1 and step_up_at is not null", o.id); err != nil {
				return err
			}
			found = true
			return nil
		})
		if errors.Is(err, errLastFactor) {
			return coded(http.StatusConflict, "LAST_SECOND_FACTOR", "", "two-factor authentication is required for your account — add another passkey or set up an authenticator app before removing this one")
		}
		if err != nil {
			return err
		}
		if !found {
			return refuse(http.StatusNotFound, "passkey not found")
		}
		if err := s.audit(c, "passkey_remove", obj{kv("credential", c.id)}); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true)})
	})(w, r)
}

// Rename is PATCH /v1/admin/passkeys/{id}.
func (s *Service) Rename(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("id", renameBody, true, func(c *call) error {
		var m summary
		err := s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "update admin_passkey_credential set label = $1 where id = $2 and admin_user_id = $3 returning "+summaryColumns, c.in.Text("label"), c.id, c.admin.ID).Scan(m.fields()...)
		})
		if tenancy.NoRows(err) {
			return refuse(http.StatusNotFound, "passkey not found")
		}
		if err != nil {
			return err
		}
		if err := s.audit(c, "passkey_rename", obj{kv("credential", c.id), kv("label", c.in.Text("label"))}); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, m.json())
	})(w, r)
}

// Review is POST /v1/admin/passkeys/review: after a password reset, keep exactly the listed passkeys.
func (s *Service) Review(w http.ResponseWriter, r *http.Request) error {
	return s.signed("", reviewBody, true, false, func(c *call) error {
		ctx := c.ctx()
		if !c.admin.PasskeyReviewRequired {
			return coded(http.StatusConflict, "NO_REVIEW_PENDING", "", "no passkey review is pending")
		}
		ip := s.ClientIP(r)
		retry, err := s.Limiter.ReserveAdminAuthAttempt(ctx, ip, c.admin.Email)
		if err != nil {
			return err
		}
		if retry > 0 {
			return rateLimited(retry)
		}
		var hash *string
		err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "select password_hash from admin_user where id = $1 limit 1", c.admin.ID).Scan(&hash)
		})
		if err != nil && !tenancy.NoRows(err) {
			return err
		}
		right := false
		if hash != nil && *hash != "" {
			right, err = s.passwords.Verify(ctx, c.in.Text("password"), *hash)
			if errors.Is(err, auth.ErrVerifyBusy) {
				return &httpx.Error{Status: http.StatusServiceUnavailable, Code: "BUSY", Message: "sign-in is busy — try again in a moment", RetryAfter: 2 * time.Second}
			}
			if err != nil {
				return err
			}
		}
		if !right {
			return coded(http.StatusUnauthorized, "INVALID_PASSWORD", "", "invalid password")
		}
		if err := s.Limiter.ClearAdminAuthFailures(ctx, ip, c.admin.Email); err != nil {
			return err
		}
		keep := adminreq.Texts(c.in.List("keep"))
		removed, ok := 0, false
		err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			removed, ok = 0, false
			if err := lockCredentials(ctx, tx, c.admin.ID); err != nil {
				return err
			}
			var current *string
			var totp bool
			var review bool
			err := tx.QueryRow(ctx, "select password_hash, coalesce(totp_secret, '') <> '', passkey_review_required from admin_user where id = $1 limit 1 for update", c.admin.ID).Scan(&current, &totp, &review)
			if tenancy.NoRows(err) || err == nil && (current == nil || *current != *hash || !review) {
				return nil
			}
			if err != nil {
				return err
			}
			mine, err := adminreq.Scan(ctx, tx, func(id *string) []any { return []any{id} }, "select id::text from admin_passkey_credential where admin_user_id = $1", c.admin.ID)
			if err != nil {
				return err
			}
			for _, id := range mine {
				if !contains(keep, id) {
					if _, err := tx.Exec(ctx, "delete from admin_passkey_credential where id = $1 and admin_user_id = $2", id, c.admin.ID); err != nil {
						return err
					}
					removed++
				}
			}
			if !totp && removed == len(mine) {
				if _, err := tx.Exec(ctx, "delete from admin_recovery_code where admin_user_id = $1", c.admin.ID); err != nil {
					return err
				}
			}
			ok = true
			_, err = tx.Exec(ctx, "update admin_user set passkey_review_required = false where id = $1", c.admin.ID)
			return err
		})
		if err != nil {
			return err
		}
		if !ok {
			return coded(http.StatusConflict, "CREDENTIAL_CHANGED", "", "your credentials changed meanwhile — sign in again")
		}
		if err := s.audit(c, "passkey_review", obj{kv("kept", len(keep)), kv("removed", removed)}); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true), kv("removed", removed)})
	})(w, r)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// StepUpOptions is POST /v1/admin/step-up/passkey/options.
func (s *Service) StepUpOptions(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("", anyObject, true, func(c *call) error {
		rp, err := s.relying("SellRight Admin")
		if err != nil {
			return err
		}
		sessionHash := sha256hex(c.token)
		if refused, err := s.sessionBudget(c, sessionHash); err != nil || refused != nil {
			return orRaise(err, refused, http.StatusUnauthorized)
		}
		var options requestOptions
		var nonce string
		var refused *refusal
		err = s.DB.WithoutStore(c.ctx(), func(ctx context.Context, tx *tenancy.Tx) error {
			refused = refusedAs("PASSKEY_INVALID")
			o, err := lockOwner(ctx, tx, c.admin.ID)
			if err != nil || o == nil {
				return err
			}
			if ok, err := s.lockLiveSession(ctx, tx, o.id, sessionHash, nil, 0); err != nil || !ok {
				return err
			}
			allow, err := ownCredentials(ctx, tx, o.id)
			if err != nil || len(allow) == 0 {
				return err
			}
			options = s.requestOptions(ctx, rp, descriptors(allow))
			nonce = s.b64(ctx, "nonce", 32)
			epoch := o.epoch
			refused = nil
			return s.insertChallenge(ctx, tx, "step_up", options.Challenge, rp.ID, nonce, &o.id, &sessionHash, &epoch)
		})
		if err != nil {
			return err
		}
		if refused != nil {
			return raise(refused, http.StatusUnauthorized)
		}
		s.keepNonce(c, nonce)
		return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
	})(w, r)
}

// StepUpVerify is POST /v1/admin/step-up/passkey/verify: step-up routes open for five minutes on this session.
func (s *Service) StepUpVerify(w http.ResponseWriter, r *http.Request) error {
	return s.signedIn("", stepUpBody, true, func(c *call) error {
		rp, err := s.relying("SellRight Admin")
		if err != nil {
			return err
		}
		sessionHash := sha256hex(c.token)
		refused, err := s.sessionBudget(c, sessionHash)
		if err != nil {
			return err
		}
		if refused == nil {
			refused = s.stepUp(c, rp, sessionHash, &err)
			if err != nil {
				return err
			}
		}
		s.dropNonce(c)
		if refused != nil {
			return raise(refused, http.StatusUnauthorized)
		}
		if err := s.audit(c, "step_up_verify", obj{kv("method", "passkey")}); err != nil {
			return err
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true)})
	})(w, r)
}

func (s *Service) stepUp(c *call, rp webauthn.RelyingParty, sessionHash string, fail *error) *refusal {
	invalid := refusedAs("PASSKEY_INVALID")
	challenge, nonce, id := challengeOf(c.in), auth.Cookie(c.r, auth.PasskeyNonceCookie), c.in.Object("response").Text("id")
	if challenge == "" || nonce == "" {
		return invalid
	}
	ctx := c.ctx()
	var rowID string
	err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select id::text from admin_passkey_credential where rp_id = $1 and credential_id = $2 and admin_user_id = $3 limit 1", rp.ID, id, c.admin.ID).Scan(&rowID)
	})
	if tenancy.NoRows(err) {
		return invalid
	}
	if err != nil {
		*fail = err
		return nil
	}
	out := invalid
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		out = invalid
		o, err := lockOwner(ctx, tx, c.admin.ID)
		if err != nil || o == nil {
			return err
		}
		if ok, err := s.lockLiveSession(ctx, tx, o.id, sessionHash, nil, 0); err != nil || !ok {
			return err
		}
		if ok, err := s.claim(ctx, tx, "step_up", challenge, rp.ID, nonce, o.id, sessionHash, o.epoch); err != nil || !ok {
			return err
		}
		cred, err := s.lockCredential(ctx, tx, rowID, o.id, o.epoch)
		if err != nil || cred == nil {
			return err
		}
		if ok, err := s.verifyAssertion(ctx, tx, rp, c.in, challenge, cred); err != nil || !ok {
			return err
		}
		out = nil
		_, err = tx.Exec(ctx, "update session set step_up_at = $1, step_up_epoch = $2 where token_hash = $3 and admin_user_id = $4", s.now(), o.epoch, sessionHash, o.id)
		return err
	})
	if err != nil {
		*fail = err
		return nil
	}
	return out
}
