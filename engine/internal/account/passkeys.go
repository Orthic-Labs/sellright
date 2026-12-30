package account

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/account/webauthn"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/ratelimit"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// Passkeys. Adding or removing one takes three steps: a proof (password, an existing passkey, or a mailed link), a grant, and
// one operation that spends the grant. Challenges and grants are rows used once, bound to the session, to the customer's
// security epoch and to the browser, which holds a nonce in a cookie.
//
// Every transaction locks the customer row first and reads the session without locking it. Budgets are spent before the
// transaction starts.

const (
	ceremonyLife       = 5 * time.Minute
	manageMinutes      = 15
	signInProofLife    = 5 * time.Minute
	signInProofWait    = 2 * time.Second // the most a sign-in waits for its proof
	maxPasskeys        = 10
	maxResponseField   = 16 * 1024
	quarter            = 15 * time.Minute
	ceremonyInvalidMsg = "passkey ceremony could not be completed — start again in this browser"
)

var errCeremony = httpx.NewError(http.StatusConflict, "CEREMONY_INVALID", ceremonyInvalidMsg)

func errPasskey() error {
	return fail(http.StatusUnauthorized, "PASSKEY_INVALID", "passkey could not be verified")
}

func errPasskeysOff() error {
	return fail(http.StatusNotFound, "FEATURE_DISABLED", "passkeys are not enabled on this installation")
}

