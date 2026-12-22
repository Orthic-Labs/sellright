package accounttest

import (
	"encoding/base64"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Account returns the stories of internal/account.
func Account() []Story {
	out := []Story{{"malformed/account bodies", malformedAccount}, {"malformed/transport", transport}, {"register", register}, {"register/limits", registerLimits}, {"register/bot check", registerBots},
		{"login/hash formats", loginHashes}, {"login/refusals", loginRefusals}, {"login/limits", loginLimits}, {"login/address limit", loginAddressLimit}, {"login/remember me", rememberMe},
		{"session/me", sessionMe}, {"session/legacy", sessionLegacy}, {"session/csrf", sessionCSRF}, {"session/cross store", crossStore}, {"deleted customer", deletedCustomer},
		{"check email", checkEmail}, {"magic link", magicLink}, {"magic link/code", magicCode}, {"magic link/together", magicTogether}, {"magic link/settings", magicSettings},
		{"verify email", verifyEmail}, {"verify email/guest orders", verifyGuestOrders}, {"reset password", resetPassword}, {"reset password/together", resetTogether},
		{"email change", emailChange}, {"email change/refusals", emailChangeRefusals}, {"email change/orders", emailChangeOrders}, {"email change/together", emailChangeTogether}, {"change password", changePassword},
		{"google", google1}, {"google/linking", googleLinking}, {"google/by mail", googleByMail}, {"apple", apple1}, {"apple/tokens", appleTokens}, {"apple/linking", appleLinking}, {"apple/link account", appleLinkAccount},
		{"federated/confirm", federatedConfirm}, {"federated/together", federatedTogether}, {"mail identity", mailIdentity}}
	return append(append(out, passkeyStories()...), profileStories()...)
}

// wrong values for any field.
var wrong = []any{nil, 5, 1.5, true, "", "   ", "x", []any{}, []any{"a", "b"}, M{}, M{"length": 3}, strings.Repeat("a", 260), "a@b.co\n", "é@example.com", -1, 1e300}

// malformed sends each body with every field replaced by each wrong value in turn, and left out.
func (r *R) malformed(method, path string, good M, as string) {
	bodies := []any{"", "{", "null", "[]", `"x"`, "5", `{"a":1}`}
	for _, k := range slices.Sorted(maps.Keys(good)) {
		for i := range len(wrong) + 1 {
			b := M{}
			for x, v := range good {
				b[x] = v
			}
			if i == len(wrong) {
				delete(b, k)
			} else {
				b[k] = wrong[i]
			}
			bodies = append(bodies, b)
		}
	}
	all := M{}
	for k := range good {
		all[k] = 7
	}
	bodies = append(bodies, all)
	for i, b := range bodies {
		// One address per few requests: these are about bodies, not about limits.
		r.Do(Req{Method: method, Path: path, Body: b, As: as, H: map[string]string{"X-Real-Ip": fmt.Sprintf("10.9.%d.%d", len(r.steps)%250, i%250)}})
	}
}

const longToken = "0123456789012345678901234567890123456789"

func malformedAccount(r *R) {
	r.Shop(M{"googleClientId": "g"})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	as := r.Session(id, "malformed-session")
	r.malformed("POST", "/v1/shop/auth/login", M{"email": r.Mail("nobody"), "password": "x", "turnstileToken": "t", "rememberMe": true}, "")
	r.malformed("POST", "/v1/shop/auth/resend-verification", M{"email": r.Mail("nobody")}, "")
	r.malformed("POST", "/v1/shop/auth/google", M{"credential": "short"}, "")
	r.malformed("POST", "/v1/shop/auth/apple", M{"identityToken": longToken}, "")
	r.malformed("POST", "/v1/shop/auth/federated/confirm", M{"token": longToken, "nonce": longToken}, "")
	r.malformed("POST", "/v1/shop/auth/magic-link/request", M{"email": r.Mail("nobody"), "turnstileToken": "t"}, "")
	r.malformed("POST", "/v1/shop/auth/magic-link/consume", M{"token": longToken}, "")
	r.malformed("POST", "/v1/shop/auth/magic-link/consume-code", M{"email": r.Mail("nobody"), "code": "000 000"}, "")
	r.malformed("POST", "/v1/shop/auth/forgot-password", M{"email": r.Mail("nobody"), "turnstileToken": "t"}, "")
	r.malformed("POST", "/v1/shop/auth/reset-password", M{"token": longToken, "password": "12345678"}, "")
	r.malformed("POST", "/v1/shop/auth/verify-email", M{"token": longToken}, "")
	r.malformed("POST", "/v1/shop/auth/verify-email-change", M{"token": longToken}, "")
	r.malformed("POST", "/v1/shop/auth/request-email-change", M{"newEmail": r.Mail("new"), "password": "p"}, "none")
	r.malformed("POST", "/v1/shop/auth/passkey/login/options", M{}, "")
	assertion := M{"id": "a", "rawId": "a", "type": "public-key", "response": M{"clientDataJSON": "e30", "authenticatorData": "e30", "signature": "e30"}, "clientExtensionResults": M{"a": 1}, "authenticatorAttachment": "platform"}
	r.malformed("POST", "/v1/shop/auth/passkey/login/verify", M{"response": assertion}, "")
	for _, k := range slices.Sorted(maps.Keys(assertion)) {
		for _, v := range wrong {
			b := M{}
			for x, y := range assertion {
				b[x] = y
			}
			b[k] = v
			r.Do(Req{Method: "POST", Path: "/v1/shop/auth/passkey/manage/verify", Body: M{"response": b}, As: "none"})
		}
	}
	r.malformed("POST", "/v1/shop/auth/passkey/register/verify", M{"response": M{"id": "a", "rawId": "a", "type": "public-key", "response": M{"clientDataJSON": 1, "attestationObject": nil, "transports": []any{1, "a", strings.Repeat("b", 40)}}}, "label": " x "}, "none")
	r.malformed("POST", "/v1/shop/auth/passkey/grant/password", M{"password": "p"}, "none")
	r.malformed("POST", "/v1/shop/auth/passkey/grant/confirm", M{"token": longToken}, "none")
	r.malformed("POST", "/v1/shop/auth/passkey/register/options", M{"grant": longToken}, "none")
	r.malformed("DELETE", "/v1/shop/account/passkeys/"+r.ID(9, 1), M{"grant": longToken}, "none")
	r.malformed("POST", "/v1/shop/account/password", M{"currentPassword": "x", "newPassword": "12345678"}, "none")
	r.malformed("POST", "/v1/shop/account/apple", M{"identityToken": longToken}, "none")
	address := M{"fullName": "A", "line1": "1 St", "line2": nil, "city": "X", "province": "Y", "postalCode": "1", "country": "us", "phone": "1", "isDefaultShipping": true, "isDefaultBilling": false}
	r.malformed("POST", "/v1/shop/account/addresses", address, "none")
	r.malformed("PATCH", "/v1/shop/account/addresses/"+r.ID(9, 1), address, as)
	r.malformed("POST", "/v1/shop/account/address-drafts/"+r.ID(9, 1)+"/complete", address, "none")
	r.malformed("PATCH", "/v1/shop/account/me", M{"title": "Dr", "firstName": "A", "lastName": nil, "phone": "1"}, as)
	r.malformed("PUT", "/v1/shop/account/birthday", M{"month": 2, "day": 30}, as)
	r.malformed("POST", "/v1/shop/account/orders/X/returns", M{"lines": []any{M{"sku": "A", "quantity": 1}}, "reason": "broken"}, as)
	for _, lines := range []any{[]any{1}, []any{M{}}, []any{M{"sku": "", "quantity": 0}}, []any{M{"sku": strings.Repeat("s", 201), "quantity": 100001}, M{"sku": 1, "quantity": "1"}}, make([]any, 101)} {
		r.Do(Req{Method: "POST", Path: "/v1/shop/account/orders/X/returns", Body: M{"lines": lines, "reason": " ab "}, As: as})
	}
	r.malformed("POST", "/v1/shop/auth/register", M{"email": "x", "password": "12345678", "firstName": "A", "lastName": "B", "turnstileToken": "t"}, "")
}

func transport(r *R) {
	r.Shop(M{})
	id := r.Customer(1, nil)
	as := r.Session(id, "transport-session")
	const login = "/v1/shop/auth/login"
	for _, h := range []map[string]string{{"Content-Type": "text/plain"}, {"Content-Type": "-"}, {"Content-Type": "application/json; charset=utf-8"}, {"Content-Type": "APPLICATION/JSON"}, {"Content-Type": "application/problem+json"},
		{"Content-Type": "application/x-www-form-urlencoded"}, {"Content-Type": "application/json;"}, {"X-Store-Slug": "nowhere"}, {"X-Store-Slug": "-", "X-Forwarded-Host": "nowhere.example"}, {"X-Request-Id": "bad id!"}} {
		if h["X-Request-Id"] == "" {
			r.Do(Req{Method: "POST", Path: login, Body: M{"email": r.Mail("x"), "password": "y"}, H: h})
		}
	}
	r.Do(Req{Method: "POST", Path: login, H: map[string]string{"Content-Type": "-"}})
	r.Do(Req{Method: "PUT", Path: "/v1/shop/account/birthday", As: as, H: map[string]string{"Content-Type": "-"}})
	r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/me", As: as, H: map[string]string{"Content-Type": "-"}})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/passkey/login/options", H: map[string]string{"Content-Type": "-"}})
	r.Do(Req{Method: "POST", Path: login, Body: "\xEF\xBB\xBF{\"email\":\"a@b.co\",\"password\":\"\\ud83d\\ude00\"}"})
	for _, m := range []string{"GET", "PUT", "HEAD"} {
		r.Do(Req{Method: m, Path: login})
	}
	r.Do(Req{Method: "HEAD", Path: "/v1/shop/auth/me", As: as})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me/", As: as})
	for _, id := range []string{"x", "%20", "00000000-0000-0000-0000-00000000000g", strings.ToUpper(r.ID(9, 1)), "00000000-0000-0000-0000-000000000000", "%E0%A4", "a%2Fb"} {
		r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/addresses/" + id, As: as})
		r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/address-drafts/" + id, As: as})
		r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/addresses/" + id, Body: M{}, As: as})
		r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/passkeys/" + id, Body: M{"grant": longToken}, As: as})
	}
	for _, a := range []string{"Bearer", "Bearer ", "Basic abc", "bearer transport-session", "Bearer  transport-session", "Bearer transport-session "} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"Authorization": a}})
	}
	r.shop(ID(1, r.N+500), r.Slug+"-closed", M{"published": false})
	r.Do(Req{Method: "POST", Path: login, Body: M{"email": r.Mail("x"), "password": "y"}, H: map[string]string{"X-Store-Slug": r.Slug + "-closed"}})
}

