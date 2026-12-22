package adminsystem

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/reqin"
	"github.com/Orthic-Labs/sellright/engine/internal/adminreq"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/catalog/shopreq"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	hubCookie      = "sr_hub"
	hubCSRFCookie  = "sr_hub_csrf"
	hubCSRFHeader  = "X-Hub-Csrf"
	hubSessionLife = 30 * 24 * time.Hour
	hubEnrolLife   = 10 * time.Minute
	hubReturnPath  = "/admin/accounts"
	redeemTimeout  = 10 * time.Second
	proxyTimeout   = 20 * time.Second
	revokeTimeout  = 5 * time.Second
	tokenBodyCap   = 64 * 1024
	proxyBodyCap   = 8 * 1024 * 1024
)

var (
	uuidText = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	hexCSRF  = regexp.MustCompile(`^[0-9a-f]{32}$`)
	storeTag = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}$`)
	keyTag   = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,200}$`)
	segment  = regexp.MustCompile(`^[A-Za-z0-9._~-]{1,200}$`)
	denied   = regexp.MustCompile(`(?i)^(handoff|login|logout|passkeys|password|2fa|step-up|api-tokens|staff/accept)(/|$)`)
)

func hubOff() error {
	return coded(http.StatusNotFound, "FEATURE_DISABLED", "", "the account hub is not enabled on this server")
}

// hubRoute is a hub route: the input is checked first, then the configuration, as in the TypeScript engine.
func (s *Service) hubRoute(in adminreq.Input, handle func(w http.ResponseWriter, r *http.Request, h *Hub, b *reqin.Object, q *reqin.Object, id string) error) adminreq.Handler {
	return open(func(w http.ResponseWriter, r *http.Request) error {
		var b, q *reqin.Object
		var id string
		var err error
		if in.Query != nil {
			if q, err = reqin.Query(r, in.Query); err != nil {
				return err
			}
		}
		if in.Param != "" {
			t := in.ID
			if t == nil {
				t = reqin.String()
			}
			if id, err = reqin.Param(r, in.Param, t); err != nil {
				return err
			}
		}
		if in.Body != nil {
			if b, err = reqin.Body(r, in.Body); err != nil {
				return err
			}
		}
		if s.Hub == nil {
			return hubOff()
		}
		return handle(w, r, s.Hub, b, q, id)
	})
}

func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

func (s *Service) hubOrigin(r *http.Request, h *Hub) error {
	if v, _ := auth.Header(r, "Origin"); v != h.Origin {
		return coded(http.StatusForbidden, "HUB_ORIGIN_REFUSED", "", "cross-origin request refused")
	}
	return nil
}

func (s *Service) hubLive(ctx context.Context, token string) (id string, err error) {
	if token == "" || len(token) > 128 {
		return "", nil
	}
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "update hub_session set last_seen_at = clock_timestamp() where token_hash = $1 and expires_at > clock_timestamp() returning id::text", sha256Hex(token)).Scan(&id)
	})
	if tenancy.NoRows(err) {
		return "", nil
	}
	return id, err
}

func (s *Service) hubSessionOf(r *http.Request) (string, error) {
	id, err := s.hubLive(r.Context(), auth.Cookie(r, hubCookie))
	if err == nil && id == "" {
		err = coded(http.StatusUnauthorized, "HUB_NO_SESSION", "", "no hub session")
	}
	return id, err
}

// hubMutation: the same origin, a live hub session, and the double-submit token.
func (s *Service) hubMutation(r *http.Request, h *Hub) (string, error) {
	if err := s.hubOrigin(r, h); err != nil {
		return "", err
	}
	id, err := s.hubSessionOf(r)
	if err != nil {
		return "", err
	}
	if header, _ := auth.Header(r, hubCSRFHeader); !equalText(header, auth.Cookie(r, hubCSRFCookie)) || header == "" {
		return "", coded(http.StatusForbidden, "CSRF_INVALID", "", "missing or invalid CSRF token")
	}
	return id, nil
}

func (s *Service) setHubCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int64) {
	secure := ""
	if proto, _ := auth.Header(r, "X-Forwarded-Proto"); proto == "https" || s.Auth.Config().Production {
		secure = "; Secure"
	}
	w.Header().Add("Set-Cookie", name+"="+value+"; HttpOnly; Path=/v1/hub; SameSite=Lax; Max-Age="+strconv.FormatInt(maxAge, 10)+secure)
}