var ipv4 = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$`)

// relyingParty derives the passkey scope from the store's configured storefront address: the host without "www.", and as
// origins that host with and without it.
func (s *Service) relyingParty(st *stores.Store) (webauthn.RelyingParty, error) {
	u, err := url.Parse(s.sender(st).StorefrontURL)
	if err != nil {
		return webauthn.RelyingParty{}, err
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if port != "" && !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
		port = ":" + port
	} else {
		port = ""
	}
	bare := strings.TrimPrefix(host, "www.")
	rp := webauthn.RelyingParty{ID: bare, Name: st.Name, Origins: []string{scheme + "://" + bare + port, scheme + "://www." + bare + port}}
	if bare == "localhost" || ipv4.MatchString(bare) || strings.Contains(bare, ":") {
		rp.Origins = []string{scheme + "://" + host + port}
	}
	return rp, nil
}

// userHandle is the opaque id an authenticator stores for a customer and returns at sign-in.
func userHandle(storeID, customerID string) string {
	sum := sha256.Sum256([]byte("sellright-customer:" + storeID + ":" + customerID))
	return webauthn.Encode(sum[:])
}

func (s *Service) budget(ctx context.Context, bucket, key string, window time.Duration, limit int) error {
	retry, err := s.Limiter.Backend().Consume(ctx, bucket, key, window, limit)
	if err == nil && retry > 0 {
		err = limited(retry)
	}
	return err
}

// ceremony is one request about passkeys.
type ceremony struct {
	s                       *Service
	w                       http.ResponseWriter
	r                       *http.Request
	st                      *stores.Store
	in                      *reqin.Object
	rp                      webauthn.RelyingParty
	customerID, sessionHash string
	nonce                   string // of this browser; "" when it has none
}

func (s *Service) ceremony(w http.ResponseWriter, r *http.Request, body reqin.Type) (*ceremony, error) {
	c := &ceremony{s: s, w: w, r: r, nonce: auth.Cookie(r, auth.PasskeyNonceCookie)}
	var err error
	if body != nil {
		if c.in, err = reqin.Body(r, body); err != nil {
			return nil, err
		}
	}
	if !s.cfg.Passkeys {
		return nil, errPasskeysOff()
	}
	if c.st, err = s.StoreFor(r); err != nil {
		return nil, err
	}
	c.rp, err = s.relyingParty(c.st)
	return c, err
}

// managed is ceremony for a signed-in customer.
func (s *Service) managed(w http.ResponseWriter, r *http.Request, body reqin.Type) (*ceremony, error) {
	c, err := s.ceremony(w, r, body)
	if err != nil {
		return nil, err
	}
	err = s.asCustomer(r, c.st, func(_ context.Context, _ *tenancy.Tx, me *auth.Customer) error {
		c.customerID, c.sessionHash = me.ID, hash(auth.CustomerToken(r))
		return nil
	})
	return c, err
}

func (c *ceremony) sessionBudget() error {
	return c.s.budget(c.r.Context(), "pk-shop-session", c.sessionHash, quarter, 20)
}

func (c *ceremony) keepNonce(nonce string, life time.Duration) {
	c.s.Auth.Config().SetPasskeyNonce(c.w, c.r, nonce, life.Seconds())
}

func (c *ceremony) dropNonce() { c.s.Auth.Config().ClearPasskeyNonce(c.w, c.r) }

// refuse forgets the browser's nonce with a refusal. A failure of the engine itself leaves it.
func (c *ceremony) refuse(err error) error {
	var known *httpx.Error
	if errors.As(err, &known) {
		c.dropNonce()
	}
	return err
}

// locked runs fn in one transaction that holds the customer row and has seen a live session and a proven address.
func (c *ceremony) locked(fn func(ctx context.Context, tx *tenancy.Tx, owner *row) error) error {
	return c.s.DB.WithStore(c.r.Context(), c.st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		owner, err := customer(ctx, tx, true, "id = $2", c.customerID)
		if err != nil {
			return err
		}
		if owner == nil || !owner.EmailVerified {
			return errCeremony
		}
		live, err := liveSession(ctx, tx, owner.ID, c.sessionHash)
		if err != nil {
			return err
		}
		if !live {
			return errCeremony
		}
		return fn(ctx, tx, owner)
	})
}

// open stores a challenge or grant. Only hashes of the secret and of the browser's nonce are kept.
func (c *ceremony) open(ctx context.Context, tx *tenancy.Tx, kind, secret string, owner *row, source, authorizing *string) (nonce string, err error) {
	nonce = newToken()
	var id, session *string
	var epoch *int64
	if owner != nil {
		id, session, epoch = &owner.ID, &c.sessionHash, &owner.epoch
	}
	_, err = tx.Exec(ctx, `INSERT INTO customer_passkey_challenge (challenge_hash, store_id, kind, rp_id, customer_id, session_hash, nonce_hash, grant_source, authorizing_credential_id, epoch, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`, hash(secret), c.st.ID, kind, c.rp.ID, id, session, hash(nonce), source, authorizing, epoch, now().Add(ceremonyLife))
	return nonce, err
}

// claim spends a challenge or grant if every binding matches, and returns the passkey that authorized it.
func (c *ceremony) claim(ctx context.Context, tx *tenancy.Tx, kind, secret string, owner *row) (ok bool, authorizing *string, err error) {
	bound, args := "customer_id IS NULL", []any{hash(secret), kind, c.rp.ID, c.st.ID, now(), hash(c.nonce)}
	if kind != "login" {
		bound, args = "customer_id = $7 AND session_hash = $8 AND epoch = $9", append(args, owner.ID, c.sessionHash, owner.epoch)
	}
	err = tx.QueryRow(ctx, `UPDATE customer_passkey_challenge SET consumed_at = $5 WHERE challenge_hash = $1 AND kind = $2 AND rp_id = $3 AND store_id = $4 AND consumed_at IS NULL
		AND expires_at > $5 AND nonce_hash = $6 AND `+bound+" RETURNING authorizing_credential_id::text", args...).Scan(&authorizing)
	if tenancy.NoRows(err) {
		return false, nil, nil
	}
	return err == nil, authorizing, err
}

func (c *ceremony) mintGrant(ctx context.Context, tx *tenancy.Tx, owner *row, source string, authorizing *string) (grant, nonce string, err error) {
	grant = newToken()
	nonce, err = c.open(ctx, tx, "grant", grant, owner, &source, authorizing)
	return grant, nonce, err
}

func (c *ceremony) answerGrant(grant, nonce string) error {
	c.keepNonce(nonce, ceremonyLife)
	return httpx.WriteJSON(c.w, http.StatusOK, struct {
		Grant string `json:"grant"`
	}{grant})
}

type descriptor struct {
	ID         string   `json:"id"`
	Transports []string `json:"transports"`
	Type       string   `json:"type"`
}

// passkeys lists the customer's credentials: row ids and what a browser needs to recognize them.
func passkeys(ctx context.Context, tx *tenancy.Tx, customerID string) (ids []string, list []descriptor, err error) {
	list = []descriptor{}
	rows, err := tx.Query(ctx, "SELECT id::text, credential_id, transports FROM customer_passkey_credential WHERE store_id = $1 AND customer_id = $2", tx.StoreID(), customerID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		id, d := "", descriptor{Type: "public-key"}
		if err := rows.Scan(&id, &d.ID, &d.Transports); err != nil {
			return nil, nil, err
		}
		if d.Transports == nil {
			d.Transports = []string{}
		}
		ids, list = append(ids, id), append(list, d)
	}
	return ids, list, rows.Err()
}

// checkAssertion verifies an assertion with the stored passkey and advances its counter. A passkey from before the last
// password reset or change is deleted instead; the caller's transaction keeps that deletion.
func (c *ceremony) checkAssertion(ctx context.Context, tx *tenancy.Tx, passkeyID string, owner *row, challenge string) (bool, error) {
	var store, customerID, credentialID string
	var key []byte
	var counter, epoch int64
	err := tx.QueryRow(ctx, "SELECT store_id::text, customer_id::text, credential_id, public_key, counter, epoch FROM customer_passkey_credential WHERE id = $1 LIMIT 1 FOR UPDATE", passkeyID).
		Scan(&store, &customerID, &credentialID, &key, &counter, &epoch)
	if tenancy.NoRows(err) || err == nil && (store != c.st.ID || customerID != owner.ID) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if epoch != owner.epoch {
		c.s.Log.Warn("passkey_invalidated", "surface", "shop", "storeId", store, "customerId", customerID, "credential", passkeyID, "epoch", epoch, "current", owner.epoch)
		_, err := tx.Exec(ctx, "DELETE FROM customer_passkey_credential WHERE id = $1", passkeyID)
		return false, err
	}
	a := c.in.Object("response")
	body := a.Object("response")
	if handle := userHandle(store, owner.ID); c.customerID == "" && body.Text("userHandle") != handle {
		return false, nil
	}
	next, err := webauthn.VerifyAssertion(c.rp, webauthn.Assertion{ID: a.Text("id"), RawID: a.Text("rawId"), ClientDataJSON: body.Text("clientDataJSON"),
		AuthenticatorData: body.Text("authenticatorData"), Signature: body.Text("signature")}, challenge, key, counter)
	if err != nil {
		return false, nil
	}
	n, err := tx.Exec(ctx, "UPDATE customer_passkey_credential SET counter = $3, last_used_at = $4 WHERE id = $1 AND counter = $2", passkeyID, counter, next, now())
	return n == 1, err
}

type requestOptions struct {
	RPID         string       `json:"rpId"`
	Challenge    string       `json:"challenge"`
	Allow        []descriptor `json:"allowCredentials"`
	Timeout      int          `json:"timeout"`
	Verification string       `json:"userVerification"`
}

func (c *ceremony) requestOptions(allow []descriptor) requestOptions {
	return requestOptions{c.rp.ID, newToken(), allow, 60000, "required"}
}

type optionsOut struct {
	Options any `json:"options"`
}

var (
	anyObject     = reqin.Shape()
	responseField = reqin.String(reqin.Max(maxResponseField))
	credentialID  = reqin.String(reqin.Min(1), reqin.Max(1024))
	grantField    = reqin.Field{Name: "grant", Type: reqin.String(reqin.Min(20), reqin.Max(256))}
	assertionBody = reqin.Shape(reqin.Field{Name: "response", Type: browserResponse(reqin.Field{Name: "clientDataJSON", Type: responseField}, reqin.Field{Name: "authenticatorData", Type: responseField},
		reqin.Field{Name: "signature", Type: responseField}, reqin.Field{Name: "userHandle", Type: reqin.Optional(responseField)})})
	attestationBody = reqin.Shape(reqin.Field{Name: "response", Type: browserResponse(reqin.Field{Name: "clientDataJSON", Type: responseField}, reqin.Field{Name: "attestationObject", Type: responseField},
		reqin.Field{Name: "transports", Type: reqin.Optional(reqin.Array(reqin.String(reqin.Max(32)), reqin.Max(8)))})},
		reqin.Field{Name: "label", Type: reqin.String(reqin.Trim(), reqin.Min(1), reqin.Max(64))})
)

func browserResponse(fields ...reqin.Field) reqin.Type {
	return reqin.Shape(reqin.Field{Name: "id", Type: credentialID}, reqin.Field{Name: "rawId", Type: credentialID}, reqin.Field{Name: "type", Type: reqin.Literal("public-key")},
		reqin.Field{Name: "response", Type: reqin.Shape(fields...)}, reqin.Field{Name: "clientExtensionResults", Type: reqin.Optional(reqin.Record(reqin.String(), reqin.Any()))},
		reqin.Field{Name: "authenticatorAttachment", Type: reqin.Optional(reqin.String(reqin.Max(32)))})
}

// challenge is what the browser signed, or "".
func (c *ceremony) challenge() string {
	return webauthn.Challenge(c.in.Object("response").Object("response").Text("clientDataJSON"), maxResponseField)
}

// PasskeyLoginOptions is POST /v1/shop/auth/passkey/login/options.
func (s *Service) PasskeyLoginOptions(w http.ResponseWriter, r *http.Request) error {
	c, err := s.ceremony(w, r, anyObject)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := s.budget(r.Context(), "pk-shop-options", c.st.ID+"|"+ratelimit.IPKey(s.ClientIP(r)), quarter, 60); err != nil {
		return err
	}
	options, nonce := c.requestOptions([]descriptor{}), ""
	if err := s.DB.WithStore(r.Context(), c.st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		nonce, err = c.open(ctx, tx, "login", options.Challenge, nil, nil, nil)
		return err
	}); err != nil {
		return err
	}
	c.keepNonce(nonce, ceremonyLife)
	return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
}

// PasskeyLogin is POST /v1/shop/auth/passkey/login/verify. Every refusal reads the same, an unproven address included.
func (s *Service) PasskeyLogin(w http.ResponseWriter, r *http.Request) error {
	c, err := s.ceremony(w, r, assertionBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	in, err := c.login()
	if err != nil {
		return c.refuse(err)
	}
	c.dropNonce()
	return s.welcome(w, r, c.st, in)
}

func (c *ceremony) login() (out *signedIn, err error) {
	s, ctx, id := c.s, c.r.Context(), c.in.Object("response").Text("id")
	if err := s.budget(ctx, "pk-shop-verify", c.st.ID+"|"+ratelimit.IPKey(s.ClientIP(c.r)), quarter, 30); err != nil {
		return nil, err
	}
	challenge := c.challenge()
	if challenge == "" || c.nonce == "" {
		return nil, errPasskey()
	}
	var passkeyID, ownerID string
	err = s.DB.WithStore(ctx, c.st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "SELECT id::text, customer_id::text FROM customer_passkey_credential WHERE store_id = $1 AND rp_id = $2 AND credential_id = $3 LIMIT 1", c.st.ID, c.rp.ID, id).Scan(&passkeyID, &ownerID)
	})
	if tenancy.NoRows(err) {
		return nil, errPasskey()
	}
	if err != nil {
		return nil, err
	}
	if err := s.budget(ctx, "pk-shop-cred", c.st.ID+"|"+hash(id), time.Hour, 10); err != nil {
		return nil, err
	}
	err = s.DB.WithStore(ctx, c.st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		out = nil
		owner, err := customer(ctx, tx, true, "id = $2", ownerID)
		if err != nil || owner == nil {
			return err
		}
		if ok, _, err := c.claim(ctx, tx, "login", challenge, nil); err != nil || !ok {
			return err
		}
		if ok, err := c.checkAssertion(ctx, tx, passkeyID, owner, challenge); err != nil || !ok || !owner.EmailVerified {
			return err
		}
		out, err = s.signIn(ctx, tx, c.st, owner.customerOut)
		return err
	})
	if err == nil && out == nil {
		err = errPasskey()
	}
	return out, err
}

var passwordBody = reqin.Shape(reqin.Field{Name: "password", Type: reqin.String(reqin.Min(1), reqin.Max(256))})

// PasskeyGrantByPassword is POST /v1/shop/auth/passkey/grant/password.
func (s *Service) PasskeyGrantByPassword(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, passwordBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := c.sessionBudget(); err != nil {
		return err
	}
	var current *row
	if err := s.DB.WithStore(r.Context(), c.st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		current, err = customer(ctx, tx, false, "id = $2", c.customerID)
		return err
	}); err != nil {
		return err
	}
	if current == nil {
		return errCeremony
	}
	right, err := s.verifyPassword(r.Context(), c.in.Text("password"), current.hash)
	if err != nil {
		return err
	}
	if !right {
		return errCeremony
	}
	var grant, nonce string
	if err := c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) (err error) {
		if owner.hash == nil || *owner.hash != *current.hash {
			return errCeremony
		}
		grant, nonce, err = c.mintGrant(ctx, tx, owner, "password", nil)
		return err
	}); err != nil {
		return err
	}
	return c.answerGrant(grant, nonce)
}

// PasskeyManageOptions is POST /v1/shop/auth/passkey/manage/options.
func (s *Service) PasskeyManageOptions(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, anyObject)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := c.sessionBudget(); err != nil {
		return err
	}
	var options requestOptions
	var nonce string
	if err := c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		_, allow, err := passkeys(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		if len(allow) == 0 {
			return errCeremony
		}
		options = c.requestOptions(allow)
		nonce, err = c.open(ctx, tx, "manage", options.Challenge, owner, nil, nil)
		return err
	}); err != nil {
		return err
	}
	c.keepNonce(nonce, ceremonyLife)
	return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
}

// PasskeyManage is POST /v1/shop/auth/passkey/manage/verify.
func (s *Service) PasskeyManage(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, assertionBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	grant, nonce, err := c.manage()
	if err != nil {
		return c.refuse(err)
	}
	return c.answerGrant(grant, nonce)
}

func (c *ceremony) manage() (grant, nonce string, err error) {
	if err := c.sessionBudget(); err != nil {
		return "", "", err
	}
	challenge := c.challenge()
	if challenge == "" || c.nonce == "" {
		return "", "", errCeremony
	}
	refused := false // not an error: a refused transaction still commits what it spent
	err = c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		refused = true
		var passkeyID string
		err := tx.QueryRow(ctx, "SELECT id::text FROM customer_passkey_credential WHERE store_id = $1 AND rp_id = $2 AND credential_id = $3 AND customer_id = $4 LIMIT 1", c.st.ID, c.rp.ID,
			c.in.Object("response").Text("id"), owner.ID).Scan(&passkeyID)
		if tenancy.NoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ok, _, err := c.claim(ctx, tx, "manage", challenge, owner); err != nil || !ok {
			return err
		}
		if ok, err := c.checkAssertion(ctx, tx, passkeyID, owner, challenge); err != nil || !ok {
			return err
		}
		refused = false
		grant, nonce, err = c.mintGrant(ctx, tx, owner, "passkey", &passkeyID)
		return err
	})
	if err == nil && refused {
		err = errCeremony
	}
	return grant, nonce, err
}

// PasskeyRequestLink is POST /v1/shop/auth/passkey/grant/request, for accounts with neither a password nor a passkey. The
// answer does not say whether a mail went out.
func (s *Service) PasskeyRequestLink(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, anyObject)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := c.sessionBudget(); err != nil {
		return err
	}
	if err := s.budget(r.Context(), "pk-shop-mail", c.st.ID+"|"+c.customerID, time.Hour, 3); err != nil {
		return err
	}
	nonce := newToken()
	if err := c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		if able, err := mailboxOnly(ctx, tx, owner); err != nil || !able {
			return err
		}
		raw := newToken()
		if _, err := tx.Exec(ctx, `INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at, payload)
			VALUES ($1, $2, 'passkey_manage', $3, $4, jsonb_build_object('sessionHash', $5::text, 'nonceHash', $6::text, 'epoch', $7::int))`,
			c.st.ID, owner.ID, hash(raw), now().Add(manageMinutes*time.Minute), c.sessionHash, hash(nonce), owner.epoch); err != nil {
			return err
		}
		from := s.sender(c.st)
		return from.Send(ctx, tx, "passkey_manage", owner.Email, "", from.PasskeyManage(from.StorefrontURL+"/account/passkeys/confirm?token="+raw, manageMinutes))
	}); err != nil {
		return err
	}
	c.keepNonce(nonce, manageMinutes*time.Minute)
	return httpx.WriteJSON(w, http.StatusAccepted, done{true})
}

// welcomeProven is welcome for a sign-in that has just shown who this is without a password (a provider or the mailbox).
func (s *Service) welcomeProven(w http.ResponseWriter, r *http.Request, st *stores.Store, in *signedIn) error {
	s.offerProof(w, r, st, in)
	return s.welcome(w, r, st, in)
}

// offerProof gives an account without a passkey a one-time proof to add one: a passkey_manage token like the mailed one,
// bound to the new session, this browser and the security epoch, and marked as made by a sign-in. It runs after the
// sign-in's transaction, so that a failure costs the offer and nothing else.
func (s *Service) offerProof(w http.ResponseWriter, r *http.Request, st *stores.Store, in *signedIn) {
	if !s.cfg.Passkeys {
		return
	}
	if _, err := s.relyingParty(st); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), signInProofWait)
	defer cancel()
	raw, nonce := newToken(), newToken()
	var made int64
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
		made, err = tx.Exec(ctx, `INSERT INTO customer_token (store_id, customer_id, kind, token_hash, expires_at, payload)
			SELECT c.store_id, c.id, 'passkey_manage', $3, $4, jsonb_build_object('sessionHash', $5::text, 'nonceHash', $6::text, 'epoch', c.security_epoch, 'signIn', true)
			FROM customer c WHERE c.store_id = $1 AND c.id = $2 AND c.email_verified
			AND NOT EXISTS (SELECT 1 FROM customer_passkey_credential p WHERE p.store_id = $1 AND p.customer_id = c.id)`,
			st.ID, in.Customer.ID, hash(raw), now().Add(signInProofLife), hash(in.Token), hash(nonce))
		return err
	}); err != nil {
		s.Log.Warn("passkey_proof_not_made", "storeId", st.ID, "err", err)
		return
	}
	if made == 1 {
		in.PasskeyProof = raw
		s.Auth.Config().SetPasskeyNonce(w, r, nonce, signInProofLife.Seconds())
	}
}

// mailboxOnly reports an account whose only proof is its mailbox.
func mailboxOnly(ctx context.Context, tx *tenancy.Tx, owner *row) (bool, error) {
	if owner.hash != nil && *owner.hash != "" {
		return false, nil
	}
	ids, _, err := passkeys(ctx, tx, owner.ID)
	return len(ids) == 0, err
}

// PasskeyConfirmLink is POST /v1/shop/auth/passkey/grant/confirm: same session, same browser. It spends a mailed token, or
// the proof a sign-in handed out. Neither counts once the account has a passkey; a mailed one not with a password either.
func (s *Service) PasskeyConfirmLink(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, tokenBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := c.sessionBudget(); err != nil {
		return c.refuse(err)
	}
	if c.nonce == "" {
		return c.refuse(errCeremony)
	}
	var grant, nonce string
	if err := c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		ids, _, err := passkeys(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		if len(ids) > 0 {
			return errCeremony
		}
		password := owner.hash != nil && *owner.hash != ""
		n, err := tx.Exec(ctx, `UPDATE customer_token SET used_at = $4 WHERE token_hash = $1 AND kind = 'passkey_manage' AND store_id = $2 AND customer_id = $3 AND used_at IS NULL AND expires_at > $4
			AND payload ->> 'sessionHash' = $5 AND payload ->> 'nonceHash' = $6 AND (payload ->> 'epoch')::int = $7
			AND (NOT $8::boolean OR payload -> 'signIn' = 'true'::jsonb)`, hash(c.in.Text("token")), c.st.ID, owner.ID, now(), c.sessionHash, hash(c.nonce), owner.epoch, password)
		if err != nil {
			return err
		}
		if n != 1 {
			return errCeremony
		}
		grant, nonce, err = c.mintGrant(ctx, tx, owner, "mailbox", nil)
		return err
	}); err != nil {
		return c.refuse(err)
	}
	return c.answerGrant(grant, nonce)
}

type creationOptions struct {
	Challenge string `json:"challenge"`
	RP        struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	} `json:"rp"`
	User struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"user"`
	Params      []keyParam   `json:"pubKeyCredParams"`
	Timeout     int          `json:"timeout"`
	Attestation string       `json:"attestation"`
	Exclude     []descriptor `json:"excludeCredentials"`
	Selection   struct {
		ResidentKey  string `json:"residentKey"`
		Verification string `json:"userVerification"`
		Required     bool   `json:"requireResidentKey"`
	} `json:"authenticatorSelection"`
	Extensions struct {
		CredProps bool `json:"credProps"`
	} `json:"extensions"`
	Hints []string `json:"hints"`
}