func register(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	in := r.Do(Req{Method: "POST", Path: "/v1/shop/auth/register", Body: M{"email": "  x", "password": password}, Browser: true})
	in = r.Do(Req{Method: "POST", Path: "/v1/shop/auth/register", Body: M{"email": strings.ToUpper(r.Mail("Ann")), "password": password, "firstName": "Änn <b>", "lastName": "O'Neil 😀"}, Browser: true})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: in.Text("token")})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", Browser: true})
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("ann"), "password": "another password"})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("ann"), "password": password})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("ann"), "password": "wrong"})
	r.Post("/v1/shop/auth/verify-email", M{"token": r.Token("email_verify", r.Mail("ann"))})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("ann"), "password": password})
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("nul"), "password": password, "firstName": "a\x00b"})
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("long"), "password": strings.Repeat("ü", 1024), "firstName": strings.Repeat("😀", 100)})
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("longer"), "password": strings.Repeat("ü", 1025), "firstName": strings.Repeat("😀", 101)})
	r.Together(Req{Method: "POST", Path: "/v1/shop/auth/verify-email", Body: M{"token": longToken}})
}

func registerLimits(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"email": r.Mail("taken")})
	for range 10 {
		r.Post("/v1/shop/auth/register", M{"email": r.Mail("taken"), "password": password})
	}
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("other"), "password": password})
}

func bots(status string) M { return M{"turnstile": M{"secretKey": " " + status + " "}} }

func registerBots(r *R) {
	r.Shop(bots("secret-a"))
	for i, token := range []any{nil, "", " ", "fail", " pass "} {
		at := map[string]string{"X-Real-Ip": fmt.Sprint("10.8.1.", i)}
		b := M{"email": r.Mail("bot"), "password": password}
		if token != nil {
			b["turnstileToken"] = token
		}
		for _, path := range []string{"login", "resend-verification", "magic-link/request", "forgot-password", "register"} {
			if path == "resend-verification" || path == "magic-link/request" || path == "forgot-password" {
				c := M{"email": b["email"]}
				if token != nil {
					c["turnstileToken"] = token
				}
				r.Do(Req{Method: "POST", Path: "/v1/shop/auth/" + path, Body: c, H: at})
				continue
			}
			r.Do(Req{Method: "POST", Path: "/v1/shop/auth/" + path, Body: b, H: at})
		}
	}
	for i, config := range []M{{"turnstileSecretKey": "flat"}, {"turnstile_secret_key": "snake"}, {"turnstileSecret": "third"}, {"turnstileSecretKey": 5, "turnstileSecret": "ignored"}, {"turnstileSecretKey": "", "turnstileSecret": "ignored"},
		{"turnstile": M{"secretKey": " "}, "turnstileSecretKey": "x"}, {"turnstile": "x"}} {
		slug := fmt.Sprint(r.Slug, "-", i)
		r.shop(ID(1, r.N*10+1000+i), slug, config)
		for _, token := range []string{"fail", "pass"} {
			r.Do(Req{Method: "GET", Path: "/v1/shop/auth/check-email?email=" + url.QueryEscape(r.Mail("a")) + "&turnstileToken=" + token, H: map[string]string{"X-Store-Slug": slug, "X-Real-Ip": fmt.Sprint("10.8.0.", i)}})
			r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("a"), "password": "x", "turnstileToken": token}, H: map[string]string{"X-Store-Slug": slug, "X-Real-Ip": fmt.Sprint("10.8.0.", i)}})
		}
	}
}

