package adminauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

// The sign-in handoff to a hub (saved accounts). The hub enrols an account like an OAuth authorization-code client with PKCE,
// every parameter fixed by configuration. A signed-in person authorizes: a code that lives 60 seconds, stored as a hash and
// bound to the client, its callback, the challenge, the issuing session and the security epoch. The hub redeems it once,
// server to server: the row is deleted by the statement that reads it, so a code works at most once whatever happens next.

const (
	handoffCodeTTL   = 60
	handoffFreshAuth = 10 * 60 * 1000
)

type handoffClient struct{ id, redirectURI, secretSHA string }

type handoffConfig struct {
	issuer  string // "" when the handoff is off
	clients []handoffClient
}

var (
	handoffID    = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{2,63}$`)
	hex64        = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pkceVerifier = regexp.MustCompile(`^[A-Za-z0-9._~-]{43,128}$`)
	pkceChallnge = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	handoffState = regexp.MustCompile(`^[A-Za-z0-9._~-]{16,256}$`)
)

func isLocal(host string) bool { return host == "localhost" || host == "127.0.0.1" }

// whatwgOrigin accepts a text only when the URL standard would print it back unchanged and it has no credentials, query or
// fragment: an exact https URL (http on localhost outside production). It returns the origin and the path.
func exactURL(raw string, production bool) (origin, path string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || strings.ContainsAny(raw, "?#") || u.User != nil || u.Opaque != "" {
		return "", "", false
	}
	if !(u.Scheme == "https" || !production && isLocal(u.Hostname()) && u.Scheme == "http") {
		return "", "", false
	}
	if u.Host != strings.ToLower(u.Host) || u.Hostname() == "" {
		return "", "", false
	}
	if p := u.Port(); p == "443" && u.Scheme == "https" || p == "80" && u.Scheme == "http" || p == "" && strings.HasSuffix(u.Host, ":") {
		return "", "", false
	}
	origin, path = u.Scheme+"://"+u.Host, u.EscapedPath()
	if path == "" {
		path = "/"
	}
	return origin, path, true
}

func parseHandoff(issuer, clients string, production bool) (handoffConfig, error) {
	var list []handoffClient
	if clients != "" {
		var raw []any
		if err := json.Unmarshal([]byte(clients), &raw); err != nil {
			if json.Valid([]byte(clients)) {
				return handoffConfig{}, errors.New("ADMIN_HANDOFF_CLIENTS must be a JSON array")
			}
			return handoffConfig{}, errors.New("ADMIN_HANDOFF_CLIENTS is not valid JSON")
		}
		seen := map[string]bool{}
		for i, c := range raw {
			m, _ := c.(map[string]any)
			id, _ := m["id"].(string)
			redirect, hasRedirect := m["redirectUri"].(string)
			secret, _ := m["secretSha256"].(string)
			n := itoa(i)
			if !handoffID.MatchString(id) || seen[id] {
				return handoffConfig{}, errors.New("ADMIN_HANDOFF_CLIENTS[" + n + "].id is missing, malformed or repeated")
			}
			if !hex64.MatchString(secret) {
				return handoffConfig{}, errors.New("ADMIN_HANDOFF_CLIENTS[" + n + "].secretSha256 must be 64 lowercase hex")
			}
			o, p, ok := exactURL(redirect, production)
			if !hasRedirect || !ok || o+p != redirect {
				return handoffConfig{}, errors.New("ADMIN_HANDOFF_CLIENTS[" + n + "].redirectUri must be an exact https URL with no query, fragment or credentials")
			}
			seen[id] = true
			list = append(list, handoffClient{id, redirect, secret})
		}
	}
	out := handoffConfig{clients: list}
	if issuer != "" {
		o, p, ok := exactURL(issuer, production)
		if !ok || (p != "/") || strings.TrimSuffix(issuer, "/") != o {
			return handoffConfig{}, errors.New("ADMIN_HANDOFF_ISSUER must be a bare https origin (scheme://host[:port], no path)")
		}
		if len(list) > 0 {
			out.issuer = o
		}
	}
	return out, nil
}

func (h handoffConfig) find(id, redirect string) *handoffClient {
	for i := range h.clients {
		if h.clients[i].id == id && h.clients[i].redirectURI == redirect {
			return &h.clients[i]
		}
	}
	return nil
}

// formEncode is URLSearchParams' serialization of one value.
func formEncode(s string) string {
	const hexd = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', strings.IndexByte("*-._", c) >= 0:
			b.WriteByte(c)
		case c == ' ':
			b.WriteByte('+')
		default:
			b.WriteByte('%')
			b.WriteByte(hexd[c>>4])
			b.WriteByte(hexd[c&15])
		}
	}
	return b.String()
}

func randomB64() string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func s256(verifier string) string {
	h := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(h[:])
}

type authorizeRefusal struct {
	status        int
	code, message string
}

var (
	handoffOff     = authorizeRefusal{http.StatusNotFound, "FEATURE_DISABLED", "account handoff is not enabled on this server"}
	handoffUnknown = authorizeRefusal{http.StatusBadRequest, "HANDOFF_UNKNOWN_CLIENT", "unknown client or callback"}
	handoffBad     = authorizeRefusal{http.StatusBadRequest, "HANDOFF_BAD_REQUEST", "state and an S256 code challenge are required"}
	handoffHuman   = authorizeRefusal{http.StatusForbidden, "HANDOFF_HUMAN_ONLY", "only a signed-in person can add this account to another admin"}
	handoffFresh   = authorizeRefusal{http.StatusForbidden, "STEP_UP_REQUIRED", "sign in again to add this account to another admin"}
)

// HandoffAuthorize is POST /v1/admin/handoff/authorize. It needs a person's session signed in or stepped up in the last ten
// minutes, since what it hands out is a long-lived session.
func (s *Service) HandoffAuthorize() adminreq.Handler {
	body := reqin.Shape(field("clientId", reqin.String(reqin.Max(64))), field("redirectUri", reqin.String(reqin.Max(512))), field("state", reqin.String(reqin.Max(256))),
		field("codeChallenge", reqin.String(reqin.Max(64))), field("codeChallengeMethod", reqin.Literal("S256")))
	return s.signed(body, "", func(c *call) error {
		a, ctx := c.Admin, c.R.Context()
		refuse := func(r authorizeRefusal) error { return httpx.NewError(r.status, r.code, r.message) }
		if s.handoff.issuer == "" {
			return refuse(handoffOff)
		}
		client := s.handoff.find(c.Body.Text("clientId"), c.Body.Text("redirectUri"))
		if client == nil {
			return refuse(handoffUnknown)
		}
		if !pkceChallnge.MatchString(c.Body.Text("codeChallenge")) || !handoffState.MatchString(c.Body.Text("state")) {
			return refuse(handoffBad)
		}
		if a.Kind != auth.KindHuman || a.APIToken || a.APITokenID != nil || a.SessionID == "" {
			return refuse(handoffHuman)
		}
		var fresh int64
		if a.SessionCreatedAt != nil {
			fresh = a.SessionCreatedAt.UnixMilli()
		}
		if a.StepUpAt != nil && a.StepUpEpoch != nil && *a.StepUpEpoch == a.SecurityEpoch {
			fresh = max(fresh, a.StepUpAt.UnixMilli())
		}
		if s.now().UnixMilli()-fresh > handoffFreshAuth {
			return refuse(handoffFresh)
		}
		code := randomB64()
		if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := tx.Exec(ctx, "delete from admin_handoff_code where expires_at < clock_timestamp()"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "insert into admin_handoff_code (code_hash, client_id, redirect_uri, code_challenge, admin_user_id, session_id, epoch, expires_at) values ($1, $2, $3, $4, $5, $6, $7, $8)",
				sha256Hex(code), client.id, client.redirectURI, c.Body.Text("codeChallenge"), a.ID, a.SessionID, a.SecurityEpoch, s.expiry(handoffCodeTTL))
			return err
		}); err != nil {
			return err
		}
		s.Log.Info("admin_handoff_code_issued", "adminUserId", a.ID, "clientId", client.id)
		to := client.redirectURI + "?code=" + formEncode(code) + "&state=" + formEncode(c.Body.Text("state")) + "&iss=" + formEncode(s.handoff.issuer)
		return httpx.WriteJSON(c.W, http.StatusOK, obj{kv("redirectTo", to)})
	})
}

// HandoffToken is POST /v1/admin/handoff/token: the hub redeems a code once for a session of its own. The client secret and the
// PKCE verifier decide; nobody is signed in.
func (s *Service) HandoffToken() adminreq.Handler {
	body := reqin.Shape(field("grantType", reqin.Literal("authorization_code")), field("clientId", reqin.String(reqin.Max(64))), field("clientSecret", reqin.String(reqin.Max(256))),
		field("redirectUri", reqin.String(reqin.Max(512))), field("code", reqin.String(reqin.Max(128))), field("codeVerifier", reqin.String(reqin.Max(128))))
	return adminreq.Public(func(w http.ResponseWriter, r *http.Request) error {
		b, err := reqin.Body(r, body)
		if err != nil {
			return err
		}
		ctx := r.Context()
		// Per address only: the client id is public, so a bucket per client would let anyone lock the hub out. The secret and the
		// code are 256 bits; the budget only bounds noise.
		retry, err := s.Limiter.ReserveAdminSecondStepAttempt(ctx, s.ClientIP(r), "")
		if err != nil {
			return err
		}
		if retry > 0 {
			w.Header().Set("Retry-After", itoa(retry))
			return tooManyPlain(retry)
		}
		token, ttl, adminID, email, reason, err := s.redeemHandoff(ctx, b)
		if err != nil {
			return err
		}
		if reason != "" {
			s.Log.Warn("admin_handoff_redeem_refused", "clientId", b.Text("clientId"), "reason", reason)
			switch reason {
			case "disabled":
				return httpx.NewError(http.StatusNotFound, "FEATURE_DISABLED", "account handoff is not enabled on this server")
			case "invalid_client":
				return httpx.NewError(http.StatusUnauthorized, "INVALID_CLIENT", "invalid client")
			}
			return httpx.NewError(http.StatusBadRequest, "INVALID_GRANT", "invalid or expired code")
		}
		s.Log.Info("admin_handoff_code_redeemed", "adminUserId", adminID, "clientId", b.Text("clientId"))
		w.Header().Set("Cache-Control", "no-store")
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("token", token), kv("tokenType", "Bearer"), kv("expiresInSeconds", ttl), kv("admin", obj{kv("id", adminID), kv("email", email)}), kv("issuer", s.handoff.issuer)})
	})
}

func (s *Service) redeemHandoff(ctx context.Context, b *reqin.Object) (token string, ttl int64, adminID, email, reason string, err error) {
	if s.handoff.issuer == "" {
		return "", 0, "", "", "disabled", nil
	}
	client := s.handoff.find(b.Text("clientId"), b.Text("redirectUri"))
	secret := sha256.Sum256([]byte(b.Text("clientSecret")))
	want, _ := hex.DecodeString("")
	if client != nil {
		want, _ = hex.DecodeString(client.secretSHA)
	}
	if client == nil || subtle.ConstantTimeCompare(secret[:], want) != 1 {
		return "", 0, "", "", "invalid_client", nil
	}
	var row struct {
		clientID, redirect, challenge, adminID, sessionID string
		epoch                                             int
	}
	found := true
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		err := tx.QueryRow(ctx, "delete from admin_handoff_code where code_hash = $1 and expires_at > clock_timestamp() returning client_id, redirect_uri, code_challenge, admin_user_id::text, session_id::text, epoch",
			sha256Hex(b.Text("code"))).Scan(&row.clientID, &row.redirect, &row.challenge, &row.adminID, &row.sessionID, &row.epoch)
		if tenancy.NoRows(err) {
			found = false
			return nil
		}
		return err
	})
	if err != nil {
		return "", 0, "", "", "", err
	}
	if !found || row.clientID != client.id || row.redirect != client.redirectURI || !pkceVerifier.MatchString(b.Text("codeVerifier")) {
		return "", 0, "", "", "invalid_grant", nil
	}
	if subtle.ConstantTimeCompare([]byte(row.challenge), []byte(s256(b.Text("codeVerifier")))) != 1 {
		return "", 0, "", "", "invalid_grant", nil
	}
	// The owner row first, FOR SHARE: a password reset or change, or a first-factor enrolment that signs out other sessions, either
	// commits before this check and the code is refused, or waits until the new session exists and then ends it too. The issuing
	// session must still be live and the epoch unchanged.
	idle := s.Auth.Config().AdminSessionIdleHours
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		var epoch int
		var kind string
		if err := tx.QueryRow(ctx, "select email, security_epoch, kind from admin_user where id = $1 limit 1 for share", row.adminID).Scan(&email, &epoch, &kind); err != nil {
			if tenancy.NoRows(err) {
				reason = "invalid_grant"
				return nil
			}
			return err
		}
		if epoch != row.epoch || kind == "agent" {
			reason = "invalid_grant"
			return nil
		}
		var own string
		err := tx.QueryRow(ctx, `select id::text from session where id = $1 and admin_user_id = $2 and api_token_id is null and expires_at > clock_timestamp()
			and ($3::float8 <= 0 or coalesce(last_seen_at, created_at) > clock_timestamp() - make_interval(secs => $3::float8 * 3600)) limit 1`, row.sessionID, row.adminID, idle).Scan(&own)
		if tenancy.NoRows(err) {
			reason = "invalid_grant"
			return nil
		}
		if err != nil {
			return err
		}
		raw := make([]byte, 32)
		_, _ = rand.Read(raw)
		token = hex.EncodeToString(raw)
		expires := s.sessionExpiry()
		_, err = tx.Exec(ctx, "insert into session (admin_user_id, token_hash, handoff_client_id, expires_at, last_seen_at) values ($1, $2, $3, $4, $5)", row.adminID, sha256Hex(token), client.id, expires, s.nowMS())
		return err
	})
	if err != nil || reason != "" {
		return "", 0, "", "", reason, err
	}
	return token, int64(s.Auth.Config().AdminSessionTTLDays * 24 * 60 * 60), row.adminID, email, "", nil
}
