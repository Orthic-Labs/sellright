package cart_test

import (
	"strings"
	"testing"
)

// Knowing an address is not having its account: only the account's own session ties a cart to it.
func TestAnAddressDoesNotTakeACart(t *testing.T) {
	r := newRace(t)
	c := r.owner("INSERT INTO customer (store_id, email, email_verified) VALUES ($1, 'mine@example.com', true) RETURNING id::text", r.store)
	session := r.slug + "-session"
	r.owner("INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ($1, $2, encode(sha256($3::text::bytea), 'hex'), '2090-01-01') RETURNING id::text", r.store, c, session)
	for _, x := range []struct {
		name, email string
		signedIn    bool
		want        string
	}{{"stranger", "mine@example.com", false, "nobody"}, {"other address", "else@example.com", true, "nobody"}, {"owner", "Mine@example.com", true, c}} {
		token, body := r.slug+"-"+strings.ReplaceAll(x.name, " ", "-"), `{"email":"`+x.email+`","expectedRevision":0}`
		r.owner("INSERT INTO cart (store_id, token) VALUES ($1, $2) RETURNING id::text", r.store, token)
		h := map[string]string{"X-Store-Slug": r.slug, "Content-Type": "application/json"}
		if x.signedIn {
			h["Authorization"] = "Bearer " + session
		}
		if w := r.serve("PATCH", "/v1/shop/cart/"+token, &body, h); w.Code != 200 {
			t.Fatalf("%s: %d %s", x.name, w.Code, w.Body)
		}
		if got := r.owner("SELECT coalesce(customer_id::text, 'nobody') FROM cart WHERE token = $1", token); got != x.want {
			t.Errorf("%s: the cart belongs to %s, want %s", x.name, got, x.want)
		}
	}
}

// A product that is not published cannot be bought by whoever knows its SKU.
func TestAnUnpublishedProductIsNotForSale(t *testing.T) {
	r := newRace(t)
	for sku, status := range map[string]string{"OPEN-1": "active", "DRAFT-1": "draft"} {
		product := r.owner("INSERT INTO product (store_id, slug, name, status) VALUES ($1, $2, 'P', $3::text::product_status) RETURNING id::text", r.store, strings.ToLower(sku), status)
		v := r.owner("INSERT INTO product_variant (store_id, product_id, sku, name, price) VALUES ($1, $2, $3, 'n', 100) RETURNING id::text", r.store, product, sku)
		r.owner("INSERT INTO stock (variant_id, store_id, on_hand) VALUES ($1, $2, 10) RETURNING 'x'", v, r.store)
		token, body := r.slug+"-"+sku, `{"lines":[{"sku":"`+sku+`","quantity":1}]}`
		r.owner("INSERT INTO cart (store_id, token) VALUES ($1, $2) RETURNING id::text", r.store, token)
		w := r.serve("PATCH", "/v1/shop/cart/"+token+"/lines", &body, map[string]string{"X-Store-Slug": r.slug, "Content-Type": "application/json"})
		if got := strings.Contains(w.Body.String(), `"available":true`); got != (status == "active") {
			t.Errorf("%s: available %v (%d %s)", status, got, w.Code, w.Body)
		}
	}
}