func (h *Hub) listed() []obj {
	out := make([]obj, len(h.Targets))
	for i, t := range h.Targets {
		out[i] = obj{kv("id", t.ID), kv("label", t.Label)}
	}
	return out
}

// HubSession is POST /v1/hub/session: start or resume this browser's hub session.
func (s *Service) HubSession() adminreq.Handler {
	return s.hubRoute(adminreq.Input{}, func(w http.ResponseWriter, r *http.Request, h *Hub, _, _ *reqin.Object, _ string) error {
		if err := s.hubOrigin(r, h); err != nil {
			return err
		}
		noStore(w)
		ctx := r.Context()
		live, err := s.hubLive(ctx, auth.Cookie(r, hubCookie))
		if err != nil {
			return err
		}
		csrf := auth.Cookie(r, hubCSRFCookie)
		if live == "" {
			retry, err := s.Limiter.HubSessionRetryAfter(ctx, s.ClientIP(r))
			if err != nil {
				return err
			}
			if retry > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(retry))
				return coded(http.StatusTooManyRequests, "RATE_LIMITED", "", "too many attempts — try again in "+strconv.Itoa(retry)+"s")
			}
			token := randomURLToken(32)
			if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
				now := s.nowMS()
				if _, err := tx.Exec(ctx, "delete from hub_session where expires_at < clock_timestamp()"); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, "insert into hub_session (token_hash, expires_at) values ($1, $2)", sha256Hex(token), now.Add(hubSessionLife))
				return err
			}); err != nil {
				return err
			}
			s.setHubCookie(w, r, hubCookie, token, int64(hubSessionLife/time.Second))
			csrf = ""
		}
		if !hexCSRF.MatchString(csrf) {
			csrf = auth.NewCSRF()
			s.setHubCookie(w, r, hubCSRFCookie, csrf, int64(hubSessionLife/time.Second))
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("csrf", csrf), kv("targets", h.listed())})
	})
}

type slot struct {
	id, target, email string
	expires           time.Time
	used              *time.Time
}

// HubAccounts is GET /v1/hub/accounts.
func (s *Service) HubAccounts() adminreq.Handler {
	return s.hubRoute(adminreq.Input{}, func(w http.ResponseWriter, r *http.Request, h *Hub, _, _ *reqin.Object, _ string) error {
		noStore(w)
		id, err := s.hubSessionOf(r)
		if err != nil {
			return err
		}
		var rows []slot
		if err := s.DB.WithoutStore(r.Context(), func(ctx context.Context, tx *tenancy.Tx) (err error) {
			rows, err = adminreq.Scan(ctx, tx, func(v *slot) []any { return []any{&v.id, &v.target, &v.email, &v.expires, &v.used} },
				"select id::text, target_id, admin_email, expires_at, last_used_at from hub_account_slot where hub_session_id = $1 and expires_at > clock_timestamp() order by created_at, id", id)
			return err
		}); err != nil {
			return err
		}
		accounts := []obj{}
		for _, v := range rows {
			if t := h.target(v.target); t != nil {
				accounts = append(accounts, obj{kv("id", v.id), kv("targetId", v.target), kv("targetLabel", t.Label), kv("adminEmail", v.email), kv("expiresAt", jsval.ISO(v.expires)), kv("lastUsedAt", jsval.ISOOrNil(v.used))})
			}
		}
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("targets", h.listed()), kv("accounts", accounts)})
	})
}

func enrolAAD(stateHash, session, target string) string {
	return "enrol|" + stateHash + "|" + session + "|" + target
}
func slotAAD(slot, session, target string) string {
	return "slot|" + slot + "|" + session + "|" + target
}

// HubEnrol is POST /v1/hub/enrol: begin adding an account on a configured server.
func (s *Service) HubEnrol() adminreq.Handler {
	in := adminreq.Input{Body: reqin.Shape(field("targetId", adminreq.Text(0, 64)))}
	return s.hubRoute(in, func(w http.ResponseWriter, r *http.Request, h *Hub, b, _ *reqin.Object, _ string) error {
		session, err := s.hubMutation(r, h)
		if err != nil {
			return err
		}
		noStore(w)
		t := h.target(b.Text("targetId"))
		if t == nil {
			return coded(http.StatusBadRequest, "HUB_UNKNOWN_TARGET", "", "unknown server")
		}
		state, verifier := randomURLToken(32), randomURLToken(48)
		stateHash := sha256Hex(state)
		sealed, err := h.seal(verifier, enrolAAD(stateHash, session, t.ID))
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(sealed)
		if err := s.DB.WithoutStore(r.Context(), func(ctx context.Context, tx *tenancy.Tx) error {
			if _, err := tx.Exec(ctx, "delete from hub_enrolment where expires_at < clock_timestamp()"); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, "insert into hub_enrolment (state_hash, hub_session_id, target_id, verifier_sealed, expires_at) values ($1, $2, $3, $4::text::jsonb, $5)",
				stateHash, session, t.ID, string(raw), s.nowMS().Add(hubEnrolLife))
			return err
		}); err != nil {
			return err
		}
		q := formEncode([2]string{"client_id", t.ClientID}, [2]string{"redirect_uri", h.callbackURI(t.ID)}, [2]string{"state", state}, [2]string{"code_challenge", s256(verifier)}, [2]string{"code_challenge_method", "S256"})
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("redirectTo", t.Origin+"/admin/handoff?"+q)})
	})
}

