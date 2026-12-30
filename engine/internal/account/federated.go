package account

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
	"github.com/Orthic-Labs/sellright/engine/internal/jsonx"
	"github.com/Orthic-Labs/sellright/engine/internal/stores"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// identity is what Google or Apple vouches for.
type identity struct {
	provider            provider
	subject             string
	email               string // "" when Apple withheld it
	verified            bool
	firstName, lastName *string
	domain              string // Google Workspace domain
	relay               bool   // Apple says the address is a Hide My Email one
	nonce               string // the token's own claim
}

type provider string

const (
	google provider = "google"
	apple  provider = "apple"
)

func (p provider) title() string {
	if p == google {
		return "Google"
	}
	return "Apple"
}

func (p provider) column() string {
	if p == google {
		return "google_sub"
	}
	return "apple_user_id"
}

func domainOf(email string) string {
	if at := strings.LastIndexByte(email, '@'); at > 0 {
		return jsnum.Lower(jsnum.Trim(email[at+1:]))
	}
	return ""
}

// authoritative reports whether the provider itself runs the mailbox. For any other address "verified" only says that this
// person once held it, and a reassigned address must not open its new owner's account.
func (i identity) authoritative() bool {
	d := domainOf(i.email)
	if !i.verified || d == "" {
		return false
	}
	if i.provider == google {
		return d == "gmail.com" || d == "googlemail.com" || d == i.domain
	}
	return slices.Contains([]string{"privaterelay.appleid.com", "icloud.com", "me.com", "mac.com"}, d)
}

// relayed reports a Hide My Email address. It was made for this app alone, so it never finds an existing account.
func (i identity) relayed() bool { return i.relay || domainOf(i.email) == "privaterelay.appleid.com" }

func (s *Service) fetch(ctx context.Context, u string) (status int, body []byte, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, nil, err
	}
	res, err := s.HTTP.Do(req)
	if err != nil {
		return 0, nil, errors.New("identity provider unreachable") // the URL holds the credential
	}
	defer res.Body.Close()
	body, err = io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return res.StatusCode, body, err
}

const (
	appleKeysURL  = "https://appleid.apple.com/auth/keys"
	googleKeysURL = "https://www.googleapis.com/oauth2/v3/certs"
	appleIssuer   = "https://appleid.apple.com"
	unknownKeyGap = 5 * time.Minute  // between downloads made for a key id the cache does not have
	failedKeyGap  = 10 * time.Second // between downloads after one that failed
)

type signingKey struct {
	Kid, Use, N, E string
}

// keyCache holds one issuer's signing keys, which rotate rarely, for an hour. With careful set, a key id it does not have
// downloads them again and a failed download is not retried at once; both are rationed, because anybody can make up a token.
type keyCache struct {
	mu      sync.Mutex
	careful bool
	at      time.Time // of keys
	tried   time.Time // the last download, good or not
	err     error     // of that download
	keys    []signingKey
}

// key is the signing key of that id, nil when the issuer has none. An error means the keys could not be had.
func (s *Service) key(ctx context.Context, c *keyCache, url, kid string) (*signingKey, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	find := func() *signingKey {
		if at := slices.IndexFunc(c.keys, func(k signingKey) bool { return k.Kid == kid && k.Use == "sig" }); at >= 0 {
			return &c.keys[at]
		}
		return nil
	}
	fresh := c.keys != nil && time.Since(c.at) < time.Hour
	if fresh {
		if k := find(); k != nil || !c.careful {
			return k, nil
		}
	}
	if c.careful {
		gap := failedKeyGap
		if fresh && c.err == nil {
			gap = unknownKeyGap
		}
		if (fresh || c.err != nil) && time.Since(c.tried) < gap {
			return nil, c.err
		}
	}
	// One shopper who hangs up must not leave a failure behind for the next.
	status, body, err := s.fetch(context.WithoutCancel(ctx), url)
	var set struct{ Keys []signingKey }
	if err == nil && (status/100 != 2 || json.Unmarshal(body, &set) != nil || set.Keys == nil) {
		err = errors.New("signing keys unavailable")
	}
	c.tried, c.err = time.Now(), err
	if err != nil {
		return nil, err
	}
	c.at, c.keys = c.tried, set.Keys
	return find(), nil
}

