package accounttest

import (
	"fmt"
	"strings"
)

func profileStories() []Story {
	return []Story{{"profile", profile}, {"addresses", addressBook}, {"address drafts", addressDrafts}, {"orders", orderHistory}, {"licenses", licenseList}, {"returns", returns1}, {"returns/together", returnsTogether},
		{"points", points}, {"birthday", birthday1}, {"erase", erase1}, {"erase/refusals", eraseRefusals}, {"erase/references", eraseReferences}, {"erase/together", eraseTogether}}
}

func profile(r *R) {
	r.Shop(M{})
	s := r.Session(r.Customer(1, M{"title": "Mr", "first_name": "A", "last_name": "B", "phone": "1"}), "profile-session")
	r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/me", Body: M{"title": "x"}})
	for _, b := range []M{{}, {"title": "  Dr "}, {"title": " "}, {"title": nil, "firstName": nil}, {"firstName": " Ünï 😀 ", "lastName": "", "phone": "+1 (2)"}, {"firstName": "a\x00"}, {"email": "x@y.zz", "emailVerified": false}} {
		r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/me", Body: b, As: s})
	}
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/export", As: s})
}

func addressBook(r *R) {
	r.Shop(M{})
	s := r.Session(r.Customer(1, nil), "address-session")
	other := r.Customer(2, nil)
	r.Insert("address", M{"id": r.ID(6, 1), "customer_id": other, "line1": "1", "city": "X", "country": "US"})
	r.Get("/v1/shop/account/addresses")
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/addresses", As: s})
	p := r.Do(Req{Method: "POST", Path: "/v1/shop/account/addresses", Body: M{"line1": " 1 Ünter ", "city": "X", "country": "ß1", "fullName": nil, "isDefaultShipping": true}, As: s})
	r.Do(Req{Method: "POST", Path: "/v1/shop/account/addresses", Body: M{"line1": "2", "city": "Y", "country": "de", "province": "P", "postalCode": "0", "phone": "3", "line2": "l", "isDefaultBilling": true}, As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/addresses", As: s})
	for _, id := range []string{p.Text("id"), r.ID(6, 1)} {
		for _, b := range []M{{}, {"country": "fr"}, {"line2": nil, "city": "Z", "isDefaultShipping": false, "phone": ""}, {"unknown": 1}} {
			r.Do(Req{Method: "PATCH", Path: "/v1/shop/account/addresses/" + id, Body: b, As: s})
		}
	}
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/addresses", As: s})
	for _, id := range []string{p.Text("id"), p.Text("id"), r.ID(6, 1)} {
		r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/addresses/" + id, As: s})
	}
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/addresses/" + r.ID(6, 1)})
}

func addressDrafts(r *R) {
	r.Shop(M{})
	id, other := r.Customer(1, nil), r.Customer(2, nil)
	s := r.Session(id, "draft-session")
	for i, owner := range []string{id, id, other} {
		r.Insert("customer_address_draft", M{"id": r.ID(6, i), "customer_id": owner, "source_key": "k", "source_id": fmt.Sprint(i), "source_customer_id": "7", "source_digest": "d", "line1": "L", "country_code": nil, "is_default_shipping": i == 0})
	}
	r.Get("/v1/shop/account/address-drafts")
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/address-drafts", As: s})
	full := M{"line1": "1", "city": "X", "country": "us"}
	done := Req{Method: "POST", Path: "/v1/shop/account/address-drafts/" + r.ID(6, 0) + "/complete", Body: full, As: s}
	r.Do(Req{Method: "POST", Path: done.Path, Body: full})
	r.Together(done, done, done)
	r.Do(Req{Method: "POST", Path: "/v1/shop/account/address-drafts/" + r.ID(6, 2) + "/complete", Body: full, As: s})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/address-drafts/" + r.ID(6, 1)})
	for _, i := range []int{1, 1, 2} {
		r.Do(Req{Method: "DELETE", Path: "/v1/shop/account/address-drafts/" + r.ID(6, i), As: s})
	}
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/export", As: s})
}

// catalog seeds two products with variants and images.
func (r *R) catalog() {
	for i, slug := range []string{"tee", "cap"} {
		r.Insert("product", M{"id": r.ID(10, i), "slug": slug, "name": "Product " + slug, "status": "active", "created_at": old, "updated_at": old})
		r.Insert("product_variant", M{"id": r.ID(11, i), "product_id": r.ID(10, i), "sku": strings.ToUpper(slug), "name": "Large", "price": 500, "is_pre_order": i == 1, "ship_date": "2097-03-04T00:00:00Z", "metafields": M{"shipDateLabel": "Spring"}, "created_at": old, "updated_at": old})
	}
	r.Insert("asset", M{"id": r.ID(12, 0), "path": "img/a.webp", "created_at": old})
	r.Insert("product_asset", M{"product_id": r.ID(10, 0), "asset_id": r.ID(12, 0), "position": 0})
}

func (r *R) line(order string, i int, row M) string {
	l := M{"id": r.ID(13, i), "order_id": order, "variant_id": r.ID(11, i%2), "variant_sku": []string{"TEE", "CAP"}[i%2], "variant_name": "Large", "product_name": "Product", "quantity": 3, "unit_price": 500, "line_subtotal": 1500, "line_total": 1500}
	for k, v := range row {
		l[k] = v
	}
	r.Insert("order_line", l)
	return l["id"].(string)
}

func orderHistory(r *R) {
	r.Shop(M{})
	r.catalog()
	id := r.Customer(1, nil)
	s := r.Session(id, "order-session")
	r.Insert("promotion", M{"id": r.ID(14, 0), "code": "SAVE", "type": "percentage", "value": 1, "stack_order": 0})
	r.Insert("promotion", M{"id": r.ID(14, 1), "code": "CREDIT", "type": "account_credit", "value": 1, "stack_order": 1})
	r.Insert("product_review", M{"id": r.ID(15, 0), "product_id": r.ID(10, 0), "author_name": "A", "author_email": r.Mail("c1"), "rating": 5, "body": "b", "status": "rejected", "created_at": old, "updated_at": old})
	for i, state := range []string{"Paid", "PendingPayment", "Cancelled", "PartiallyRefunded", "Refunded"} {
		o := r.order(i+1, fmt.Sprint("H-", i), M{"customer_id": id, "state": state, "promotion_id": r.ID(14, i%2), "coupon_codes": []string{"SAVE", "CREDIT"}, "shipping_method_name": "Std", "billing_address": M{"b": 1.0, "a": M{"x": nil}, "10": "z"}, "deleted_at": map[bool]any{true: old}[i == 4]})
		r.line(o, i*2, M{"fulfilled_qty": i % 3, "metadata": M{"backorder": i == 0, "shipLabel": "Soon"}})
		if i%2 == 0 {
			r.line(o, i*2+1, M{"product_name": nil, "cancelled_qty": 1, "edit_removed_qty": 1})
		}
		r.Insert("payment", M{"id": r.ID(16, i), "order_id": o, "amount": 1004, "method": "stripe", "provider_ref": fmt.Sprint("pi_", r.N, i), "state": []string{"Settled", "Pending", "Declined", "Settled", "Settled"}[i], "created_at": old, "metadata": M{"card": M{"brand": "Visa", "last4": "4242"}}})
		r.Insert("fulfillment", M{"id": r.ID(17, i), "order_id": o, "state": []string{"Shipped", "Pending", "Delivered", "Delivered", "Shipped"}[i], "tracking_code": map[bool]any{true: "TRK"}[i != 1], "carrier": "UPS", "created_at": old, "updated_at": old})
	}
	r.order(30, "OTHER", M{"customer_id": r.Customer(2, nil)})
	for _, q := range []string{"", "?limit=2", "?limit=2&offset=3", "?offset=9", "?limit=0", "?limit=51", "?limit=x", "?limit=1.5", "?limit=", "?limit=1&limit=2", "?offset=-1", "?offset=1e3", "?offset=99999999999999999999", "?limit=%201"} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/account/orders" + q, As: s})
	}
	r.Get("/v1/shop/account/orders")
	for _, code := range []string{"H-0", "H-1", "H-2", "H-3", "H-4", "h-0", "OTHER", "none", "%20", "H%2D0", strings.Repeat("x", 300)} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/account/orders/" + code, As: s})
	}
	r.Get("/v1/shop/account/orders/H-0")
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/export", As: s})
}