func loginHashes(r *R) {
	r.Shop(M{"auth": M{"sessionTtlDays": 3}})
	for i, kind := range []string{"argon2", "bcrypt", "scrypt"} {
		id := r.Customer(i+1, M{"password_hash": hashes()[kind], "first_name": "A", "title": "Dr"})
		r.Insert("customer_passkey_credential", M{"id": r.ID(8, i), "customer_id": id, "rp_id": "x", "credential_id": fmt.Sprint("cred", i), "public_key": raw(`'\x00'`), "device_type": "singleDevice", "backed_up": false, "label": "k", "epoch": 0, "created_at": old})
		email := r.Mail(fmt.Sprint("c", i+1))
		r.Post("/v1/shop/auth/login", M{"email": email, "password": password + " "})
		in := r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": " x"}, Browser: true})
		in = r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": strings.ToUpper(email), "password": password}, Browser: true})
		r.Post("/v1/shop/auth/login", M{"email": email, "password": password}) // now with the new form
		r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: in.Text("token")})
	}
	// 2y is the same algorithm under PHP's name.
	r.Customer(7, M{"password_hash": strings.Replace(hashes()["bcrypt"], "$2a$", "$2y$", 1)})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c7"), "password": password})
	r.Customer(8, M{"password_hash": hashes()["bcrypt"], "email_verified": false}) // rehashed, but not signed in
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c8"), "password": password})
}

func loginRefusals(r *R) {
	r.Shop(M{})
	for i, h := range []any{nil, "", "x", "$argon2id$v=19$m=999999,t=2,p=1$AAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAA", "$2a$31$" + strings.Repeat("a", 53), "scrypt$zz$00", hashes()["argon2"] + "x"} {
		r.Customer(i+1, M{"password_hash": h})
		r.Post("/v1/shop/auth/login", M{"email": r.Mail(fmt.Sprint("c", i+1)), "password": password})
		r.Post("/v1/shop/auth/login", M{"email": r.Mail(fmt.Sprint("c", i+1)), "password": ""})
	}
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("nobody"), "password": password})
}

func loginLimits(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	try := func(p, ip string) {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("c1"), "password": p}, H: map[string]string{"X-Real-Ip": ip}})
	}
	for range 7 {
		try("wrong", "10.7.0.1")
	}
	try(password, "10.7.0.1") // forgets the pair's failures, not the address's
	for range 9 {
		try("wrong", "10.7.0.1")
	}
	try(password, "10.7.0.1")
	try(password, "2001:db8:1:2:3::4")
	try("wrong", "2001:db8:1:2:9::9")
	try("wrong", "::ffff:10.7.0.9")
}

func loginAddressLimit(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.SQL("INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT 'auth-ip', '10.7.1.1', now() - interval '5 minutes' FROM generate_series(1, 39)")
	for range 2 {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("nobody"), "password": "x"}, H: map[string]string{"X-Real-Ip": "10.7.1.1"}})
	}
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("c1"), "password": password}, H: map[string]string{"X-Real-Ip": "10.7.1.1"}})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/register", Body: M{"email": r.Mail("new"), "password": password}, H: map[string]string{"X-Real-Ip": "10.7.1.1"}})
}

func rememberMe(r *R) {
	r.Shop(M{"auth": M{"sessionTtlDays": 10}})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{"auth": M{"sessionTtlDays": 0.25}})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Customer(2, M{"password_hash": hashes()["argon2"], "store_id": ID(1, r.N+500)})
	for _, remember := range []bool{true, false} {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("c1"), "password": password, "rememberMe": remember}, H: map[string]string{"X-Forwarded-Proto": "https"}})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("c2"), "password": password, "rememberMe": remember}, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
	}
}

func sessionMe(r *R) {
	r.Shop(M{"auth": M{"renewable": true, "sessionTtlDays": 30, "sessionRenewWindowDays": 7}})
	id := r.Customer(1, M{"first_name": "A", "phone": "1"})
	add := func(token, expires, legacy string) {
		r.Insert("session", M{"id": raw("gen_random_uuid()"), "customer_id": id, "token_hash": sha(token), "expires_at": raw("now() + interval '" + expires + "'"), "legacy_expires_at": raw(legacy), "created_at": old})
	}
	add("fresh-session", "40 days", "NULL")
	add("near-session", "2 days", "NULL")
	add("mid-session", "20 days", "NULL")
	add("dead-session", "-1 minute", "NULL")
	add("legacy-session", "2 days", "now() + interval '1 day'")
	add("legacy-dead", "2 days", "now() - interval '1 minute'")
	for _, s := range []string{"near-session", "mid-session", "fresh-session", "dead-session", "legacy-session", "legacy-dead", "unknown", ""} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/account/addresses", As: s})
		r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s})
	}
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"Cookie": "sr_cust=near-session"}})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"Cookie": "sr_cust=unknown", "Authorization": "Bearer near-session"}})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"Cookie": "sr_cust=near-session", "Authorization": "Bearer unknown"}})
}

func sessionLegacy(r *R) {
	r.Shop(M{})
	id := r.Customer(1, nil)
	grant := func(i int, token string, authenticated bool, sessionFor string) {
		session := r.ID(4, i)
		r.Insert("session", M{"id": session, "customer_id": id, "token_hash": sha(sessionFor), "expires_at": raw("now() + interval '3 days'"), "legacy_expires_at": raw("now() + interval '3 days'"), "created_at": old})
		row := M{"id": r.ID(5, i), "source_key": "k", "source_session_id": fmt.Sprint(i), "token_hash": sha(token), "authenticated": authenticated, "expires_at": raw("now() + interval '2 days'"), "created_at": old}
		if authenticated {
			row["customer_id"], row["session_id"], row["source_user_id"], row["source_customer_id"] = id, session, "7", "8"
		}
		r.Insert("legacy_session_grant", row)
	}
	grant(1, "legacytoken1", true, "legacytoken1")
	grant(2, "legacytoken2", false, "legacytoken2")
	grant(3, "legacytoken3", true, "another")
	wrapped := base64.StdEncoding.EncodeToString([]byte(`{"token":"legacytoken1"}`))
	for _, h := range []map[string]string{{"X-Vendure-Session-Token": "legacytoken1"}, {"Cookie": "authToken=legacytoken1"}, {"Cookie": "__vendure_session=" + wrapped}, {"X-Vendure-Session-Token": "legacytoken2"}, {"X-Vendure-Session-Token": "legacytoken3"},
		{"X-Vendure-Session-Token": "no good"}, {"Cookie": "sr_cust=unknown; authToken=legacytoken1"}, {"Authorization": "Bearer legacytoken1"}} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: h})
	}
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout", H: map[string]string{"Authorization": "Bearer legacytoken1"}})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"X-Vendure-Session-Token": "legacytoken1"}})
}

func sessionCSRF(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Session(id, "csrf-session")
	cookie := "sr_cust=csrf-session; sr_cust_csrf=good"
	for _, h := range []map[string]string{{"Cookie": cookie}, {"Cookie": cookie, "X-Csrf-Token": "bad"}, {"Cookie": "sr_cust=csrf-session", "X-Csrf-Token": ""}, {"X-Csrf-Token": "good"}, {}, {"Cookie": "sr_cust_csrf=good", "X-Csrf-Token": "good"},
		{"Cookie": cookie, "Authorization": "x"}, {"Cookie": cookie, "Authorization": "Bearer other"}} {
		for _, call := range []Req{{Method: "PATCH", Path: "/v1/shop/account/me", Body: M{"title": "x"}}, {Method: "POST", Path: "/v1/shop/account/apple", Body: M{"identityToken": longToken}}, {Method: "DELETE", Path: "/v1/shop/account"},
			{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("c1"), "password": password}}, {Method: "POST", Path: "/v1/shop/auth/verify-email-change", Body: M{"token": longToken}},
			{Method: "POST", Path: "/v1/shop/auth/passkey/login/options", Body: M{}}, {Method: "POST", Path: "/v1/shop/auth/passkey/manage/options", Body: M{}}} {
			call.H = h
			if call.Method == "DELETE" && h["X-Csrf-Token"] == "good" && h["Cookie"] == cookie {
				continue
			}
			r.Do(call)
		}
	}
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout"})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout", H: map[string]string{"Cookie": cookie}})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout", H: map[string]string{"Cookie": cookie, "X-Csrf-Token": "good"}})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", H: map[string]string{"Cookie": cookie}})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout", H: map[string]string{"Cookie": cookie, "X-Csrf-Token": "good"}})
}