// verifyJWT checks an RS256 token: algorithm, the claims ours accepts, subject, expiry and signature. nil claims are a
// refusal of whatever kind; an error means the issuer's keys could not be had. ours runs first, so that a token made for
// somebody else costs no download.
func (s *Service) verifyJWT(ctx context.Context, token string, c *keyCache, url string, ours func(claims any) bool) (any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, nil
	}
	decode := func(part string) (any, bool) {
		b, err := base64.RawURLEncoding.DecodeString(part)
		return jsval.Parse(b), err == nil
	}
	header, ok1 := decode(parts[0])
	claims, ok2 := decode(parts[1])
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	kid := claim(header, "kid")
	exp, _ := jsval.Get(claims, "exp").(float64)
	if !ok1 || !ok2 || err != nil || claim(header, "alg") != "RS256" || kid == "" || !ours(claims) || claim(claims, "sub") == "" || exp <= float64(time.Now().Unix()) {
		return nil, nil
	}
	k, err := s.key(ctx, c, url, kid)
	if err != nil || k == nil {
		return nil, err
	}
	n, err1 := base64.RawURLEncoding.DecodeString(k.N)
	e, err2 := base64.RawURLEncoding.DecodeString(k.E)
	exponent := new(big.Int).SetBytes(e)
	if err1 != nil || err2 != nil || !exponent.IsInt64() || exponent.Int64() > 1<<31-1 {
		return nil, nil
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(&rsa.PublicKey{N: new(big.Int).SetBytes(n), E: int(exponent.Int64())}, crypto.SHA256, sum[:], sig) != nil {
		return nil, nil
	}
	return claims, nil
}

// claim is a text member of a token's header or claims, "" when it is anything else.
func claim(v any, k string) string {
	t, _ := jsval.Text(jsval.Get(v, k))
	return t
}

func flag(v any) bool { return v == true || v == "true" }

// verifyGoogle checks an ID token made for the store's client id; nil is a refusal.
func (s *Service) verifyGoogle(ctx context.Context, credential, clientID string) (*identity, error) {
	p, err := s.verifyJWT(ctx, credential, &s.google, googleKeysURL, func(p any) bool {
		iss := claim(p, "iss")
		return (iss == "https://accounts.google.com" || iss == "accounts.google.com") && clientID != "" && claim(p, "aud") == clientID && claim(p, "email") != ""
	})
	if err != nil { // Google's outage, not a bad token
		return nil, fail(http.StatusBadGateway, "UPSTREAM_UNAVAILABLE", "Google sign-in is not answering — try again in a moment")
	}
	if p == nil {
		return nil, nil
	}
	i := &identity{provider: google, subject: claim(p, "sub"), email: auth.NormalizeEmail(claim(p, "email")), verified: flag(jsval.Get(p, "email_verified")), nonce: claim(p, "nonce")}
	i.domain = jsnum.Lower(jsnum.Trim(claim(p, "hd")))
	for k, to := range map[string]**string{"given_name": &i.firstName, "family_name": &i.lastName} {
		if t, ok := jsval.Text(jsval.Get(p, k)); ok {
			*to = &t
		}
	}
	return i, nil
}

// verifyApple checks an identity token against the store's audiences. nil is a refusal of whatever kind.
func (s *Service) verifyApple(ctx context.Context, token string, audiences []string) *identity {
	p, err := s.verifyJWT(ctx, token, &s.apple, appleKeysURL, func(p any) bool {
		return claim(p, "iss") == appleIssuer && slices.Contains(audiences, claim(p, "aud"))
	})
	if err != nil || p == nil {
		return nil
	}
	return &identity{provider: apple, subject: claim(p, "sub"), email: claim(p, "email"), verified: flag(jsval.Get(p, "email_verified")), relay: flag(jsval.Get(p, "is_private_email")), nonce: claim(p, "nonce")}
}