func licenseList(r *R) {
	r.Shop(M{})
	id := r.Customer(1, nil)
	s := r.Session(id, "license-session")
	o := r.order(1, "L-1", M{"customer_id": id})
	for i, app := range []string{"alpha", "beta", "alpha"} {
		row := M{"id": r.ID(7, i), "customer_id": id, "app_key": app, "license_key": fmt.Sprint("L-", r.N, "-", i), "seats": i, "created_at": fmt.Sprintf("2026-03-0%dT00:00:00Z", i+1), "updated_at": old}
		if i > 0 {
			row["order_id"], row["updates_until"], row["expires_at"], row["status"] = o, "2097-01-01T00:00:00Z", "2097-02-01T00:00:00Z", "revoked"
		}
		r.Insert("license", row)
	}
	for i, v := range [][3]string{{"1.0", "stable", "2026-01-01"}, {"2.0", "stable", "2026-02-01"}, {"3.0-beta", "beta", "2026-03-01"}} {
		r.Insert("app_release", M{"id": r.ID(18, i), "app_key": "alpha", "version": v[0], "channel": v[1], "manifest": M{}, "published_at": v[2], "created_at": old})
	}
	r.Get("/v1/shop/account/licenses")
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/licenses", As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/licenses", As: r.Session(r.Customer(2, nil), "no-licenses")})
}