// callAt sends one request to a target and returns what came back, capped. ok is false for any transport failure.
func (h *Hub) callAt(ctx context.Context, timeout time.Duration, method, url string, header http.Header, body []byte, cap int64) (status int, resp http.Header, out []byte, ok bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return 0, nil, nil, false
	}
	req.Header = header
	res, err := h.Client.Do(req)
	if err != nil {
		return 0, nil, nil, false
	}
	defer res.Body.Close()
	if cap < 0 || res.StatusCode >= 300 && res.StatusCode < 400 {
		return res.StatusCode, res.Header, nil, true
	}
	if res.ContentLength > cap && cap > 0 {
		return res.StatusCode, res.Header, nil, false
	}
	out, err = io.ReadAll(io.LimitReader(res.Body, cap+1))
	if err != nil || int64(len(out)) > cap {
		return res.StatusCode, res.Header, nil, false
	}
	return res.StatusCode, res.Header, out, true
}

// revokeAt signs a session out on its target, best effort: the target session ends on its own anyway.
func (h *Hub) revokeAt(ctx context.Context, t *HubTarget, token string) {
	h.callAt(ctx, revokeTimeout, http.MethodPost, t.Origin+"/v1/admin/logout", http.Header{"Authorization": {"Bearer " + token}}, nil, -1)
}

func (h *Hub) revokeSlot(ctx context.Context, v slotRow) {
	t := h.target(v.target)
	if t == nil {
		return
	}
	var sealed Sealed
	if json.Unmarshal(v.sealed, &sealed) != nil {
		return
	}
	if token, err := h.open(sealed, slotAAD(v.id, v.session, v.target)); err == nil {
		h.revokeAt(ctx, t, token)
	}
}

type slotRow struct {
	id, session, target, adminID, email string
	sealed                              []byte
}

const slotColumns = "id::text, hub_session_id::text, target_id, admin_id, admin_email, token_sealed"

func (v *slotRow) cols() []any {
	return []any{&v.id, &v.session, &v.target, &v.adminID, &v.email, &v.sealed}
}

type tokenReply struct {
	Token            string `json:"token"`
	TokenType        string `json:"tokenType"`
	ExpiresInSeconds *int64 `json:"expiresInSeconds"`
	Admin            struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	} `json:"admin"`
	Issuer string `json:"issuer"`
}

func (t tokenReply) valid() bool {
	n := func(s string, lo, hi int) bool { l := len([]rune(s)); return l >= lo && l <= hi }
	return n(t.Token, 16, 512) && t.TokenType == "Bearer" && t.ExpiresInSeconds != nil && *t.ExpiresInSeconds > 0 && n(t.Admin.ID, 1, 64) && n(t.Admin.Email, 1, 320) && n(t.Issuer, 0, 512)
}

