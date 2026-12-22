package checkout_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/checkout/checkouttest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// The races of scripts/oracle/checkout-races.vec.ts. How twelve requests interleave is free; what they leave is not, and
// it has to be what the TypeScript engine left (testdata/races.json).
func TestRaces(t *testing.T) {
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]struct {
		Answers map[string]int
		Rows    string
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	testdb.Reset(t)
	c := testdb.Owner(t)
	one := func(sql string, args ...any) (s string) {
		t.Helper()
		if err := c.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return s
	}
	const (
		orders    = `(SELECT count(*) FROM "order" WHERE store_id = $1)`
		allocated = `(SELECT string_agg(k.allocated::text, ',' ORDER BY v.sku) FROM stock k JOIN product_variant v ON v.id = k.variant_id WHERE k.store_id = $1)`
		order     = `{"shippingMethodCode":"std","items":[{"sku":"A","quantity":1}]`
	)
	type request struct {
		method, path, body string
		headers            map[string]string
	}
	key := func(k string) map[string]string { return map[string]string{"Idempotency-Key": k} }
	cartOf := func(store string) string { return store + "-cart" }
	withCart := func(store string) {
		one("WITH c AS (INSERT INTO cart (store_id, token) VALUES ($1::uuid, $2) RETURNING id) INSERT INTO cart_line (store_id, cart_id, sku, quantity) SELECT $1::uuid, id, 'A', 1 FROM c RETURNING id::text", store, cartOf(store))
	}
	fromCart := func(store string) string {
		return `{"shippingMethodCode":"std","items":[{"sku":"B","quantity":1}],"cartToken":"` + cartOf(store) + `","expectedRevision":0}`
	}
	db := testdb.Open(t, "14")
	plain, err := checkouttest.New(db)
	if err != nil {
		t.Fatal(err)
	}
	guarded, err := checkouttest.New(db, checkouttest.Script{ID: "alpha", Replay: json.RawMessage("true")})
	if err != nil {
		t.Fatal(err)
	}
	races := []struct {
		name  string
		app   *checkouttest.App
		setup func(store string)
		send  func(store string, i int) request
		rows  string
	}{
		{"same key", plain, nil, func(string, int) request { return request{body: order + "}", headers: key("k")} }, "SELECT concat_ws('|', " + orders + ", " + allocated + ")"},
		{"same cart", plain, withCart, func(s string, _ int) request { return request{body: fromCart(s)} },
			"SELECT concat_ws('|', " + orders + ", " + allocated + ", (SELECT concat(status, revision) FROM cart WHERE store_id = $1))"},
		{"last unit", plain, func(s string) { one("UPDATE stock SET on_hand = 1 WHERE store_id = $1 RETURNING 'x'", s) },
			func(_ string, i int) request { return request{body: order + "}", headers: key(fmt.Sprint("k", i))} }, "SELECT concat_ws('|', " + orders + ", " + allocated + ")"},
		{"cart edit", plain, withCart, func(s string, i int) request {
			if i == 5 {
				return request{body: fromCart(s)}
			}
			return request{method: "PATCH", path: "/v1/shop/cart/" + cartOf(s) + "/lines", body: fmt.Sprintf(`{"lines":[{"sku":"A","quantity":%d}],"expectedRevision":0}`, 2+i)}
		}, `SELECT concat_ws('|', (SELECT revision FROM cart WHERE store_id = $1), ((SELECT count(*) FROM cart WHERE store_id = $1 AND status = 'converted') = ` + orders + `),
			coalesce((SELECT bool_and(l.quantity = 1) FROM order_line l WHERE l.store_id = $1), true),
			((SELECT coalesce(sum(quantity), 0) FROM order_line WHERE store_id = $1) = (SELECT sum(allocated) FROM stock WHERE store_id = $1)))`},
		{"opposite carts", plain, nil, func(_ string, i int) request {
			a, b := "A", "B"
			if i%2 == 0 {
				a, b = b, a
			}
			return request{body: `{"shippingMethodCode":"std","items":[{"sku":"` + a + `","quantity":1},{"sku":"` + b + `","quantity":1}]}`}
		}, "SELECT concat_ws('|', " + orders + ", " + allocated + `, (SELECT count(DISTINCT code) FROM "order" WHERE store_id = $1))`},
		{"points", plain, func(s string) {
			one(`WITH c AS (INSERT INTO customer (store_id, email, email_verified) VALUES ($1::uuid, 'c@example.com', true) RETURNING id),
				s AS (INSERT INTO session (store_id, customer_id, token_hash, expires_at) SELECT $1::uuid, id, encode(sha256($1::text::bytea), 'hex'), '2090-01-01' FROM c)
				INSERT INTO loyalty_ledger (store_id, customer_id, kind, points) SELECT $1::uuid, id, 'import', 250 FROM c RETURNING id::text`, s)
		}, func(s string, _ int) request {
			return request{body: order + `,"redeemPoints":100}`, headers: map[string]string{"Authorization": "Bearer " + s}}
		}, "SELECT concat_ws('|', " + orders + ", (SELECT sum(points) FROM loyalty_ledger WHERE store_id = $1), " + allocated + ")"},
		{"gift card", plain, func(s string) {
			one("INSERT INTO gift_card (store_id, code, initial_balance, balance) VALUES ($1::uuid, $1::text, 1500, 1500) RETURNING code", s)
		}, func(s string, _ int) request { return request{body: order + `,"giftCardCode":"` + s + `"}`} },
			"SELECT concat_ws('|', " + orders + `, (SELECT count(*) FROM "order" WHERE store_id = $1 AND state = 'Paid'), (SELECT balance FROM gift_card WHERE store_id = $1), (SELECT count(*) FROM payment WHERE store_id = $1))`},
		{"same key replay policy", guarded, nil, func(string, int) request { return request{body: order + "}", headers: key("k")} }, "SELECT concat_ws('|', " + orders + ", " + allocated + ")"},
	}
	for round := range 5 {
		for n, r := range races {
			slug := fmt.Sprintf("race-%d-%d", round, n)
			store := testdb.Store(t, c, slug, `{"loyalty":{"enabled":true,"earnRatePerDollar":1,"pointsPerDollarOff":10,"minRedeemPoints":0}}`)
			product := one("INSERT INTO product (store_id, slug, name, status) VALUES ($1, 'p', 'P', 'active') RETURNING id::text", store)
			for _, sku := range []string{"A", "B"} {
				v := one("INSERT INTO product_variant (store_id, product_id, sku, name, price) VALUES ($1, $2, $3, $3, 1000) RETURNING id::text", store, product, sku)
				one("INSERT INTO stock (variant_id, store_id, on_hand) VALUES ($1, $2, 100) RETURNING 'x'", v, store)
			}
			one(`INSERT INTO shipping_method (store_id, code, name, calculator) VALUES ($1, 'std', 'Std', '{"flat":0}') RETURNING id::text`, store)
			if r.setup != nil {
				r.setup(store)
			}
			answers := map[string]int{}
			var mu sync.Mutex
			var wg sync.WaitGroup
			for i := range 12 {
				wg.Go(func() {
					q := r.send(store, i)
					if q.method == "" {
						q.method, q.path = "POST", "/v1/shop/checkout"
					} else {
						time.Sleep(time.Duration(round%3*8) * time.Millisecond) // who wins has to vary
					}
					h := map[string]string{"Content-Type": "application/json", "X-Store-Slug": slug, "X-Real-Ip": fmt.Sprint("203.0.113.", i)}
					maps.Copy(h, q.headers)
					w := r.app.Serve(checkouttest.Request{Method: q.method, Path: q.path, Body: &q.body, Headers: h})
					var b struct{ Error struct{ Code string } }
					_ = json.Unmarshal(w.Body.Bytes(), &b)
					k := fmt.Sprint(w.Code)
					if b.Error.Code != "" && r.name != "cart edit" { // the reason depends on who won
						k += " " + b.Error.Code
					}
					mu.Lock()
					defer mu.Unlock()
					answers[k]++
				})
			}
			wg.Wait()
			if rows := one(r.rows, store); !maps.Equal(answers, want[r.name].Answers) || rows != want[r.name].Rows {
				t.Errorf("%s: %v, rows %s; TypeScript %v, rows %s", r.name, answers, rows, want[r.name].Answers, want[r.name].Rows)
			}
		}
	}
}
