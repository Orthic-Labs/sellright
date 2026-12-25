package adminsystem

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func digest(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

type fixture struct {
	t       *testing.T
	w       *world
	exec    func(sql string)
	texts   func(sql string) []string
	logs    *bytes.Buffer
	plainID string
}

// fixtureFor builds a service over a database of its own making: one store, an installation administrator with a password and
// recovery codes, an ordinary owner and sessions of each.
func fixtureFor(t *testing.T, tag string) *fixture {
	db := testdb.Open(t, "8")
	o := owner(t)
	f := &fixture{t: t, logs: &bytes.Buffer{}}
	f.exec = func(sql string) {
		if err := o.Exec(sql); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	f.texts = func(sql string) []string {
		out, err := o.Texts(sql)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	world := replay.NewWorld(t)
	f.w = openWorld(t, db, world, true)
	f.w.svc.Log = slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f.w.svc.Deps.Log = f.w.svc.Log
	hash := auth.HashPassword("correct horse battery")
	store, inst, plain := "ada00001-0000-4000-8000-00000000"+tag+"01", "ada00002-0000-4000-8000-00000000"+tag+"01", "ada00002-0000-4000-8000-00000000"+tag+"02"
	f.exec("DELETE FROM admin_user_store; DELETE FROM session; DELETE FROM admin_recovery_code; DELETE FROM admin_totp_used_step; DELETE FROM setup_claim_token; DELETE FROM admin_user")
	f.exec(fmt.Sprintf(`INSERT INTO store (id, slug, name, currency, config) VALUES ('%s', 'safety-%s', 'Safety', 'USD', '{}') ON CONFLICT DO NOTHING`, store, tag))
	for _, p := range [][2]string{{inst, "true"}, {plain, "false"}} {
		f.exec(fmt.Sprintf(`INSERT INTO admin_user (id, email, password_hash, is_installation_admin) VALUES ('%s', '%s-%s@example.com', '%s', %s)`, p[0], p[0][len(p[0])-4:], tag, hash, p[1]))
		f.exec(fmt.Sprintf(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('%s', '%s', 'owner')`, p[0], store))
		f.exec(fmt.Sprintf(`INSERT INTO session (admin_user_id, token_hash, expires_at, step_up_at, step_up_epoch) VALUES ('%s', '%s', '2099-01-01', now(), 0)`, p[0], digest("tok-"+p[0])))
	}
	f.plainID = inst
	return f
}

func (f *fixture) do(method, path, body, adminID string, extra ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:1"
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if adminID != "" {
		r.Header.Set("Cookie", "sr_admin=tok-"+adminID+"; sr_csrf=c5")
		r.Header.Set("X-Csrf-Token", "c5")
	}
	for i := 0; i+1 < len(extra); i += 2 {
		r.Header.Set(extra[i], extra[i+1])
	}
	rec := httptest.NewRecorder()
	f.w.raw.ServeHTTP(rec, r)
	return rec
}

// Of any number of requests that carry the same recovery code at once, one succeeds: the code is spent by one UPDATE.
func TestRecoveryCodeSpendsOnce(t *testing.T) {
	f := fixtureFor(t, "01")
	f.exec(fmt.Sprintf(`INSERT INTO admin_recovery_code (admin_user_id, code_hash) VALUES ('%s', '%s')`, f.plainID, digest("sellright-recovery:abcdefghijklmnop")))
	f.exec(fmt.Sprintf(`INSERT INTO admin_passkey_credential (admin_user_id, rp_id, credential_id, public_key, device_type, backed_up, label, epoch) VALUES ('%s', 'x.example', 'c1', 'k', 'singleDevice', false, 'K', 0)`, f.plainID))
	var wg sync.WaitGroup
	ok := make([]int, 6)
	for i := range ok {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok[i] = f.do("POST", "/v1/admin/step-up", `{"password":"correct horse battery","totp":"abcd-efgh-ijkl-mnop"}`, f.plainID).Code
		}()
	}
	wg.Wait()
	n := 0
	for _, c := range ok {
		if c == 200 {
			n++
		} else if c != 401 && c != 409 {
			t.Errorf("unexpected status %d", c)
		}
	}
	if n != 1 {
		t.Fatalf("%d requests spent one recovery code: %v", n, ok)
	}
}

// A claim link redeems once, whatever the number of requests that carry it.
func TestSetupClaimRedeemsOnce(t *testing.T) {
	f := fixtureFor(t, "02")
	f.exec("DELETE FROM admin_user_store; DELETE FROM session; DELETE FROM admin_recovery_code; DELETE FROM admin_passkey_credential; DELETE FROM admin_user")
	f.exec(fmt.Sprintf(`INSERT INTO setup_claim_token (token_hash, expires_at) VALUES ('%s', '2099-01-01')`, digest("link-token")))
	var wg sync.WaitGroup
	codes := make([]int, 6)
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			codes[i] = f.do("POST", "/v1/setup/claim", fmt.Sprintf(`{"token":"link-token","email":"claim%d@example.com","name":"N","password":"correct horse battery"}`, i), "").Code
		}()
	}
	wg.Wait()
	n := 0
	for _, c := range codes {
		if c == 200 {
			n++
		} else if c != 404 {
			t.Errorf("unexpected status %d", c)
		}
	}
	if n != 1 {
		t.Fatalf("%d claims succeeded: %v", n, codes)
	}
	if got := f.texts("SELECT count(*)::text FROM admin_user"); got[0] != "1" {
		t.Fatalf("%v admin users", got)
	}
}

// Whoever prepares a store may work through an agent seat. It owns nothing: the link still works and hands over that store, not a new one.
func TestAnAgentSeatDoesNotClaim(t *testing.T) {
	f := fixtureFor(t, "05")
	f.exec("DELETE FROM admin_user_store; DELETE FROM session; DELETE FROM admin_recovery_code; DELETE FROM admin_passkey_credential; DELETE FROM admin_user")
	f.exec(`WITH a AS (INSERT INTO admin_user (email, password_hash, name, kind) VALUES ('agent@agents.invalid', '', 'Agent: setup', 'agent') RETURNING id)
		INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT a.id, store.id, 'manager' FROM a, store`)
	stores := f.texts("SELECT count(*)::text FROM store")[0]
	f.exec(fmt.Sprintf(`INSERT INTO setup_claim_token (token_hash, expires_at) VALUES ('%s', '2099-01-01')`, digest("link-token")))
	if got := f.do("GET", "/v1/setup/status", "", ""); got.Code != 200 {
		t.Fatalf("status %d %s", got.Code, got.Body)
	}
	if got := f.do("POST", "/v1/setup/claim", `{"token":"link-token","email":"owner@example.com","name":"N","password":"correct horse battery"}`, ""); got.Code != 200 {
		t.Fatalf("claim %d %s", got.Code, got.Body)
	}
	if got := f.texts("SELECT count(*)::text FROM store")[0]; got != stores {
		t.Fatalf("%s stores, there were %s", got, stores)
	}
	if got := f.do("GET", "/v1/setup/status", "", ""); got.Code != 404 {
		t.Fatalf("status after the claim: %d", got.Code)
	}
}

// The master key is in one answer and nowhere else: not in a log line, not in an audit row, not in the error of a refused request.
func TestRecoveryKitKeepsTheKeyOut(t *testing.T) {
	f := fixtureFor(t, "03")
	rec := f.do("GET", "/v1/admin/system/recovery-kit", "", f.plainID)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), masterKey) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	denied := f.do("GET", "/v1/admin/system/recovery-kit", "", "ada00002-0000-4000-8000-000000000302")
	if denied.Code != 403 || strings.Contains(denied.Body.String(), masterKey) {
		t.Fatalf("%d %s", denied.Code, denied.Body)
	}
	bad := f.do("POST", "/v1/admin/step-up", `{"password":"wrong password here"}`, f.plainID)
	if bad.Code != 401 || strings.Contains(bad.Body.String(), "wrong password here") {
		t.Fatalf("%d %s", bad.Code, bad.Body)
	}
	if strings.Contains(f.logs.String(), masterKey) || strings.Contains(f.logs.String(), "wrong password here") {
		t.Fatal("a secret reached the log")
	}
	for _, row := range f.texts("SELECT to_jsonb(x)::text FROM audit_log x") {
		if strings.Contains(row, masterKey) || strings.Contains(row, "wrong password here") {
			t.Fatalf("a secret reached an audit row: %s", row)
		}
	}
	if got := f.texts("SELECT action FROM audit_log WHERE entity = 'installation' ORDER BY action"); len(got) == 0 {
		t.Fatal("the download left no audit row")
	}
}

// capture answers every call to a target and keeps what it was sent.
type capture struct {
	mu    sync.Mutex
	calls []string
	reply func(path string, body string) (int, string)
}

func (c *capture) RoundTrip(r *http.Request) (*http.Response, error) {
	var raw []byte
	if r.Body != nil {
		raw, _ = io.ReadAll(r.Body)
	}
	c.mu.Lock()
	c.calls = append(c.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(raw))
	c.mu.Unlock()
	status, body := c.reply(r.URL.Path, string(raw))
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

// An enrolment is spent once however many callbacks carry its state; the code verifier the target receives belongs to the
// challenge the browser was sent; the token it hands back is sealed at rest and never leaves the hub.
func TestHubEnrolmentIsOneUseAndSealed(t *testing.T) {
	f := fixtureFor(t, "04")
	cap := &capture{reply: func(path, _ string) (int, string) {
		if path == "/v1/admin/handoff/token" {
			return 200, `{"token":"target-session-token-0123456789","tokenType":"Bearer","expiresInSeconds":3600,"admin":{"id":"adm-9","email":"x@one.example"},"issuer":"https://one.example.com"}`
		}
		return 200, `{"ok":true}`
	}}
	f.w.svc.Hub.Client.Transport = cap
	f.exec("DELETE FROM hub_account_slot; DELETE FROM hub_enrolment; DELETE FROM hub_session")
	hubHeaders := func(csrf string) []string {
		return []string{"Origin", "https://hub.example.com", "Cookie", "sr_hub=" + hubTokenFor + "; sr_hub_csrf=" + csrf, "X-Hub-Csrf", csrf}
	}
	_ = hubHeaders
	start := f.do("POST", "/v1/hub/session", "", "", "Origin", "https://hub.example.com")
	if start.Code != 200 {
		t.Fatalf("%d %s", start.Code, start.Body)
	}
	cookies := strings.Join(start.Header().Values("Set-Cookie"), "; ")
	token := between(cookies, "sr_hub=", ";")
	csrf := between(cookies, "sr_hub_csrf=", ";")
	h := []string{"Origin", "https://hub.example.com", "Cookie", "sr_hub=" + token + "; sr_hub_csrf=" + csrf, "X-Hub-Csrf", csrf}
	enrol := f.do("POST", "/v1/hub/enrol", `{"targetId":"target-one"}`, "", h...)
	if enrol.Code != 200 {
		t.Fatalf("%d %s", enrol.Code, enrol.Body)
	}
	to := between(enrol.Body.String(), `"redirectTo":"`, `"`)
	state, challenge := between(to, "state=", "&"), between(to, "code_challenge=", "&")
	var wg sync.WaitGroup
	back := make([]string, 5)
	for i := range back {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := f.do("GET", "/v1/hub/callback/target-one?code=code-1&state="+state+"&iss=https://one.example.com", "", "", h...)
			back[i] = rec.Header().Get("Location")
		}()
	}
	wg.Wait()
	enrolled := 0
	for _, l := range back {
		if strings.Contains(l, "enrolled=") {
			enrolled++
		} else if !strings.Contains(l, "error=unknown_state") {
			t.Errorf("unexpected %s", l)
		}
	}
	if enrolled != 1 {
		t.Fatalf("%d callbacks enrolled: %v", enrolled, back)
	}
	var redeems int
	for _, c := range cap.calls {
		if strings.HasPrefix(c, "POST /v1/admin/handoff/token") {
			redeems++
			verifier := between(c, `"codeVerifier":"`, `"`)
			if s256(verifier) != challenge {
				t.Errorf("the verifier sent does not match the challenge shown to the browser")
			}
		}
	}
	if redeems != 1 {
		t.Fatalf("%d redemptions", redeems)
	}
	for _, row := range f.texts("SELECT to_jsonb(x)::text FROM hub_account_slot x") {
		if strings.Contains(row, "target-session-token") {
			t.Fatal("the target's token is stored in the clear")
		}
	}
	list := f.do("GET", "/v1/hub/accounts", "", "", h...)
	if strings.Contains(list.Body.String(), "target-session-token") || strings.Contains(list.Body.String(), "token") {
		t.Fatalf("the account list shows a token: %s", list.Body)
	}
	if strings.Contains(f.logs.String(), "target-session-token") {
		t.Fatal("the target's token reached the log")
	}
	// The relay adds the bearer, and a 401 from the target ends the saved account.
	slot := f.texts("SELECT id::text FROM hub_account_slot")[0]
	cap.reply = func(string, string) (int, string) { return 200, `{"items":[]}` }
	if rec := f.do("GET", "/v1/hub/accounts/"+slot+"/admin/orders?x=1", "", "", h...); rec.Code != 200 || !strings.Contains(cap.calls[len(cap.calls)-1], "Bearer target-session-token-0123456789") {
		t.Fatalf("%d %s %v\n%s", rec.Code, rec.Body, cap.calls[len(cap.calls)-1], f.logs)
	}
	cap.reply = func(string, string) (int, string) { return 401, `{}` }
	if rec := f.do("GET", "/v1/hub/accounts/"+slot+"/admin/orders", "", "", h...); rec.Code != 401 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if n := f.texts("SELECT count(*)::text FROM hub_account_slot")[0]; n != "0" {
		t.Fatalf("a refused session left its slot: %s", n)
	}
}

const hubTokenFor = ""

func between(s, from, to string) string {
	_, after, _ := strings.Cut(s, from)
	out, _, _ := strings.Cut(after, to)
	return out
}

func TestProxyPaths(t *testing.T) {
	for p, want := range map[string]bool{"orders": true, "orders/123": true, "a/b.c_d~e-f": true, "": false, "orders/": false, "a//b": false, "../x": false, "./x": false, "a b": false, "a%2Fb": false,
		"handoff/token": false, "Login": false, "passkeys/1": false, "Password/reset": false, "2fa": false, "step-up": false, "api-tokens": false, "staff/accept": false, "staff": true, "login-history": true} {
		if got := pathAllowed(p); got != want {
			t.Errorf("%q: %v", p, got)
		}
	}
}