// enrol finishes an enrolment: it spends the enrolment whatever happens, redeems the code at the target and keeps the account.
func (s *Service) enrol(ctx context.Context, h *Hub, session, targetID string, q *reqin.Object) (slotID, refusal string, err error) {
	t := h.target(targetID)
	if t == nil {
		return "", "unknown_target", nil
	}
	code, state := q.Text("code"), q.Text("state")
	if code == "" || state == "" || len([]rune(code)) > 128 || len([]rune(state)) > 256 {
		return "", "bad_request", nil
	}
	stateHash := sha256Hex(state)
	var sealedRaw []byte
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "delete from hub_enrolment where state_hash = $1 and hub_session_id = $2 and target_id = $3 and expires_at > clock_timestamp() returning verifier_sealed", stateHash, session, targetID).Scan(&sealedRaw)
	})
	if tenancy.NoRows(err) {
		return "", "unknown_state", nil
	}
	if err != nil {
		return "", "", err
	}
	// RFC 9207: the code must come from the server the enrolment was sent to.
	if q.Text("iss") != t.Origin {
		return "", "issuer_mismatch", nil
	}
	var sealed Sealed
	if err := json.Unmarshal(sealedRaw, &sealed); err != nil {
		return "", "", err
	}
	verifier, err := h.open(sealed, enrolAAD(stateHash, session, targetID))
	if err != nil {
		return "", "", err
	}
	// From here the target has issued a session: it is stored or revoked whether or not the browser waits.
	ctx, cancel := settled(ctx)
	defer cancel()
	body, _ := json.Marshal(obj{kv("grantType", "authorization_code"), kv("clientId", t.ClientID), kv("clientSecret", t.ClientSecret), kv("redirectUri", h.callbackURI(t.ID)), kv("code", code), kv("codeVerifier", verifier)})
	status, _, raw, ok := h.callAt(ctx, redeemTimeout, http.MethodPost, t.Origin+"/v1/admin/handoff/token", http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}}, body, tokenBodyCap)
	var reply tokenReply
	if !ok || status != 200 || json.Unmarshal(raw, &reply) != nil || !reply.valid() {
		return "", "redeem_failed", nil
	}
	if reply.Issuer != t.Origin {
		h.revokeAt(ctx, t, reply.Token)
		return "", "issuer_mismatch", nil
	}
	expires := s.nowMS().Add(time.Duration(*reply.ExpiresInSeconds) * time.Second)
	var old *slotRow
	err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		v := slotRow{}
		err := tx.QueryRow(ctx, "select "+slotColumns+" from hub_account_slot where hub_session_id = $1 and target_id = $2 and admin_id = $3 limit 1 for update", session, t.ID, reply.Admin.ID).Scan(v.cols()...)
		old = &v
		if tenancy.NoRows(err) {
			old, err = nil, nil
		}
		if err != nil {
			return err
		}
		slotID = randomUUID()
		if old != nil {
			slotID = old.id
		}
		sealed, err := h.seal(reply.Token, slotAAD(slotID, session, t.ID))
		if err != nil {
			return err
		}
		raw, _ := json.Marshal(sealed)
		if old != nil {
			_, err = tx.Exec(ctx, "update hub_account_slot set token_sealed = $2::text::jsonb, admin_email = $3, expires_at = $4 where id = $1", slotID, string(raw), reply.Admin.Email, expires)
			return err
		}
		_, err = tx.Exec(ctx, "insert into hub_account_slot (id, hub_session_id, target_id, admin_id, admin_email, token_sealed, expires_at) values ($1, $2, $3, $4, $5, $6::text::jsonb, $7)",
			slotID, session, t.ID, reply.Admin.ID, reply.Admin.Email, string(raw), expires)
		return err
	})
	if err != nil {
		h.revokeAt(ctx, t, reply.Token) // nothing keeps it now
		return "", "", err
	}
	if old != nil {
		h.revokeSlot(ctx, *old)
	}
	return slotID, "", nil
}

// HubCallback is GET /v1/hub/callback/{targetId}: the target sends the browser here with a one-use code.
func (s *Service) HubCallback() adminreq.Handler {
	in := adminreq.Input{Param: "targetId", ID: adminreq.Text(0, 64), Query: reqin.Shape(field("code", reqin.Optional(adminreq.Text(0, 128))), field("state", reqin.Optional(adminreq.Text(0, 256))),
		field("iss", reqin.Optional(adminreq.Text(0, 512))))}
	return s.hubRoute(in, func(w http.ResponseWriter, r *http.Request, h *Hub, _, q *reqin.Object, targetID string) error {
		noStore(w)
		w.Header().Set("Referrer-Policy", "no-referrer")
		back := h.Origin + hubReturnPath
		session, err := s.hubLive(r.Context(), auth.Cookie(r, hubCookie))
		if err != nil {
			return err
		}
		if session == "" {
			return redirect(w, back+"?error=no_session")
		}
		slotID, refusal, err := s.enrol(r.Context(), h, session, targetID, q)
		if err != nil {
			return err
		}
		if refusal != "" {
			s.Log.Warn("hub_enrolment_refused", "targetId", targetID, "reason", refusal)
			return redirect(w, back+"?error="+refusal)
		}
		s.Log.Info("hub_account_enrolled", "targetId", targetID, "slotId", slotID)
		return redirect(w, back+"?enrolled="+slotID)
	})
}

