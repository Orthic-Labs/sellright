package refunds_test

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
	"github.com/Orthic-Labs/sellright/engine/internal/testdb"
)

// iosExchanges is the file the iOS app's tests encode and decode, so the two sides cannot drift apart.
type iosExchanges struct {
	RefundID  string `json:"refundId"`
	Exchanges []struct {
		Name    string          `json:"name"`
		Request json.RawMessage `json:"request"`
		Answer  map[string]any  `json:"answer"`
	} `json:"exchanges"`
}

func iosFixture(t *testing.T) iosExchanges {
	t.Helper()
	b, err := os.ReadFile("../../../ios/Tests/Fixtures/refund-exchanges.json")
	if err != nil {
		t.Fatal(err)
	}
	var out iosExchanges
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Exchanges) != 3 {
		t.Fatalf("%d exchanges, want full, lines and amount", len(out.Exchanges))
	}
	return out
}

const iosToken = "2123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func sqlText(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// seedPaid makes one order of 2 x 25.00 and 1 x 10.00 plus 5.00 shipping, paid by card through NMI.
func seedPaid(r *paytest.R) {
	id := func(kind int) string { return sqlText(paytest.ID(kind, r.N)) }
	store := sqlText(r.Store)
	for _, sql := range []string{
		`INSERT INTO store (id, slug, name, currency, config) VALUES (` + store + `, ` + sqlText(r.Slug) + `, 'Test Shop', 'USD', '{"payments":{"nmi":true},"paymentAccounts":{"nmi":"acct"}}')`,
		`INSERT INTO admin_user (id, email) VALUES (` + id(2) + `, 'owner@example.com')`,
		`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES (` + id(2) + `, ` + store + `, 'owner')`,
		`INSERT INTO session (admin_user_id, token_hash, expires_at) VALUES (` + id(2) + `, encode(sha256(convert_to('` + iosToken + `','UTF8')),'hex'), now() + interval '1 day')`,
		`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token, metadata, placed_at)
			VALUES (` + id(6) + `, ` + store + `, ` + sqlText(r.Code) + `, 'Paid', 'USD', 6000, 500, 6500, 'receipt', '{"contact":{"email":"buyer@example.com"}}', now())`,
	} {
		r.SQL(sql)
	}
	for i, l := range []struct{ quantity, price int }{{2, 2500}, {1, 1000}} {
		r.SQL(fmt.Sprintf(`INSERT INTO product (id, store_id, slug, name, status) VALUES (%s, %s, 'p%d', 'Product %d', 'active')`, id(10+i), store, i, i))
		r.SQL(fmt.Sprintf(`INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES (%s, %s, %s, 'SKU-%d', 'Blue', %d)`, id(20+i), store, id(10+i), i, l.price))
		r.SQL(fmt.Sprintf(`INSERT INTO stock (variant_id, store_id, on_hand, allocated) VALUES (%s, %s, 10, %d)`, id(20+i), store, l.quantity))
		r.SQL(fmt.Sprintf(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total)
			VALUES (%s, %s, %s, %s, 'SKU-%d', 'Blue', %d, %d, %d, %d)`, id(30+i), store, id(6), id(20+i), i, l.quantity, l.price, l.quantity*l.price, l.quantity*l.price))
	}
	r.SQL(`INSERT INTO payment (id, store_id, order_id, amount, method, provider_ref, state, metadata, gateway_account, gateway_mode, currency)
		VALUES (` + id(7) + `, ` + store + `, ` + id(6) + `, 6500, 'nmi', 'nmi_seed', 'Settled',
		'{"gateway":{"accountId":"acct","storeId":"` + r.Store + `","method":"nmi","mode":"test","nmiEnvironment":"sandbox"}}', 'acct', 'test', 'USD')`)
}

func iosArm(t *testing.T) *paytest.Arm {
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
	a := &paytest.Arm{Name: "ios", Owner: connect(t)(owner), Fake: paytest.NewFake(), LogDir: t.TempDir()}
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

// The exact bodies the iOS app sends are accepted, answered in the form it reads, and move money once however often the
// app has to repeat them.
func TestIOSRefundBodies(t *testing.T) {
	fixture, arm := iosFixture(t), iosArm(t)
	play := func(t *testing.T, run func(t *testing.T, r *paytest.R)) {
		t.Helper()
		if _, err := arm.Play(1, paytest.Scenario{Name: t.Name(), Run: func(r *paytest.R) {
			seedPaid(r)
			run(t, r)
		}}); err != nil {
			t.Error(err)
		}
	}
	staff := paytest.Header{"Authorization": "Bearer " + iosToken}
	send := func(t *testing.T, r *paytest.R, body string, status int) paytest.Response {
		t.Helper()
		res := r.Do("refund", "POST", "/v1/admin/orders/"+r.Code+"/refund", body, staff)
		if res.Status != status {
			t.Fatalf("answered %d %s, want %d", res.Status, res.Body, status)
		}
		return res
	}
	refusal := func(res paytest.Response) (message, param any) {
		e, _ := res.JSON["error"].(map[string]any)
		return e["message"], e["param"]
	}

	for _, x := range fixture.Exchanges {
		body := string(x.Request)
		t.Run(x.Name, func(t *testing.T) {
			play(t, func(t *testing.T, r *paytest.R) {
				first := send(t, r, body, 200)
				if id, _ := first.JSON["refundId"].(string); len(id) != 36 {
					t.Errorf("refundId %q", id)
				}
				got := map[string]any{}
				for k, v := range first.JSON {
					got[k] = v
				}
				got["refundId"] = fixture.RefundID
				if stock, ok := got["stockEffects"].(map[string]any); ok {
					delete(stock, "requestDigest") // the engine's own bookkeeping
				}
				if !reflect.DeepEqual(got, x.Answer) {
					b, _ := json.Marshal(got)
					t.Errorf("answered %s, the app's fixture says otherwise", b)
				}
				if again := send(t, r, body, 200); again.JSON["refundId"] != first.JSON["refundId"] || again.JSON["refundState"] != "Settled" {
					t.Errorf("the repeat answered %s, first %s", again.Body, first.Body)
				}
				r.Want(0, 1)
				r.Count("refunds", 1, "refund")
			})
		})
		t.Run(x.Name+" with the answer lost", func(t *testing.T) {
			play(t, func(t *testing.T, r *paytest.R) {
				r.HangUp("refund", "nmi refund", "/v1/admin/orders/"+r.Code+"/refund", body, staff, `SELECT (count(*) = 1)::text FROM refund WHERE state = 'Settled'`)
				if res := send(t, r, body, 200); res.JSON["refundState"] != "Settled" || res.JSON["refunded"] != x.Answer["refunded"] {
					t.Errorf("answered %s", res.Body)
				}
				r.Want(0, 1)
				r.Count("refunds", 1, "refund")
			})
		})
		t.Run(x.Name+" with the provider's answer lost", func(t *testing.T) {
			play(t, func(t *testing.T, r *paytest.R) {
				r.Fake().Fail("nmi refund", paytest.DropAfter, 1)
				for range 2 {
					res := r.Do("refund", "POST", "/v1/admin/orders/"+r.Code+"/refund", body, staff)
					if res.Status != 200 || res.JSON["refundState"] != "Pending" {
						t.Errorf("an unproven refund answered %d %s", res.Status, res.Body)
					}
				}
				r.Want(0, 1)
				r.Count("refunds", 1, "refund")
			})
		})
	}

	t.Run("a key names one refund for good", func(t *testing.T) {
		play(t, func(t *testing.T, r *paytest.R) {
			amount := string(fixture.Exchanges[2].Request)
			send(t, r, amount, 200)
			changed := strings.Replace(amount, "1250", "1300", 1)
			if message, _ := refusal(send(t, r, changed, 409)); message != "Idempotency key belongs to another refund" {
				t.Errorf("refused with %v", message)
			}
			r.Want(0, 1)
		})
	})
	t.Run("a refund without a key is refused", func(t *testing.T) {
		play(t, func(t *testing.T, r *paytest.R) {
			if _, param := refusal(send(t, r, `{"amount":1250,"restock":false}`, 400)); param != "idempotencyKey" {
				t.Errorf("param %v", param)
			}
			r.Want(0, 0)
		})
	})
}