// returnMailsOnce checks that the store and the customer are told of each return request once, and of a refused or repeated
// one never. The recorded engine told nobody, so the rows are then taken out of the comparison.
func (r *R) returnMailsOnce(email string) {
	requests := r.Value("SELECT count(*)::text FROM return_request")
	for kind, to := range map[string]string{"return_team": "team@default.example.com", "return_ack": email} {
		if n := r.Value("SELECT count(*)::text FROM email_outbox WHERE kind = '" + kind + "' AND recipient = '" + to + "'"); n != requests || n == "0" {
			r.fail("%s %s mails for %s requests", n, kind, requests)
		}
	}
	r.SQL("DELETE FROM email_outbox WHERE kind IN ('return_team', 'return_ack')")
}

// returnMailText checks what the two mails say.
func (r *R) returnMailText(email string) {
	for kind, link := range map[string]string{"return_team": "https://default.example.com/admin/returns", "return_ack": "https://default.example.com/account/orders/R%201%2F%C3%A9"} {
		at := " FROM email_outbox WHERE kind = '" + kind + "' AND payload->>'text' LIKE '%two of <them>%'"
		text := r.Value("SELECT payload->>'subject' || E'\\n' || (payload->>'text')" + at)
		for _, want := range []string{"R 1/é", "3 × Product · Large (TEE)", "1 × Loose (ZED)", "two of <them>", link} {
			if !strings.Contains(text, want) {
				r.fail("%s does not say %q:\n%s", kind, want, text)
			}
		}
		if strings.Contains(r.Value("SELECT payload->>'html'"+at), "<them>") {
			r.fail("%s: the customer's words stand in it as markup", kind)
		}
	}
	if got := r.Value("SELECT DISTINCT payload->>'replyTo' FROM email_outbox WHERE kind = 'return_team'"); got != email {
		r.fail("a reply from the store's inbox goes to %q, not to the customer", got)
	}
}

