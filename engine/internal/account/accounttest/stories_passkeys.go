package accounttest

import (
	"crypto/sha256"
	"fmt"
	"strings"
)

func passkeyStories() []Story {
	return []Story{{"passkey/life", passkeyLife}, {"passkey/kinds", passkeyKinds}, {"passkey/bad registrations", passkeyBadRegistrations}, {"passkey/bad assertions", passkeyBadAssertions}, {"passkey/bindings", passkeyBindings},
		{"passkey/mailed link", passkeyMail}, {"passkey/last one", passkeyLast}, {"passkey/most", passkeyMost}, {"passkey/epoch", passkeyEpoch}, {"passkey/together", passkeyTogether}, {"passkey/limits", passkeyLimits}, {"passkey/hosts", passkeyHosts}}
}

const pk = "/v1/shop/auth/passkey/"

func (r *R) handle(customerID string) string {
	sum := sha256.Sum256([]byte("sellright-customer:" + r.Store + ":" + customerID))
	return b64(sum[:])
}

// app is a browser of one signed-in customer: it keeps the ceremony nonce.
type app struct {
	r         *R
	as, nonce string
	slug      string
}

func (a *app) post(path string, body any) Response { return a.send("POST", pk+path, body) }

func (a *app) send(method, path string, body any) Response {
	h := map[string]string{}
	if a.nonce != "" {
		h["Cookie"] = "sr_pk_nonce=" + a.nonce
	}
	if a.slug != "" {
		h["X-Store-Slug"] = a.slug
	}
	p := a.r.Do(Req{Method: method, Path: path, Body: body, As: a.as, H: h})
	for _, c := range res(p.Header).Cookies() {
		if c.Name == "sr_pk_nonce" {
			if a.nonce = c.Value; c.MaxAge < 0 {
				a.nonce = ""
			}
		}
	}
	return p
}

func challengeOf(p Response) string { return p.Text("options", "challenge") }

func (a *app) grant() string { return a.post("grant/password", M{"password": password}).Text("grant") }

func (a *app) add(key authenticator, label string, c ceremony) Response {
	c.challenge = challengeOf(a.post("register/options", M{"grant": a.grant()}))
	return a.post("register/verify", M{"response": key.register(c), "label": label})
}

func (r *R) owner(i int, row M) (id string, a *app) {
	c := M{"password_hash": hashes()["argon2"]}
	for k, v := range row {
		c[k] = v
	}
	id = r.Customer(i, c)
	return id, &app{r: r, as: r.Session(id, fmt.Sprint("passkey-session-", i))}
}