// The same address in two stores is two customers; nothing of one opens the other.
func crossStore(r *R) {
	other, slug := ID(1, r.N+500), r.Slug+"-b"
	r.Shop(M{})
	r.shop(other, slug, M{})
	in := map[string]string{"X-Store-Slug": slug}
	a := r.Customer(1, M{"password_hash": hashes()["argon2"], "email": r.Mail("same"), "google_sub": "g-1", "apple_user_id": "a-1"})
	r.Customer(2, M{"email": r.Mail("same"), "store_id": other, "email_verified": false})
	s := r.Session(a, "cross-session")
	r.Insert("address", M{"id": r.ID(6, 1), "customer_id": a, "line1": "1", "city": "X", "country": "US"})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s, H: in})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/export", As: s, H: in})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/addresses/" + r.ID(6, 1), As: s, H: in})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: s, H: in})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/login", Body: M{"email": r.Mail("same"), "password": password}, H: in})
	r.Post("/v1/shop/auth/magic-link/request", M{"email": r.Mail("same")})
	r.Post("/v1/shop/auth/forgot-password", M{"email": r.Mail("same")})
	for _, call := range []Req{{Path: "magic-link/consume", Body: M{"token": r.Token("magic_link", r.Mail("same"))}}, {Path: "magic-link/consume-code", Body: M{"email": r.Mail("same"), "code": r.Code(r.Mail("same"))}},
		{Path: "reset-password", Body: M{"token": r.Token("password_reset", r.Mail("same")), "password": "a new password"}}} {
		call.Method, call.Path = "POST", "/v1/shop/auth/"+call.Path
		call.H = in
		r.Do(call)
		call.H = nil
		r.Do(call)
	}
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/google", Body: M{"credential": googleToken(M{"sub": "g-1", "email": "same@gmail.com"})}, H: in})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/apple", Body: M{"identityToken": appleToken(M{"sub": "a-1", "email": "same@icloud.com"}, nil)}, H: in})
	s2 := r.Session(a, "cross-session-2")
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/logout", As: s2, H: in}) // the raw token is the authority
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s2})
}

// Nothing in the routes reads customer.deleted_at. This story shows what a customer marked deleted can still do.
func deletedCustomer(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"], "deleted_at": old, "google_sub": "g-del", "apple_user_id": "a-del"})
	s := r.Session(id, "deleted-session")
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s})
	r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/me", Body: M{"firstName": "Still here"}, As: s})
	r.Do(Req{Method: "POST", Path: "/v1/shop/account/addresses", Body: M{"line1": "1", "city": "X", "country": "us"}, As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/export", As: s})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c1"), "password": password})
	r.Post("/v1/shop/auth/magic-link/request", M{"email": r.Mail("c1")})
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": r.Token("magic_link", r.Mail("c1"))})
	r.Post("/v1/shop/auth/forgot-password", M{"email": r.Mail("c1")})
	r.Post("/v1/shop/auth/reset-password", M{"token": r.Token("password_reset", r.Mail("c1")), "password": "a new password"})
	r.Post("/v1/shop/auth/google", M{"credential": googleToken(M{"sub": "g-del", "email": "d@gmail.com"})})
	r.Post("/v1/shop/auth/apple", M{"identityToken": appleToken(M{"sub": "a-del"}, nil)})
	r.Post("/v1/shop/auth/register", M{"email": r.Mail("c1"), "password": password})
	r.Get("/v1/shop/auth/check-email?email=" + url.QueryEscape(r.Mail("c1")))
}

func checkEmail(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Customer(2, M{"google_sub": "g"})
	r.Customer(3, M{"apple_user_id": "a"})
	r.Customer(4, nil)
	r.Customer(5, M{"password_hash": ""})
	for i, qs := range []string{"email=" + r.Mail("c1"), "email=" + strings.ToUpper(r.Mail("c1")), "email=" + r.Mail("c2"), "email=" + r.Mail("c3"), "email=" + r.Mail("c4"), "email=" + r.Mail("c5"), "email=" + r.Mail("none"), "", "email=", "email=x", "email=a%40b.co&email=c%40d.co",
		"email=" + r.Mail("c1") + "&honeypot=1", "email=" + r.Mail("c1") + "&honeypot=", "email=a+b%40c.co", "email=%", "email=" + strings.Repeat("a", 250) + "@b.co", "email=" + r.Mail("c1") + "&turnstileToken=a&turnstileToken=b"} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/auth/check-email?" + qs, H: map[string]string{"X-Real-Ip": fmt.Sprint("10.6.0.", i/4)}})
	}
	for range 12 {
		r.Get("/v1/shop/auth/check-email?email=" + r.Mail("c1"))
	}
}

func magicLink(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	r.Customer(1, M{"email_verified": false, "first_name": "A"})
	to := r.Mail("c1")
	ask := func(email string) { r.Post("/v1/shop/auth/magic-link/request", M{"email": email}) }
	ask(r.Mail("nobody"))
	ask(strings.ToUpper(to))
	first, code := r.Token("magic_link", to), r.Code(to)
	ask(to)
	second := r.Token("magic_link", to)
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": code}) // replaced by the newer one
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": first})                 // its link still works
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/consume", Body: M{"token": first}, Browser: true})
	in := r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/consume", Body: M{"token": second}, Browser: true})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/loyalty", As: in.Text("token")})
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": r.Code(to)}) // spent with its link
	ask(to)
	r.SQL("UPDATE customer_token SET expires_at = now() - interval '1 second' WHERE used_at IS NULL")
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": r.Token("magic_link", to)})
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": r.Code(to)})
	r.Post("/v1/shop/auth/reset-password", M{"token": r.Token("magic_link", to), "password": "a new password"}) // another kind
	r.Post("/v1/shop/auth/verify-email", M{"token": r.Token("magic_link", to)})
	for range 7 {
		ask(to)
	}
	for range 9 {
		ask(r.Mail("nobody"))
	}
}

func magicCode(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"email_verified": false})
	to := r.Mail("c1")
	r.Post("/v1/shop/auth/magic-link/request", M{"email": to})
	code, link := r.Code(to), r.Token("magic_link", to)
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": r.Mail("nobody"), "code": code})
	for _, c := range []string{"12345", "1234567", "abcdef", "12 34-5", "٣٣٣٣٣٣", "-"} {
		r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": c})
	}
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/consume-code", Body: M{"email": strings.ToUpper(to), "code": " " + code[:3] + " -" + code[3:]}, Label: "the code, spaced"})
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": code})
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": link})
	r.Post("/v1/shop/auth/magic-link/request", M{"email": to})
	right := r.Code(to)
	guess := "000000"
	if right == guess {
		guess = "000001"
	}
	for i := range 9 { // the mailbox budget holds over all addresses
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/consume-code", Body: M{"email": to, "code": "x"}, H: map[string]string{"X-Real-Ip": fmt.Sprint("10.5.0.", i)}})
	}
	_ = guess
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/consume-code", Body: M{"email": to, "code": right}, H: map[string]string{"X-Real-Ip": "10.5.1.1"}})
}