// appleAudiences are the client ids a token may be made for, from configuration only. false in the store's config turns
// Apple off for that store.
func (s *Service) appleAudiences(config json.RawMessage) []string {
	v := storeAuth(config, "appleClientId")
	if v == false {
		return nil
	}
	var ids []any
	switch x := v.(type) {
	case []any:
		ids = slices.Clone(x)
	case string:
		ids = []any{x}
	}
	if t, ok := jsval.Trimmed(storeAuth(config, "appleServicesId")); ok {
		ids = append(ids, t)
	}
	if len(ids) == 0 {
		return splitList(s.cfg.AppleClientIDs)
	}
	var out []string
	for _, id := range ids {
		if t := jsnum.Trim(jsval.String(id)); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// ── the mailed confirmation link ──

const linkLife = 30 * time.Minute

// linkClaims is the signed content of a confirmation link, in the field order of the other engine. The link works only in
// the browser that started, which holds the nonce, and once.
type linkClaims struct {
	V         int     `json:"v"`
	Provider  string  `json:"p"`
	Store     string  `json:"st"`
	Subject   string  `json:"sub"`
	Email     string  `json:"em"`
	FirstName *string `json:"fn"`
	LastName  *string `json:"ln"`
	NonceHash string  `json:"nh"`
	ID        string  `json:"jti"`
	Expires   int64   `json:"exp"`
}

func (s *Service) signLink(body string) string {
	m := hmac.New(sha256.New, s.linkKey)
	m.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func (s *Service) newLink(st *stores.Store, i *identity, nonce string) (string, error) {
	b, err := jsonx.Marshal(linkClaims{1, string(i.provider), st.ID, i.subject, i.email, i.firstName, i.lastName, hash(nonce), base64.RawURLEncoding.EncodeToString(random(16)), now().Add(linkLife).UnixMilli()})
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(b)
	return body + "." + s.signLink(body), nil
}

// readLink returns nil unless the signature, store, provider and expiry are right.
func (s *Service) readLink(token, storeID string) *linkClaims {
	body, sig, ok := strings.Cut(token, ".")
	if !ok || body == "" || s.linkKey == nil || subtle.ConstantTimeCompare([]byte(sig), []byte(s.signLink(body))) != 1 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(body)
	var c linkClaims
	if err != nil || json.Unmarshal(raw, &c) != nil || c.V != 1 || c.Store != storeID || c.Provider != string(google) && c.Provider != string(apple) || c.Subject == "" || c.Email == "" ||
		c.ID == "" || c.Expires <= time.Now().UnixMilli() {
		return nil
	}
	return &c
}

// ── sign-in ──

// outcome is a finished federated sign-in: in, or a refusal.
type outcome struct {
	in      *signedIn
	refusal *httpx.Error
}

func errUnproven() *httpx.Error {
	return httpx.NewError(http.StatusConflict, "EMAIL_TAKEN_UNVERIFIED", "an account with this email already exists — sign in with your password and verify your email first")
}

func errNotLinkable() *httpx.Error {
	return httpx.NewError(http.StatusConflict, "EMAIL_TAKEN", "an account with this email already exists — sign in with your password or a sign-in link first")
}

// complete finds the customer by subject, else links one by address, else creates one. proven means that the caller showed
// current control of the mailbox; without it an address neither links nor creates.
//
// An existing account is linked only if its own address was verified or it has no password: otherwise whoever registered
// somebody else's address first would share the account with its real owner. An account bound to another subject keeps it.
func (s *Service) complete(ctx context.Context, tx *tenancy.Tx, st *stores.Store, i *identity, proven bool) (outcome, error) {
	col := i.provider.column()
	c, err := customer(ctx, tx, false, col+" = $2", i.subject)
	if err != nil {
		return outcome{}, err
	}
	email := auth.NormalizeEmail(i.email)
	if c == nil && i.email != "" && (i.provider == google || !i.relayed()) {
		if !proven {
			return outcome{refusal: errNotLinkable()}, nil
		}
		// Locked: an e-mail change that commits first makes this read find nothing.
		if c, err = customer(ctx, tx, true, "email = $2", email); err != nil {
			return outcome{}, err
		}
		if c != nil {
			bound := map[provider]*string{google: c.google, apple: c.apple}[i.provider]
			if !c.EmailVerified && c.hash != nil && *c.hash != "" {
				return outcome{refusal: errUnproven()}, nil
			}
			if bound != nil && *bound != "" && *bound != i.subject {
				return outcome{refusal: errNotLinkable()}, nil
			}
			n, err := tx.Exec(ctx, "UPDATE customer SET "+col+" = $4, email_verified = true, updated_at = $5 WHERE store_id = $1 AND id = $2 AND email = $3 AND ("+col+" IS NULL OR "+col+" = $4)",
				st.ID, c.ID, email, i.subject, now())
			if err != nil {
				return outcome{}, err
			}
			if n == 0 {
				return outcome{refusal: errNotLinkable()}, nil
			}
			c.EmailVerified = true
		}
	}
	if c == nil {
		if i.email == "" {
			return outcome{refusal: httpx.NewError(http.StatusConflict, "APPLE_EMAIL_REQUIRED",
				"Apple did not share an email address for this sign-in — sign in with a sign-in link or your password, then link Apple from your account")}, nil
		}
		c, err = scanCustomer(tx.QueryRow(ctx, "INSERT INTO customer (store_id, email, first_name, last_name, "+col+", email_verified) VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING RETURNING "+rowColumns,
			st.ID, email, i.firstName, i.lastName, i.subject, i.provider == google || i.verified))
		if err != nil {
			return outcome{}, err
		}
		if c == nil { // another request claimed the address or the subject meanwhile
			return outcome{refusal: errNotLinkable()}, nil
		}
	}
	if i.provider == google {
		c.EmailVerified = true
	}
	if _, err := s.Loyalty.GrantSignup(ctx, tx, c.ID); err != nil {
		return outcome{}, err
	}
	in, err := s.signIn(ctx, tx, st, c.customerOut)
	return outcome{in: in}, err
}

func (s *Service) finish(w http.ResponseWriter, r *http.Request, st *stores.Store, o outcome) error {
	if o.refusal != nil {
		return o.refusal
	}
	return s.welcomeProven(w, r, st, o.in)
}

// federated signs an identity in. One that names an address the provider does not run gets a confirmation mail instead, and
// no lookup by that address: the answer is the same whether or not it has an account.
func (s *Service) federated(w http.ResponseWriter, r *http.Request, st *stores.Store, i *identity, notConfigured error) error {
	ctx, authoritative := r.Context(), i.authoritative()
	var budget mailboxBudget
	byMail := i.email != "" && !authoritative
	if byMail {
		var known *row
		if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			known, err = customer(ctx, tx, false, i.provider.column()+" = $2", i.subject)
			return err
		}); err != nil {
			return err
		}
		byMail = known == nil
	}
	if !byMail {
		var o outcome
		if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			o, err = s.complete(ctx, tx, st, i, authoritative)
			return err
		}); err != nil {
			return err
		}
		return s.finish(w, r, st, o)
	}
	if s.linkKey == nil {
		return notConfigured
	}
	i.email = auth.NormalizeEmail(i.email)
	budget = s.mailboxBudget(s.ClientIP(r), "federatedlink", i.email)
	retry, err := budget.retryAfter(ctx)
	if err != nil {
		return err
	}
	if retry > 0 {
		return limited(retry)
	}
	nonce := newToken()
	link, err := s.newLink(st, i, nonce)
	if err != nil {
		return err
	}
	if err := s.DB.WithStore(ctx, st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		from := s.sender(st)
		return from.Send(ctx, tx, "federated_link_confirm", i.email, "", from.FederatedConfirm(from.StorefrontURL+"/sign-in/confirm?token="+link, i.provider.title(), i.email, int(linkLife.Minutes())))
	}); err != nil {
		return err
	}
	if err := budget.record(ctx); err != nil {
		return err
	}
	s.Auth.Config().SetFederatedNonce(w, r, nonce, linkLife.Seconds())
	return httpx.WriteJSON(w, http.StatusAccepted, struct {
		Required bool   `json:"verificationRequired"`
		Nonce    string `json:"nonce"` // for apps without a cookie jar; never part of a link
	}{true, nonce})
}