func passkeyLife(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, M{"first_name": "A"})
	key := authenticators()["es256"]
	a.post("grant/password", M{"password": "wrong"})
	a.post("manage/options", M{}) // none yet
	a.add(key, "  My phone 😀 ", ceremony{})
	a.add(key, "again", ceremony{}) // the same one
	a.send("GET", "/v1/shop/account/passkeys", nil)
	guest := &app{r: r}
	p := guest.post("login/options", M{})
	in := guest.post("login/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: 1})})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: in.Text("token")})
	guest.post("login/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: 2})}) // spent, and the nonce is gone
	p = a.post("manage/options", M{"x": 1})
	g := a.post("manage/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), counter: 5})})
	o := a.post("register/options", M{"grant": g.Text("grant")})
	a.post("register/verify", M{"response": authenticators()["eddsa"].register(ceremony{challenge: challengeOf(o)}), "label": "second"})
	list := a.send("GET", "/v1/shop/account/passkeys", nil)
	items, _ := list.JSON["items"].([]any)
	for _, x := range items {
		a.send("DELETE", "/v1/shop/account/passkeys/"+x.(map[string]any)["id"].(string), M{"grant": a.grant()})
	}
	a.send("GET", "/v1/shop/account/passkeys", nil)
}

func passkeyKinds(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, nil)
	for _, kind := range []string{"es256", "rs256", "eddsa", "mldsa"} {
		key := authenticators()[kind]
		a.add(key, kind, ceremony{})
		for _, n := range []uint32{0, 0, 3, 3, 2, 4} { // one that counts must grow
			guest := &app{r: r}
			p := guest.post("login/options", M{})
			guest.post("login/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: n})})
		}
	}
}

func passkeyBadRegistrations(r *R) {
	r.Shop(M{})
	key := authenticators()["es256"]
	bad := []ceremony{{origin: "https://evil.example"}, {origin: "http://default.example.com"}, {origin: "https://sub.default.example.com"}, {origin: "https://www.default.example.com"}, {rpID: "evil.example"}, {kind: "webauthn.get"}, {flags: 1 | 8}, {flags: 4}, {flags: 1 | 4 | 16},
		{fmt: "packed"}, {fmt: "packed", statement: []pair{{"alg", -7}, {"sig", []byte("no")}}}, {fmt: "none", statement: []pair{{"a", 1}}}, {fmt: "other"}, {trailing: []byte{1}}, {client: M{"tokenBinding": M{"status": "supported"}}}, {client: M{"tokenBinding": M{"status": "x"}}},
		{client: M{"challenge": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}}, {client: M{"challenge": 5}}, {counter: 9, flags: 1 | 4}}
	for i, c := range bad {
		_, a := r.owner(i+1, nil)
		a.add(key, fmt.Sprint(i), c)
		r.SQL("DELETE FROM customer_passkey_credential")
	}
	_, a := r.owner(50, nil)
	o := a.post("register/options", M{"grant": a.grant()})
	x := key.register(ceremony{challenge: challengeOf(o)})
	x["rawId"] = "different"
	a.post("register/verify", M{"response": x, "label": "l"})
	_, a = r.owner(51, nil)
	o = a.post("register/options", M{"grant": a.grant()})
	x = key.register(ceremony{challenge: challengeOf(o)})
	x["response"].(M)["attestationObject"] = "AAAA"
	a.post("register/verify", M{"response": x, "label": "l"})
}

func passkeyBadAssertions(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, nil)
	key, other := authenticators()["es256"], authenticators()["eddsa"]
	a.add(key, "k", ceremony{})
	n := uint32(0)
	try := func(c ceremony, change func(M)) {
		guest := &app{r: r}
		p := guest.post("login/options", M{})
		if n++; c.counter == 0 {
			c.counter = n
		}
		if c.challenge == "" {
			c.challenge = challengeOf(p)
		}
		if c.handle == "" {
			c.handle = r.handle(id)
		}
		x := key.assert(c)
		if change != nil {
			change(x)
		}
		guest.post("login/verify", M{"response": x})
		r.SQL("DELETE FROM rate_limit_attempt WHERE bucket LIKE 'pk-%'")
	}
	for _, c := range []ceremony{{origin: "https://evil.example"}, {rpID: "evil.example"}, {kind: "webauthn.create"}, {flags: 1}, {flags: 4}, {flags: 1 | 4 | 16}, {handle: "wrong"}, {trailing: []byte{0}}, {client: M{"topOrigin": "https://evil.example"}},
		{client: M{"crossOrigin": true}}, {client: M{"crossOrigin": true, "topOrigin": "https://evil.example"}}, {client: M{"tokenBinding": M{"status": "not-supported"}}}, {client: M{"tokenBinding": M{"status": "notSupported"}}}, {challenge: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}, {challenge: "short"}} {
		try(c, nil)
	}
	try(ceremony{}, func(x M) { x["rawId"] = "x" })
	try(ceremony{}, func(x M) { x["id"], x["rawId"] = b64(other.id), b64(other.id) })
	try(ceremony{}, func(x M) { x["response"].(M)["signature"] = "AAAA" })
	try(ceremony{}, func(x M) { x["response"].(M)["signature"] = "%%%" })
	try(ceremony{}, func(x M) { x["response"].(M)["authenticatorData"] = "AAAA" })
	try(ceremony{}, func(x M) { delete(x["response"].(M), "userHandle") })
	try(ceremony{}, func(x M) { x["response"].(M)["clientDataJSON"] = "bm90IGpzb24" })
	r.SQL("UPDATE customer SET email_verified = false")
	try(ceremony{}, nil)
	r.SQL("UPDATE customer SET email_verified = true")
	try(ceremony{}, nil)
}

// A challenge or grant works for one session, one browser and one kind of step.
func passkeyBindings(r *R) {
	r.Shop(M{})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	id, a := r.owner(1, nil)
	key := authenticators()["es256"]
	a.add(key, "k", ceremony{})
	twin := &app{r: r, as: r.Session(id, "twin-session")}
	g := a.grant()
	nonce := a.nonce
	twin.nonce = nonce
	twin.post("register/options", M{"grant": g}) // another session
	a.nonce = ""
	a.post("register/options", M{"grant": g}) // another browser
	a.nonce = "wrong"
	a.post("register/options", M{"grant": g})
	a.nonce = nonce
	a.slug = r.Slug + "-b"
	a.post("register/options", M{"grant": g}) // another store
	a.slug, a.nonce = "", nonce
	a.post("register/options", M{"grant": g})
	a.nonce = nonce
	a.post("register/options", M{"grant": g}) // spent
	p := a.post("manage/options", M{})
	a.post("register/verify", M{"response": authenticators()["eddsa"].register(ceremony{challenge: challengeOf(p)}), "label": "l"}) // a manage challenge
	p = a.post("manage/options", M{})
	guest := &app{r: r, nonce: a.nonce}
	guest.post("login/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: 1})})
	p = a.post("manage/options", M{})
	r.SQL("UPDATE customer_passkey_challenge SET expires_at = now() - interval '1 second' WHERE consumed_at IS NULL")
	a.post("manage/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), counter: 2})})
	p = a.post("manage/options", M{})
	r.SQL("DELETE FROM session WHERE token_hash = " + q(sha(a.as)))
	a.post("manage/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), counter: 3})})
	stranger, b := r.owner(2, M{"email_verified": false})
	_ = stranger
	b.post("grant/password", M{"password": password})
	b.post("manage/options", M{})
	b.send("DELETE", "/v1/shop/account/passkeys/"+r.ID(8, 1), M{"grant": longToken})
	_, c := r.owner(3, nil)
	own := r.Value("SELECT id::text FROM customer_passkey_credential LIMIT 1")
	c.send("DELETE", "/v1/shop/account/passkeys/"+own, M{"grant": c.grant()}) // somebody else's
	for _, path := range []string{"grant/request", "manage/options"} {
		(&app{r: r}).post(path, M{})
	}
	(&app{r: r}).send("GET", "/v1/shop/account/passkeys", nil)
}

func passkeyMail(r *R) {
	r.Shop(M{"storefrontUrl": "https://www.shop.example:8443"})
	_, a := r.owner(1, M{"password_hash": nil})
	_, b := r.owner(2, nil)
	b.post("grant/request", M{}) // has a password: the same answer, no mail
	a.post("grant/confirm", M{"token": longToken})
	a.post("grant/request", M{})
	token, nonce := r.Token("passkey_manage", r.Mail("c1")), a.nonce
	b.nonce = nonce
	b.post("grant/confirm", M{"token": token})
	a.nonce = "wrong"
	a.post("grant/confirm", M{"token": token})
	a.nonce = nonce
	g := a.post("grant/confirm", M{"token": token})
	o := a.post("register/options", M{"grant": g.Text("grant")})
	key := authenticators()["es256"]
	a.post("register/verify", M{"response": key.register(ceremony{challenge: challengeOf(o), origin: "https://shop.example:8443", rpID: "shop.example"}), "label": "l"})
	a.post("grant/request", M{}) // has a passkey now
	_, c := r.owner(3, M{"password_hash": nil})
	c.post("grant/request", M{})
	r.SQL("UPDATE customer_token SET expires_at = now() - interval '1 second' WHERE used_at IS NULL")
	c.post("grant/confirm", M{"token": r.Token("passkey_manage", r.Mail("c3"))})
	for range 4 {
		c.post("grant/request", M{})
	}
}

func passkeyLast(r *R) {
	r.Shop(M{"auth": M{"magicLink": false}})
	for i, row := range []M{{"password_hash": nil}, {"password_hash": nil, "google_sub": "g"}, {"password_hash": nil, "apple_user_id": "a"}, {}} {
		id, a := r.owner(i+1, row)
		r.Insert("customer_passkey_credential", M{"id": r.ID(8, i), "customer_id": id, "rp_id": "default.example.com", "credential_id": fmt.Sprint("cred", i), "public_key": raw(`'\x00'`), "device_type": "singleDevice", "backed_up": false, "label": "k", "epoch": 0, "created_at": old})
		grant := fmt.Sprint("grant-grant-grant-grant-", i)
		r.Insert("customer_passkey_challenge", M{"challenge_hash": sha(grant), "kind": "grant", "rp_id": "default.example.com", "customer_id": id, "session_hash": sha(a.as), "nonce_hash": sha("nonce"), "grant_source": "mailbox", "epoch": 0, "expires_at": raw("now() + interval '5 minutes'")})
		a.nonce = "nonce"
		a.send("DELETE", "/v1/shop/account/passkeys/"+r.ID(8, i), M{"grant": grant})
	}
}

func passkeyMost(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, nil)
	seed := func(from, to int) {
		for i := from; i < to; i++ {
			r.Insert("customer_passkey_credential", M{"id": r.ID(8, i), "customer_id": id, "rp_id": "default.example.com", "credential_id": fmt.Sprint("cred", i), "public_key": raw(`'\x00'`), "transports": []string{"usb"}, "device_type": "singleDevice", "backed_up": false, "label": "k", "epoch": 0, "created_at": fmt.Sprintf("2026-01-%02dT00:00:00Z", i+1)})
		}
	}
	seed(0, 9)
	o := a.post("register/options", M{"grant": a.grant()})
	seed(9, 10)
	a.post("register/verify", M{"response": authenticators()["es256"].register(ceremony{challenge: challengeOf(o)}), "label": "l"})
	a.post("register/options", M{"grant": a.grant()})
}

// A password change by another path ends the passkeys made before it.
func passkeyEpoch(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, nil)
	key := authenticators()["es256"]
	a.add(key, "k", ceremony{})
	g := a.grant()
	r.SQL("UPDATE customer SET password_hash = " + q(hashes()["scrypt"]))
	a.post("register/options", M{"grant": g})
	guest := &app{r: r}
	p := guest.post("login/options", M{})
	guest.post("login/verify", M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: 1})})
	a.send("GET", "/v1/shop/account/passkeys", nil)
}