func post(path string, body any) Req { return Req{Method: "POST", Path: path, Body: body} }

func magicTogether(r *R) {
	r.Shop(M{})
	r.Customer(1, nil)
	to := r.Mail("c1")
	r.Post("/v1/shop/auth/magic-link/request", M{"email": to})
	link := post("/v1/shop/auth/magic-link/consume", M{"token": r.Token("magic_link", to)})
	r.Together(link, link, link, link)
	r.Post("/v1/shop/auth/magic-link/request", M{"email": to})
	code := post("/v1/shop/auth/magic-link/consume-code", M{"email": to, "code": r.Code(to)})
	r.Together(code, code, code, code)
	// The winner clears the failures while the others still add theirs, so how many stay is chance in either engine.
	r.SQL("DELETE FROM rate_limit_attempt WHERE key LIKE '%magiccode%'")
}

func magicSettings(r *R) {
	r.Shop(M{"auth": M{"magicLink": false}})
	r.Post("/v1/shop/auth/magic-link/request", M{"email": r.Mail("c1")})
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": longToken})
	r.Post("/v1/shop/auth/magic-link/consume-code", M{"email": r.Mail("c1"), "code": "1"})
	for i, a := range []M{{"magicLinkTtlMinutes": 2.5, "magicLinkPath": " in/here "}, {"magicLinkTtlMinutes": -1, "magicLinkPath": 5, "magicLink": "no"}, {"magicLinkTtlMinutes": 1000, "magicLinkPath": "/x?y"}} {
		id, slug := ID(1, r.N*10+1000+i), fmt.Sprint(r.Slug, "-", i)
		r.shop(id, slug, M{"auth": a})
		r.Customer(i+1, M{"store_id": id})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/request", Body: M{"email": r.Mail(fmt.Sprint("c", i+1))}, H: map[string]string{"X-Store-Slug": slug}})
	}
}

// Token seeds a one-time token and returns its raw value.
func (r *R) token(customerID, kind, value, expires string, payload any) string {
	row := M{"id": raw("gen_random_uuid()"), "customer_id": customerID, "kind": kind, "token_hash": sha(value), "expires_at": raw("now() + interval '" + expires + "'"), "created_at": old}
	if payload != nil {
		row["payload"] = payload
	}
	r.Insert("customer_token", row)
	return value
}

func verifyEmail(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	id := r.Customer(1, M{"email_verified": false, "created_at": "2026-02-01T00:00:00Z"})
	to := r.Mail("c1")
	r.Post("/v1/shop/auth/resend-verification", M{"email": to})
	r.Post("/v1/shop/auth/resend-verification", M{"email": r.Mail("nobody")})
	one := r.Token("email_verify", to)
	r.Post("/v1/shop/auth/resend-verification", M{"email": to})
	two := r.Token("email_verify", to)
	dead := r.token(id, "email_verify", "dead-token-dead-token-dead", "-1 second", nil)
	r.Post("/v1/shop/auth/verify-email", M{"token": dead})
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/verify-email", Body: M{"token": one + "x"}, Label: "one more letter"})
	together := post("/v1/shop/auth/verify-email", M{"token": one})
	r.Together(together, together, together)
	r.Post("/v1/shop/auth/verify-email", M{"token": one})
	r.Post("/v1/shop/auth/verify-email", M{"token": two})
	r.Post("/v1/shop/auth/resend-verification", M{"email": to}) // verified: nothing is mailed
	for range 6 {
		r.Post("/v1/shop/auth/verify-email", M{"token": longToken})
	}
	r.Post("/v1/shop/auth/verify-email", M{"token": two})
	for range 7 {
		r.Post("/v1/shop/auth/resend-verification", M{"email": to})
	}
}

// Order seeds an order linked to a customer.
func (r *R) order(i int, code string, row M) string {
	o := M{"id": r.ID(3, i), "code": code, "state": "Paid", "currency": "USD", "subtotal": 1000, "shipping_total": 5, "tax_total": 6, "discount_total": 7, "grand_total": 1004, "placed_at": old, "created_at": fmt.Sprintf("2026-03-%02dT00:00:00Z", i%28+1), "updated_at": old,
		"shipping_address": M{"fullName": "A", "city": "Reno", "province": "NV", "country": "US", "line1": "1 Road"}}
	for k, v := range row {
		o[k] = v
	}
	r.Insert("order", o)
	return o["id"].(string)
}

func contact(email, linked string) M {
	m := M{"contact": M{"email": email, "phone": "1"}}
	if linked != "" {
		m["linked_via"] = linked
	}
	return m
}

// A guest order found by address alone shows only once the address is proven, and only for that address.
func verifyGuestOrders(r *R) {
	r.Shop(M{})
	in := r.Post("/v1/shop/auth/register", M{"email": r.Mail("ann"), "password": password})
	id, s := in.Text("customer", "id"), in.Text("token")
	r.order(1, "G-1", M{"customer_id": id, "metadata": contact(" "+strings.ToUpper(r.Mail("ann"))+" ", "email_match")})
	r.order(2, "G-2", M{"customer_id": id, "metadata": contact(r.Mail("someone"), "email_match")})
	r.order(3, "G-3", M{"customer_id": id, "metadata": contact(r.Mail("someone"), "session")})
	r.order(4, "G-4", M{"customer_id": id, "metadata": M{"linked_via": "email_match"}})
	r.order(5, "G-5", M{"customer_id": id})
	for _, o := range []int{1, 2, 3} {
		r.Insert("license", M{"id": r.ID(7, o), "customer_id": id, "order_id": r.ID(3, o), "app_key": "app", "license_key": fmt.Sprint("K-", r.N, "-", o), "created_at": fmt.Sprintf("2026-03-0%dT00:00:00Z", o), "updated_at": old})
	}
	see := func() {
		for _, p := range []string{"orders", "orders/G-1", "orders/G-2", "orders/G-3", "orders/G-4", "licenses", "export", "orders/G-1/returns"} {
			r.Do(Req{Method: "GET", Path: "/v1/shop/account/" + p, As: s})
		}
	}
	see()
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: s}) // unproven
	r.Post("/v1/shop/auth/verify-email", M{"token": r.Token("email_verify", r.Mail("ann"))})
	see()
}