type keyParam struct {
	Alg  int64  `json:"alg"`
	Type string `json:"type"`
}

// PasskeyRegisterOptions is POST /v1/shop/auth/passkey/register/options. It spends the grant.
func (s *Service) PasskeyRegisterOptions(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, reqin.Shape(grantField))
	if err != nil {
		return reqin.Answer(w, err)
	}
	options, nonce, err := c.registerOptions()
	if err != nil {
		return c.refuse(err)
	}
	c.keepNonce(nonce, ceremonyLife)
	return httpx.WriteJSON(w, http.StatusOK, optionsOut{options})
}

func errTooMany() error {
	return fail(http.StatusConflict, "TOO_MANY_PASSKEYS", "this account already has the maximum number of passkeys")
}

func (c *ceremony) registerOptions() (o creationOptions, nonce string, err error) {
	if err := c.sessionBudget(); err != nil {
		return o, "", err
	}
	if c.nonce == "" {
		return o, "", errCeremony
	}
	var refusal error // the grant stays spent
	err = c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		refusal = errCeremony
		ok, authorizing, err := c.claim(ctx, tx, "grant", c.in.Text("grant"), owner)
		if err != nil || !ok {
			return err
		}
		_, exclude, err := passkeys(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		if len(exclude) >= maxPasskeys {
			refusal = errTooMany()
			return nil
		}
		refusal = nil
		o = creationOptions{Challenge: newToken(), Timeout: 60000, Attestation: "none", Exclude: exclude, Hints: []string{}}
		o.RP.Name, o.RP.ID = c.rp.Name, c.rp.ID
		o.User.ID, o.User.Name = userHandle(c.st.ID, owner.ID), owner.Email
		for _, alg := range webauthn.Algorithms() {
			o.Params = append(o.Params, keyParam{alg, "public-key"})
		}
		o.Selection.ResidentKey, o.Selection.Verification, o.Selection.Required = "required", "required", true
		o.Extensions.CredProps = true
		nonce, err = c.open(ctx, tx, "register", o.Challenge, owner, nil, authorizing)
		return err
	})
	if err == nil {
		err = refusal
	}
	return o, nonce, err
}

