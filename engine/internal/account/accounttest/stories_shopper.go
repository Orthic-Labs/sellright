package accounttest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Shopper returns the stories of internal/shopper.
func Shopper() []Story {
	return []Story{{"malformed/shopper bodies", malformedShopper}, {"contact", contactForm}, {"contact/refusals", contactRefusals}, {"contact/together", contactTogether}, {"contact/recipients", contactRecipients}, {"contact/legacy", contactLegacy},
		{"newsletter", newsletter}, {"newsletter/cooldown", newsletterCooldown}, {"newsletter/waitlist", newsletterWaitlist}, {"newsletter/together", newsletterTogether}, {"newsletter/limits", newsletterLimits},
		{"restock", restock}, {"restock/notify", restockNotify}, {"restock/sweep", restockSweep}, {"track", trackOrder}, {"track/limits", trackLimits}, {"gift card", giftCard},
		{"sheerid/shopper", sheerShopper}, {"sheerid/webhook", sheerWebhook}, {"sheerid/webhook refusals", sheerRefusals}, {"sheerid/admin", sheerAdmin}, {"sheerid/admin access", sheerAccess}, {"sheerid/sweep", sheerSweep}, {"malformed/sheerid admin", malformedAdmin}}
}

func sign(key, message string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(message))
	return hex.EncodeToString(m.Sum(nil))
}

func message(r *R) M {
	return M{"name": " Ann <b> ", "email": "  " + strings.ToUpper(r.Mail("ann")) + " ", "subject": "Hi & bye\r\nBcc: x@y.zz", "message": " Line\n<script>😀 "}
}

func malformedShopper(r *R) {
	r.Shop(M{"sheerid": M{"programId": "p"}})
	s := r.Session(r.Customer(1, nil), "malformed-shopper")
	r.malformed("POST", "/v1/shop/contact", M{"name": "A", "email": "a@b.co", "subject": "S", "message": "M", "turnstileToken": "t", "honeypot": "h", "website": ""}, "")
	r.malformed("POST", "/v1/shop/newsletter-signup", M{"email": r.Mail("a"), "name": "A", "kind": "waitlist", "topic": "app", "source": "api", "meta": M{"k": "v"}, "turnstileToken": "t"}, "")
	big, long := M{}, M{strings.Repeat("k", 65): 1, "ok": strings.Repeat("v", 501), "7": []int{1}, "n": nil, "b": true, "x": 1.5}
	for i := range 21 {
		big[fmt.Sprint("k", i)] = i
	}
	for i, b := range []M{{"meta": big}, {"meta": long}, {"meta": M{"a": M{}}, "kind": "waitlist"}, {"name": strings.Repeat("n", 201), "kind": "waitlist"}, {"topic": "bad topic!"}, {"topic": strings.Repeat("t", 65)}, {"topic": "", "kind": "waitlist"}} {
		b["email"] = r.Mail(fmt.Sprint("m", i))
		r.Post("/v1/shop/newsletter-signup", b)
	}
	r.malformed("POST", "/v1/shop/restock-request", M{"variantId": r.ID(11, 0), "email": "a@b.co", "turnstileToken": "t", "website": "w"}, "")
	r.malformed("POST", "/v1/shop/restock-request", M{"productId": r.ID(10, 0), "email": "a@b.co"}, "")
	r.Post("/v1/shop/restock-request", M{"productId": r.ID(10, 0), "variantId": r.ID(11, 0), "email": "x"})
	r.Post("/v1/shop/restock-request", M{"productId": r.ID(10, 0), "variantId": r.ID(11, 0), "email": "a@b.co"})
	r.malformed("POST", "/v1/shop/sheerid/start", M{"programId": "p"}, s)
	for _, p := range []string{"subscriber/confirm", "subscriber/unsubscribe", "restock-request/cancel"} {
		for _, id := range []string{"x", r.ID(1, 1), strings.ToUpper(r.ID(1, 1))} {
			r.Do(Req{Method: "POST", Path: "/v1/shop/" + p + "/" + id})
			r.Do(Req{Method: "POST", Path: "/v1/shop/" + p + "/" + id, H: map[string]string{"X-Store-Slug": "nowhere"}})
		}
	}
	for _, q := range []string{"", "id=x", "id=" + r.ID(1, 1) + "&ts=0&sig=x", "id=" + r.ID(1, 1) + "&ts=-1&sig=" + strings.Repeat("a", 64), "id=" + r.ID(1, 1) + "&ts=1.5&sig=" + strings.Repeat("A", 64), "id=" + r.ID(1, 1) + "&ts=1e3&s=a&s=b&sig=" + strings.Repeat("a", 64), "id=" + r.ID(1, 1) + "&ts=1e3&sig=" + strings.Repeat("a", 64)} {
		r.Get("/v1/shop/contact/confirm?" + q)
	}
	for _, q := range []string{"", "data=&ts=1&sig=2", "data=a&ts=1&sig=2&s=x", "data=a&ts=1&sig=2&y=1&x=2", "data=a&data=b&ts=1&sig=2", "data=a&ts=1&sig=2"} {
		r.Get("/v1/shop/contact/confirm-legacy?" + q)
	}
}

