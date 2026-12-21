package cart_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/credit"
	"github.com/Orthic-Labs/sellright/engine/internal/loyalty"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/promotions"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// race is one store with its rows. The expected outcomes are what the TypeScript engine reached in the same races
// (testdata/races.json).
type race struct {
	*app
	t     *testing.T
	store string
	slug  string
	owner func(sql string, args ...any) string
}

func newRace(t *testing.T) *race {
	r := &race{app: newApp(t, "14"), t: t, slug: fmt.Sprintf("race-%d", time.Now().UnixNano())}
	c := testdb.Owner(t)
	r.owner = func(sql string, args ...any) (s string) {
		t.Helper()
		if err := c.QueryRow(context.Background(), sql, args...).Scan(&s); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
		return s
	}
	r.store = testdb.Store(t, c, r.slug, "{}")
	return r
}

func (r *race) orders(n int, promotionID *string) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = r.owner(`INSERT INTO "order" (store_id, code, grand_total, promotion_id) VALUES ($1, $2, 1000, $3::text::uuid) RETURNING id::text`, r.store, fmt.Sprint("O", i), promotionID)
	}
	return out
}

func (r *race) credit() (promotionID, accountID string) {
	promotionID = r.owner("INSERT INTO promotion (store_id, code, type, value) VALUES ($1, 'ACC', 'account_credit', 0) RETURNING id::text", r.store)
	accountID = r.owner(`INSERT INTO account_credit (store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance)
		VALUES ($1, $2, 'USD', 'a@example.com', 'k', 500, 500) RETURNING id::text`, r.store, promotionID)
	return promotionID, accountID
}

func all(n int, f func(i int) bool) int32 {
	var won atomic.Int32
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			if f(i) {
				won.Add(1)
			}
		})
	}
	wg.Wait()
	return won.Load()
}

func (r *race) tx(fn func(context.Context, *tenancy.Tx) error) error {
	return r.db.WithStore(r.t.Context(), r.store, fn)
}

func (r *race) expect(name string, won int32, rows string) {
	r.t.Helper()
	raw, err := os.ReadFile("testdata/races.json")
	if err != nil {
		r.t.Fatal(err)
	}
	var want map[string]struct {
		Won  int32
		Rows string
	}
	if err := json.Unmarshal(raw, &want); err != nil {
		r.t.Fatal(err)
	}
	if w, ok := want[name]; !ok || w.Won != won || w.Rows != rows {
		r.t.Fatalf("%s: %d won, rows %s; TypeScript %+v", name, won, rows, w)
	}
}

func TestCheckoutsNeverOverspendOneCredit(t *testing.T) {
	for name, amount := range map[string]int64{"creditOne": 300, "creditMany": 100} {
		r := newRace(t)
		s := credit.New(r.locker, quiet)
		promotionID, accountID := r.credit()
		orders := r.orders(12, &promotionID)
		won := all(12, func(i int) bool {
			return r.tx(func(ctx context.Context, tx *tenancy.Tx) error {
				_, err := s.Reserve(ctx, tx, orders[i], accountID, amount, time.Time{})
				return err
			}) == nil
		})
		if ok := r.owner("SELECT (sum(amount) <= 500)::text FROM account_credit_transaction WHERE store_id = $1 AND status = 'PENDING'", r.store); ok != "true" {
			t.Errorf("%s: more is held than the balance", name)
		}
		r.expect(name, won, r.owner("SELECT concat_ws('|', sum(amount), count(*)) FROM account_credit_transaction WHERE store_id = $1 AND status = 'PENDING'", r.store))
	}
}

