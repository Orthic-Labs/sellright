package payments_test

import (
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/payments/paytest"
)

// #726: the shopper pays with Stripe and closes the page before it can confirm, and no webhook comes. The recovery pass asks
// Stripe and confirms the order, once. It never cancels: an intent that is still open may yet be paid.
func TestAPaidIntentIsSettledWithoutPageOrWebhook(t *testing.T) {
	quote := func(s string) string { return "'" + s + "'" }
	begin := func(r *paytest.R) string {
		store := quote(r.Store)
		r.SQL(`INSERT INTO store (id, slug, name, currency, config) VALUES (` + store + `, ` + quote(r.Slug) + `, 'Test Shop', 'USD', '{"payments":{"stripe":true}}')`)
		r.SQL(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token, metadata, placed_at)
			VALUES (` + quote(paytest.ID(6, r.N)) + `, ` + store + `, ` + quote(r.Code) + `, 'PendingPayment', 'USD', 6000, 500, 6500, 'receipt-token-of-the-order', '{"contact":{"email":"buyer@example.com"}}', now())`)
		res := r.Do("payment-intent", "POST", "/v1/shop/orders/"+r.Code+"/payment-intent", "", paytest.Header{"X-Receipt-Token": "receipt-token-of-the-order"})
		if res.Status != 200 {
			t.Fatalf("payment-intent: %d %s", res.Status, res.Body)
		}
		return r.Value(`SELECT provider_ref FROM payment_attempt WHERE operation = 'intent' AND store_id = ` + store)
	}
	status := func(r *paytest.R, want string) {
		t.Helper()
		if got := r.Value(`SELECT status::text FROM payment_attempt WHERE operation = 'intent' AND store_id = ` + quote(r.Store)); got != want {
			t.Errorf("the attempt is %s, want %s", got, want)
		}
	}
	arm := unpaidArm(t)
	for i, c := range []struct {
		name string
		run  func(r *paytest.R)
	}{
		{"paid", func(r *paytest.R) {
			id := begin(r)
			event := r.IntentEvent(id)
			r.Confirm(id)
			r.Job("settle", 5*time.Minute)
			r.State("PendingPayment") // still in the hands of the page
			r.Job("settle-dry", time.Hour)
			r.State("PendingPayment")
			r.Job("settle", 20*time.Minute)
			r.State("Paid")
			status(r, "settled")
			r.Job("settle", time.Hour)
			r.Hook("evt_late", "payment_intent.succeeded", event)
			r.Hook("evt_later", "payment_intent.succeeded", r.IntentEvent(id))
			for what, from := range map[string]string{"payments": "payment", "confirmations": "email_outbox"} {
				if n := r.Value("SELECT count(*)::text FROM " + from + " WHERE store_id = " + quote(r.Store)); n != "1" {
					t.Errorf("%s %s, want 1", n, what)
				}
			}
			r.Want(1, 0)
		}},
		{"still open", func(r *paytest.R) {
			id := begin(r)
			for _, after := range []time.Duration{20 * time.Minute, 21 * time.Minute, 26 * time.Minute, 40 * time.Minute, 5 * time.Hour, 50 * time.Hour} {
				r.Job("settle", after)
			}
			r.Asked("stripe GET /v1/payment_intents/"+id, 3) // at 20, 26 and 40 minutes, then no more
			r.Asked("cancel", 0)
			r.State("PendingPayment")
			status(r, "open")
			// The shopper pays after all, and the sweep that may cancel still has all its tries.
			r.Confirm(id)
			r.Job("stale", 60*time.Hour)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{"on its way, then paid", func(r *paytest.R) {
			id := begin(r)
			r.Fake().With(id, func(p *paytest.Intent) { p.Status = "processing" })
			r.Job("settle", 20*time.Minute)
			status(r, "processing")
			r.State("PendingPayment")
			r.Confirm(id)
			r.Job("settle", 30*time.Minute)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{"Stripe does not answer", func(r *paytest.R) {
			id := begin(r)
			r.Confirm(id)
			r.Fake().Fail("stripe GET", paytest.Status500, 2) // the lookup and its one retry
			r.Job("settle", 20*time.Minute)
			r.State("PendingPayment")
			r.Job("settle", 30*time.Minute)
			r.State("Paid")
		}},
	} {
		if _, err := arm.Play(i+1, paytest.Scenario{Name: t.Name() + "/" + c.name, Run: c.run}); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}