type passkeyOut struct {
	ID         string  `json:"id"`
	Label      string  `json:"label"`
	DeviceType string  `json:"deviceType"`
	BackedUp   bool    `json:"backedUp"`
	CreatedAt  string  `json:"createdAt"`
	LastUsedAt *string `json:"lastUsedAt"`
}

func scanPasskey(scan func(...any) error) (p passkeyOut, err error) {
	var created time.Time
	var used *time.Time
	err = scan(&p.ID, &p.Label, &p.DeviceType, &p.BackedUp, &created, &used)
	p.CreatedAt, p.LastUsedAt = jsval.ISO(created), jsval.ISOOrNil(used)
	return p, err
}

const passkeyColumns = "id::text, label, device_type, backed_up, created_at, last_used_at"

// PasskeyRegister is POST /v1/shop/auth/passkey/register/verify.
func (s *Service) PasskeyRegister(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, attestationBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	p, err := c.register()
	if err != nil {
		return c.refuse(err)
	}
	c.dropNonce()
	return httpx.WriteJSON(w, http.StatusOK, p)
}

func (c *ceremony) register() (p passkeyOut, err error) {
	if err := c.sessionBudget(); err != nil {
		return p, err
	}
	challenge := c.challenge()
	if challenge == "" || c.nonce == "" {
		return p, errCeremony
	}
	var refusal error // the challenge stays spent
	err = c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		refusal = errCeremony
		if ok, _, err := c.claim(ctx, tx, "register", challenge, owner); err != nil || !ok {
			return err
		}
		a := c.in.Object("response")
		body := a.Object("response")
		v, err := webauthn.VerifyRegistration(c.rp, webauthn.Registration{ID: a.Text("id"), RawID: a.Text("rawId"), ClientDataJSON: body.Text("clientDataJSON"), AttestationObject: body.Text("attestationObject")}, challenge)
		if err != nil {
			return nil
		}
		ids, _, err := passkeys(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		if len(ids) >= maxPasskeys {
			refusal = errTooMany()
			return nil
		}
		var known bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM customer_passkey_credential WHERE store_id = $1 AND rp_id = $2 AND credential_id = $3)", c.st.ID, c.rp.ID, v.ID).Scan(&known); err != nil {
			return err
		}
		if known {
			refusal = fail(http.StatusConflict, "CREDENTIAL_EXISTS", "this passkey is already registered")
			return nil
		}
		transports, device := []string{}, "singleDevice"
		for _, t := range body.List("transports") {
			transports = append(transports, t.(string))
		}
		if v.MultiDevice {
			device = "multiDevice"
		}
		if p, err = scanPasskey(tx.QueryRow(ctx, `INSERT INTO customer_passkey_credential (store_id, customer_id, rp_id, credential_id, public_key, counter, transports, device_type, backed_up, aaguid, label, epoch)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12) RETURNING `+passkeyColumns, c.st.ID, owner.ID, c.rp.ID, v.ID, v.PublicKey, v.Counter, transports, device, v.BackedUp, v.AAGUID,
			c.in.Text("label"), owner.epoch).Scan); err != nil {
			return err
		}
		refusal = nil
		if err := burn(ctx, tx, owner.ID, "passkey_manage"); err != nil { // the mailbox alone no longer suffices
			return err
		}
		if len(ids) > 0 {
			return nil
		}
		return dropPending(ctx, tx, owner.ID)
	})
	if err == nil {
		err = refusal
	}
	return p, err
}

