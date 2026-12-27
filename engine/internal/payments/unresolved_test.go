package payments_test

import (
	"net"
	"os"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

func unpaidArm(t *testing.T) *paytest.Arm {
	t.Helper()
	app, owner := testdb.Env(t)
	port := func() int {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		return l.Addr().(*net.TCPAddr).Port
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a := &paytest.Arm{Name: "unresolved", Owner: connect(t)(owner), Fake: paytest.NewFake(), LogDir: t.TempDir()}
	t.Cleanup(a.Fake.Close)
	e := &paytest.Engine{Kind: "go", Port: port(), Jobs: port(), Command: []string{self}}
	e.Env = append(paytest.Env(app, a.Fake.URL(), e.Port, e.Jobs), "PAY_SERVE=1")
	if err := e.Start(a.LogDir + "/engine.log"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Kill)
	a.Engines = []*paytest.Engine{e}
	return a
}

// While nobody knows whether a card charge went through, no second payment of the order starts, at whatever provider. Once the
// charge has an answer the order can be paid again, or is paid.
func TestNoSecondPaymentWhileAChargeIsUnresolved(t *testing.T) {
	quote := func(s string) string { return "'" + s + "'" }
	_, err := unpaidArm(t).Play(1, paytest.Scenario{Name: t.Name(), Run: func(r *paytest.R) {
		id := func(kind int) string { return quote(paytest.ID(kind, r.N)) }
		store := quote(r.Store)
		r.SQL(`INSERT INTO store (id, slug, name, currency, config) VALUES (` + store + `, ` + quote(r.Slug) + `, 'Test Shop', 'USD', '{"payments":{"nmi":true,"stripe":true},"paymentAccounts":{"nmi":"acct"}}')`)
		r.SQL(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token, metadata, placed_at)
			VALUES (` + id(6) + `, ` + store + `, ` + quote(r.Code) + `, 'PendingPayment', 'USD', 6000, 500, 6500, 'receipt-token-of-the-order', '{"contact":{"email":"buyer@example.com"}}', now())`)
		start := func() paytest.Response {
			return r.Do("payment-intent", "POST", "/v1/shop/orders/"+r.Code+"/payment-intent", "", paytest.Header{"X-Receipt-Token": "receipt-token-of-the-order"})
		}

		r.Fake().Fail("nmi sale", paytest.DropAfter, 1)
		if res := r.Charge("first"); res.JSON["status"] != "unknown" {
			t.Fatalf("a charge whose answer was lost: %d %s", res.Status, res.Body)
		}
		res := start()
		if res.Status != 409 || !strings.Contains(res.Body, "PAYMENT_IN_PROGRESS") {
			t.Errorf("a second payment beside it: %d %s", res.Status, res.Body)
		}
		if n := r.Value(`SELECT count(*)::text FROM payment_attempt WHERE operation = 'intent' AND order_id = ` + id(6)); n != "0" {
			t.Errorf("%s intents were recorded", n)
		}
		// The page repeats its request when the answer got lost: the same answer, no second charge.
		if res := r.Charge("first"); res.JSON["status"] != "unknown" {
			t.Errorf("the repeated request: %d %s", res.Status, res.Body)
		}
		r.SQL(`UPDATE payment_attempt SET status = 'failed' WHERE operation = 'charge' AND order_id = ` + id(6))
		if res := start(); res.Status != 200 {
			t.Errorf("after the charge turned out declined: %d %s", res.Status, res.Body)
		}
		r.Want(1, 0)
	}})
	if err != nil {
		t.Error(err)
	}
}