// HubForget is DELETE /v1/hub/accounts/{slotId}.
func (s *Service) HubForget() adminreq.Handler {
	in := adminreq.Input{Param: "slotId", ID: reqin.String(reqin.Pattern(uuidText.String()))}
	return s.hubRoute(in, func(w http.ResponseWriter, r *http.Request, h *Hub, _, _ *reqin.Object, slotID string) error {
		session, err := s.hubMutation(r, h)
		if err != nil {
			return err
		}
		noStore(w)
		ctx, cancel := settled(r.Context()) // once the row is gone only this request can revoke its bearer
		defer cancel()
		var v slotRow
		err = s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			return tx.QueryRow(ctx, "delete from hub_account_slot where id = $1 and hub_session_id = $2 returning "+slotColumns, slotID, session).Scan(v.cols()...)
		})
		if tenancy.NoRows(err) {
			return coded(http.StatusNotFound, "HUB_SLOT_NOT_FOUND", "", "no such saved account")
		}
		if err != nil {
			return err
		}
		h.revokeSlot(ctx, v)
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true)})
	})
}

// HubSignOut is POST /v1/hub/signout: every saved account is revoked on its server, then the hub session ends.
func (s *Service) HubSignOut() adminreq.Handler {
	return s.hubRoute(adminreq.Input{}, func(w http.ResponseWriter, r *http.Request, h *Hub, _, _ *reqin.Object, _ string) error {
		session, err := s.hubMutation(r, h)
		if err != nil {
			return err
		}
		noStore(w)
		ctx, cancel := settled(r.Context())
		defer cancel()
		var rows []slotRow
		if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) (err error) {
			if rows, err = adminreq.Scan(ctx, tx, func(v *slotRow) []any { return v.cols() }, "delete from hub_account_slot where hub_session_id = $1 returning "+slotColumns, session); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "delete from hub_session where id = $1", session)
			return err
		}); err != nil {
			return err
		}
		var revoking sync.WaitGroup // all at once, as the TypeScript engine does: a slow target delays no other
		for _, v := range rows {
			revoking.Go(func() { h.revokeSlot(ctx, v) })
		}
		revoking.Wait()
		s.setHubCookie(w, r, hubCookie, "", 0)
		s.setHubCookie(w, r, hubCSRFCookie, "", 0)
		return httpx.WriteJSON(w, http.StatusOK, obj{kv("ok", true)})
	})
}

func pathAllowed(sub string) bool {
	if sub == "" || len(sub) > 1024 {
		return false
	}
	for _, seg := range strings.Split(sub, "/") {
		if !segment.MatchString(seg) || seg == "." || seg == ".." {
			return false
		}
	}
	return !denied.MatchString(sub)
}

// HubRelay is the relay /v1/hub/accounts/{slotId}/admin/*: one admin API call for a saved account. The bearer never reaches the
// browser, and only an allow-listed admin path on that target's origin is called.
func (s *Service) HubRelay() adminreq.Handler {
	return open(func(w http.ResponseWriter, r *http.Request) error {
		h := s.Hub
		if h == nil {
			return hubOff()
		}
		slotID := shopreq.Param(r, "slotId")
		// A browser, and the TypeScript server's URL parser, resolve dot segments before routing; a path that no longer reaches this
		// route is no route, and so is an empty slot id.
		p := whatwgPath(r.URL.EscapedPath())
		prefix := "/v1/hub/accounts/" + slotID + "/admin/"
		if slotID == "" || !strings.HasPrefix(p, prefix) {
			w.Header().Set("Content-Type", "text/plain; charset=UTF-8")
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, "404 Not Found")
			return nil
		}
		noStore(w)
		sub := p[len(prefix):]
		// The path is checked before the session is touched: a refused path changes nothing.
		if !uuidText.MatchString(slotID) || !pathAllowed(sub) {
			return coded(http.StatusBadRequest, "HUB_PATH_REFUSED", "", "path not allowed through the hub")
		}
		var session string
		var err error
		if r.Method == http.MethodGet {
			session, err = s.hubSessionOf(r)
		} else {
			session, err = s.hubMutation(r, h)
		}
		if err != nil {
			return err
		}
		var body []byte
		if r.Method != http.MethodGet {
			if body, err = io.ReadAll(r.Body); err != nil {
				return err
			}
		}
		return s.relay(w, r, h, session, slotID, sub, body)
	})
}

