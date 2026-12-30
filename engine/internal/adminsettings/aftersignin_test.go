package adminsettings

import (
	"strings"
	"testing"
)

// Where a customer goes after signing in: an https address that an owner sets; no agent and no manager does.
func TestTheAddressAfterSignInIsAnOwnersHTTPSAddress(t *testing.T) {
	const store = "/v1/admin/settings/store"
	x := newShop(t, "after-sign-in", `{"auth":{"appleServicesId":"com.example.shop"}}`)
	x.want(200, `"afterSignInUrl":null`, "GET", store, "")
	for _, bad := range []string{"http://example.com", "https://a:b@example.com", "https://example.com/#top", "/account", "javascript:alert(1)"} {
		x.want(400, "afterSignInUrl", "PATCH", store, `{"afterSignInUrl":"`+bad+`"}`)
	}
	x.want(200, "", "PATCH", store, `{"afterSignInUrl":"https://example.com/welcome?a=1","expected":{"afterSignInUrl":null}}`)
	x.want(200, `"afterSignInUrl":"https://example.com/welcome?a=1"`, "GET", store, "")
	x.want(200, `"appleServicesId":"com.example.shop"`, "GET", store, "") // the rest of auth stays
	x.want(409, "CHANGED_SINCE_OPENED", "PATCH", store, `{"afterSignInUrl":null,"expected":{"afterSignInUrl":null}}`)

	manager := x.member("manager")
	if status, answer := x.as(manager, "PATCH", store, `{"afterSignInUrl":"https://elsewhere.example"}`); status != 403 {
		t.Fatalf("a manager: %d %s", status, answer)
	}
	// An agent's sign-in is a session bound to a live token of its own, here with a manager's rights.
	bot := x.member("manager")
	x.texts(`update admin_user set kind = 'agent' where id in (select admin_user_id from session where token_hash = encode(sha256('` + bot + `'), 'hex')) returning id::text`)
	agent := "sra_synthetic-after-sign-in"
	x.texts(`with t as (insert into admin_api_token (admin_user_id, store_id, name, token_hash) select admin_user_id, $store, 'bot', encode(sha256('` + agent + `'), 'hex')
		from session where token_hash = encode(sha256('` + bot + `'), 'hex') returning id, admin_user_id)
		insert into session (admin_user_id, token_hash, expires_at, api_token_id) select admin_user_id, encode(sha256('` + agent + `'), 'hex'), '2099-01-01', id from t returning id::text`)
	if status, answer := x.as(agent, "PATCH", store, `{"afterSignInUrl":"https://elsewhere.example"}`); status != 403 {
		t.Fatalf("an agent: %d %s", status, answer)
	} else if !strings.Contains(answer, "AGENT_NOT_ALLOWED") {
		t.Fatal(answer)
	}
	x.want(200, `"afterSignInUrl":"https://example.com/welcome?a=1"`, "GET", store, "")

	x.want(200, "", "PATCH", store, `{"afterSignInUrl":null}`)
	x.want(200, `"afterSignInUrl":null`, "GET", store, "")
}