var signInNonce = reqin.Field{Name: "nonce", Type: reqin.Optional(reqin.String(reqin.Min(16), reqin.Max(256)))}
var googleBody = reqin.Shape(reqin.Field{Name: "credential", Type: reqin.String(reqin.Min(20), reqin.Max(16384))}, signInNonce)
var appleSignInBody = reqin.Shape(reqin.Field{Name: "identityToken", Type: reqin.String(reqin.Min(20), reqin.Max(16384))}, signInNonce)
var appleBody = reqin.Shape(reqin.Field{Name: "identityToken", Type: reqin.String(reqin.Min(20), reqin.Max(16384))})

// nonceHolds reports whether a sign-in may go on: a nonce that was sent must be the token's, and a store with
// auth.requireNonce accepts none without. The claim is compared as it stands, never hashed here.
func nonceHolds(in *reqin.Object, i *identity, config json.RawMessage) bool {
	if !in.Has("nonce") {
		return storeAuth(config, "requireNonce") != true
	}
	return subtle.ConstantTimeCompare([]byte(in.Text("nonce")), []byte(i.nonce)) == 1
}

// Google is POST /v1/shop/auth/google.
func (s *Service) Google(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, googleBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	var config json.RawMessage // read fresh: the owner may just have changed it
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, "SELECT config FROM store WHERE id = $1 LIMIT 1", st.ID).Scan(&config)
		if tenancy.NoRows(err) {
			return nil
		}
		return err
	}); err != nil {
		return err
	}
	clientID := jsval.Get(jsval.Parse(config), "googleClientId")
	if clientID == nil {
		clientID = s.cfg.GoogleClientID
	}
	notConfigured := fail(http.StatusConflict, "GOOGLE_SIGNIN_NOT_CONFIGURED", "Google sign-in is not configured for this store")
	if !jsval.Truthy(clientID) {
		return notConfigured
	}
	audience, _ := clientID.(string) // a setting that is not text matches no token
	i, err := s.verifyGoogle(r.Context(), in.Text("credential"), audience)
	if err != nil {
		return err
	}
	if i == nil || !i.verified || !nonceHolds(in, i, config) {
		return fail(http.StatusUnauthorized, "GOOGLE_TOKEN_INVALID", "invalid or unverified Google token")
	}
	return s.federated(w, r, st, i, notConfigured)
}