func passkeyTogether(r *R) {
	r.Shop(M{})
	id, a := r.owner(1, nil)
	key := authenticators()["es256"]
	a.add(key, "k", ceremony{})
	guest := &app{r: r}
	p := guest.post("login/options", M{})
	one := Req{Method: "POST", Path: pk + "login/verify", Body: M{"response": key.assert(ceremony{challenge: challengeOf(p), handle: r.handle(id), counter: 1})}, H: map[string]string{"Cookie": "sr_pk_nonce=" + guest.nonce}}
	r.Together(one, one, one)
	spend := Req{Method: "POST", Path: pk + "register/options", Body: M{"grant": a.grant()}, As: a.as, H: map[string]string{"Cookie": "sr_pk_nonce=" + a.nonce}}
	r.Together(spend, spend, spend)
}

func passkeyLimits(r *R) {
	r.Shop(M{})
	_, a := r.owner(1, nil)
	for _, b := range []string{"pk-shop-options", "pk-shop-verify"} {
		r.SQL(fmt.Sprintf("INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT '%s', '%s|10.2.0.1', now() FROM generate_series(1, %d)", b, r.Store, map[string]int{"pk-shop-options": 59, "pk-shop-verify": 29}[b]))
	}
	at := map[string]string{"X-Real-Ip": "10.2.0.1", "Cookie": "sr_pk_nonce=x"}
	for range 2 {
		r.Do(Req{Method: "POST", Path: pk + "login/options", Body: M{}, H: at})
		r.Do(Req{Method: "POST", Path: pk + "login/verify", Body: M{"response": authenticators()["es256"].assert(ceremony{challenge: strings.Repeat("c", 20)})}, H: at})
	}
	for range 21 {
		a.post("manage/options", M{})
	}
	a.post("grant/password", M{"password": password})
}

func passkeyHosts(r *R) {
	for i, u := range []string{"http://localhost:3000", "https://10.0.0.1", "https://WWW.Shop.Example/path", "https://shop.example:443", "http://www.shop.example:80/"} {
		slug := fmt.Sprint(r.Slug, "-", i)
		r.shop(ID(1, r.N*10+1000+i), slug, M{"storefrontUrl": u})
		r.Do(Req{Method: "POST", Path: pk + "login/options", Body: M{}, H: map[string]string{"X-Store-Slug": slug}})
	}
}