func returns1(r *R) {
	r.Shop(M{})
	r.catalog()
	id := r.Customer(1, nil)
	s := r.Session(id, "return-session")
	o := r.order(1, "R 1/é", M{"customer_id": id})
	r.line(o, 0, M{"fulfilled_qty": 3, "refunded_qty": 1})
	r.line(o, 2, M{"fulfilled_qty": 2, "refunded_qty": 1, "cancelled_qty": 1, "variant_name": "Product - Small", "product_name": "Product"})
	r.line(o, 1, M{"fulfilled_qty": 0})
	r.line(o, 3, M{"variant_sku": "ZED", "variant_id": nil, "product_name": nil, "variant_name": "Loose", "fulfilled_qty": 2, "quantity": 5, "cancelled_qty": 2, "edit_removed_qty": 2, "refunded_qty": 1})
	unpaid := r.order(2, "R-2", M{"customer_id": id, "state": "PendingPayment"})
	r.line(unpaid, 4, M{"fulfilled_qty": 3})
	r.order(3, "R-3", M{"customer_id": r.Customer(2, nil)})
	const at = "/v1/shop/account/orders/R%201%2F%C3%A9/returns"
	see := func() { r.Do(Req{Method: "GET", Path: at, As: s}) }
	r.Get(at)
	see()
	for _, code := range []string{"R-2", "R-3", "none", strings.Repeat("x", 129)} {
		r.Do(Req{Method: "GET", Path: "/v1/shop/account/orders/" + code + "/returns", As: s})
		r.Do(Req{Method: "POST", Path: "/v1/shop/account/orders/" + code + "/returns", Body: M{"lines": []M{{"sku": "TEE", "quantity": 1}}, "reason": "broken"}, As: s})
	}
	ask := func(key string, reason string, lines ...M) {
		h := map[string]string{}
		if key != "" {
			h["Idempotency-Key"] = strings.TrimPrefix(key, "=")
		}
		r.Do(Req{Method: "POST", Path: at, Body: M{"lines": lines, "reason": reason}, As: s, H: h})
	}
	ask("", "broken", M{"sku": "TEE", "quantity": 9})
	ask("", "broken", M{"sku": "TEE", "quantity": 1}, M{"sku": "TEE", "quantity": 1})
	ask("", "broken", M{"sku": "NOPE", "quantity": 1})
	ask("=", "broken", M{"sku": "TEE", "quantity": 1})
	ask(strings.Repeat("k", 201), "broken", M{"sku": "TEE", "quantity": 1})
	ask("key-1", "  two of <them>  ", M{"sku": "ZED", "quantity": 1}, M{"sku": "TEE", "quantity": 3})
	see()
	ask("key-1", "another", M{"sku": "ZED", "quantity": 99})
	ask("key-2", "more", M{"sku": "TEE", "quantity": 2})
	r.SQL("UPDATE return_request SET status = 'rejected'")
	see()
	ask("key-2", "more", M{"sku": "TEE", "quantity": 4})
	ask("", "more", M{"sku": "TEE", "quantity": 1})
	r.Do(Req{Method: "POST", Path: at, Body: M{"lines": []M{{"sku": "TEE", "quantity": 1}}, "reason": "broken"}})
	r.returnMailText(r.Mail("c1"))
	r.returnMailsOnce(r.Mail("c1"))
	see()
}

func returnsTogether(r *R) {
	r.Shop(M{})
	r.catalog()
	id := r.Customer(1, nil)
	o := r.order(1, "T-1", M{"customer_id": id})
	r.line(o, 0, M{"fulfilled_qty": 3})
	one := Req{Method: "POST", Path: "/v1/shop/account/orders/T-1/returns", Body: M{"lines": []M{{"sku": "TEE", "quantity": 2}}, "reason": "broken"}, As: r.Session(id, "race-session")}
	r.Together(one, one, one)
	one.H = map[string]string{"Idempotency-Key": "same"}
	one.Body = M{"lines": []M{{"sku": "TEE", "quantity": 1}}, "reason": "broken"}
	r.Together(one, one, one)
	r.returnMailsOnce(r.Mail("c1"))
}