func errAppleOff() error {
	return fail(http.StatusConflict, "APPLE_SIGNIN_NOT_CONFIGURED", "Sign in with Apple is not configured for this store")
}

func errAppleToken() error {
	return fail(http.StatusUnauthorized, "APPLE_TOKEN_INVALID", "invalid Apple identity token")
}

// Apple is POST /v1/shop/auth/apple.
func (s *Service) Apple(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, appleSignInBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	audiences := s.appleAudiences(st.Config)
	if len(audiences) == 0 {
		return errAppleOff()
	}
	i := s.verifyApple(r.Context(), in.Text("identityToken"), audiences)
	if i == nil || i.email != "" && !i.verified || !nonceHolds(in, i, st.Config) {
		return errAppleToken()
	}
	return s.federated(w, r, st, i, errAppleOff())
}

var confirmBody = reqin.Shape(reqin.Field{Name: "token", Type: reqin.String(reqin.Min(20), reqin.Max(2048))}, reqin.Field{Name: "nonce", Type: reqin.Optional(reqin.String(reqin.Min(20), reqin.Max(256)))})

// ConfirmFederated is POST /v1/shop/auth/federated/confirm. A link opened in another browser is refused and stays unspent.
func (s *Service) ConfirmFederated(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, confirmBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	invalid := fail(http.StatusUnauthorized, "TOKEN_INVALID", "this confirmation link is invalid, expired, or was already used — start the sign-in again in this browser")
	claims := s.readLink(in.Text("token"), st.ID)
	nonce := in.Text("nonce")
	if !in.Has("nonce") {
		nonce = auth.Cookie(r, auth.FederatedNonceCookie)
	}
	if claims == nil || nonce == "" || subtle.ConstantTimeCompare([]byte(hash(nonce)), []byte(claims.NonceHash)) != 1 {
		return invalid
	}
	var o outcome
	replayed := false
	if err := s.DB.WithStore(r.Context(), st.ID, func(ctx context.Context, tx *tenancy.Tx) error {
		n, err := tx.Exec(ctx, "INSERT INTO federated_link_redemption (store_id, jti_hash, expires_at) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING", st.ID, hash(claims.ID), time.UnixMilli(claims.Expires).UTC())
		if err != nil {
			return err
		}
		if replayed = n == 0; replayed {
			return nil
		}
		o, err = s.complete(ctx, tx, st, &identity{provider: provider(claims.Provider), subject: claims.Subject, email: claims.Email, verified: true, firstName: claims.FirstName, lastName: claims.LastName}, true)
		return err
	}); err != nil {
		return err
	}
	if replayed {
		return invalid
	}
	s.Auth.Config().ClearFederatedNonce(w, r)
	return s.finish(w, r, st, o)
}