func TestOneSettlementRedeemsOnce(t *testing.T) {
	r := newRace(t)
	s := credit.New(r.locker, quiet)
	promotionID, accountID := r.credit()
	order := r.orders(1, &promotionID)[0]
	line := r.owner("INSERT INTO order_line (store_id, order_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name) VALUES ($1, $2, 1, 1000, 1000, 1000, 's', 'n') RETURNING id::text", r.store, order)
	r.owner("INSERT INTO payment (store_id, order_id, amount, method, state) VALUES ($1, $2, 1000, 'stripe', 'Settled') RETURNING id::text", r.store, order)
	if err := r.tx(func(ctx context.Context, tx *tenancy.Tx) error {
		_, err := s.Reserve(ctx, tx, order, accountID, 300, time.Time{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	won := all(12, func(int) bool {
		return r.tx(func(ctx context.Context, tx *tenancy.Tx) error {
			_, err := s.Redeem(ctx, tx, order, 300, credit.Allocation{{OrderLineID: line, Cents: []int64{300}}})
			return err
		}) == nil
	})
	r.expect("redeem", won, r.owner("SELECT concat_ws('|', balance, (SELECT count(*) FROM account_credit_transaction WHERE store_id = $1 AND kind = 'REDEEM')) FROM account_credit WHERE store_id = $1", r.store))
}

func TestCouponIsNeverUsedPastItsLimit(t *testing.T) {
	r := newRace(t)
	orders := r.orders(13, nil)
	p := r.owner("INSERT INTO promotion (store_id, code, type, value, usage_limit, used_count, stack_order) VALUES ($1, 'LAST', 'percentage', 10, 4, 3, 1) RETURNING id::text", r.store)
	r.owner(`UPDATE "order" SET state = 'Cancelled' WHERE id = $1 RETURNING code`, orders[12])
	r.owner("INSERT INTO promotion_usage (store_id, promotion_id, order_id) VALUES ($1, $2, $3) RETURNING id::text", r.store, p, orders[12])
	won := all(12, func(i int) bool {
		applied := false
		err := r.tx(func(ctx context.Context, tx *tenancy.Tx) error {
			res, err := promotions.Resolve(ctx, tx, promotions.Input{OrderID: orders[i], Mode: promotions.ModePayment, Stack: money.StackInput{CouponCodes: []string{"last"}, Phase: "AddingItems", Currency: "USD",
				Lines: []money.StackLine{{Key: "l", Quantity: 1, PlacedQuantity: 1, UnitListPrice: 1000}}}})
			if err != nil || !res.Coupons[0].Applied {
				return err
			}
			applied = true
			if _, err := tx.Exec(ctx, "INSERT INTO promotion_usage (store_id, promotion_id, order_id) VALUES ($1, $2, $3)", r.store, p, orders[i]); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, "UPDATE promotion SET used_count = used_count + 1 WHERE id = $1", p)
			return err
		})
		if err != nil {
			t.Error(err)
		}
		return applied && err == nil
	})
	r.expect("coupon", won, r.owner("SELECT concat_ws('|', used_count, (SELECT count(*) FROM promotion_usage WHERE promotion_id = $1)) FROM promotion WHERE id = $1", p))
}

func TestPointsAreNeverSpentTwice(t *testing.T) {
	r := newRace(t)
	s := loyalty.New(r.locker, nil)
	orders := r.orders(12, nil)
	c := r.owner("INSERT INTO customer (store_id, email, email_verified) VALUES ($1, 'c@example.com', true) RETURNING id::text", r.store)
	for _, o := range orders { // only the rows of the customer's own orders count
		r.owner(`UPDATE "order" SET customer_id = $1 WHERE id = $2 RETURNING code`, c, o)
	}
	r.owner("INSERT INTO loyalty_ledger (store_id, customer_id, kind, points) VALUES ($1, $2, 'import', 250) RETURNING id::text", r.store, c)
	won := all(12, func(i int) bool {
		spent := false
		if err := r.tx(func(ctx context.Context, tx *tenancy.Tx) error {
			free, err := s.LockedAvailable(ctx, tx, c, time.Now())
			if err != nil || free < 100 {
				return err
			}
			spent = true
			return s.ReserveRedemption(ctx, tx, c, orders[i], 100, 1000)
		}); err != nil {
			t.Error(err)
		}
		return spent
	})
	if left := r.owner("SELECT (sum(points) >= 0)::text FROM loyalty_ledger WHERE store_id = $1", r.store); left != "true" {
		t.Error("the balance is negative")
	}
	r.expect("points", won, r.owner("SELECT concat_ws('|', sum(points), count(*)) FROM loyalty_ledger WHERE store_id = $1", r.store))
}

func TestConcurrentCartRequests(t *testing.T) {
	r := newRace(t)
	product := r.owner("INSERT INTO product (store_id, slug, name, status) VALUES ($1, 'p', 'P', 'active') RETURNING id::text", r.store)
	v := r.owner("INSERT INTO product_variant (store_id, product_id, sku, name, price) VALUES ($1, $2, 'A', 'n', 100) RETURNING id::text", r.store, product)
	r.owner("INSERT INTO stock (variant_id, store_id, on_hand, allocated) VALUES ($1, $2, 100, 10) RETURNING 'x'", v, r.store)
	c := r.owner("INSERT INTO customer (store_id, email) VALUES ($1, 'd@example.com') RETURNING id::text", r.store)
	session := r.slug + "-session"
	r.owner("INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ($1, $2, encode(sha256($3::text::bytea), 'hex'), '2090-01-01') RETURNING id::text", r.store, c, session)
	token := func(n string) string { return r.slug + "-" + n }
	for _, n := range []string{"one", "two", "three"} {
		var customer *string
		if n != "three" {
			customer = &c
		}
		r.owner("INSERT INTO cart (store_id, token, customer_id) VALUES ($1, $2, $3::text::uuid) RETURNING id::text", r.store, token(n), customer)
	}
	names := []string{"two", "one"}
	send := func(method, path string, body *string, signedIn bool) bool {
		h := map[string]string{"X-Store-Slug": r.slug}
		if body != nil {
			h["Content-Type"] = "application/json"
		}
		if signedIn {
			h["Authorization"] = "Bearer " + session
		}
		return r.serve(method, "/v1/shop/cart/"+path, body, h).Code == 200
	}
	add := `{"lines":[{"sku":"A","quantity":1}]}`
	won := all(16, func(i int) bool { return send("PATCH", token(names[i%2])+"/lines", &add, false) })
	r.expect("append", won, r.owner(`SELECT concat_ws('|', string_agg(quantity::text, ','), (SELECT string_agg(revision::text, ',' ORDER BY token) FROM cart WHERE store_id = $1)) FROM cart_line WHERE store_id = $1`, r.store))
	won = all(2, func(i int) bool { return send("POST", token(names[i])+"/merge?expectedRevision=8", nil, true) })
	r.expect("merge", won, r.owner("SELECT concat_ws('|', count(*), sum(quantity), (SELECT count(*) FROM cart WHERE store_id = $1 AND status = 'merged')) FROM cart_line WHERE store_id = $1", r.store))
	order := r.orders(1, nil)[0]
	r.owner("INSERT INTO order_line (store_id, order_id, variant_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name) VALUES ($1, $2, $3, 4, 1, 1, 1, 'A', 'n') RETURNING id::text", r.store, order, v)
	r.owner("UPDATE cart SET status = 'converted', converted_order_id = $1 WHERE token = $2 RETURNING id::text", order, token("three"))
	won = all(8, func(int) bool { return send("POST", token("three")+"/reopen", nil, false) })
	r.expect("reopen", won, r.owner(`SELECT concat_ws('|', allocated, (SELECT concat(status, revision) FROM cart WHERE token = $2), (SELECT count(*) FROM audit_log WHERE store_id = $3)) FROM stock WHERE variant_id = $1`, v, token("three"), r.store))
}