func points(r *R) {
	r.Shop(M{"loyalty": M{"enabled": true, "earnRatePerDollar": 2, "pointsPerDollarOff": 7, "expiryDays": 90, "signupBonusPoints": 50, "productMultipliers": []M{{"productId": r.ID(10, 0), "multiplier": 1.5}}}})
	id := r.Customer(1, M{"birth_month": 2, "birth_day": 29})
	s := r.Session(id, "points-session")
	o := r.order(1, "P-1", M{"customer_id": id})
	hidden := r.order(2, "P-2", M{"customer_id": id, "metadata": contact(r.Mail("someone"), "email_match")})
	for i, l := range []M{{"kind": "earn", "points": 100, "order_id": o, "expires_at": raw("now() + interval '30 days'")}, {"kind": "earn", "points": 40, "expires_at": raw("now() - interval '1 day'")}, {"kind": "earn", "points": 9, "order_id": hidden},
		{"kind": "bonus", "points": 25, "metadata": M{"rule": "review"}}, {"kind": "bonus", "points": 5, "metadata": M{"rule": "unknown"}}, {"kind": "bonus", "points": 5}, {"kind": "redeem", "points": -30, "order_id": o}} {
		l["id"], l["customer_id"], l["created_at"], l["source_ref"] = r.ID(19, i), id, fmt.Sprintf("2026-04-%02dT00:00:00.123Z", i+1), fmt.Sprint("ref-", i)
		r.Insert("loyalty_ledger", l)
	}
	r.Get("/v1/shop/account/loyalty")
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/loyalty", As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/loyalty", As: r.Session(r.Customer(2, M{"email_verified": false}), "unproven-points")})
	r.shop(ID(1, r.N+500), r.Slug+"-off", M{})
	other := r.Customer(3, M{"store_id": ID(1, r.N+500)})
	r.Insert("session", M{"id": raw("gen_random_uuid()"), "store_id": ID(1, r.N+500), "customer_id": other, "token_hash": sha("off-points"), "expires_at": raw("now() + interval '20 days'"), "created_at": old})
	r.Do(Req{Method: "GET", Path: "/v1/shop/account/loyalty", As: "off-points", H: map[string]string{"X-Store-Slug": r.Slug + "-off"}})
}

func birthday1(r *R) {
	r.Shop(M{})
	s := r.Session(r.Customer(1, nil), "birthday-session")
	set := func(as string, month, day int) {
		r.Do(Req{Method: "PUT", Path: "/v1/shop/account/birthday", Body: M{"month": month, "day": day}, As: as})
	}
	set(s, 2, 30)
	set(s, 4, 31)
	set("", 2, 29)
	set(r.Session(r.Customer(2, M{"email_verified": false}), "unproven-birthday"), 2, 29)
	set(s, 2, 29)
	set(s, 2, 28)
}

