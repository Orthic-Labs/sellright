package compose_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/compose"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The whole server, on a store with auth.hostCookie: sign-up, use, sign-out.
func TestHostCookieStore(t *testing.T) {
	testdb.Store(t, testdb.Owner(t), "hostonly", `{"auth":{"hostCookie":true}}`)
	h := newApp(t, nil, compose.Extensions{}).Server.Handler()
	code, body, head := post(h, "/v1/shop/auth/register", `{"email":"host@example.com","password":"a long enough password 9!"}`, map[string]string{"X-Store-Slug": "hostonly"})
	jar := map[string]string{}
	for _, c := range (&http.Response{Header: head}).Cookies() {
		if !c.Secure || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
			t.Errorf("attributes: %s", c.Raw)
		}
		jar[c.Name] = c.Value
	}
	token, csrf := jar["__Host-sr_cust"], jar["__Host-sr_cust_csrf"]
	if code != 200 || len(jar) != 2 || token == "" || csrf == "" {
		t.Fatalf("register: %d %s %v", code, body, head["Set-Cookie"])
	}
	cookie := "__Host-sr_cust=" + token + "; __Host-sr_cust_csrf=" + csrf
	me := func(cookie string) int {
		code, _, _ := answer(h, "GET", "/v1/shop/auth/me", map[string]string{"X-Store-Slug": "hostonly", "Cookie": cookie})
		return code
	}
	if in, planted := me(cookie), me("sr_cust="+token); in != 200 || planted != 401 {
		t.Fatalf("me: %d with the host cookie, %d with the plain one", in, planted)
	}
	if code, body, _ := post(h, "/v1/shop/auth/logout", "", map[string]string{"X-Store-Slug": "hostonly", "Cookie": cookie}); code != 403 || !strings.Contains(body, "CSRF_INVALID") {
		t.Fatalf("logout without the header: %d %s", code, body)
	}
	code, body, head = post(h, "/v1/shop/auth/logout", "", map[string]string{"X-Store-Slug": "hostonly", "Cookie": cookie, "X-Csrf-Token": csrf})
	var cleared []string
	for _, c := range (&http.Response{Header: head}).Cookies() {
		if c.MaxAge < 0 && c.Secure {
			cleared = append(cleared, c.Name)
		}
	}
	if code != 200 || !slices.Equal(cleared, []string{"__Host-sr_cust", "__Host-sr_cust_csrf"}) || me(cookie) != 401 {
		t.Fatalf("logout: %d %s %v", code, body, head["Set-Cookie"])
	}
}