func resetPassword(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["bcrypt"], "email_verified": false})
	to := r.Mail("c1")
	r.Session(id, "reset-session")
	r.token(id, "email_change", "pending-change-token-pending", "1 hour", M{"newEmail": r.Mail("thief")})
	r.token(id, "passkey_manage", "pending-manage-token-pending", "1 hour", nil)
	r.token(id, "email_verify", "pending-verify-token-pending", "1 hour", nil)
	r.Insert("customer_passkey_credential", M{"id": r.ID(8, 1), "customer_id": id, "rp_id": "x", "credential_id": "c", "public_key": raw(`'\x00'`), "device_type": "singleDevice", "backed_up": false, "label": "k", "epoch": 0, "created_at": old})
	r.Insert("customer_passkey_challenge", M{"challenge_hash": "h1", "kind": "manage", "rp_id": "x", "customer_id": id, "session_hash": "s", "nonce_hash": "n", "epoch": 0, "expires_at": raw("now() + interval '5 minutes'")})
	r.Post("/v1/shop/auth/forgot-password", M{"email": strings.ToUpper(to)})
	r.Post("/v1/shop/auth/forgot-password", M{"email": r.Mail("nobody")})
	one := r.Token("password_reset", to)
	r.Post("/v1/shop/auth/forgot-password", M{"email": to})
	two := r.Token("password_reset", to)
	r.Post("/v1/shop/auth/reset-password", M{"token": longToken, "password": "a new password"})
	r.Post("/v1/shop/auth/reset-password", M{"token": r.token(id, "password_reset", "dead-token-dead-token-dead", "-1 second", nil), "password": "a new password"})
	r.Post("/v1/shop/auth/reset-password", M{"token": one, "password": "short"})
	r.Post("/v1/shop/auth/reset-password", M{"token": one, "password": "a new password"})
	r.Post("/v1/shop/auth/reset-password", M{"token": one, "password": "a third password"})
	r.Post("/v1/shop/auth/reset-password", M{"token": two, "password": "a third password"}) // ended with the first
	r.Post("/v1/shop/auth/verify-email-change", M{"token": "pending-change-token-pending"})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: "reset-session"})
	r.Post("/v1/shop/auth/login", M{"email": to, "password": password})
	r.Post("/v1/shop/auth/login", M{"email": to, "password": "a new password"})
	r.SQL("UPDATE customer SET email_verified = true")
	r.Post("/v1/shop/auth/login", M{"email": to, "password": "a new password"})
	for range 7 {
		r.Post("/v1/shop/auth/forgot-password", M{"email": to})
	}
}

func resetTogether(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	a, b := r.token(id, "password_reset", "first-token-first-token-1", "1 hour", nil), r.token(id, "password_reset", "other-token-other-token-2", "1 hour", nil)
	one := post("/v1/shop/auth/reset-password", M{"token": a, "password": "a new password"})
	r.Together(one, one, one, one)
	r.SQL("UPDATE customer_token SET used_at = NULL WHERE token_hash = " + q(sha(b)))
	r.Together(post("/v1/shop/auth/reset-password", M{"token": b, "password": "a new password"}), post("/v1/shop/auth/reset-password", M{"token": b, "password": "a new password"}))
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c1"), "password": "a new password"})
}

func emailChange(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	s := r.Session(id, "change-session")
	ask := func(to, p string) Response {
		return r.Do(Req{Method: "POST", Path: "/v1/shop/auth/request-email-change", Body: M{"newEmail": to, "password": p}, As: s})
	}
	r.Post("/v1/shop/auth/magic-link/request", M{"email": r.Mail("c1")})
	stale := r.Token("magic_link", r.Mail("c1"))
	ask(strings.ToUpper(r.Mail("new")), password)
	one := r.Token("email_change", r.Mail("new"))
	ask(r.Mail("newer"), password)
	two := r.Token("email_change", r.Mail("newer"))
	r.Post("/v1/shop/auth/verify-email-change", M{"token": one}) // replaced
	r.Post("/v1/shop/auth/verify-email-change", M{"token": two})
	r.Post("/v1/shop/auth/verify-email-change", M{"token": two})
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": stale}) // made for the old address
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c1"), "password": password})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("newer"), "password": password})
}

func emailChangeRefusals(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Customer(2, nil)
	free := r.Customer(3, nil)
	s, s3 := r.Session(id, "refusal-session"), r.Session(free, "free-session")
	ask := func(to, p, as string) {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/request-email-change", Body: M{"newEmail": to, "password": p}, As: as})
	}
	ask(r.Mail("x"), password, "")
	ask(r.Mail("x"), password, "unknown")
	ask(r.Mail("x"), "wrong", s)
	ask(strings.ToUpper(r.Mail("c1")), password, s)
	ask(r.Mail("c2"), password, s)
	ask(r.Mail("x"), password, s3) // has no password
	dead := r.token(id, "email_change", "dead-token-dead-token-dead", "-1 second", M{"newEmail": r.Mail("y")})
	r.Post("/v1/shop/auth/verify-email-change", M{"token": dead})
	r.Post("/v1/shop/auth/verify-email-change", M{"token": r.token(id, "email_change", "taken-token-taken-token-1", "1 hour", M{"newEmail": r.Mail("c2")})})
	r.Post("/v1/shop/auth/verify-email-change", M{"token": r.token(id, "email_change", "blank-token-blank-token-1", "1 hour", M{"newEmail": " "})})
	r.Post("/v1/shop/auth/verify-email-change", M{"token": r.token(id, "email_change", "empty-token-empty-token-1", "1 hour", nil)})
	for range 8 {
		ask(r.Mail("z"), "wrong", s)
	}
	for range 5 {
		r.Post("/v1/shop/auth/verify-email-change", M{"token": longToken})
	}
	r.SQL(fmt.Sprintf("INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT 'customer-email-change-ip', '%s:10.4.0.1', now() FROM generate_series(1, 49)", r.Store))
	for range 2 {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/request-email-change", Body: M{"newEmail": r.Mail("x"), "password": "p"}, As: "unknown", H: map[string]string{"X-Real-Ip": "10.4.0.1"}})
	}
}

func emailChangeOrders(r *R) {
	r.Shop(M{})
	for i, verified := range []bool{true, false} {
		id := r.Customer(i+1, M{"password_hash": hashes()["argon2"], "email_verified": verified})
		mine := r.Mail(fmt.Sprint("c", i+1))
		r.order(i*10+1, fmt.Sprint("E-", i, "-1"), M{"customer_id": id, "metadata": contact(mine, "email_match")})
		r.order(i*10+2, fmt.Sprint("E-", i, "-2"), M{"customer_id": id, "metadata": contact(r.Mail("someone"), "email_match")})
		r.order(i*10+3, fmt.Sprint("E-", i, "-3"), M{"customer_id": id, "metadata": contact(mine, "session")})
		r.Post("/v1/shop/auth/verify-email-change", M{"token": r.token(id, "email_change", fmt.Sprint("change-token-change-token-", i), "1 hour", M{"newEmail": r.Mail(fmt.Sprint("n", i))})})
		s := r.Session(id, fmt.Sprint("after-change-", i))
		r.Do(Req{Method: "GET", Path: "/v1/shop/account/orders", As: s})
	}
}

func emailChangeTogether(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	one := post("/v1/shop/auth/verify-email-change", M{"token": r.token(id, "email_change", "change-token-change-token-1", "1 hour", M{"newEmail": r.Mail("n")})})
	r.Together(one, one, one)
	other := r.Customer(2, nil)
	third := r.Customer(3, nil)
	r.Together(post("/v1/shop/auth/verify-email-change", M{"token": r.token(other, "email_change", "change-token-change-token-2", "1 hour", M{"newEmail": r.Mail("m")})}))
	r.Post("/v1/shop/auth/verify-email-change", M{"token": r.token(third, "email_change", "change-token-change-token-3", "1 hour", M{"newEmail": r.Mail("m")})})
}