// dropPending deletes the customer's unspent challenges and grants.
func dropPending(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	_, err := tx.Exec(ctx, "DELETE FROM customer_passkey_challenge WHERE store_id = $1 AND customer_id = $2 AND consumed_at IS NULL", tx.StoreID(), customerID)
	return err
}

func endPending(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	if err := dropPending(ctx, tx, customerID); err != nil {
		return err
	}
	return burn(ctx, tx, customerID, "passkey_manage")
}

// deletePasskeys ends every passkey and pending authorization after a password reset or change.
func deletePasskeys(ctx context.Context, tx *tenancy.Tx, customerID string) error {
	if err := endPending(ctx, tx, customerID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, "DELETE FROM customer_passkey_credential WHERE store_id = $1 AND customer_id = $2", tx.StoreID(), customerID)
	return err
}

// Passkeys is GET /v1/shop/account/passkeys.
func (s *Service) Passkeys(w http.ResponseWriter, r *http.Request) error {
	c, err := s.managed(w, r, nil)
	if err != nil {
		return err
	}
	items := []passkeyOut{}
	if err := s.DB.WithStore(r.Context(), c.st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		rows, err := tx.Query(ctx, "SELECT "+passkeyColumns+" FROM customer_passkey_credential WHERE store_id = $1 AND customer_id = $2 ORDER BY created_at", c.st.ID, c.customerID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			p, err := scanPasskey(rows.Scan)
			if err != nil {
				return err
			}
			items = append(items, p)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, itemsOut[passkeyOut]{items})
}

type itemsOut[T any] struct {
	Items []T `json:"items"`
}

// DeletePasskey is DELETE /v1/shop/account/passkeys/{id}. The last passkey stays if the account could not be opened without
// it.
func (s *Service) DeletePasskey(w http.ResponseWriter, r *http.Request) error {
	id, err := reqin.Param(r, "id", reqin.String(reqin.UUID()))
	if err != nil {
		return reqin.Answer(w, err)
	}
	c, err := s.managed(w, r, reqin.Shape(grantField))
	if err != nil {
		return reqin.Answer(w, err)
	}
	if err := c.remove(id); err != nil {
		return c.refuse(err)
	}
	c.dropNonce()
	return httpx.WriteJSON(w, http.StatusOK, done{true})
}

func (c *ceremony) remove(id string) error {
	if err := c.sessionBudget(); err != nil {
		return err
	}
	if c.nonce == "" {
		return errCeremony
	}
	var refusal error // the grant stays spent
	err := c.locked(func(ctx context.Context, tx *tenancy.Tx, owner *row) error {
		refusal = errCeremony
		if ok, _, err := c.claim(ctx, tx, "grant", c.in.Text("grant"), owner); err != nil || !ok {
			return err
		}
		ids, _, err := passkeys(ctx, tx, owner.ID)
		if err != nil {
			return err
		}
		mine := false
		for _, own := range ids {
			mine = mine || own == id // the exact spelling, as in the source
		}
		if !mine {
			return nil
		}
		set := func(p *string) bool { return p != nil && *p != "" }
		if len(ids) == 1 && !set(owner.hash) && !set(owner.google) && !set(owner.apple) && !c.s.magicPolicy(c.st.Config).enabled {
			refusal = fail(http.StatusConflict, "NO_RECOVERY_PATH", "add a password or another sign-in method before removing your last passkey")
			return nil
		}
		refusal = nil
		if _, err := tx.Exec(ctx, "DELETE FROM customer_passkey_credential WHERE store_id = $1 AND id = $2 AND customer_id = $3", c.st.ID, id, owner.ID); err != nil {
			return err
		}
		return endPending(ctx, tx, owner.ID)
	})
	if err == nil {
		err = refusal
	}
	return err
}