func erase1(r *R) {
	r.Shop(M{})
	r.catalog()
	id, other := r.Customer(1, M{"password_hash": hashes()["argon2"]}), r.Customer(2, nil)
	mine := r.Mail("c1")
	r.Session(id, "erase-session")
	r.Session(id, "erase-session-2")
	pii := contact(mine, "email_match")
	for _, k := range []string{"email", "phone", "customerEmail", "guestEmail", "customerName", "customerNote", "kept"} {
		pii[k] = k
	}
	o1 := r.order(1, "X-1", M{"customer_id": id, "metadata": pii, "billing_address": M{"a": 1}})
	o2 := r.order(2, "X-2", M{"customer_id": id, "metadata": contact(r.Mail("someone"), "email_match")})
	r.order(3, "X-3", M{"customer_id": other, "metadata": contact(mine, "")})
	r.order(4, "X-4", M{"customer_id": id})
	for i, o := range []string{o1, o2} {
		r.Insert("order_edit", M{"id": r.ID(20, i), "order_id": o, "before": M{"shippingAddress": 1, "lines": []int{1}}, "after": M{"addresses": 1, "billingAddress": 2, "k": 3}, "reason": "moved", "created_at": old})
		r.Insert("audit_log", M{"id": r.ID(21, i), "actor": "x", "entity": "order", "entity_id": o, "action": "edit_address", "data": M{"before": 1, "after": 2, "reason": 3, "k": 4}, "at": old})
		r.Insert("license", M{"id": r.ID(7, i), "customer_id": id, "order_id": o, "app_key": "app", "license_key": fmt.Sprint("X-", r.N, "-", i), "created_at": old, "updated_at": old})
		for k, state := range []string{"active", "removed"} {
			r.Insert("license_activation", M{"id": r.ID(22, i*2+k), "license_id": r.ID(7, i), "app_key": "app", "device_id_hash": fmt.Sprint("d", i, k), "state": state, "generation": 3, "activated_at": old, "last_seen_at": old, "updated_at": old})
		}
	}
	r.Insert("gift_card", M{"id": r.ID(23, 0), "code": "G", "initial_balance": 5, "balance": 5, "customer_id": id, "created_at": old, "updated_at": old})
	r.Insert("promotion", M{"id": r.ID(14, 0), "code": "SAVE", "type": "percentage", "value": 1, "stack_order": 0})
	r.Insert("promotion_usage", M{"id": r.ID(24, 0), "promotion_id": r.ID(14, 0), "customer_id": id, "order_id": o1, "created_at": old})
	r.Insert("subscription", M{"id": r.ID(25, 0), "customer_id": id, "stripe_subscription_id": fmt.Sprint("sub_", r.N), "status": "canceled", "created_at": old, "updated_at": old})
	r.Insert("loyalty_ledger", M{"id": r.ID(19, 0), "customer_id": id, "kind": "earn", "points": 5, "created_at": old})
	r.Insert("product_review", M{"id": r.ID(15, 0), "product_id": r.ID(10, 0), "customer_id": other, "author_name": "A", "author_email": mine, "rating": 5, "body": "b", "created_at": old, "updated_at": old})
	r.Insert("product_review", M{"id": r.ID(15, 1), "product_id": r.ID(10, 1), "customer_id": id, "author_name": "A", "author_email": "z@example.com", "rating": 5, "body": "b", "created_at": old, "updated_at": old})
	r.Insert("payment_method", M{"id": r.ID(26, 0), "customer_id": id, "gateway": "stripe", "created_at": old})
	r.token(id, "magic_link", "erase-token-erase-token-1", "1 hour", nil)
	r.Insert("cart", M{"id": r.ID(27, 0), "customer_id": id, "token": fmt.Sprint("cart-", r.N), "created_at": old, "updated_at": old})
	r.Insert("address", M{"id": r.ID(6, 0), "customer_id": id, "line1": "1", "city": "X", "country": "US"})
	r.Insert("customer_address_draft", M{"id": r.ID(6, 1), "customer_id": id, "source_key": "k", "source_id": "1", "source_customer_id": "7", "source_digest": "d"})
	for i, to := range []string{mine, r.Mail("c2")} {
		r.Insert("email_outbox", M{"id": r.ID(28, i), "kind": "x", "recipient": to, "payload": M{"to": to}, "status": "sent", "created_at": old, "updated_at": old, "next_attempt_at": old})
		r.Insert("subscriber", M{"id": r.ID(29, i), "email": to, "kind": "newsletter", "status": "confirmed", "token": r.ID(30, i), "created_at": old, "updated_at": old})
	}
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: "erase-session"})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: "erase-session"})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: "erase-session-2"})
	r.Post("/v1/shop/auth/magic-link/consume", M{"token": "erase-token-erase-token-1"})
	r.Post("/v1/shop/auth/login", M{"email": mine, "password": password})
}

