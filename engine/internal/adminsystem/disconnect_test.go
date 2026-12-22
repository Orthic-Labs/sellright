package adminsystem

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// leaving is a target reached by a browser that goes away: the first call that matches `at` ends the browser's request, and a
// call only arrives if its own context is still alive.
type leaving struct {
	mu      sync.Mutex
	at      string
	gone    func()
	arrived []string
	email   string // what the redeemed account is called, as a JSON string body
}

func (l *leaving) RoundTrip(r *http.Request) (*http.Response, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.at != "" && r.URL.Path == l.at {
		l.gone()
	}
	if err := r.Context().Err(); err != nil {
		return nil, err
	}
	l.arrived = append(l.arrived, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	body := `{"ok":true}`
	if r.URL.Path == "/v1/admin/handoff/token" {
		body = `{"token":"target-session-token-0123456789","tokenType":"Bearer","expiresInSeconds":3600,"admin":{"id":"adm-9","email":"` + l.email + `"},"issuer":"https://one.example.com"}`
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

const revoked = "POST /v1/admin/logout Bearer target-session-token-0123456789"

// What a browser's disconnect must not undo: a redeemed token is stored, a forgotten or signed-out account is revoked on its
// server, and a token that cannot be stored is revoked.
func TestHubWorkOutlivesTheBrowser(t *testing.T) {
	f := fixtureFor(t, "07")
	target := &leaving{email: "x@one.example"}
	f.w.svc.Hub.Client.Transport = target
	f.exec("DELETE FROM hub_account_slot; DELETE FROM hub_enrolment; DELETE FROM hub_session")

	send := func(at, method, path, body string, headers []string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		target.at, target.gone, target.arrived = at, cancel, nil
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1"
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(headers); i += 2 {
			r.Header.Set(headers[i], headers[i+1])
		}
		rec := httptest.NewRecorder()
		f.w.raw.ServeHTTP(rec, r)
		return rec
	}
	start := send("", "POST", "/v1/hub/session", "", []string{"Origin", "https://hub.example.com"})
	if start.Code != 200 {
		t.Fatalf("%d %s", start.Code, start.Body)
	}
	cookies := strings.Join(start.Header().Values("Set-Cookie"), "; ")
	token, csrf := between(cookies, "sr_hub=", ";"), between(cookies, "sr_hub_csrf=", ";")
	h := []string{"Origin", "https://hub.example.com", "Cookie", "sr_hub=" + token + "; sr_hub_csrf=" + csrf, "X-Hub-Csrf", csrf}
	enrol := func(at string) *httptest.ResponseRecorder {
		begun := send("", "POST", "/v1/hub/enrol", `{"targetId":"target-one"}`, h)
		if begun.Code != 200 {
			t.Fatalf("%d %s", begun.Code, begun.Body)
		}
		state := between(between(begun.Body.String(), `"redirectTo":"`, `"`), "state=", "&")
		return send(at, "GET", "/v1/hub/callback/target-one?code=code-1&state="+state+"&iss=https://one.example.com", "", h)
	}
	slots := func() string { return f.texts("SELECT count(*)::text FROM hub_account_slot")[0] }
	arrived := func() string { return strings.Join(target.arrived, "\n") }

	if rec := enrol("/v1/admin/handoff/token"); !strings.Contains(rec.Header().Get("Location"), "enrolled=") || slots() != "1" {
		t.Fatalf("gone during the redemption: %d %s, %s slots", rec.Code, rec.Header().Get("Location"), slots())
	}
	slot := f.texts("SELECT id::text FROM hub_account_slot")[0]
	if rec := send("/v1/admin/logout", "DELETE", "/v1/hub/accounts/"+slot, "", h); rec.Code != 200 || arrived() != revoked || slots() != "0" {
		t.Fatalf("forget: %d %s, target got %q, %s slots", rec.Code, rec.Body, arrived(), slots())
	}

	enrol("")
	slot = f.texts("SELECT id::text FROM hub_account_slot")[0]
	if rec := send("/v1/admin/orders", "POST", "/v1/hub/accounts/"+slot+"/admin/orders", `{}`, h); rec.Code != 200 || !strings.HasPrefix(arrived(), "POST /v1/admin/orders ") {
		t.Fatalf("relayed change: %d %s, target got %q", rec.Code, rec.Body, arrived())
	}
	if n := f.texts("SELECT count(*)::text FROM hub_account_slot WHERE last_used_at IS NOT NULL")[0]; n != "1" {
		t.Fatalf("the relayed change is not recorded: %s", n)
	}
	if rec := send("/v1/admin/logout", "POST", "/v1/hub/signout", "", h); rec.Code != 200 || arrived() != revoked || slots() != "0" {
		t.Fatalf("sign-out: %d %s, target got %q, %s slots", rec.Code, rec.Body, arrived(), slots())
	}

	// A token the database refuses to keep (no text column holds a NUL) is signed out on its server.
	f.exec("DELETE FROM hub_session")
	start = send("", "POST", "/v1/hub/session", "", []string{"Origin", "https://hub.example.com"})
	cookies = strings.Join(start.Header().Values("Set-Cookie"), "; ")
	token, csrf = between(cookies, "sr_hub=", ";"), between(cookies, "sr_hub_csrf=", ";")
	h = []string{"Origin", "https://hub.example.com", "Cookie", "sr_hub=" + token + "; sr_hub_csrf=" + csrf, "X-Hub-Csrf", csrf}
	target.email = `x\u0000@one.example`
	if rec := enrol(""); rec.Code != 500 || !strings.HasSuffix(arrived(), revoked) || slots() != "0" {
		t.Fatalf("unstorable token: %d %s, target got %q, %s slots", rec.Code, rec.Body, arrived(), slots())
	}
}