func changePassword(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["scrypt"]})
	bare := r.Customer(2, nil)
	s := r.Session(id, "keep-session")
	r.Session(id, "end-session")
	r.token(id, "passkey_manage", "pending-manage-token-pending", "1 hour", nil)
	r.Insert("customer_passkey_credential", M{"id": r.ID(8, 1), "customer_id": id, "rp_id": "x", "credential_id": "c", "public_key": raw(`'\x00'`), "device_type": "singleDevice", "backed_up": false, "label": "k", "epoch": 0, "created_at": old})
	change := func(as, from, to string) {
		r.Do(Req{Method: "POST", Path: "/v1/shop/account/password", Body: M{"currentPassword": from, "newPassword": to}, As: as})
	}
	change("", password, "a new password")
	change("unknown", password, "a new password")
	change(r.Session(bare, "bare-session"), password, "a new password")
	change(s, "wrong", "a new password")
	change(s, password, "a new password")
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: "end-session"})
	r.Post("/v1/shop/auth/login", M{"email": r.Mail("c1"), "password": "a new password"})
	one := Req{Method: "POST", Path: "/v1/shop/account/password", Body: M{"currentPassword": "a new password", "newPassword": "a new password"}, As: s}
	r.Do(one)
	for range 7 {
		change(s, "wrong", "a new password")
	}
}

func (r *R) google(claims M) Response {
	return r.Post("/v1/shop/auth/google", M{"credential": googleToken(claims)})
}

func google1(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	for _, claims := range []M{{"sub": "g1", "email": "Ann.One@Gmail.com", "given_name": "Ann", "family_name": "Öne"}, {"sub": "g1", "email": "changed@gmail.com"}, {"sub": "g2", "email": "x@corp.example", "hd": " Corp.example "}, {"sub": "g3", "email": "y@googlemail.com", "email_verified": true},
		{"sub": "g4", "email": "z@gmail.com", "email_verified": "false"}, {"sub": "g4", "email": "z@gmail.com", "email_verified": false}, {"sub": "g4", "email": "z@gmail.com", "aud": "another"}, {"sub": "", "email": "z@gmail.com"}, {"sub": "g4"}, {"sub": "g5", "email": "x@gmail.com.evil.example"}} {
		r.google(claims)
	}
	r.Post("/v1/shop/auth/google", M{"credential": googleAnswer(400, `{"error":"invalid_token"}`)})
	r.Post("/v1/shop/auth/google", M{"credential": googleAnswer(200, `<html>not json</html>`)})
	r.Post("/v1/shop/auth/google", M{"credential": googleAnswer(503, `{}`)})
	for i, c := range []M{{"googleClientId": "mine"}, {"googleClientId": ""}, {"googleClientId": nil}, {"googleClientId": 5}} {
		slug := fmt.Sprint(r.Slug, "-", i)
		r.shop(ID(1, r.N*10+1000+i), slug, c)
		for _, aud := range []string{"mine", "google-client"} {
			r.Do(Req{Method: "POST", Path: "/v1/shop/auth/google", Body: M{"credential": googleToken(M{"aud": aud, "sub": "s" + aud, "email": aud + "@gmail.com"})}, H: map[string]string{"X-Store-Slug": slug}})
		}
	}
}

func googleLinking(r *R) {
	r.Shop(M{})
	link := func(i int, name string, row M) {
		row["email"] = name + "@gmail.com"
		r.Customer(i, row)
		r.google(M{"sub": "sub-" + name, "email": name + "@gmail.com", "given_name": "New"})
	}
	link(1, "proven", M{"password_hash": hashes()["argon2"]})
	link(2, "unproven", M{"password_hash": hashes()["argon2"], "email_verified": false}) // somebody else may have registered it
	link(3, "imported", M{"email_verified": false, "first_name": "Old"})
	link(4, "bound", M{"google_sub": "another"})
	link(5, "blank", M{"password_hash": "", "email_verified": false})
	one := post("/v1/shop/auth/google", M{"credential": googleToken(M{"sub": "race", "email": "race@gmail.com"})})
	r.google(M{"sub": "race", "email": "race@gmail.com"})
	r.Together(one, one, one)
}

func googleByMail(r *R) {
	r.Shop(M{})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Customer(2, M{"google_sub": "known"})
	ask := func(sub, email string) Response {
		return r.Do(Req{Method: "POST", Path: "/v1/shop/auth/google", Body: M{"credential": googleToken(M{"sub": sub, "email": email, "given_name": "É"})}, Browser: true})
	}
	ask("new", r.Mail("nobody"))
	ask("new", r.Mail("c1")) // the same answer
	ask("known", r.Mail("c2"))
	ask("known", r.Mail("changed"))
	for i := range 9 {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/google", Body: M{"credential": googleToken(M{"sub": "new", "email": r.Mail("c1")})}, H: map[string]string{"X-Real-Ip": fmt.Sprint("10.3.0.", i)}})
	}
}

func (r *R) apple(claims M) Response {
	return r.Post("/v1/shop/auth/apple", M{"identityToken": appleToken(claims, nil)})
}

func apple1(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "signupBonusPoints": 50, "signupBonusSince": "2020-01-01T00:00:00Z"}})
	r.apple(M{"sub": "a1", "email": "Ann@icloud.com"})
	r.apple(M{"sub": "a1"})
	r.apple(M{"sub": "a2"}) // first time, no address
	r.apple(M{"sub": "a3", "email": "relay@privaterelay.appleid.com", "is_private_email": "true"})
	r.apple(M{"sub": "a4", "email": "x@me.com", "email_verified": "true", "aud": "com.example.web"})
	r.apple(M{"sub": "a5", "email": "x@mac.com", "email_verified": false})
	r.apple(M{"sub": "a6", "email": r.Mail("elsewhere")})
	r.apple(M{"sub": "a7", "email": r.Mail("relayed"), "is_private_email": true})
	for i, a := range []M{{"appleClientId": false}, {"appleClientId": "one"}, {"appleClientId": []any{" two ", 3, ""}}, {"appleServicesId": "web"}, {"appleClientId": "", "appleServicesId": " "}, {"appleClientId": 7}} {
		slug := fmt.Sprint(r.Slug, "-", i)
		r.shop(ID(1, r.N*10+1000+i), slug, M{"auth": a})
		for _, aud := range []string{"one", "two", "3", "web", "com.example.app"} {
			r.Do(Req{Method: "POST", Path: "/v1/shop/auth/apple", Body: M{"identityToken": appleToken(M{"sub": "s-" + aud, "email": aud + "@icloud.com", "aud": aud}, nil)}, H: map[string]string{"X-Store-Slug": slug}})
		}
	}
}

func appleTokens(r *R) {
	r.Shop(M{})
	base := M{"sub": "t1", "email": "t@icloud.com"}
	with := func(k string, v any) M { return M{"sub": "t1", "email": "t@icloud.com", k: v} }
	send := func(token string) { r.Post("/v1/shop/auth/apple", M{"identityToken": token}) }
	for _, c := range []M{with("iss", "https://evil.example"), with("aud", "evil"), with("aud", []string{"com.example.app"}), with("exp", time.Now().Add(-time.Minute).Unix()), with("exp", "9999999999"), with("exp", nil), with("sub", ""), with("sub", nil)} {
		send(appleToken(c, nil))
	}
	for _, h := range []M{{"alg": "none"}, {"alg": "HS256"}, {"kid": "unknown"}, {"kid": "k-enc"}, {"kid": nil}} {
		send(appleToken(base, h))
	}
	good := appleToken(base, nil)
	parts := strings.Split(good, ".")
	other := strings.Split(appleToken(M{"sub": "victim", "email": "v@icloud.com"}, nil), ".")
	send(parts[0] + "." + other[1] + "." + parts[2])
	send(parts[0] + "." + parts[1] + ".")
	send(parts[0] + "." + parts[1])
	send(good + ".x")
	send("%%%%%%%%%%." + parts[1] + "." + parts[2])
	send(good)
}