func (s *Service) relay(w http.ResponseWriter, r *http.Request, h *Hub, session, slotID, sub string, body []byte) error {
	ctx := r.Context()
	if r.Method != http.MethodGet { // the target may act on it: finish and record what it answered
		var cancel context.CancelFunc
		ctx, cancel = settled(ctx)
		defer cancel()
	}
	var v slotRow
	err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		return tx.QueryRow(ctx, "select "+slotColumns+" from hub_account_slot where id = $1 and hub_session_id = $2 and expires_at > clock_timestamp() limit 1", slotID, session).Scan(v.cols()...)
	})
	t := h.target(v.target)
	if tenancy.NoRows(err) || err == nil && t == nil {
		return coded(http.StatusNotFound, "HUB_SLOT_NOT_FOUND", "", "no such saved account")
	}
	if err != nil {
		return err
	}
	again := coded(http.StatusUnauthorized, "HUB_SLOT_REAUTH", "", "this saved account needs a new sign-in")
	var sealed Sealed
	if json.Unmarshal(v.sealed, &sealed) != nil {
		return again
	}
	token, err := h.open(sealed, slotAAD(v.id, v.session, v.target))
	if err != nil {
		return again
	}
	header := http.Header{"Authorization": {"Bearer " + token}}
	if ct, ok := auth.Header(r, "Content-Type"); ok && ct != "" {
		header.Set("Content-Type", ct)
	}
	if a, ok := auth.Header(r, "Accept"); ok && a != "" {
		header.Set("Accept", a)
	}
	if v, _ := auth.Header(r, "X-Store-Slug"); storeTag.MatchString(v) {
		header.Set("X-Store-Slug", v)
	}
	if v, _ := auth.Header(r, "Idempotency-Key"); keyTag.MatchString(v) {
		header.Set("Idempotency-Key", v)
	}
	search := ""
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		search = "?" + r.URL.RawQuery
	}
	upstream := coded(http.StatusBadGateway, "HUB_UPSTREAM", "", "the server did not answer")
	var send []byte
	if r.Method != http.MethodGet {
		send = body
	}
	status, resp, out, ok := h.callAt(ctx, proxyTimeout, r.Method, t.Origin+"/v1/admin/"+sub+search, header, send, proxyBodyCap)
	switch {
	case !ok || status >= 300 && status < 400:
		return upstream
	case status == http.StatusUnauthorized:
		// The target ended this session (sign-out, password reset, revocation): the saved account needs a new sign-in.
		if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := tx.Exec(ctx, "delete from hub_account_slot where id = $1", v.id)
			return err
		}); err != nil {
			return err
		}
		return again
	}
	if err := s.DB.WithoutStore(ctx, func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := tx.Exec(ctx, "update hub_account_slot set last_used_at = clock_timestamp() where id = $1", v.id)
		return err
	}); err != nil {
		return err
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if ct := resp.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(status)
	if status != http.StatusNoContent && status != http.StatusNotModified {
		_, _ = w.Write(out)
	}
	return nil
}

// open wraps a route outside /v1/admin: the TypeScript engine shows those routes' input errors as the validator made them.
func open(handle adminreq.Handler) adminreq.Handler {
	return func(w http.ResponseWriter, r *http.Request) error { return reqin.Answer(w, handle(w, r)) }
}

// redirect is a bare 302: Hono sends the Location header and no body.
func redirect(w http.ResponseWriter, to string) error {
	w.Header().Set("Location", to)
	w.WriteHeader(http.StatusFound)
	return nil
}

// whatwgPath resolves the dot segments of a path as a URL parser does, percent-encoded dots included.
func whatwgPath(p string) string {
	segs := strings.Split(p, "/")
	out := make([]string, 0, len(segs))
	for i, s := range segs {
		l, last := strings.ToLower(s), i == len(segs)-1
		switch l {
		case "..", ".%2e", "%2e.", "%2e%2e":
			if len(out) > 1 {
				out = out[:len(out)-1]
			}
			if last {
				out = append(out, "")
			}
		case ".", "%2e":
			if last {
				out = append(out, "")
			}
		default:
			out = append(out, s)
		}
	}
	return strings.Join(out, "/")
}

// settledLimit bounds the work of a change once the browser can no longer cancel it.
const settledLimit = time.Minute

// settled is r's context for work that must finish although the browser goes away: the TypeScript engine cancels nothing on a
// disconnect, and a change left half done (a row committed without its audit row or its revocation) is worse than a late answer.
func settled(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), settledLimit)
}