func eraseRefusals(r *R) {
	r.Shop(M{})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account"})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: "unknown"})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: r.Session(r.Customer(1, M{"email_verified": false}), "erase-unproven")})
	id := r.Customer(2, nil)
	r.Insert("subscription", M{"id": r.ID(25, 0), "customer_id": id, "stripe_subscription_id": fmt.Sprint("sub_", r.N), "status": "past_due", "created_at": old, "updated_at": old})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: r.Session(id, "erase-subscribed")})
}

// Everything that points at the customer, or holds the address as text, must not stop erasure or outlive it.
func eraseReferences(r *R) {
	r.Shop(M{"sheerid": M{"programId": "p"}})
	r.catalog()
	id := r.Customer(1, nil)
	s, mine := r.Session(id, "erase-verified"), r.Mail("c1")
	r.Insert("license", M{"id": r.ID(7, 0), "customer_id": id, "app_key": "app", "license_key": fmt.Sprint("S-", r.N), "source": "storekit", "created_at": old, "updated_at": old})
	r.Insert("storekit_purchase", M{"id": r.ID(37, 0), "customer_id": id, "license_id": r.ID(7, 0), "app_key": "app", "environment": "Production", "bundle_id": "b", "product_id": "p", "original_transaction_id": "1", "created_at": old, "updated_at": old})
	r.shop(ID(1, r.N+500), r.Slug+"-b", M{})
	for i, store := range []string{r.Store, ID(1, r.N+500)} {
		r.Insert("contact_submission", M{"id": r.ID(31, i), "store_id": store, "name": "A", "email": mine, "subject": "S", "message": "M", "created_at": old, "updated_at": old})
		r.Insert("cart", M{"id": r.ID(27, i), "store_id": store, "token": fmt.Sprint("guest-", r.N, i), "email": " " + strings.ToUpper(mine), "created_at": old, "updated_at": old})
		r.Insert("email_outbox", M{"id": r.ID(28, i), "store_id": store, "kind": "contact_team", "recipient": "team@example.com", "payload": M{"replyTo": mine}, "status": "sent", "created_at": old, "updated_at": old, "next_attempt_at": old})
		r.Insert("audit_log", M{"id": r.ID(21, i), "store_id": store, "actor": mine, "entity": "return", "entity_id": "x", "action": "create", "data": M{"lines": 1}, "at": old})
	}
	r.Insert("audit_log", M{"id": r.ID(21, 5), "actor": "x", "entity": "customer", "entity_id": id, "action": "email_changed", "data": M{"email": mine, "previousEmail": "o", "k": 1}, "at": old})
	r.wait(0, 0, mine)
	r.wait(1, 0, r.Mail("other"))
	o := r.order(1, "Z-1", M{"customer_id": id})
	r.Insert("imported_order_modification", M{"id": r.ID(38, 0), "order_id": o, "source_key": "k", "source_id": "1", "source_digest": "d", "source_record": "{\"a\":1}", "scope_disposition": "selected_channel", "price_change": 0, "note": "n", "billing_address_change": "x"})
	r.Do(Req{Method: "POST", Path: "/v1/shop/sheerid/start", Body: M{}, As: s})
	r.Do(Req{Method: "DELETE", Path: "/v1/shop/account", As: s})
	r.Do(Req{Method: "GET", Path: "/v1/shop/auth/me", As: s})
}

func eraseTogether(r *R) {
	r.Shop(M{})
	id := r.Customer(1, M{"password_hash": hashes()["argon2"]})
	r.order(1, "Y-1", M{"customer_id": id})
	one := Req{Method: "DELETE", Path: "/v1/shop/account", As: r.Session(id, "erase-race")}
	r.Together(one, one, one)
}