// LinkApple is POST /v1/shop/account/apple: the one way an existing account gains a Hide My Email identity. The session is
// the proof. An unverified account is refused, because the binding would pass to whoever verifies its address later.
func (s *Service) LinkApple(w http.ResponseWriter, r *http.Request) error {
	st, in, err := s.begin(r, appleBody)
	if err != nil {
		return reqin.Answer(w, err)
	}
	if auth.CustomerToken(r) == "" {
		return unauthenticated()
	}
	if !auth.CustomerCSRFValid(r) {
		return fail(http.StatusForbidden, "CSRF_INVALID", "invalid CSRF token")
	}
	if err := s.asCustomer(r, st, func(context.Context, *tenancy.Tx, *auth.Customer) error { return nil }); err != nil {
		return err
	}
	audiences := s.appleAudiences(st.Config)
	if len(audiences) == 0 {
		return errAppleOff()
	}
	i := s.verifyApple(r.Context(), in.Text("identityToken"), audiences)
	if i == nil {
		return errAppleToken()
	}
	taken := fail(http.StatusConflict, "APPLE_ALREADY_LINKED", "this Apple account is already linked to another account")
	err = s.asCustomer(r, st, func(ctx context.Context, tx *tenancy.Tx, me *auth.Customer) error {
		c, err := customer(ctx, tx, true, "id = $2", me.ID)
		switch {
		case err != nil:
			return err
		case c == nil:
			return unauthenticated()
		case !c.EmailVerified:
			return fail(http.StatusConflict, "EMAIL_UNVERIFIED", "verify your email address before linking Apple")
		case c.apple != nil && *c.apple == i.subject:
			return nil
		case c.apple != nil && *c.apple != "":
			return fail(http.StatusConflict, "APPLE_ACCOUNT_MISMATCH", "this account is already linked to a different Apple account")
		}
		n, err := tx.Exec(ctx, `UPDATE customer SET apple_user_id = $3, updated_at = now() WHERE store_id = $1 AND id = $2 AND apple_user_id IS NULL
			AND NOT EXISTS (SELECT 1 FROM customer o WHERE o.store_id = $1 AND o.apple_user_id = $3)`, st.ID, c.ID, i.subject)
		if tenancy.SQLState(err) == "23505" || err == nil && n == 0 { // two accounts claimed one identity: the unique index lets one win
			return taken
		}
		return err
	})
	if err != nil {
		return err
	}
	return httpx.WriteJSON(w, http.StatusOK, struct {
		Linked bool `json:"linked"`
	}{true})
}