func contactForm(r *R) {
	r.Shop(M{"notifications": M{"contactEmail": "desk@shop.example"}, "emailTheme": M{"colors": M{"button": "#123456"}}, "emailFrom": "ignored@shop.example"})
	r.Post("/v1/shop/contact", message(r))
	link := r.Link("contact_confirm", r.Mail("ann"))
	r.Do(Req{Method: "GET", Path: link, H: map[string]string{"X-Store-Slug": "nowhere"}}) // the link knows its store
	r.Get(link)
	b := message(r)
	b["honeypot"] = "x"
	r.Post("/v1/shop/contact", b)
	r.Post("/v1/shop/contact", M{"name": "A", "email": "a@b.co", "subject": "S", "message": "M", "website": "x"})
	for range 5 {
		r.Post("/v1/shop/contact", M{"name": "A", "email": "a@b.co", "subject": "S", "message": "M"})
	}
}

const cookieSecret = "synthetic-cookie-secret-of-forty-letters"

func contactRefusals(r *R) {
	r.Shop(M{"turnstileSecret": "form-secret"})
	r.Post("/v1/shop/contact", message(r))
	b := message(r)
	b["turnstileToken"] = "fail"
	r.Post("/v1/shop/contact", b)
	b["turnstileToken"] = "pass"
	r.Do(Req{Method: "POST", Path: "/v1/shop/contact", Body: b, H: map[string]string{"X-Store-Slug": "nowhere"}})
	r.Post("/v1/shop/contact", b)
	id := r.ID(31, 1)
	r.Insert("contact_submission", M{"id": id, "name": "A", "email": "a@b.co", "subject": "S", "message": "M", "created_at": old, "updated_at": old})
	made := int64(0)
	link := func(ts time.Time, sig string, more string) {
		made += 10 // so that no two links are the same
		ms := fmt.Sprint(ts.UnixMilli() - made)
		if sig == "" {
			sig = sign(cookieSecret, id+":"+ms)
		}
		r.Get("/v1/shop/contact/confirm?id=" + id + "&ts=" + ms + "&sig=" + sig + more)
	}
	link(time.Now().Add(-25*time.Hour), "", "")
	link(time.Now().Add(10*time.Minute), "", "")
	link(time.Now(), strings.Repeat("0", 64), "")
	link(time.Now(), "", "&s=nowhere")
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	link(time.Now(), "", "&s="+r.Slug+"-b") // not that store's message
	link(time.Now().Add(-23*time.Hour), "", "")
	link(time.Now(), "", "&s="+r.Slug)
}

func contactTogether(r *R) {
	r.Shop(M{})
	r.Post("/v1/shop/contact", message(r))
	one := Req{Method: "GET", Path: r.Link("contact_confirm", r.Mail("ann"))}
	r.Together(one, one, one, one)
}

func contactRecipients(r *R) {
	for i, c := range []M{{"contactEmail": "flat@shop.example"}, {"notifications": M{"contactEmail": 5}, "contactEmail": ""}, {"notifications": "x"}} {
		slug := fmt.Sprint(r.Slug, "-", i)
		r.shop(ID(1, r.N*10+1000+i), slug, c)
		to := r.Mail(fmt.Sprint("w", i))
		r.Do(Req{Method: "POST", Path: "/v1/shop/contact", Body: M{"name": "A", "email": to, "subject": "S", "message": "M"}, H: map[string]string{"X-Store-Slug": slug}})
		r.Get(r.Link("contact_confirm", to))
	}
}

func contactLegacy(r *R) {
	r.Shop(M{})
	other := r.Slug + "-b" // its id has no key
	r.shop("aaaaaaaa-0000-4000-8000-00000000aaaa", other, M{})
	link := func(body string, at time.Time, h map[string]string) string {
		data, ts := base64.RawURLEncoding.EncodeToString([]byte(body)), fmt.Sprint(at.UnixMilli())
		sig := sign(fmt.Sprint(oldKey, r.N), data+":"+ts)
		r.Do(Req{Method: "GET", Path: "/v1/shop/contact/confirm-legacy?data=" + data + "&ts=" + ts + "&sig=" + sig, H: h})
		return sig
	}
	good := `{"name":" A ","email":" old@x.yz ","subject":"S","message":"M é"}`
	at := time.Now().Add(-time.Hour)
	link(good, at, map[string]string{"X-Store-Slug": other})
	link(good, at, map[string]string{"X-Store-Slug": "nowhere"})
	link(good, at, nil)
	link(good, at, nil)
	link(good, time.Now().Add(-25*time.Hour), nil)
	link(good, time.Now().Add(10*time.Minute), nil)
	for _, b := range []string{"", "x", "{}", `{"name":"A","email":"no","subject":"S","message":"M"}`, `{"name":"A","email":"a@b.c","subject":"S","message":"M","x":1}`, "\xff", "\xEF\xBB\xBF" + good, `null`} {
		link(b, at, nil)
	}
	r.Get("/v1/shop/contact/confirm-legacy?data=" + url.QueryEscape("a+b") + "&ts=1&sig=" + strings.Repeat("a", 64))
	r.Get("/v1/shop/contact/confirm-legacy?data=ab&ts=0&sig=" + strings.Repeat("a", 64))
	r.Get("/v1/shop/contact/confirm-legacy?data=ab&ts=99999999999999999&sig=" + strings.Repeat("a", 64))
	r.Get("/v1/shop/contact/confirm-legacy?data=ab&ts=9&sig=" + strings.Repeat("a", 64))
	sig := sign(fmt.Sprint(oldKey, r.N), "aGk:"+fmt.Sprint(at.UnixMilli()))
	r.Insert("processed_event", M{"id": "legacy-contact:" + r.Store + ":" + sig, "type": "legacy_contact_confirm", "processed_at": old}) // used on the old platform
	one := Req{Method: "GET", Path: func() string {
		data, ts := base64.RawURLEncoding.EncodeToString([]byte(good+" ")), fmt.Sprint(at.UnixMilli())
		return "/v1/shop/contact/confirm-legacy?data=" + data + "&ts=" + ts + "&sig=" + sign(fmt.Sprint(oldKey, r.N), data+":"+ts)
	}()}
	r.Together(one, one, one)
}