func appleLinking(r *R) {
	r.Shop(M{})
	link := func(i int, name string, row M) {
		row["email"] = name + "@icloud.com"
		r.Customer(i, row)
		r.apple(M{"sub": "sub-" + name, "email": name + "@icloud.com"})
	}
	link(1, "proven", M{"password_hash": hashes()["argon2"]})
	link(2, "unproven", M{"password_hash": hashes()["argon2"], "email_verified": false})
	link(3, "imported", M{"email_verified": false})
	link(4, "bound", M{"apple_user_id": "another"})
	r.Customer(5, M{"email": "hidden@privaterelay.appleid.com"}) // a relay address never finds an account
	r.apple(M{"sub": "sub-hidden", "email": "hidden@privaterelay.appleid.com"})
}

func appleLinkAccount(r *R) {
	r.Shop(M{})
	r.shop(ID(1, r.N+500), r.Slug+"-off", M{"auth": M{"appleClientId": false}})
	link := func(as, sub string) {
		r.Do(Req{Method: "POST", Path: "/v1/shop/account/apple", Body: M{"identityToken": appleToken(M{"sub": sub}, nil)}, As: as})
	}
	a, b, c := r.Session(r.Customer(1, nil), "link-a"), r.Session(r.Customer(2, nil), "link-b"), r.Session(r.Customer(3, M{"email_verified": false}), "link-c")
	link("", "s1")
	link("unknown", "s1")
	link(c, "s1")
	link(a, "s1")
	link(a, "s1")
	link(a, "s2")
	link(b, "s1")
	r.Do(Req{Method: "POST", Path: "/v1/shop/account/apple", Body: M{"identityToken": longToken}, As: a})
	d := r.Session(r.Customer(4, M{"store_id": ID(1, r.N+500)}), "x")
	r.Do(Req{Method: "POST", Path: "/v1/shop/account/apple", Body: M{"identityToken": longToken}, As: d, H: map[string]string{"X-Store-Slug": r.Slug + "-off"}})
	r.apple(M{"sub": "s1"})
	e := r.Session(r.Customer(5, nil), "link-e")
	req := func(as string) Req {
		return Req{Method: "POST", Path: "/v1/shop/account/apple", Body: M{"identityToken": appleToken(M{"sub": "s9", "exp": 4102444800}, nil)}, As: as}
	}
	r.Do(req(b))
	r.Do(req(e))
}

func federatedConfirm(r *R) {
	r.Shop(M{})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.Customer(2, M{"password_hash": hashes()["argon2"], "email_verified": false})
	altered := func(token, nonce, how string) {
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/federated/confirm", Body: M{"token": token, "nonce": nonce}, Label: how})
	}
	confirm := func(token, nonce string) Response {
		b := M{"token": token}
		if nonce != "" {
			b["nonce"] = nonce
		}
		return r.Post("/v1/shop/auth/federated/confirm", b)
	}
	begin := func(provider, sub, email string) (token, nonce string) {
		var p Response
		if provider == "google" {
			p = r.google(M{"sub": sub, "email": email, "given_name": "Zoë", "family_name": "<x>"})
		} else {
			p = r.apple(M{"sub": sub, "email": email})
		}
		return r.Token("federated_link_confirm", email), p.Text("nonce")
	}
	token, nonce := begin("google", "f1", r.Mail("new"))
	confirm(token, "")
	confirm(token, longToken)
	altered(token[:len(token)-2]+"zz", nonce, "another signature")
	altered(strings.Replace(token, ".", "..", 1), nonce, "three parts")
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/federated/confirm", Body: M{"token": token, "nonce": nonce}, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
	confirm(token, nonce)
	confirm(token, nonce)
	token, nonce = begin("google", "f2", r.Mail("c1")) // the browser's cookie instead of the body
	r.Do(Req{Method: "POST", Path: "/v1/shop/auth/federated/confirm", Body: M{"token": token}, H: map[string]string{"Cookie": "sr_fed_link=" + nonce, "X-Forwarded-Proto": "https"}})
	token, nonce = begin("apple", "f3", r.Mail("c1"))
	confirm(token, nonce)
	token, nonce = begin("google", "f4", r.Mail("c2")) // unproven account with a password
	confirm(token, nonce)
	token, nonce = begin("google", "f5", r.Mail("c1")) // bound to f2 by now
	confirm(token, nonce)
	token, nonce = begin("apple", "f6", r.Mail("newer"))
	confirm(token, nonce)
}

func federatedTogether(r *R) {
	r.Shop(M{})
	p := r.google(M{"sub": "t", "email": r.Mail("new")})
	one := post("/v1/shop/auth/federated/confirm", M{"token": r.Token("federated_link_confirm", r.Mail("new")), "nonce": p.Text("nonce")})
	r.Together(one, one, one, one)
}

func mailIdentity(r *R) {
	theme := M{"colors": M{"text": "#123", "button": "#abcdef", "card": "red", "accent": " #fff "}, "fontFamily": "Georgia, 'Times New Roman'", "headingFont": "x;y", "footerText": "Footer & Co", "logoUrl": "https://cdn.example/l.png?a=1&b=2"}
	for i, c := range []M{{"storefrontUrl": "https://www.shop.example/base//", "emailFrom": " Shop <hi@shop.example> ", "emailTheme": theme}, {"storefrontUrl": "ftp://x", "fromEmail": "from@shop.example", "emailTheme": M{"footerText": "a\nb", "logoUrl": "javascript:1"}}, {"storefrontUrl": "not a url", "emailFrom": 5}} {
		id, slug := ID(1, r.N*10+1000+i), fmt.Sprint(r.Slug, "-", i)
		r.shop(id, slug, c)
		at := map[string]string{"X-Store-Slug": slug}
		cust := r.Customer(i+1, M{"store_id": id, "password_hash": hashes()["argon2"], "email_verified": i == 0})
		r.Insert("session", M{"id": raw("gen_random_uuid()"), "store_id": id, "customer_id": cust, "token_hash": sha(fmt.Sprint("theme-", i)), "expires_at": raw("now() + interval '20 days'"), "created_at": old})
		mail := r.Mail(fmt.Sprint("c", i+1))
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/forgot-password", Body: M{"email": mail}, H: at})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/magic-link/request", Body: M{"email": mail}, H: at})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/resend-verification", Body: M{"email": mail}, H: at})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/request-email-change", Body: M{"newEmail": r.Mail(fmt.Sprint("n", i)), "password": password}, As: fmt.Sprint("theme-", i), H: at})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/verify-email-change", Body: M{"token": r.Token("email_change", r.Mail(fmt.Sprint("n", i)))}, H: at})
		r.Do(Req{Method: "POST", Path: "/v1/shop/auth/google", Body: M{"credential": googleToken(M{"sub": "x", "email": r.Mail("else")})}, H: at})
	}
}
