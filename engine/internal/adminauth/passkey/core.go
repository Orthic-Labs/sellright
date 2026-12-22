package passkey

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/account/webauthn"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"strconv"
)

const (
	challengeLife    = 5 * time.Minute
	maxPasskeys      = 10
	stepUpWindowSecs = 5 * 60
	freshEnrollSecs  = 15 * 60
	labelMax         = 64
	credentialIDMax  = 1024
	responseFieldMax = 16 * 1024
	quarter          = 15 * time.Minute
)

var (
	kv     = adminreq.KV
	refuse = adminreq.Refuse
	coded  = adminreq.Coded
)

type obj = adminreq.Obj

func sha256hex(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func (s *Service) disabled() error {
	if !s.PasskeysEnabled {
		return coded(http.StatusNotFound, "FEATURE_DISABLED", "", "passkeys are not enabled on this installation")
	}
	return nil
}

func (s *Service) b64(ctx context.Context, purpose string, n int) string {
	return webauthn.Encode(s.Random(ctx, purpose, n))
}

// relying is the installation's passkey scope, derived from configuration only: the host without "www.", and as origins that host
// with and without it.
func (s *Service) relying(name string) (webauthn.RelyingParty, error) {
	surface := s.AdminURL
	if surface == "" {
		surface = s.StorefrontURL
	}
	u, err := url.Parse(surface)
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
	rp := webauthn.RelyingParty{ID: bare, Name: name, Origins: []string{scheme + "://" + bare + port, scheme + "://www." + bare + port}}
	if bare == "localhost" || ipv4.MatchString(bare) || strings.Contains(bare, ":") {
		rp.Origins = []string{scheme + "://" + host + port}
	}
	return rp, nil
}

var ipv4 = regexp.MustCompile(`^\d+\.\d+\.\d+\.\d+$`)

// adminHandle is the opaque user handle an authenticator stores and returns on a discoverable sign-in.
func adminHandle(adminID string) string {
	sum := sha256.Sum256([]byte("sellright-admin:" + adminID))
	return webauthn.Encode(sum[:])
}

// budget spends one attempt; a spent budget is a 429 that names the wait.
func (s *Service) budget(ctx context.Context, bucket, key string, window time.Duration, limit int) (retry int, err error) {
	return s.Limiter.Backend().Consume(ctx, bucket, key, window, limit)
}

func rateLimited(retry int) error {
	return &httpx.Error{Status: http.StatusTooManyRequests, Code: "RATE_LIMITED", Message: "too many attempts — try again in " + strconv.Itoa(retry) + "s",
		RetryAfter: time.Duration(retry) * time.Second}
}

// refusal is what a ceremony says when it does not succeed.
type refusal struct {
	code  string
	retry int
}

// raise maps a refusal to the answer. generic is the status of a failed proof: 401 for sign-in and step-up, 409 for ceremonies.
func raise(r *refusal, generic int) error {
	switch r.code {
	case "RATE_LIMITED":
		retry := r.retry
		if retry == 0 {
			retry = 60
		}
		return rateLimited(retry)
	case "STEP_UP_REQUIRED":
		return refuse(http.StatusForbidden, "step_up_required")
	case "TOO_MANY_PASSKEYS":
		return coded(http.StatusConflict, "TOO_MANY_PASSKEYS", "", "this account already has the maximum number of passkeys")
	case "CREDENTIAL_EXISTS":
		return coded(http.StatusConflict, "CREDENTIAL_EXISTS", "", "this passkey is already registered")
	case "PASSKEY_INVALID":
		if generic == http.StatusUnauthorized {
			return coded(generic, "PASSKEY_INVALID", "", "passkey could not be verified")
		}
		return coded(generic, "CEREMONY_INVALID", "", "passkey ceremony could not be completed")
	case "CEREMONY_INVALID":
		return coded(http.StatusConflict, "CEREMONY_INVALID", "", "passkey ceremony could not be completed — start again in this browser")
	}
	return coded(http.StatusInternalServerError, "INTERNAL", "", "internal error")
}

func refusedAs(code string) *refusal { return &refusal{code: code} }

// The input types.

var (
	anyObject     = reqin.Shape()
	responseField = reqin.String(reqin.Max(responseFieldMax))
	credentialID  = reqin.String(reqin.Min(1), reqin.Max(credentialIDMax))
	labelType     = reqin.String(reqin.Trim(), reqin.Min(1), reqin.Max(labelMax))
)

func browserResponse(fields ...reqin.Field) reqin.Type {
	return reqin.Shape(reqin.Field{Name: "id", Type: credentialID}, reqin.Field{Name: "rawId", Type: credentialID}, reqin.Field{Name: "type", Type: reqin.Literal("public-key")},
		reqin.Field{Name: "response", Type: reqin.Shape(fields...)}, reqin.Field{Name: "clientExtensionResults", Type: reqin.Optional(reqin.Record(reqin.String(), reqin.Any()))},
		reqin.Field{Name: "authenticatorAttachment", Type: reqin.Optional(reqin.String(reqin.Max(32)))})
}

func assertion() reqin.Field {
	return reqin.Field{Name: "response", Type: browserResponse(reqin.Field{Name: "clientDataJSON", Type: responseField}, reqin.Field{Name: "authenticatorData", Type: responseField},
		reqin.Field{Name: "signature", Type: responseField}, reqin.Field{Name: "userHandle", Type: reqin.Optional(responseField)})}
}

var (
	loginBody  = reqin.Shape(assertion(), reqin.Field{Name: "returnToken", Type: reqin.Optional(reqin.Bool())})
	stepUpBody = reqin.Shape(assertion())
	attestBody = reqin.Shape(reqin.Field{Name: "response", Type: browserResponse(reqin.Field{Name: "clientDataJSON", Type: responseField}, reqin.Field{Name: "attestationObject", Type: responseField},
		reqin.Field{Name: "transports", Type: reqin.Optional(reqin.Array(reqin.String(reqin.Max(32)), reqin.Max(8)))})}, reqin.Field{Name: "label", Type: labelType})
	renameBody = reqin.Shape(reqin.Field{Name: "label", Type: labelType})
	reviewBody = reqin.Shape(reqin.Field{Name: "password", Type: reqin.String(reqin.Min(1), reqin.Max(1024))},
		reqin.Field{Name: "keep", Type: reqin.Array(reqin.String(reqin.UUID()), reqin.Max(20))})
	uuidParam = reqin.String(reqin.UUID())
)

// challenge is what the browser signed, or "".
func challengeOf(o *reqin.Object) string {
	return webauthn.Challenge(o.Object("response").Object("response").Text("clientDataJSON"), responseFieldMax)
}

// descriptor names one passkey to a browser. The key order is the TypeScript library's.
type descriptor struct {
	ID         string   `json:"id"`
	Transports []string `json:"transports"`
	Type       string   `json:"type"`
}

type credentialRef struct {
	rowID string
	desc  descriptor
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

type requestOptions struct {
	RPID         string       `json:"rpId"`
	Challenge    string       `json:"challenge"`
	Allow        []descriptor `json:"allowCredentials"`
	Timeout      int          `json:"timeout"`
	Verification string       `json:"userVerification"`
}

func (s *Service) requestOptions(ctx context.Context, rp webauthn.RelyingParty, allow []descriptor) requestOptions {
	if allow == nil {
		allow = []descriptor{}
	}
	return requestOptions{rp.ID, s.b64(ctx, "challenge", 32), allow, 60000, "required"}
}

func (s *Service) creationOptions(ctx context.Context, rp webauthn.RelyingParty, adminID, email string, exclude []descriptor) creationOptions {
	if exclude == nil {
		exclude = []descriptor{}
	}
	o := creationOptions{Challenge: s.b64(ctx, "challenge", 32), Timeout: 60000, Attestation: "none", Exclude: exclude, Hints: []string{}}
	o.RP.Name, o.RP.ID = rp.Name, rp.ID
	o.User.ID, o.User.Name = adminHandle(adminID), email
	for _, alg := range webauthn.Algorithms() {
		o.Params = append(o.Params, keyParam{alg, "public-key"})
	}
	o.Selection.ResidentKey, o.Selection.Verification, o.Selection.Required = "required", "required", true
	o.Extensions.CredProps = true
	return o
}

type optionsOut struct {
	Options any `json:"options"`
}

// summary is the row shape of a list or registration answer: never key material.
type summary struct {
	ID, Label, DeviceType string
	BackedUp              bool
	CreatedAt             time.Time
	LastUsedAt            *time.Time
}

const summaryColumns = "id::text, label, device_type, backed_up, created_at, last_used_at"

func (m *summary) fields() []any {
	return []any{&m.ID, &m.Label, &m.DeviceType, &m.BackedUp, &m.CreatedAt, &m.LastUsedAt}
}

func (m summary) json() obj {
	var last any
	if m.LastUsedAt != nil {
		last = m.LastUsedAt.UTC().Format("2006-01-02T15:04:05.000Z")
	}
	return obj{kv("id", m.ID), kv("label", m.Label), kv("deviceType", m.DeviceType), kv("backedUp", m.BackedUp), kv("createdAt", m.CreatedAt.UTC().Format("2006-01-02T15:04:05.000Z")), kv("lastUsedAt", last)}
}

// ---- the account and its locks

type owner struct {
	id, email string
	epoch     int
	hasTOTP   bool
}

// lockOwner takes the account's row: the epoch every artifact is compared with. Only a person has passkeys.
func lockOwner(ctx context.Context, tx *tenancy.Tx, adminID string) (*owner, error) {
	var o owner
	var kind string
	err := tx.QueryRow(ctx, "select id::text, security_epoch, kind, coalesce(totp_secret, '') <> '', email from admin_user where id = $1 limit 1 for update", adminID).Scan(&o.id, &o.epoch, &kind, &o.hasTOTP, &o.email)
	if tenancy.NoRows(err) || err == nil && kind != "human" {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func lockCredentials(ctx context.Context, tx *tenancy.Tx, adminID string) error {
	_, err := tx.Exec(ctx, "select pg_advisory_xact_lock(hashtextextended($1, 0))", "admin-credentials:"+adminID)
	return err
}

// lockLiveSession locks the calling session if it is live: not expired, not idle, not an API token's. withStepUp also needs a step-up
// of the last five minutes earned under epoch; createdWithin a sign-in of the last n seconds.
func (s *Service) lockLiveSession(ctx context.Context, tx *tenancy.Tx, adminID, sessionHash string, stepUpEpoch *int, createdWithin int) (bool, error) {
	sql := `select id::text from session where token_hash = $1 and admin_user_id = $2 and api_token_id is null and expires_at > clock_timestamp()
	 and ($3::float8 <= 0 or coalesce(last_seen_at, created_at) > clock_timestamp() - make_interval(secs => $3::float8 * 3600))`
	args := []any{sessionHash, adminID, s.Auth.Config().AdminSessionIdleHours}
	if stepUpEpoch != nil {
		sql += " and step_up_at > clock_timestamp() - make_interval(secs => $4::float8) and step_up_epoch = $5"
		args = append(args, float64(stepUpWindowSecs), *stepUpEpoch)
	}
	if createdWithin > 0 {
		sql += " and created_at > clock_timestamp() - make_interval(secs => $" + strconv.Itoa(len(args)+1) + "::float8)"
		args = append(args, float64(createdWithin))
	}
	var id string
	err := tx.QueryRow(ctx, sql+" limit 1 for update", args...).Scan(&id)
	if tenancy.NoRows(err) {
		return false, nil
	}
	return err == nil, err
}

// lockEnrollSession: the calling session may add a passkey with a step-up earned under the current epoch, or, for the account's first
// second factor only, when it signed in within the last quarter hour. The caller holds the owner lock.
func (s *Service) lockEnrollSession(ctx context.Context, tx *tenancy.Tx, o *owner, sessionHash string) (bool, error) {
	epoch := o.epoch
	stepped, err := s.lockLiveSession(ctx, tx, o.id, sessionHash, &epoch, 0)
	if err != nil || stepped || o.hasTOTP {
		return stepped, err
	}
	n, err := countCredentials(ctx, tx, o.id)
	if err != nil || n > 0 {
		return false, err
	}
	return s.lockLiveSession(ctx, tx, o.id, sessionHash, nil, freshEnrollSecs)
}

func countCredentials(ctx context.Context, tx *tenancy.Tx, adminID string) (n int, err error) {
	err = tx.QueryRow(ctx, "select count(*) from admin_passkey_credential where admin_user_id = $1", adminID).Scan(&n)
	return n, err
}

func ownCredentials(ctx context.Context, tx *tenancy.Tx, adminID string) ([]credentialRef, error) {
	rows, err := tx.Query(ctx, "select id::text, credential_id, transports from admin_passkey_credential where admin_user_id = $1 order by created_at, id", adminID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []credentialRef
	for rows.Next() {
		c := credentialRef{desc: descriptor{Type: "public-key"}}
		if err := rows.Scan(&c.rowID, &c.desc.ID, &c.desc.Transports); err != nil {
			return nil, err
		}
		if c.desc.Transports == nil {
			c.desc.Transports = []string{}
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func descriptors(list []credentialRef) []descriptor {
	out := make([]descriptor, len(list))
	for i, c := range list {
		out[i] = c.desc
	}
	return out
}

// claim spends a challenge if every binding holds: kind, relying party, the browser's nonce, unconsumed, unexpired, and for a signed-in
// kind the account, session and epoch.
func (s *Service) claim(ctx context.Context, tx *tenancy.Tx, kind, challenge, rpID, nonce string, adminID, sessionHash string, epoch int) (bool, error) {
	now := s.now()
	args := []any{sha256hex(challenge), kind, rpID, now, sha256hex(nonce)}
	bound := "admin_user_id is null"
	if kind != "login" {
		bound, args = "admin_user_id = $6 and session_hash = $7 and epoch = $8", append(args, adminID, sessionHash, epoch)
	}
	n, err := tx.Exec(ctx, `update admin_passkey_challenge set consumed_at = $4 where challenge_hash = $1 and kind = $2 and rp_id = $3 and consumed_at is null
	 and expires_at > $4 and nonce_hash = $5 and `+bound, args...)
	return n == 1, err
}

type credentialRow struct {
	id, credentialID string
	key              []byte
	counter          int64
}

// lockCredential returns the passkey under lock if it is the account's and was issued under the account's epoch. One from an older
// epoch is deleted on the spot, and the caller's transaction keeps that deletion.
func (s *Service) lockCredential(ctx context.Context, tx *tenancy.Tx, id, adminID string, epoch int) (*credentialRow, error) {
	var c credentialRow
	var owner string
	var stored int
	err := tx.QueryRow(ctx, "select id::text, admin_user_id::text, credential_id, public_key, counter, epoch from admin_passkey_credential where id = $1 limit 1 for update", id).
		Scan(&c.id, &owner, &c.credentialID, &c.key, &c.counter, &stored)
	if tenancy.NoRows(err) || err == nil && owner != adminID {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if stored != epoch {
		s.Log.Warn("passkey_invalidated", "surface", "admin", "adminId", adminID, "credential", c.id, "epoch", stored, "current", epoch)
		_, err := tx.Exec(ctx, "delete from admin_passkey_credential where id = $1", c.id)
		return nil, err
	}
	return &c, nil
}

// verifyAssertion checks the signature and advances the counter; a passkey whose counter moved meanwhile is refused.
func (s *Service) verifyAssertion(ctx context.Context, tx *tenancy.Tx, rp webauthn.RelyingParty, in *reqin.Object, challenge string, c *credentialRow) (bool, error) {
	a := in.Object("response")
	body := a.Object("response")
	next, err := webauthn.VerifyAssertion(rp, webauthn.Assertion{ID: a.Text("id"), RawID: a.Text("rawId"), ClientDataJSON: body.Text("clientDataJSON"),
		AuthenticatorData: body.Text("authenticatorData"), Signature: body.Text("signature")}, challenge, c.key, c.counter)
	if err != nil {
		return false, nil
	}
	if !(next > c.counter || c.counter == 0 && next == 0) {
		s.Log.Warn("passkey_counter_regression", "surface", "admin", "credential", c.id)
		return false, nil
	}
	n, err := tx.Exec(ctx, "update admin_passkey_credential set counter = $1, last_used_at = $2 where id = $3 and counter = $4", next, s.now(), c.id, c.counter)
	return n == 1, err
}

// jsSlice is String.prototype.slice(0, n): UTF-16 code units.
func jsSlice(s string, n int) string {
	u := utf16.Encode([]rune(s))
	if len(u) <= n {
		return s
	}
	return string(utf16.Decode(u[:n]))
}

func msDuration(ms int64) time.Duration { return time.Duration(ms) * time.Millisecond }

// Random is n bytes from the system's source.
func Random(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}