func (r *R) subscribe(b M) Response {
	return r.Do(Req{Method: "POST", Path: "/v1/shop/newsletter-signup", Body: b, H: map[string]string{"X-Real-Ip": fmt.Sprint("10.11.", len(r.steps)/200, ".", len(r.steps)%200)}})
}

func newsletter(r *R) {
	r.Shop(M{})
	to := r.Mail("ann")
	r.subscribe(M{"email": " " + strings.ToUpper(to) + " ", "name": "Ann", "meta": M{"a": 1.50, "b": "x", "c": true, "1": 2}})
	link, leave := r.Link("subscriber_newsletter_confirm", to), ""
	r.Do(Req{Method: "POST", Path: link, H: map[string]string{"X-Store-Slug": "nowhere"}})
	r.Do(Req{Method: "POST", Path: link})
	r.Do(Req{Method: "POST", Path: link})
	r.subscribe(M{"email": to, "source": "checkout", "meta": M{"z": 1}}) // confirmed: nothing changes
	leave = strings.Replace(link, "/confirm/", "/unsubscribe/", 1)
	r.Do(Req{Method: "POST", Path: leave, Body: "List-Unsubscribe=One-Click", H: map[string]string{"Content-Type": "application/x-www-form-urlencoded"}})
	r.Do(Req{Method: "POST", Path: leave})
	r.Do(Req{Method: "POST", Path: link})        // needs a new signup
	r.subscribe(M{"email": to, "source": "api"}) // asks again: mailed at once
	r.Do(Req{Method: "POST", Path: leave})       // pending
	r.Do(Req{Method: "POST", Path: link})
	r.Do(Req{Method: "POST", Path: "/v1/shop/subscriber/confirm/" + r.ID(29, 1)})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	r.subscribe(M{"email": to})
	r.Do(Req{Method: "POST", Path: link, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
	r.Do(Req{Method: "POST", Path: leave, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
}

func newsletterCooldown(r *R) {
	r.Shop(M{})
	to := r.Mail("ann")
	r.subscribe(M{"email": to})
	r.subscribe(M{"email": to, "meta": M{"late": 1}, "source": "import"}) // kept, not mailed
	r.SQL("UPDATE subscriber SET last_sent_at = now() - interval '61 minutes'")
	r.subscribe(M{"email": to})
	for i := range 5 { // another topic buys no more mail
		r.subscribe(M{"email": to, "topic": fmt.Sprint("t", i)})
	}
	r.subscribe(M{"email": to, "topic": "t4"})
	r.SQL("UPDATE subscriber SET status = 'unsubscribed', unsubscribed_at = now() WHERE topic = 't4'")
	r.subscribe(M{"email": to, "topic": "t4"})
}

func newsletterWaitlist(r *R) {
	r.Shop(M{"waitlistLabels": M{"viewright": "View <Right>"}})
	for i, topic := range []string{"viewright", "other", "restock:" + r.ID(11, 0)} {
		r.subscribe(M{"email": r.Mail(fmt.Sprint("w", i)), "kind": "waitlist", "topic": topic})
		r.subscribe(M{"email": r.Mail(fmt.Sprint("w", i)), "kind": "newsletter", "topic": topic})
	}
}

func newsletterTogether(r *R) {
	r.Shop(M{})
	one := post("/v1/shop/newsletter-signup", M{"email": r.Mail("ann")})
	r.Together(one, one, one, one)
}

func newsletterLimits(r *R) {
	r.Shop(M{"turnstile": M{"secretKey": "nl"}})
	for _, token := range []string{"", "fail", "pass", "pass", "pass", "pass"} {
		b := M{"email": r.Mail("ann")}
		if token != "" {
			b["turnstileToken"] = token
		}
		r.Post("/v1/shop/newsletter-signup", b)
	}
}

func (r *R) stock(i int, row M) {
	s := M{"variant_id": r.ID(11, i), "updated_at": old}
	for k, v := range row {
		s[k] = v
	}
	r.Insert("stock", s)
}

func restock(r *R) {
	r.Shop(M{})
	r.catalog()
	for i, row := range []M{{"name": "Gone", "deleted_at": old}, {"name": "Off", "enabled": false}, {"name": "In & stock"}, {"name": "Allocated"}} {
		v := M{"id": r.ID(11, i+2), "product_id": r.ID(10, 0), "sku": fmt.Sprint("V", i), "price": 1, "created_at": old, "updated_at": old}
		for k, x := range row {
			v[k] = x
		}
		r.Insert("product_variant", v)
	}
	r.stock(0, M{"on_hand": 0})
	r.stock(4, M{"on_hand": 1})
	r.stock(5, M{"on_hand": 3, "allocated": 5, "incoming": 1})
	to := r.Mail("ann")
	ask := func(b M) { r.Post("/v1/shop/restock-request", b) }
	for i := range 6 {
		ask(M{"variantId": r.ID(11, i), "email": " " + strings.ToUpper(to) + " "})
	}
	ask(M{"variantId": r.ID(11, 0), "email": to})
	ask(M{"productId": r.ID(10, 0), "email": r.Mail("bob")})
	ask(M{"productId": r.ID(10, 9), "email": to})
	ask(M{"variantId": r.ID(11, 0), "email": to, "website": "bot"})
	ask(M{"variantId": r.ID(11, 0), "email": to})
	ask(M{"variantId": r.ID(11, 0), "email": to}) // over the limit
	token := r.Value("SELECT token::text FROM restock_request WHERE email = " + q(to) + " ORDER BY created_at LIMIT 1")
	cancel := Req{Method: "POST", Path: "/v1/shop/restock-request/cancel/" + token}
	r.Do(Req{Method: "POST", Path: cancel.Path, H: map[string]string{"X-Store-Slug": "nowhere"}})
	r.Do(cancel)
	r.Do(cancel)
	r.Do(Req{Method: "POST", Path: "/v1/shop/restock-request", Body: M{"variantId": r.ID(11, 0), "email": to}, H: map[string]string{"X-Real-Ip": "10.12.0.1"}})
}

func (r *R) wait(i, variant int, email string) {
	r.Insert("restock_request", M{"id": r.ID(32, i), "variant_id": r.ID(11, variant), "email": email, "product_name": "Then & <now>", "variant_name": "V", "product_slug": "a b/ü", "token": r.ID(33, i), "created_at": fmt.Sprintf("2026-01-01T00:%02d:%02dZ", i/60, i%60), "updated_at": old})
}

func (r *R) waitlist(i, variant int, status string, group any) {
	r.Insert("subscriber", M{"id": r.ID(29, i), "email": r.Mail(fmt.Sprint("s", i)), "kind": "waitlist", "topic": "restock:" + r.ID(11, variant), "status": status, "token": r.ID(30, i), "signup_group": group, "created_at": old, "updated_at": old})
}

func restockNotify(r *R) {
	r.Shop(M{"seo": M{"productUrlPattern": "/p/{slug}"}})
	r.catalog()
	r.SQL("UPDATE product_variant SET app_key = 'ViewRight' WHERE id = " + q(r.ID(11, 1)))
	r.stock(0, M{"on_hand": 0})
	r.stock(1, M{"on_hand": 2})
	r.SQL("DELETE FROM restock_event")
	for i := range 3 {
		r.wait(i, 0, r.Mail(fmt.Sprint("r", i)))
	}
	r.wait(3, 1, r.Mail("app"))
	r.SQL("UPDATE restock_request SET status = 'canceled' WHERE id = " + q(r.ID(32, 2)))
	r.waitlist(1, 0, "confirmed", nil)
	r.waitlist(2, 0, "pending", nil)
	r.waitlist(3, 0, "confirmed", "g1")
	r.waitlist(4, 1, "confirmed", "g1")
	r.waitlist(5, 0, "confirmed", "g1")
	notify := func(v int) { r.Job("/notify", url.Values{"store": {r.Store}, "variant": {r.ID(11, v)}}) }
	notify(0) // still out of stock
	r.SQL("UPDATE stock SET on_hand = 5 WHERE variant_id = " + q(r.ID(11, 0)))
	notify(0)
	notify(0)
	notify(1)
	notify(9)
}

func restockSweep(r *R) {
	r.Shop(M{})
	r.catalog()
	r.stock(0, M{"on_hand": 0})
	r.stock(1, M{"on_hand": 0})
	for i := range 205 {
		r.wait(i, 0, fmt.Sprintf("many%d.%d@example.com", i, r.N))
	}
	r.wait(300, 1, r.Mail("other"))
	r.Loose()
	sweep := func() { r.JobsTogether(1, "/restock", url.Values{"store": {r.Store}}) }
	r.SQL("UPDATE stock SET on_hand = 5")
	sweep()
	// The TypeScript claim takes more than its 200 when the planner chooses to run it again; only the end is the same.
	if n := r.Value("SELECT count(*)::text FROM restock_request WHERE status = 'notified'"); r.OnlyGo() && n != "201" {
		r.Note("%s mailed in one pass", n)
	}
	sweep()
	r.SQL("UPDATE stock SET on_hand = 0")
	r.SQL("UPDATE stock SET on_hand = 1")
	sweep()
	r.Note("notified %s, mails %s, people %s, events open %s", r.Value("SELECT count(*)::text FROM restock_request WHERE status = 'notified'"), r.Value("SELECT count(*)::text FROM email_outbox"),
		r.Value("SELECT count(DISTINCT recipient)::text FROM email_outbox"), r.Value("SELECT count(*)::text FROM restock_event WHERE processed_at IS NULL"))
}

func trackOrder(r *R) {
	r.Shop(M{})
	r.catalog()
	id := r.Customer(1, nil)
	o := r.order(1, "1001", M{"receipt_token": "receipt-é", "metadata": contact(strings.ToUpper(r.Mail("guest")), ""), "customer_id": id})
	r.line(o, 0, M{"fulfilled_qty": 1, "metadata": M{"backorder": true}})
	r.line(o, 1, nil)
	r.Insert("payment", M{"id": r.ID(16, 0), "order_id": o, "amount": 1004, "method": "stripe", "provider_ref": "pi", "state": "Settled", "created_at": old})
	r.Insert("fulfillment", M{"id": r.ID(17, 0), "order_id": o, "state": "Shipped", "tracking_code": "T", "carrier": "UPS", "created_at": old, "updated_at": old})
	r.order(2, "#1001", M{"metadata": contact(r.Mail("hash"), ""), "shipping_address": []int{1}})
	r.order(3, "AB-7", M{"metadata": contact(r.Mail("guest"), ""), "shipping_address": M{"region": "R", "province": "", "city": 5}})
	r.order(4, "DEL", M{"metadata": contact(r.Mail("guest"), ""), "deleted_at": old})
	r.order(5, "NONE", M{"shipping_address": nil, "customer_id": r.Customer(2, M{"email": "Mixed.Case@Example.com"}), "metadata": M{"contact": M{}}})
	i := 0
	track := func(qs string, h map[string]string) {
		if h == nil {
			h = map[string]string{}
		}
		i++
		h["X-Real-Ip"] = fmt.Sprint("10.13.0.", i)
		r.Do(Req{Method: "GET", Path: "/v1/shop/track?" + qs, H: h})
	}
	guest, e := "&email="+r.Mail("guest"), url.QueryEscape
	for _, code := range []string{"1001", "%231001", "%23%231001", "+1001+", "ab-7", "AB-7", "%23ab-7", "DEL", "x"} {
		track("code="+code+guest, nil)
	}
	track("code=1001&email="+r.Mail("c1"), nil)
	track("code=1001&email=+"+strings.ToUpper(r.Mail("guest"))+"+", nil)
	track("code=%231001&email="+r.Mail("hash"), nil)
	track("code=NONE&email=mixed.case@example.com", nil)
	track("code=1001"+guest+"&rt="+e("receipt-é"), nil)
	track("code=1001"+guest, map[string]string{"X-Receipt-Token": "wrong"})
	track("code=1001"+guest+"&rt=", map[string]string{"X-Receipt-Token": "receipt-é"})
	track("code=AB-7"+guest+"&rt=x", nil)
	for _, bad := range []string{"", "code=", "code=" + strings.Repeat("x", 129) + guest, "code=1&email=x", "code=1&code=2" + guest, "code=1001" + guest + "&rt=" + strings.Repeat("r", 257)} {
		track(bad, nil)
	}
}

func trackLimits(r *R) {
	r.Shop(M{"turnstile": M{"secretKey": "track"}})
	for i := range 40 {
		r.order(i, fmt.Sprint("T-", i), M{"metadata": contact(r.Mail("guest"), "")})
	}
	get := func(code, email, ip string) {
		r.Do(Req{Method: "GET", Path: "/v1/shop/track?turnstileToken=pass&code=" + code + "&email=" + email, H: map[string]string{"X-Real-Ip": ip}})
	}
	r.Get("/v1/shop/track?code=T-1&email=" + r.Mail("guest"))
	for range 4 {
		get("T-1", r.Mail("wrong"), "10.14.0.1")
	}
	get("T-1", r.Mail("guest"), "10.14.0.1")
	for range 6 {
		get("t-1", r.Mail("wrong"), "10.14.0.1")
	}
	for i := range 32 {
		get(fmt.Sprint("T-", i), r.Mail("guest"), "10.14.0.2")
	}
	for i := range 12 {
		get("%23T-1", fmt.Sprint(i, "@example.com"), "10.14.0.3")
	}
}

func giftCard(r *R) {
	r.Shop(M{})
	for i, row := range []M{{}, {"balance": 0}, {"enabled": false}, {"expires_at": raw("now() - interval '1 minute'")}, {"expires_at": raw("now() + interval '1 day'")}} {
		c := M{"id": r.ID(23, i), "code": fmt.Sprint("G ", i, "/é"), "initial_balance": 500, "balance": 500, "created_at": old, "updated_at": old}
		for k, v := range row {
			c[k] = v
		}
		r.Insert("gift_card", c)
		r.Get("/v1/shop/gift-card/" + url.PathEscape(c["code"].(string)))
	}
	r.Get("/v1/shop/gift-card/" + strings.Repeat("x", 129))
	r.Get("/v1/shop/gift-card/")
	for range 11 {
		r.Get("/v1/shop/gift-card/none")
	}
	r.Get("/v1/shop/gift-card/G%200%2F%C3%A9")
	r.SQL(fmt.Sprintf("INSERT INTO rate_limit_attempt (bucket, key, attempted_at) SELECT 'gift-card', 'lookup:%s|10.15.0.1', now() FROM generate_series(1, 59)", r.Store))
	for range 2 {
		r.Do(Req{Method: "GET", Path: "/v1/shop/gift-card/none", H: map[string]string{"X-Real-Ip": "10.15.0.1"}})
	}
}

func sheerShopper(r *R) {
	r.Shop(M{"sheerid": M{"programId": "prog/ram", "theme": "a~b*c d", "verifyBaseUrl": "https://verify.example/base//"}})
	past, future := "2026-01-01T00:00:00.000Z", "2999-01-01T00:00:00.000Z"
	id := r.Customer(1, M{"sheerid_verifications": []M{{"category": "teacher", "status": "verified", "discountPercent": 15, "verifiedAt": past, "expiresAt": future}, {"category": "student", "status": "verified", "expiresAt": past}, {"category": "senior", "status": "failed"},
		{"category": "military", "status": "verified", "verificationId": "v-1"}, {"category": "medical", "status": "verified", "verificationId": "gone", "extra": M{"a": 1.0}, "expiresAt": nil}}, "active_verifications": []string{"teacher", "student"}})
	s := r.Session(id, "sheer-session")
	for i, v := range []M{{"verification_id": "v-1", "category": "military", "status": "revoked"}, {"verification_id": "v-2", "category": "student", "status": "success", "discount_percent": 10, "expires_at": "2999-01-01T00:00:00Z"},
		{"verification_id": "v-3", "category": "senior", "status": "success", "expires_at": raw("now() - interval '1 minute'")}} {
		v["id"], v["customer_id"], v["program_id"], v["created_at"], v["updated_at"] = r.ID(34, i), id, "p", fmt.Sprintf("2026-02-0%dT00:00:00Z", i+1), old
		r.Insert("sheerid_verification", v)
	}
	r.Post("/v1/shop/sheerid/start", M{})
	r.Get("/v1/shop/sheerid/status")
	r.Do(Req{Method: "POST", Path: "/v1/shop/sheerid/start", Body: M{}, As: s})
	r.Do(Req{Method: "POST", Path: "/v1/shop/sheerid/start", Body: M{"programId": "other é"}, As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/sheerid/status", As: s})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	for _, b := range []M{{}, {"programId": "x"}} {
		r.Do(Req{Method: "POST", Path: "/v1/shop/sheerid/start", Body: b, As: s, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
	}
}

func (r *R) hook(store string, body string, h map[string]string) Response {
	head := map[string]string{"X-Sheerid-Signature": sign("hook-secret", body)}
	for k, v := range h {
		head[k] = v
	}
	return r.Do(Req{Method: "POST", Path: "/v1/webhooks/sheerid/" + store, Body: body, H: head})
}

func sheerDetails(id, step, segment, customer string) string {
	d := M{"verificationId": id, "lastResponse": M{"currentStep": step, "segment": segment, "subSegment": "x"}, "personInfo": M{"metadata": M{"customerId": customer}}}
	if segment == "" {
		delete(d["lastResponse"].(M), "segment")
	}
	b, _ := json.Marshal(d)
	return string(b)
}

func sheerWebhook(r *R) {
	r.Shop(M{"sheerid": M{"programId": "p", "webhookSecret": "hook-secret", "clientId": "c id", "clientSecret": "s", "verificationTtlDays": 10, "segments": M{"nurse": M{"category": "medical", "discountPercent": 33}, "teacher": M{"category": "", "discountPercent": 5}, "bare": M{}}}})
	r.Insert("webhook_endpoint", M{"id": r.ID(35, 1), "url": "https://hook.example", "secret": "s", "topics": []string{"*"}, "created_at": old})
	id := r.Customer(1, M{"sheerid_verifications": []M{{"category": "military", "status": "verified", "discountPercent": 20}}, "active_verifications": []string{"military"}})
	s := r.Session(id, "hook-session")
	r.Do(Req{Method: "POST", Path: "/v1/shop/sheerid/start", Body: M{}, As: s})
	say := func(vid, details string) {
		r.arm.fake.mu.Lock()
		r.arm.fake.details[vid] = details
		r.arm.fake.mu.Unlock()
		r.hook(r.Store, `{"verificationId":"`+vid+`"}`, nil)
	}
	say("w1", sheerDetails("w1", "success", "student", id))
	r.hook(r.Store, `{"verificationId":"w1"}`, nil) // again
	r.Do(Req{Method: "GET", Path: "/v1/shop/sheerid/status", As: s})
	say("w2", sheerDetails("w2", "error", "student", id)) // withdraws it
	say("w3", sheerDetails("w3", "success", "nurse", id))
	say("w4", sheerDetails("w4", "success", "unknown", id))
	say("w5", sheerDetails("w5", "success", "teacher", id))
	say("w6", sheerDetails("w6", "success", "military", ""))
	say("w7", sheerDetails("w7", "success", "military", "anonymous"))
	say("w8", sheerDetails("w8", "error", "military", id))
	say("w9", sheerDetails("w9", "docUpload", "", id))
	say("w10", sheerDetails("w10", "success", "bare", id))
	say("w11", sheerDetails("w11", "success", "senior", "not-a-uuid"))
	say("w12", sheerDetails("w12", "success", "senior", r.ID(2, 99)))
	say("w13", `{"verificationId":"w13"}`)
	say("w14", `{}`)
	say("w15", `<html>`)
	say("w 16/é", sheerDetails("w16", "success", "senior", id))
	r.hook(r.Store, `{"verificationId":"missing"}`, nil)
	r.hook(r.Store, `{"verificationId":5}`, nil)
	r.Do(Req{Method: "GET", Path: "/v1/shop/sheerid/status", As: s})
}

func sheerRefusals(r *R) {
	r.Shop(M{"sheerid": M{"webhookSecret": "hook-secret"}})
	body := `{"verificationId":"x"}`
	r.hook("nope", body, nil)
	r.hook(r.ID(1, 77), body, nil)
	r.hook(r.Store, body, map[string]string{"X-Sheerid-Signature": "-"})
	r.hook(r.Store, body, map[string]string{"X-Sheerid-Signature": strings.Repeat("0", 64)})
	r.hook(r.Store, body, map[string]string{"X-Sheerid-Signature": strings.ToUpper(sign("hook-secret", body))})
	r.hook(r.Store, body, map[string]string{"X-Sheerid-Signature": sign("hook-secret", body) + "0"})
	r.hook(r.Store, "{", nil)
	r.hook(r.Store, "{}", nil)
	r.hook(r.Store, `{"verificationId":""}`, nil)
	r.hook(r.Store, "\xEF\xBB\xBF"+body, nil)
	r.hook(r.Store, "{\"verificationId\":\"\xff\"}", nil)
	r.hook(r.Store, `{"a":"`+strings.Repeat("a", 262144)+`"}`, nil)
	other := ID(1, r.N+500)
	r.shop(other, r.Slug+"-b", M{})
	r.hook(other, body, nil)
	r.SQL("UPDATE store SET config = " + q(M{"sheerid": M{"webhookSecret": "hook-secret", "clientId": "c", "clientSecret": "wrong"}}) + " WHERE id = " + q(other))
	r.hook(other, body, nil)
}

// Admin seeds an admin with a role in the story's store and returns a session token.
func (r *R) admin(i int, role string, permissions any) string {
	id, token := r.ID(36, i), fmt.Sprintf("%064x", r.N*100+i)
	r.Insert("admin_user", M{"id": id, "email": fmt.Sprintf("%s%d.%d@admin.example", role, i, r.N), "created_at": old})
	r.Insert("admin_user_store", M{"admin_user_id": id, "role": role, "permissions": permissions})
	r.Insert("session", M{"id": raw("gen_random_uuid()"), "store_id": nil, "admin_user_id": id, "token_hash": sha(token), "expires_at": raw("now() + interval '10 days'"), "created_at": raw("now() - interval '1 hour'"), "last_seen_at": raw("now()")})
	return token
}

func (r *R) manage(as, method, path string, body any) Response {
	return r.Do(Req{Method: method, Path: "/v1/admin/" + path, Body: body, As: as})
}

func sheerAdmin(r *R) {
	r.Shop(M{"keep": M{"n": 1.10}, "sheerid": M{"theme": "old", "clientSecret": "s"}})
	a := r.admin(1, "owner", nil)
	see := func() { r.manage(a, "GET", "sheerid/config", nil) }
	see()
	r.manage(a, "PATCH", "sheerid/config", M{"programId": "p", "theme": nil, "webhookSecret": "w", "clientId": "c", "verificationTtlDays": 30, "segments": M{"x": M{"category": "c", "discountPercent": 5, "other": 1}}, "baseUrl": " https://sheer.example/x "})
	see()
	r.manage(a, "PATCH", "sheerid/config", M{})
	r.manage(a, "PATCH", "sheerid/config", M{"segments": nil, "clientSecret": nil})
	see()
	id := r.Customer(1, M{"sheerid_verifications": []M{{"category": "teacher", "status": "verified", "programId": "p", "discountPercent": 15, "verifiedAt": "x", "expiresAt": "2999-01-01"}, {"category": "student", "status": "verified", "verificationId": "v-0"}, {"category": 5}}})
	for i, v := range []M{{"category": "student", "status": "success"}, {"category": "military", "status": "success"}, {"category": nil, "status": "pending"}, {"category": "senior", "status": "failed"}} {
		v["id"], v["customer_id"], v["program_id"], v["created_at"], v["updated_at"], v["verification_id"] = r.ID(34, i), id, "p", fmt.Sprintf("2026-02-0%dT00:00:00Z", i+1), old, fmt.Sprint("v-", i)
		r.Insert("sheerid_verification", v)
	}
	r.Insert("sheerid_verification", M{"id": r.ID(34, 9), "customer_id": nil, "program_id": "p", "status": "failed", "created_at": old, "updated_at": old})
	r.Insert("audit_log", M{"id": r.ID(21, 1), "actor": "x", "entity": "customer", "entity_id": id, "action": "verification_revoked", "data": M{"category": "medical"}, "at": old})
	r.Insert("audit_log", M{"id": r.ID(21, 2), "actor": nil, "entity": "customer", "entity_id": id, "action": "verification_cleared", "data": M{"categories": []any{"a", 5}, "reason": 5}, "at": "2026-01-03T00:00:00Z"})
	for _, q := range []string{"", "?status=success", "?status=nope", "?status="} {
		r.manage(a, "GET", "sheerid/verifications"+q, nil)
	}
	one := func() { r.manage(a, "GET", "customers/"+id+"/verification", nil) }
	one()
	r.manage(a, "POST", "sheerid/revoke", M{"customerId": id, "category": "teacher"})
	r.manage(a, "POST", "sheerid/revoke", M{"customerId": id, "category": "student"})
	r.manage(a, "POST", "sheerid/revoke", M{"customerId": id, "category": "none"})
	r.manage(a, "POST", "sheerid/revoke", M{"customerId": r.ID(2, 99), "category": "none"})
	one()
	clear := "customers/" + id + "/verification/clear"
	r.manage(a, "POST", clear, M{"category": "senior", "reason": " wrong person "})
	r.SQL("UPDATE customer SET sheerid_verifications = " + q([]M{{"category": "teacher", "status": "verified"}, {"category": "military", "status": "verified", "verificationId": "v-1"}}))
	r.manage(a, "POST", clear, M{"category": "teacher", "reason": "because"})
	r.manage(a, "POST", clear, M{"reason": "all of it"})
	r.manage(a, "POST", clear, M{"reason": "nothing left"})
	r.manage(a, "POST", "customers/"+r.ID(2, 99)+"/verification/clear", M{"reason": "nobody"})
	r.manage(a, "GET", "customers/"+r.ID(2, 99)+"/verification", nil)
	one()
}

func sheerAccess(r *R) {
	r.Shop(M{})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	id := r.Customer(1, nil)
	tokens := []string{"", "unknown", r.admin(1, "owner", nil), r.admin(2, "manager", nil), r.admin(3, "staff", M{"customer_verification": true}), r.admin(4, "staff", M{"refunds": true}), r.admin(5, "read_only", M{"customer_verification": true})}
	for i, as := range tokens {
		r.manage(as, "GET", "sheerid/config", nil)
		r.manage(as, "PATCH", "sheerid/config", M{"theme": fmt.Sprint("t", i)})
		r.manage(as, "GET", "sheerid/verifications", nil)
		r.manage(as, "POST", "sheerid/revoke", M{"customerId": id, "category": "x"})
		r.manage(as, "GET", "customers/"+id+"/verification", nil)
		r.manage(as, "POST", "customers/"+id+"/verification/clear", M{"reason": "because"})
		r.Do(Req{Method: "GET", Path: "/v1/admin/sheerid/config", As: as, H: map[string]string{"X-Store-Slug": r.Slug + "-b"}})
		r.Do(Req{Method: "GET", Path: "/v1/admin/sheerid/config", As: as, H: map[string]string{"X-Store-Slug": "-"}})
	}
	r.Do(Req{Method: "PATCH", Path: "/v1/admin/sheerid/config", Body: M{}, H: map[string]string{"Cookie": "sr_admin=" + tokens[2] + "; sr_csrf=a"}})
	r.Do(Req{Method: "PATCH", Path: "/v1/admin/sheerid/config", Body: M{}, H: map[string]string{"Cookie": "sr_admin=" + tokens[2] + "; sr_csrf=a", "X-Csrf-Token": "a"}})
}

func sheerSweep(r *R) {
	r.Shop(M{})
	for i := range 3 {
		id := r.Customer(i, M{"active_verifications": []string{"student"}})
		for k, expires := range []any{raw("now() - interval '1 day'"), "2999-01-01", nil}[i:] {
			r.Insert("sheerid_verification", M{"id": r.ID(34, i*10+k), "customer_id": id, "program_id": "p", "category": fmt.Sprint("c", k), "status": "success", "expires_at": expires, "created_at": old, "updated_at": old})
		}
	}
	r.Job("/verifications", url.Values{"store": {r.Store}})
	r.Job("/verifications", url.Values{"store": {r.Store}})
}

func malformedAdmin(r *R) {
	r.Shop(M{})
	a := r.admin(1, "owner", nil)
	id := r.Customer(1, nil)
	r.malformed("PATCH", "/v1/admin/sheerid/config", M{"programId": "p", "theme": "t", "clientId": "c", "baseUrl": "https://x.example", "verificationTtlDays": 5, "segments": M{"a": M{"category": "c"}}}, a)
	for _, s := range []any{M{"a": 1}, M{"a": M{"category": 1}}, M{"a": M{"discountPercent": 101}}, M{"a": M{"discountPercent": 1.5}}} {
		r.manage(a, "PATCH", "sheerid/config", M{"segments": s})
	}
	r.malformed("POST", "/v1/admin/sheerid/revoke", M{"customerId": id, "category": "c"}, a)
	r.malformed("POST", "/v1/admin/customers/"+id+"/verification/clear", M{"category": "c", "reason": "because"}, a)
	r.manage(a, "POST", "customers/x/verification/clear", M{})
	r.manage(a, "GET", "customers/x/verification", nil)
}
