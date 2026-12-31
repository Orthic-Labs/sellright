package adminsettings

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/admincatalog/replay"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
	"github.com/Orthic-Labs/sellright/engine/internal/weburl"
)

// shop is a store with one owner, whose requests carry the token "synthetic-" + slug.
type shop struct {
	t     *testing.T
	id    string
	h     http.Handler
	w     *replay.World
	s     *Service
	texts func(sql string) []string
	slug  string
}

func newShop(t *testing.T, slug, config string) *shop {
	db, c := testdb.Open(t, "8"), testdb.Owner(t)
	x := &shop{t: t, id: testdb.Store(t, c, slug, config), w: replay.NewWorld(t), slug: slug}
	x.texts = func(sql string) []string {
		out, err := owner(t).Texts(strings.ReplaceAll(sql, "$store", "'"+x.id+"'"))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	x.member("owner")
	x.s, x.h, _ = open(t, db, x.w)
	x.w.Answer(http.StatusOK, `{}`, 0)
	return x
}

func (x *shop) member(role string) (id string) {
	return x.texts(`with u as (insert into admin_user (email) values (gen_random_uuid()::text || '@example.com') returning id), m as (insert into admin_user_store (admin_user_id, store_id, role) select id, $store, '` + role + `' from u),
		s as (insert into session (admin_user_id, token_hash, expires_at) select id, encode(sha256(convert_to(case when '` + role + `' = 'owner' and not exists (select 1 from session where token_hash = encode(sha256('synthetic-` + x.slug + `'), 'hex'))
		then 'synthetic-` + x.slug + `' else id::text end, 'UTF8')), 'hex'), '2099-01-01' from u) select id::text from u`)[0]
}

func (x *shop) ask(method, path, body string) (int, string) {
	return x.as("synthetic-"+x.slug, method, path, body)
}

func (x *shop) as(token, method, path, body string) (int, string) {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	w := httptest.NewRecorder()
	x.h.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func (x *shop) want(status int, in string, method, path, body string) string {
	x.t.Helper()
	got, answer := x.ask(method, path, body)
	if got != status || !strings.Contains(answer, in) {
		x.t.Errorf("%s %s %s: %d %s, want %d with %q", method, path, body, got, answer, status, in)
	}
	return answer
}

// Each of these is the client's error, or nothing to do; none is a failure (#518).
func TestRefusalsAreNotFailures(t *testing.T) {
	x := newShop(t, "settings-refusals", "{}")
	id := x.texts("insert into shipping_method (store_id, code, name, calculator) values ($store, 'a', 'A', '{}') returning id::text")[0]
	zone := x.texts("insert into tax_zone (store_id, name, countries, rate) values ($store, 'A', '{US}', 1) returning id::text")[0]
	hook := x.texts("insert into webhook_endpoint (store_id, url, topics, secret) values ($store, 'https://hook.example.com/', '{*}', 'x') returning id::text")[0]
	for _, path := range []string{"shipping-methods/" + id, "tax-zones/" + zone, "webhooks/" + hook} {
		x.want(200, `{"id":`, "PATCH", "/v1/admin/"+path, "{}")
	}
	if n := x.texts("select count(*)::text from audit_log where store_id = $store")[0]; n != "0" {
		t.Errorf("%s audit rows for changes of nothing", n)
	}
	for address, why := range map[string]string{"http://127.0.0.1/": "private network", "https://inside.example.com/": "private network", "https://missing.example.com/": "could not be resolved", "ftp://hook.example.com/": "http or https"} {
		x.want(400, why, "POST", "/v1/admin/webhooks", `{"url":"`+address+`","topics":["*"]}`)
		x.want(400, why, "PATCH", "/v1/admin/webhooks/"+hook, `{"url":"`+address+`"}`)
	}
	x.want(400, `"param":"rate"`, "PUT", "/v1/admin/currency-rates/EUR", `{"rate":2147483648}`)
	x.want(400, `"param":"priority"`, "PATCH", "/v1/admin/tax-zones/"+zone, `{"priority":2147483648}`)
	x.want(400, `"param":"topics"`, "PATCH", "/v1/admin/webhooks/"+hook, `{"topics":[]}`)
}

// Whoever creates or renames a shipping method at the same moment, one of them has the code.
func TestAShippingCodeIsUsedOnce(t *testing.T) {
	x := newShop(t, "settings-codes", "{}")
	id := x.texts("insert into shipping_method (store_id, code, name, calculator) values ($store, 'first', 'A', '{}') returning id::text")[0]
	codes := make(chan int)
	for i := range 6 {
		go func() {
			method, path := "POST", "/v1/admin/shipping-methods"
			if i == 0 {
				method, path = "PATCH", path+"/"+id
			}
			c, _ := x.ask(method, path, `{"code":"std","name":"Standard"}`)
			codes <- c
		}()
	}
	won := 0
	for range 6 {
		switch c := <-codes; c {
		case 200:
			won++
		case 409:
		default:
			t.Errorf("status %d", c)
		}
	}
	if n := x.texts("select count(*)::text from shipping_method where store_id = $store and code = 'std'")[0]; won != 1 || n != "1" {
		t.Errorf("%d requests got the code, %s methods have it", won, n)
	}
}

func TestStoreSettingsAreSavedTogether(t *testing.T) {
	newShop(t, "settings-neighbour", `{"hostnames":["taken.example.org"]}`)
	x := newShop(t, "settings-together", "{}")
	const state = "select name || ' ' || coalesce(config->>'storefrontUrl', '-') || ' ' || coalesce(config->'hostnames'->>0, '-') || ' ' || (select count(*) from audit_log where store_id = $store) from store where id = $store"
	before := x.texts(state)[0]
	x.want(409, "HOSTNAME_IN_USE", "PATCH", "/v1/admin/settings/store", `{"name":"After","hostnames":["taken.example.org"],"storefrontUrl":"https://a.example"}`)
	if got := x.texts(state)[0]; got != before {
		t.Errorf("a refused change left %q, was %q", got, before)
	}
	x.want(200, `"ok":true`, "PATCH", "/v1/admin/settings/store", `{"name":"After","hostnames":["own.example.org"],"storefrontUrl":"https://a.example"}`)
	if got := x.texts(state)[0]; got != "After https://a.example own.example.org 3" {
		t.Errorf("saved %q", got)
	}
}

func TestATypedWebhookSecretForgetsTheEndpoint(t *testing.T) {
	x := newShop(t, "settings-typed", "{}")
	x.want(200, `"ok":true`, "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"webhookSecret":"whsec_setup"}}`)
	x.texts(`update store_secret set metadata = '{"webhookEndpointId":"we_1"}' where store_id = $store returning id::text`)
	x.want(200, `"ok":true`, "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"webhookSecret":"whsec_typed"}}`)
	if got := x.texts("select (metadata is null)::text from store_secret where store_id = $store")[0]; got != "true" {
		t.Error("the endpoint of the earlier setup is still trusted")
	}
}

func TestProviderTroubleIsNamedAndNothingIsStored(t *testing.T) {
	x := newShop(t, "settings-provider", "{}")
	x.want(200, `"ok":true`, "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"secretKey":"sk_test_synthetic1111"}}`)
	x.want(200, `"ok":true`, "PUT", "/v1/admin/payments/settings/sezzle/sandbox", `{"fields":{"publicKey":"pub-1111","privateKey":"priv-2222"}}`)
	x.w.Answer(http.StatusForbidden, `{"error":{"message":"internal words"}}`, 1)
	if answer := x.want(502, "Stripe did not set up the webhook: The Stripe key does not have the permission this needs", "POST", "/v1/admin/payments/settings/stripe/test/webhook", ""); strings.Contains(answer, "internal") {
		t.Error("Stripe's text was shown")
	}
	x.w.Answer(http.StatusOK, `{"data":[],"id":"we_1"}`, 9) // no signing secret in the answer
	x.want(502, "signing secret", "POST", "/v1/admin/payments/settings/stripe/test/webhook", "")
	if n := x.texts("select count(*)::text from store_secret where store_id = $store and field = 'webhookSecret'")[0]; n != "0" {
		t.Error("a webhook secret was stored without one")
	}
	x.w.Answer(http.StatusOK, "<html>internal page of the provider</html>", 1)
	if answer := x.want(200, `"ok":false,"error":"Sezzle verification failed"`, "POST", "/v1/admin/payments/settings/sezzle/sandbox/verify", ""); strings.Contains(answer, "html") {
		t.Error("the provider's text was shown")
	}
	x.w.Provider.Close()
	x.want(200, "Sezzle could not be reached", "POST", "/v1/admin/payments/settings/sezzle/sandbox/verify", "")
}

// A credential goes in and never comes out.
func TestCredentialsStayInside(t *testing.T) {
	x := newShop(t, "settings-credentials", "{}")
	keys := []string{"sk_test_hidden-aaaa1111", "whsec_hidden-bbbb2222", "nmi_hidden-cccc3333", "mail_hidden-dddd4444"}
	x.want(200, "", "PUT", "/v1/admin/payments/settings/stripe/test", `{"fields":{"secretKey":"`+keys[0]+`","webhookSecret":"`+keys[1]+`"}}`)
	x.want(200, "", "PUT", "/v1/admin/payments/settings/nmi/live", `{"fields":{"securityKey":"`+keys[2]+`"}}`)
	x.want(200, "", "PUT", "/v1/admin/email/settings", `{"preset":"custom","host":"smtp.example.com","user":"u","credential":"`+keys[3]+`"}`)
	seen := x.want(200, "1111", "GET", "/v1/admin/payments/settings", "") + x.want(200, `"credentialConfigured":true`, "GET", "/v1/admin/email/settings", "") + x.want(200, "", "GET", "/v1/admin/settings/store", "")
	seen += strings.Join(x.texts("select to_jsonb(a)::text from audit_log a where store_id = $store union all select to_jsonb(k)::text from store_secret k where store_id = $store union all select to_jsonb(s)::text from store s where id = $store"), "\n")
	for _, k := range keys {
		if strings.Contains(seen, k) || strings.Contains(seen, k[:len(k)-4]) {
			t.Errorf("%s was shown or stored in the clear", k)
		}
	}
	if !strings.Contains(seen, "3333") {
		t.Error("the last four characters are missing")
	}
	x.w.Answer(http.StatusOK, "<nm_response></nm_response>", 1)
	x.want(200, `{"ok":true}`, "POST", "/v1/admin/payments/settings/nmi/live/verify", "") // it opens again
}

// Two owners who demote each other at the same moment must not leave the store without one.
func TestTheLastOwnerStays(t *testing.T) {
	x := newShop(t, "settings-owners", "{}")
	first := x.texts("select admin_user_id::text from admin_user_store where store_id = $store")[0]
	second := x.member("owner")
	codes := make(chan int)
	go func() {
		c, _ := x.ask("PATCH", "/v1/admin/staff/"+second, `{"role":"staff"}`)
		codes <- c
	}()
	go func() {
		c, _ := x.as(second, "PATCH", "/v1/admin/staff/"+first, `{"role":"staff"}`)
		codes <- c
	}()
	a, b := <-codes, <-codes
	if owners := x.texts("select count(*)::text from admin_user_store where store_id = $store and role = 'owner'")[0]; owners != "1" || a+b != 200+403 {
		t.Errorf("%s owners after %d and %d", owners, a, b)
	}
}

func TestAnInvitationWorksOnce(t *testing.T) {
	x := newShop(t, "settings-invite", "{}")
	x.texts("insert into staff_invite (store_id, email, role, token_hash, expires_at) values ($store, 'once@example.com', 'staff', encode(sha256('once'), 'hex'), '2099-01-01') returning id::text")
	codes := make(chan int)
	for range 6 {
		go func() {
			c, _ := x.as("", "POST", "/v1/admin/staff/accept", `{"token":"once","password":"long enough 1"}`)
			codes <- c
		}()
	}
	joined := 0
	for range 6 {
		if c := <-codes; c == 200 {
			joined++
		} else if c != 409 && c != 401 { // 401: the account exists by now, and must prove itself
			t.Errorf("status %d", c)
		}
	}
	if joined != 1 {
		t.Errorf("%d people joined", joined)
	}
}

func TestACodeWorksOnce(t *testing.T) {
	x := newShop(t, "settings-totp", "{}")
	id := x.texts("select admin_user_id::text from admin_user_store where store_id = $store")[0]
	const key = "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ" // RFC 6238's test key
	x.s.now = func() time.Time { return time.Unix(1111111109, 0) }
	if step := matchStep(key, "081804", x.s.now()); step != 1111111109/30 {
		t.Fatalf("step %d", step)
	}
	for i, want := range []bool{true, false} {
		if ok, _, err := x.s.secondFactor(t.Context(), id, key, " 081804 "); err != nil || ok != want {
			t.Errorf("use %d: %v, %v", i+1, ok, err)
		}
	}
	if ok, _, _ := x.s.secondFactor(t.Context(), id, key, "081805"); ok {
		t.Error("a wrong code passed")
	}
}

func TestStorefrontURL(t *testing.T) {
	for in, want := range map[string]string{"https://a.example": "https://a.example", " https://A.example:443/x/../y// ": "https://a.example/y", "http://localhost:3000/": "http://localhost:3000", "http://[::1]/": "http://[::1]",
		"https://bücher.example/": "https://xn--bcher-kva.example", "http://a.example": "", "https://u@a.example": "", "https://a.example?x": "", "https://a.example#x": "", "javascript:alert(1)": "", "//a.example": "", "https://": "",
		"https://1.2.3": "", "https://a b.example": "", "https://a.example:99999": ""} {
		if got, ok := weburl.Storefront(in); got != want || ok != (want != "") {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
}

// The saved mail password cannot be read, so it must not be sent to another server, or under another name, either.
func TestMailPasswordStaysWithItsServer(t *testing.T) {
	x := newShop(t, "mail-password", "{}")
	const path = "/v1/admin/email/settings"
	state := func() string {
		return x.texts("select (config->'email')::text || coalesce((select ciphertext from store_secret where store_id = $store and provider = 'smtp'), ' none') from store where id = $store")[0]
	}
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"smtp.example.com","port":587,"secure":false,"user":"u"}`) // nothing is saved yet that could go anywhere
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"smtp.example.com","port":587,"secure":false,"user":"u","credential":"synthetic"}`)
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"SMTP.example.com.","port":587,"secure":false,"user":"u","from":"shop@example.com"}`) // the same server and name
	before := state()
	for _, other := range []string{
		`"host":"smtp2.example.com","port":587,"secure":false,"user":"u"`,
		`"host":"smtp.example.com","port":2525,"secure":false,"user":"u"`,
		`"host":"smtp.example.com","port":587,"secure":true,"user":"u"`,
		`"host":"smtp.example.com","port":587,"secure":false,"user":"v"`,
		`"host":"smtp2.example.com","port":587,"secure":false,"user":"u","credential":""`,
	} {
		x.want(400, "Enter the password again", "PUT", path, `{"preset":"custom",`+other+`}`)
		if state() != before {
			t.Fatalf("a refused change was saved: %s", other)
		}
	}
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"smtp2.example.com","port":587,"secure":false,"user":"u","credential":"synthetic2"}`)
	// Without a user name the password is of no use, and it must not wait for one.
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"smtp3.example.com","port":587,"secure":false}`)
	x.want(200, `"credentialConfigured":false`, "GET", path, "")
	x.want(200, "", "PUT", path, `{"preset":"custom","host":"smtp3.example.com","port":587,"secure":false,"user":"u"}`)
	x.want(200, `"credentialConfigured":false`, "GET", path, "")
}
