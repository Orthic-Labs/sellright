package paytest

import (
	"fmt"
	"strings"
	"time"
)

// Scenario is one story, told to every arm. Case names the requirement it covers.
type Scenario struct {
	Name string // area/name
	Case string
	Run  func(r *R)
	// GoOnly is a deliberate difference from the TypeScript engine: only the Go engine is run, against its own assertions.
	GoOnly bool
}

type seed struct {
	config   string // merged into the store's config
	state    string
	metadata string // the order's
	shipping int    // -1: none
	paid     string // nmi, stripe, manual or gift_card: a settled payment of the whole order
	noMode   bool   // the payment has no recorded mode or account
	quantity int    // of line 1; default 2
	customer bool
	lineMeta string
	columns  string // more order columns: "name = value, ..."
}

func q(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Seed makes the store, its staff, two products and one order. All ids are fixed.
func (r *R) Seed(s seed) {
	if s.state == "" {
		s.state = "PendingPayment"
		if s.paid != "" {
			s.state = "Paid"
		}
	}
	if s.metadata == "" {
		s.metadata = `{"contact":{"email":"buyer@example.com"}}`
	}
	if s.quantity == 0 {
		s.quantity = 2
	}
	if s.lineMeta == "" {
		s.lineMeta = "null"
	}
	shipping := 500 + s.shipping
	if s.shipping == -1 {
		shipping = 0
	}
	first := 2500 * s.quantity
	total := first + 1000 + shipping
	n := r.N
	config := `{"stripe":{"mode":"test"},"payments":{"stripe":true,"nmi":true},"paymentAccounts":{"nmi":"acct"},"notifications":{"operatorEmail":"ops@example.com"},"storefrontUrl":"https://shop.example.com"}`
	if s.config == "" {
		s.config = "{}"
	}
	admin := func(kind int, role, permissions, token, email string) {
		id := ID(kind, n)
		r.SQL("INSERT INTO admin_user (id, email) VALUES (" + q(id) + "," + q(email) + ") ON CONFLICT DO NOTHING")
		r.SQL("INSERT INTO admin_user_store (admin_user_id, store_id, role, permissions) VALUES (" + q(id) + "," + q(r.Store) + "," + q(role) + "," + permissions + ")")
		r.SQL("INSERT INTO session (admin_user_id, token_hash, expires_at) VALUES (" + q(id) + ", encode(sha256(convert_to(" + q(token) + ",'UTF8')),'hex'), now() + interval '1 day')")
	}
	r.SQL("INSERT INTO store (id, slug, name, currency, config) VALUES (" + q(r.Store) + "," + q(r.Slug) + ",'Test Shop','USD'," + q(config) + "::jsonb || " + q(s.config) + "::jsonb)")
	admin(2, "owner", "NULL", adminToken, fmt.Sprintf("boss%d@example.com", n))
	admin(3, "staff", "NULL", staffToken, fmt.Sprintf("staff%d@example.com", n))
	r.SQL("INSERT INTO webhook_endpoint (id, store_id, url, topics, secret) VALUES (" + q(ID(4, n)) + "," + q(r.Store) + ",'https://hooks.example.com','{*}','s')")
	customer := "NULL"
	if s.customer {
		customer = q(ID(5, n))
		r.SQL("INSERT INTO customer (id, store_id, email, email_verified) VALUES (" + customer + "," + q(r.Store) + ",'buyer@example.com', true)")
	}
	r.SQL(fmt.Sprintf(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token, metadata, customer_id, shipping_address, billing_address)
		VALUES (%s, %s, %s, 'PendingPayment', 'USD', %d, %d, %d, %s, %s::jsonb, %s, '{"fullName":"Ann Buyer","line1":"1 Road","city":"Town","province":"CA","postalCode":"90001","country":"US"}', NULL)`,
		q(ID(6, n)), q(r.Store), q(r.Code), first+1000, shipping, total, q(receipt), q(s.metadata), customer))
	for i, l := range []struct{ qty, price int }{{s.quantity, 2500}, {1, 1000}} {
		p, v := q(ID(10+i, n)), q(ID(20+i, n))
		r.SQL(fmt.Sprintf("INSERT INTO product (id, store_id, slug, name, status) VALUES (%s, %s, 'p%d', 'Product %d', 'active')", p, q(r.Store), i, i))
		r.SQL(fmt.Sprintf("INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES (%s, %s, %s, 'SKU-%d', 'Blue', %d)", v, q(r.Store), p, i, l.price))
		r.SQL(fmt.Sprintf("INSERT INTO stock (variant_id, store_id, on_hand, allocated) VALUES (%s, %s, 10, %d)", v, q(r.Store), l.qty))
		meta := "NULL"
		if i == 0 {
			meta = q(s.lineMeta) + "::jsonb"
		}
		r.SQL(fmt.Sprintf(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total, metadata)
			VALUES (%s, %s, %s, %s, 'SKU-%d', 'Blue', %d, %d, %d, %d, %s)`, q(ID(30+i, n)), q(r.Store), q(ID(6, n)), v, i, l.qty, l.price, l.qty*l.price, l.qty*l.price, meta))
	}
	if s.paid != "" {
		ref, account, mode, metadata := "'pi_seed'", "NULL", "'test'", `{"gateway":{"mode":"test"}}`
		switch s.paid {
		case "nmi":
			ref, account = "'nmi_seed'", "'acct'"
			metadata = `{"gateway":{"accountId":"acct","storeId":"` + r.Store + `","method":"nmi","mode":"test","nmiEnvironment":"sandbox"}}`
		case "manual", "gift_card":
			ref, mode, metadata = "NULL", "NULL", "{}"
		}
		if s.noMode {
			account, mode, metadata = "NULL", "NULL", "{}"
		}
		r.SQL(fmt.Sprintf(`INSERT INTO payment (id, store_id, order_id, amount, method, provider_ref, state, metadata, gateway_account, gateway_mode, currency)
			VALUES (%s, %s, %s, %d, %s, %s, 'Settled', %s::jsonb, %s, %s, 'USD')`, q(ID(7, n)), q(r.Store), q(ID(6, n)), total, q(s.paid), ref, q(metadata), account, mode))
		if s.paid == "stripe" {
			r.Fake().Add(Intent{ID: "pi_seed", Amount: int64(total), Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
		}
	}
	if s.columns != "" || s.state != "PendingPayment" {
		set := "state = " + q(s.state)
		if s.state != "PendingPayment" {
			set += ", placed_at = now()"
		}
		if s.columns != "" {
			set += ", " + s.columns
		}
		r.Order(set)
	}
}

// Order changes the order behind the engines' backs.
func (r *R) Order(set string) {
	r.SQL(`UPDATE "order" SET ` + set + " WHERE id = " + q(ID(6, r.N)))
}

func (r *R) line(i int) string { return ID(30+i, r.N) }

func (r *R) lines(quantity int, more string) string {
	return fmt.Sprintf(`,"lines":[{"orderLineId":"%s","quantity":%d%s}]`, r.line(0), quantity, more)
}

const later = 2 * time.Hour

func hooks(alpha string) string {
	return `{"contact":{"email":"buyer@example.com"},"hooks":{"alpha":{` + alpha + `}}}`
}

// credited gives the order a posted store-credit redemption of cents per unit: 2 units of line one, 1 of line two.
func (r *R) credited(a, b, c int) {
	n := r.N
	total := a + b + c
	r.SQL("INSERT INTO promotion (id, store_id, code, type, value, discount_scope) VALUES (" + q(ID(40, n)) + "," + q(r.Store) + ",'CREDIT','account_credit',0,'order')")
	r.SQL(fmt.Sprintf(`INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES (%s, %s, %s, 'USD', 'buyer@example.com', 'k', 9000, %d)`,
		q(ID(41, n)), q(r.Store), q(ID(40, n)), 9000-total))
	r.SQL(fmt.Sprintf(`INSERT INTO account_credit_transaction (id, store_id, account_credit_id, kind, status, amount, delta, balance_after, idempotency_key, order_id, order_code, allocation, operational_allocation)
		VALUES (%s, %s, %s, 'REDEEM', 'POSTED', %d, %d, %d, 'redeem:x', %s, %s, '{}', '{"%s":[%d,%d],"%s":[%d]}')`, q(ID(42, n)), q(r.Store), q(ID(41, n)), total, -total, 9000-total, q(ID(6, n)), q(r.Code),
		r.line(0), a, b, r.line(1), c))
}

// Scenarios is every story, in a fixed order: a scenario's number names its rows.
func Scenarios() []Scenario {
	return slicesOf(paymentStories(), gatewayStories(), webhookStories(), refundStories(), disputeStories(), adminStories(), differences(), editStories(), agentStories(), moreDifferences())
}

func slicesOf(lists ...[]Scenario) (out []Scenario) {
	for _, l := range lists {
		out = append(out, l...)
	}
	return out
}

func paymentStories() []Scenario {
	return []Scenario{
		{Name: "payments/stripe happy path", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Intent() // a double click gets the same intent
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.Hook("evt_2", "payment_intent.succeeded", r.IntentEvent(id))
			r.Pay(id, nil)
			r.Refresh()
			r.Want(1, 0)
		}},
		{Name: "payments/webhook before browser", Case: "webhook against browser confirmation", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.State("Paid")
			r.Pay(id, nil)
			r.Pay(id, Header{"Idempotency-Key": "k1"})
			r.Want(1, 0)
		}},
		{Name: "payments/browser and webhook together", Case: "webhook against browser confirmation", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			event := r.IntentEvent(id)
			done := make(chan struct{})
			go func() { defer close(done); r.quietHook("evt_1", "payment_intent.succeeded", event) }()
			r.quietPay(id)
			<-done
			r.note("both sent")
			r.chance = true
			r.Count("payments", 1, "payment WHERE store_id = "+q(r.Store))
			r.Count("paid transitions", 1, "settlement_operation WHERE operation_kind = 'order_paid_transition' AND store_id = "+q(r.Store))
			r.Count("confirmations", 1, "email_outbox WHERE store_id = "+q(r.Store))
			r.Count("settled attempts", 1, "payment_attempt WHERE status = 'settled' AND store_id = "+q(r.Store))
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/out of order events", Case: "out-of-order callback", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			created := r.IntentEvent(id)
			r.Fake().With(id, func(p *Intent) { p.Status, p.Error = "requires_payment_method", "Your card was declined." })
			declined := r.IntentEvent(id)
			r.Fake().With(id, func(p *Intent) { p.Status, p.Error = "processing", "" })
			processing := r.IntentEvent(id)
			r.Confirm(id)
			r.Hook("evt_4", "payment_intent.succeeded", r.IntentEvent(id))
			r.Hook("evt_3", "payment_intent.processing", processing)
			r.Hook("evt_2", "payment_intent.payment_failed", declined)
			r.Hook("evt_1", "payment_intent.canceled", strings.Replace(created, "requires_payment_method", "canceled", 1))
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/declined then paid", Case: "out-of-order callback", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Fake().With(id, func(p *Intent) { p.Error = "Your card was declined." })
			r.Hook("evt_1", "payment_intent.payment_failed", r.IntentEvent(id))
			r.Pay(id, nil)
			r.Fake().With(id, func(p *Intent) { p.Status, p.Error = "requires_action", "" })
			r.Hook("evt_2", "payment_intent.requires_action", r.IntentEvent(id))
			r.Fake().With(id, func(p *Intent) { p.Status = "processing" })
			r.Refresh()
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/stripe unanswered", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().Fail("stripe GET", DropBefore, 2)
			r.Pay(id, nil)
			r.State("PendingPayment")
			r.Pay(id, nil) // the claim is taken: nothing is asked again
			r.Admin("reconcile", "POST", "/payment-reconciliation/orders/"+r.Code+"/stripe-reconcile", "")
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/stripe unreadable answer", Case: "unreadable Stripe answer (#488)", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().Fail("stripe GET", Garbage, 1)
			r.Pay(id, nil)
			r.State("PendingPayment")
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/stripe empty answer", Case: "unreadable Stripe answer (#488)", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().Fail("stripe GET", EmptyObject, 1)
			r.Pay(id, Header{"Idempotency-Key": "k"})
			r.State("PendingPayment")
			r.Refresh()
			r.State("Paid")
		}},
		{Name: "payments/stripe server errors", Case: "unreadable Stripe answer (#488)", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("stripe POST /v1/payment_intents", Status500, 2)
			r.Intent() // refused, and the row waits for the sweep
			id := r.Intent()
			r.Pay("pi_nobody", nil)
			r.Confirm(id)
			r.Fake().Fail("stripe GET", Status500, 2)
			r.Pay(id, nil)
			r.Refresh()
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/mint crash before", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.Crash("POST /v1/payment_intents", HoldBefore, func() { r.Intent() })
			r.Job("orphans", 0) // too young
			r.Job("orphans", later)
			id := r.Intent()
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/mint crash after", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.Crash("POST /v1/payment_intents", HoldAfter, func() { r.Intent() })
			r.Job("orphans", later)
			r.Job("stale", later)
			id := r.Intent()
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/pay crash", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Crash("stripe GET", HoldAfter, func() { r.Pay(id, nil) })
			r.State("PendingPayment")
			r.Pay(id, nil)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/shopper hangs up", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.HangUp("pay", "stripe GET", "/v1/shop/orders/"+r.Code+"/pay", `{"method":"stripe","token":"`+id+`"}`, nil,
				`SELECT (state = 'Paid')::text FROM "order" WHERE id = `+q(ID(6, r.N)))
			r.State("Paid")
			r.Pay(id, nil)
			r.Want(1, 0)
		}},
		{Name: "payments/stale quote", Case: "stale quote", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.shop("express stale", "/payment-intent", "", Header{"X-Expected-Amount": "6400"})
			r.shop("express exact", "/payment-intent", "", Header{"X-Expected-Amount": "6500"})
			r.shop("express bad", "/payment-intent", "", Header{"X-Expected-Amount": "65.00"})
			r.Order("grand_total = 7000, shipping_total = 1000")
			r.Confirm(id)
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id)) // paid the old total: held, not applied
			r.Hook("evt_2", "payment_intent.succeeded", r.IntentEvent(id))
			r.State("PendingPayment")
			r.Pay(id, nil)
			r.Charge("n1") // the order is held by the money nobody could match
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Want(1, 0)
		}},
		{Name: "payments/second intent is a duplicate", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{})
			a := r.Intent()
			r.Order("grand_total = 7000")
			b := r.Intent()
			r.Confirm(b)
			r.Pay(b, nil)
			r.State("Paid")
			r.Order("grand_total = 6500") // as if the first tab still showed the old total
			r.Fake().With(a, func(p *Intent) { p.Status = "succeeded" })
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(a))
			r.Hook("evt_2", "payment_intent.succeeded", r.IntentEvent(a))
			dup := r.Value("SELECT id::text FROM payment WHERE store_id = " + q(r.Store) + " AND metadata ? 'duplicate'")
			r.Mask(`("requestDigest": ?"|"fingerprint": ?")[0-9a-f]{64}`, "$1<digest>") // it hashes the payment's id
			r.Refund("lines", `,"paymentId":"`+dup+`"`+r.lines(1, ""))
			r.Refund("dup", `,"paymentId":"`+dup+`"`)
			r.State("Paid")
			r.Want(2, 1)
		}},
		{Name: "payments/cancelled order settles", Case: "cancelled order that then settles", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Order("state = 'Cancelled'")
			r.Confirm(id)
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.State("Cancelled")
			r.Pay(id, nil)
			r.Refund("back", "")
			r.State("Cancelled")
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Want(1, 1)
		}},
		{Name: "payments/cancelled during pay", Case: "cancelled order that then settles", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().Fail("stripe GET", HoldAfter, 1)
			done := make(chan struct{})
			go func() { defer close(done); r.Pay(id, nil) }()
			r.Fake().WaitHeld(20 * time.Second)
			r.Order("state = 'Cancelled'")
			r.Fake().Release()
			<-done
			r.State("Cancelled")
			r.Want(1, 0)
		}},
		{Name: "payments/veto before attempt", Case: "policy veto before attempt", Run: func(r *R) {
			r.Seed(seed{metadata: hooks(`"attempt":"veto"`)})
			r.Intent()
			r.Charge("n1")
			r.Order(`metadata = ` + q(hooks(`"attempt":"throw"`)))
			r.Intent()
			r.Charge("n1")
			r.Order(`metadata = ` + q(hooks(`"attempt":"reserve"`)))
			r.Charge("n1")
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/approved then refused on replay", Case: "approval then refusal on replay and the reverse", Run: func(r *R) {
			r.Seed(seed{metadata: hooks("")})
			r.Charge("n1")
			r.Order(`metadata = ` + q(hooks(`"attempt":"veto"`)))
			r.Charge("n1")
			r.Order(`metadata = ` + q(hooks("")))
			r.Charge("n1")
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/refused then approved on replay", Case: "approval then refusal on replay and the reverse", Run: func(r *R) {
			r.Seed(seed{metadata: hooks(`"attempt":"veto"`)})
			r.Charge("n1")
			r.Intent()
			r.Order(`metadata = ` + q(hooks("")))
			r.Charge("n1")
			r.Order(`metadata = ` + q(hooks(`"attempt":"veto"`)))
			r.Charge("n2")
			r.Intent()
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/refused after money moved", Case: "refusal after money moved", Run: func(r *R) {
			r.Seed(seed{metadata: hooks(`"shape":"override"`)})
			id := r.Intent()
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Pay(id, nil)
			r.Want(1, 0)
		}},
		{Name: "payments/broken policy after money moved", Case: "refusal after money moved", Run: func(r *R) {
			r.Seed(seed{metadata: hooks(`"shape":"sql"`)})
			id := r.Intent()
			r.Confirm(id)
			r.Pay(id, nil)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/balance through stripe", Case: "balance payment on an edited order", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Order("grand_total = grand_total + 1500, subtotal = subtotal + 1500")
			id := r.Intent()
			r.Intent()
			r.Confirm(id)
			r.Pay(id, Header{"Idempotency-Key": "page"})
			r.Intent()
			r.Order("grand_total = grand_total + 1500") // the same amount again must be a new payment
			second := r.Intent()
			r.Confirm(second)
			r.Pay(second, Header{"Idempotency-Key": "page"})
			r.Pay(second, Header{"Idempotency-Key": "page"})
			r.State("Paid")
			r.Want(2, 0)
		}},
		{Name: "payments/balance through nmi", Case: "balance payment on an edited order", Run: func(r *R) {
			r.Seed(seed{})
			r.Charge("page")
			r.Order("grand_total = grand_total + 1500")
			r.Charge("page") // the old answer
			r.Charge("page2")
			r.Charge("page2")
			r.Order("grand_total = grand_total + 700")
			r.Charge("page2") // the count moved on
			r.State("Paid")
			r.Want(3, 0)
		}},
		{Name: "payments/balance expires", Case: "balance payment on an edited order", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Order("grand_total = grand_total + 1500")
			r.Intent()
			r.Job("balance", 0)
			r.Job("balance", later)
			r.Intent()
			r.State("Paid")
			r.Want(0, 0)
		}},
		{Name: "payments/staged edit blocks payment", Case: "balance payment on an edited order", Run: func(r *R) {
			r.Seed(seed{})
			r.SQL(`INSERT INTO order_edit (store_id, order_id, before, after, settlement) VALUES (` + q(r.Store) + `,` + q(ID(6, r.N)) + `,'{}','{}','{"phase":"ready"}')`)
			r.Intent()
			r.Charge("n1")
			r.Pay("pi_x", nil)
			r.Want(0, 0)
		}},
		{Name: "payments/imported order without shipping", Case: "legacy import with zero shipping total", Run: func(r *R) {
			r.Seed(seed{shipping: -1, paid: "nmi", metadata: `{"contact":{"email":"buyer@example.com"},"vendure":{"id":"9","sourceKey":"dd"}}`,
				lineMeta: `{"vendure":{"quantity":2,"placedQuantity":2,"listPrice":2500,"listPriceIncludesTax":false,"adjustments":[{"amount":-333}],"taxLines":[{"taxRate":8.25}]}}`})
			r.Refund("one", r.lines(1, `,"restock":true`))
			r.Refund("all", "")
			r.State("Refunded")
			r.Want(0, 2)
		}},
		{Name: "payments/unreconciled import", Case: "legacy import with zero shipping total", Run: func(r *R) {
			r.Seed(seed{shipping: -1, metadata: `{"contact":{"email":"buyer@example.com"},"vendure":{"id":"9","financialReconciliationV1":{}}}`})
			r.Intent()
			r.Charge("n1")
			r.Pay("pi_x", nil)
			r.Fake().Add(Intent{ID: "pi_import", Amount: 6000, Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent("pi_import"))
			r.Fake().Add(Intent{ID: "pi_eur", Amount: 6000, Currency: "eur", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
			r.Hook("evt_2", "payment_intent.succeeded", r.IntentEvent("pi_eur"))
			r.State("PendingPayment")
			r.Refund("no", "")
			r.Hook("evt_3", "charge.dispute.created", `{"id":"dp_1","amount":6000,"reason":"fraudulent","status":"needs_response","payment_intent":"pi_import"}`)
		}},
		{Name: "payments/signed-in customer", Case: "input", Run: func(r *R) {
			r.Seed(seed{customer: true})
			r.SQL("INSERT INTO session (customer_id, token_hash, expires_at) VALUES (" + q(ID(5, r.N)) + ", encode(sha256(convert_to('customer-token','UTF8')),'hex'), now() + interval '1 day')")
			signedIn := Header{"X-Receipt-Token": "-", "Authorization": "Bearer customer-token"}
			r.shop("intent", "/payment-intent", "", signedIn)
			r.Order(`metadata = metadata || '{"linked_via":"email_match"}', customer_id = customer_id`)
			r.shop("linked by mail", "/payment-intent", "", signedIn)
			r.SQL("UPDATE customer SET email_verified = false WHERE store_id = " + q(r.Store))
			r.shop("linked by an unproven mail", "/payment-intent", "", signedIn)
		}},
		{Name: "payments/refusals", Case: "input", Run: func(r *R) {
			r.Seed(seed{})
			other := Header{"X-Receipt-Token": "wrong"}
			r.shop("intent, not the owner", "/payment-intent", "", other)
			r.shop("pay, not the owner", "/pay", `{"method":"stripe","token":"pi_1"}`, other)
			r.shop("refresh, not the owner", "/payment/refresh", "", other)
			r.shop("charge, not the owner", "/gateway-payment", `{"method":"nmi","token":"t"}`, Header{"X-Receipt-Token": "wrong", "Idempotency-Key": "k"})
			r.shop("pay with manual", "/pay", `{"method":"manual"}`, nil)
			r.shop("pay with nothing", "/pay", `{}`, nil)
			r.shop("pay with a list", "/pay", `[]`, nil)
			r.shop("pay not json", "/pay", `{`, nil)
			r.shop("pay empty key", "/pay", `{"method":"stripe"}`, Header{"Idempotency-Key": strings.Repeat("k", 201)})
			r.shop("pay without token", "/pay", `{"method":"stripe"}`, nil)
			r.shop("charge without key", "/gateway-payment", `{"method":"nmi","token":"t"}`, nil)
			r.shop("charge with card number", "/gateway-payment", `{"method":"nmi","token":"t","card":{"brand":"Visa","last4":"1111","number":"4111"}}`, Header{"Idempotency-Key": "k"})
			r.shop("charge without token", "/gateway-payment", `{"method":"nmi"}`, Header{"Idempotency-Key": "k"})
			r.shop("verify nothing", "/gateway-payment/not-an-id/verify", "", nil)
			r.shop("verify unknown", "/gateway-payment/"+ID(99, r.N)+"/verify", "", nil)
			r.Want(0, 0)
		}},
		{Name: "payments/wrong states", Case: "input", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Intent()
			r.shop("pay paid", "/pay", `{"method":"stripe","token":"pi_1"}`, nil)
			r.Charge("k1")
			r.Order("state = 'Refunded'")
			r.Intent()
			r.shop("pay refunded", "/pay", `{"method":"stripe","token":"pi_1"}`, nil)
			r.Charge("k2")
			r.Order("state = 'PendingPayment'")
			r.Intent()
			r.shop("pay covered", "/pay", `{"method":"stripe","token":"pi_1"}`, nil)
			r.Charge("k3")
			r.Order("deleted_at = now()")
			r.Intent()
			r.Want(0, 0)
		}},
		{Name: "payments/methods off", Case: "input", Run: func(r *R) {
			r.Seed(seed{config: `{"payments":{"stripe":false,"nmi":{"enabled":false}}}`})
			r.Intent()
			r.shop("pay", "/pay", `{"method":"stripe","token":"pi_1"}`, nil)
			r.Charge("k1")
		}},
		{Name: "payments/no account", Case: "input", Run: func(r *R) {
			r.Seed(seed{config: `{"paymentAccounts":{"nmi":"gone"},"stripe":{"mode":"live"}}`})
			r.Intent()
			r.Charge("k1")
		}},
		{Name: "payments/untracked intent is found", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Add(Intent{ID: "pi_lost", Amount: 6500, Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
			r.Refresh()
			r.State("Paid")
		}},
		{Name: "payments/stale order sweep", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("search", Status500, 10)
			r.Job("discover", later)
			r.Job("discover", 2*later)
			r.Job("discover", 20*later)
			r.Job("discover", 40*later)
			r.Job("discover", 60*later)
			r.Job("discover", 80*later)
			r.Want(0, 0)
		}},
		{Name: "payments/clean order sweep", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Job("discover", later)
			r.Job("discover", later)
			id := r.Intent()
			r.Fake().With(id, func(p *Intent) { p.Status = "processing" })
			r.Job("stale", later)
			r.Fake().With(id, func(p *Intent) { p.Status = "requires_action" })
			r.Refresh()
			r.Job("stale", later)
			r.Intent()
			r.Want(0, 0)
		}},
		{Name: "payments/intent that cannot be swept", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Intent()
			r.Fake().Fail("stripe GET", Status500, 20)
			for i := range 6 {
				r.Job("stale", time.Duration(i+1)*10*later)
			}
			r.Want(0, 0)
		}},
		{Name: "payments/staff cancel open intents", Case: "cancelled order that then settles", Run: func(r *R) {
			r.Seed(seed{})
			r.Intent()
			r.Order("state = 'Cancelled'")
			r.Job("cancel", 0)
			r.Want(0, 0)
		}},
		{Name: "payments/staff cancel a paid intent", Case: "cancelled order that then settles", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Order("state = 'Cancelled'")
			r.Confirm(id)
			r.Job("cancel", 0)
			r.State("Cancelled")
			r.Want(1, 0)
		}},
	}
}

func gatewayStories() []Scenario {
	return []Scenario{
		{Name: "payments/nmi happy path", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{customer: true})
			r.Charge("k1")
			r.Charge("k1")
			r.Charge("k2")
			r.ShopVerify()
			r.AdminVerify("charge")
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi declined then paid", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", Decline, 1)
			r.Charge("k1")
			r.Charge("k1") // the same request keeps its answer
			r.Fake().Fail("nmi sale", Duplicate, 1)
			r.Charge("k2")
			r.Charge("k3")
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi lost before", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", DropBefore, 1)
			r.Charge("k1")
			r.Charge("k1")
			r.Charge("k2")
			r.ShopVerify()
			r.Job("recover", time.Minute)
			r.Job("recover", 2*later)
			r.Job("recover", 4*later)
			r.Job("recover", 8*later)
			r.State("PendingPayment")
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Want(0, 0)
		}},
		{Name: "payments/nmi lost after", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", DropAfter, 1)
			r.Charge("k1")
			r.Charge("k2")
			r.ShopVerify()
			r.State("Paid")
			r.Charge("k1")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi times out", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", StallAfter, 1)
			r.Charge("k1")
			r.Fake().Fail("nmi query", DropBefore, 1)
			r.Job("recover", time.Minute)
			r.State("PendingPayment")
			r.Job("recover", 2*later)
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi answers without a reference", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", NoReference, 1)
			r.Charge("k1")
			r.Admin("verify with a wrong reference", "POST", "/payment-reconciliation/"+r.Attempt("charge")+"/verify", `{"providerRef":"nmi_wrong"}`)
			r.Admin("change the reference", "POST", "/payment-reconciliation/"+r.Attempt("charge")+"/verify", `{"providerRef":"nmi_other"}`)
			r.State("PendingPayment")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi processor error", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", Processor, 1)
			r.Charge("k1")
			r.Charge("k2")
			r.AdminVerify("charge")
			r.Want(0, 0)
		}},
		{Name: "payments/nmi failed at the gateway", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", DropAfter, 1)
			r.Charge("k1")
			r.Fake().SetSales(func(s *sale) { s.Condition = "failed" })
			r.AdminVerify("charge")
			r.Fake().SetSales(func(s *sale) { s.OrderID = "x" })
			r.Charge("k2")
			r.State("Paid")
		}},
		{Name: "payments/nmi crash before", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.Crash("nmi sale", HoldBefore, func() { r.Charge("k1") })
			r.Charge("k1")
			r.Charge("k2")
			r.AdminVerify("charge")
			r.State("PendingPayment")
			r.Want(0, 0)
		}},
		{Name: "payments/nmi crash after", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.Crash("nmi sale", HoldAfter, func() { r.Charge("k1") })
			r.Charge("k1")
			r.Charge("k2")
			r.Job("recover", time.Minute)
			r.State("Paid")
			r.Charge("k1")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi database lost while recording", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.CutDatabase("charge", "nmi sale", r.lockOrder, r.unlockOrder, func() { r.Charge("k1") })
			r.State("PendingPayment")
			r.Charge("k2")
			r.ShopVerify()
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi shopper hangs up", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{})
			r.HangUp("charge", "nmi sale", "/v1/shop/orders/"+r.Code+"/gateway-payment", `{"method":"nmi","token":"tok"}`, Header{"Idempotency-Key": "k1"},
				`SELECT (state = 'Paid')::text FROM "order" WHERE id = `+q(ID(6, r.N)))
			r.State("Paid")
			r.Charge("k1")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi cancelled during charge", Case: "cancelled order that then settles", Run: func(r *R) {
			r.Seed(seed{})
			r.Fake().Fail("nmi sale", HoldAfter, 1)
			done := make(chan struct{})
			go func() { defer close(done); r.Charge("k1") }()
			r.Fake().WaitHeld(20 * time.Second)
			r.Order("state = 'Cancelled'")
			r.Fake().Release()
			<-done
			r.State("Cancelled")
			r.Refund("back", "")
			r.State("Cancelled")
			r.Want(1, 1)
		}},
		{Name: "payments/nmi two tabs", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{})
			r.Together("same key", 2, "POST", "/v1/shop/orders/"+r.Code+"/gateway-payment", func(int) string { return `{"method":"nmi","token":"tok"}` }, Header{"X-Receipt-Token": receipt, "Idempotency-Key": "k1"})
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "payments/nmi live account in test mode", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{config: `{"paymentAccounts":{"nmi":"livea"}}`})
			r.Fake().Fail("nmi sale", DropAfter, 1)
			r.Charge("k1")
			r.Fake().SetSales(func(s *sale) { s.Card = "411111******1111" })
			r.ShopVerify()
			r.State("Paid")
			r.Want(1, 0)
		}},
	}
}

func webhookStories() []Scenario {
	return []Scenario{
		{Name: "webhooks/signatures", Case: "bad/stale signatures", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			event := r.IntentEvent(id)
			r.Do("no signature", "POST", "/v1/webhooks/stripe", "{}", nil)
			r.Do("blank signature", "POST", "/v1/webhooks/stripe", "{}", Header{"Stripe-Signature": " "})
			r.Do("malformed", "POST", "/v1/webhooks/stripe", "{}", Header{"Stripe-Signature": "t=x,v1=y"})
			r.HookSigned("evt_1", "payment_intent.succeeded", event, webhookSecret, time.Now().Add(-time.Hour))
			r.HookSigned("evt_1", "payment_intent.succeeded", event, webhookSecret, time.Now().Add(time.Hour))
			r.HookSigned("evt_1", "payment_intent.succeeded", event, "whsec_wrong", time.Now())
			r.State("PendingPayment")
			r.HookSigned("evt_1", "payment_intent.succeeded", event, webhookSecret, time.Now())
			r.State("Paid")
			r.Do("too large", "POST", "/v1/webhooks/stripe", strings.Repeat("x", 600<<10), Header{"Stripe-Signature": "t=1"})
		}},
		{Name: "webhooks/unknown things", Case: "out-of-order callback", Run: func(r *R) {
			r.Seed(seed{})
			r.Hook("evt_1", "payment_intent.succeeded", `{"id":"pi_nobody","amount":1,"currency":"usd","status":"succeeded","metadata":{}}`)
			r.Hook("evt_2", "payment_intent.succeeded", `{"id":"pi_x","amount":1,"currency":"usd","status":"succeeded","metadata":{"storeId":"`+r.Store+`"}}`)
			r.Hook("evt_3", "payment_intent.succeeded", `{"id":"pi_x","amount":1,"currency":"usd","status":"succeeded","metadata":{"storeId":"`+r.Store+`","orderCode":"NO-SUCH"}}`)
			r.Hook("evt_4", "price.updated", `{"id":"price_1","metadata":{"storeId":"`+r.Store+`"}}`)
			r.Hook("evt_5", "refund.created", `{"id":"re_1","amount":100,"status":"succeeded","payment_intent":"pi_later"}`)
		}},
		{Name: "webhooks/other mode", Case: "bad/stale signatures", Run: func(r *R) {
			r.Seed(seed{config: `{"stripe":{"mode":"live"}}`})
			r.Hook("evt_1", "payment_intent.succeeded", `{"id":"pi_x","amount":6500,"currency":"usd","status":"succeeded","metadata":{"storeId":"`+r.Store+`","orderCode":"`+r.Code+`"}}`)
			r.State("PendingPayment")
			r.Admin("list", "GET", "/payment-reconciliation", "")
		}},
		{Name: "webhooks/own secret, other store", Case: "bad/stale signatures", Run: func(r *R) {
			r.Seed(seed{})
			r.storeSecret("stripe", "test", "webhookSecret", "whsec_own")
			good := `{"id":"pi_x","amount":6500,"currency":"usd","status":"succeeded","metadata":{"storeId":"` + r.Store + `","orderCode":"` + r.Code + `"}}`
			r.HookSigned("evt_1", "payment_intent.succeeded", strings.Replace(good, r.Store, ID(1, maxStores), 1), "whsec_own", time.Now())
			r.State("PendingPayment")
			r.HookSigned("evt_2", "payment_intent.succeeded", good, "whsec_own", time.Now())
			r.State("Paid")
		}},
		{Name: "webhooks/stripe secret unreadable", Case: "outage 503 (#489)", Run: func(r *R) {
			r.Seed(seed{})
			r.storeSecret("stripe", "test", "webhookSecret", "whsec_own")
			r.SQL("UPDATE store_secret SET ciphertext = 'AAAA' WHERE store_id = " + q(r.Store))
			r.HookSigned("evt_1", "payment_intent.succeeded", `{"id":"pi_x"}`, "whsec_own", time.Now())
		}},
		{Name: "webhooks/dashboard refunds", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().AddRefund("re_a", "pi_seed", 1000, "pending", nil)
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.State("Paid")
			r.Fake().SetRefund(0, "succeeded")
			r.Hook("evt_2", "refund.updated", r.RefundEvent(0))
			r.State("PartiallyRefunded")
			r.Fake().SetRefund(0, "pending")
			r.Hook("evt_3", "refund.updated", r.RefundEvent(0)) // late
			r.Fake().AddRefund("re_b", "pi_seed", 500, "succeeded", nil)
			r.Fake().AddRefund("re_c", "pi_seed", 5000, "succeeded", nil)
			r.Hook("evt_4", "charge.refunded", `{"id":"ch_1","payment_intent":"pi_seed","refunds":{"data":[`+r.RefundEvent(1)+`,`+r.RefundEvent(2)+`]}}`)
			r.State("Refunded")
		}},
		{Name: "webhooks/refund before its payment", Case: "out-of-order callback", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().AddRefund("re_a", id, 6500, "succeeded", nil)
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.Hook("evt_2", "payment_intent.succeeded", r.IntentEvent(id))
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.State("Refunded")
		}},
		{Name: "webhooks/refund answer lost, webhook brings it", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropAfter, 2)
			r.Refund("k", r.lines(1, ""))
			r.State("Paid")
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.State("PartiallyRefunded")
			r.Refund("k", r.lines(1, ""))
			r.Hook("evt_2", "refund.updated", r.RefundEvent(0))
			r.Want(0, 1)
		}},
		{Name: "webhooks/refund without a stamp", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropBefore, 4)
			r.Refund("a", `,"amount":1000`)
			r.Refund("b", `,"amount":1000`)
			r.Fake().AddRefund("re_x", "pi_seed", 1000, "succeeded", nil)
			r.Hook("evt_1", "refund.created", r.RefundEvent(0)) // which of the two?
			r.Fake().AddRefund("re_y", "pi_seed", 1000, "succeeded", map[string]string{"sellright_refund_attempt": ID(98, r.N)})
			r.Hook("evt_2", "refund.created", r.RefundEvent(1)) // somebody else's stamp
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Want(0, 0)
		}},
		{Name: "webhooks/refund fails later", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", Pending, 1)
			r.Refund("k", r.lines(1, ""))
			r.Fake().SetRefund(0, "failed")
			r.Hook("evt_1", "refund.updated", r.RefundEvent(0))
			r.State("Paid")
			r.Refund("k", r.lines(1, ""))
			r.Refund("again", r.lines(1, ""))
			r.State("PartiallyRefunded")
		}},
		{Name: "webhooks/event twice at once", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			event := r.IntentEvent(id)
			done := make(chan struct{})
			for i := range 4 {
				go func() {
					r.quietHook(fmt.Sprintf("evt_%d", i%2), "payment_intent.succeeded", event)
					done <- struct{}{}
				}()
			}
			for range 4 {
				<-done
			}
			r.note("four deliveries")
			r.chance = true
			r.Count("payments", 1, "payment WHERE store_id = "+q(r.Store))
			r.Count("paid transitions", 1, "settlement_operation WHERE operation_kind = 'order_paid_transition' AND store_id = "+q(r.Store))
			r.Count("confirmations", 1, "email_outbox WHERE store_id = "+q(r.Store))
			r.Count("settled attempts", 1, "payment_attempt WHERE status = 'settled' AND store_id = "+q(r.Store))
			r.State("Paid")
			r.Want(1, 0)
		}},
		{Name: "webhooks/subscription invoices", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{customer: true})
			r.Hook("evt_1", "invoice.paid", r.invoice("in_1", "subscription_create", 6500)) // before the checkout event
			r.State("Paid")
			r.Hook("evt_2", "checkout.session.completed", `{"id":"cs_1","subscription":"sub_1","customer":"cus_1","metadata":{"storeId":"`+r.Store+`","orderCode":"`+r.Code+`"}}`)
			r.Hook("evt_1", "invoice.paid", r.invoice("in_1", "subscription_create", 6500))
			r.Hook("evt_3", "invoice.paid", r.invoice("in_1", "subscription_create", 6500)) // the same invoice, another event
			r.Hook("evt_4", "invoice.paid", r.invoice("in_2", "subscription_cycle", 6500))
			r.Hook("evt_5", "invoice.payment_failed", r.invoice("in_3", "subscription_cycle", 0))
			for range 2 { // the second is known by its event id alone: nothing else keeps it from being written down again
				r.Hook("evt_6", "customer.subscription.deleted", `{"id":"sub_1","status":"canceled","metadata":{"storeId":"`+r.Store+`"}}`)
			}
			r.Count("payments", 2, "payment WHERE store_id = "+q(r.Store))
		}},
		{Name: "webhooks/renewal of a licence of another order", Case: "duplicate callback", Run: func(r *R) {
			r.Seed(seed{paid: "manual"})
			owner := ID(51, r.N)
			r.SQL(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, shipping_total, grand_total, receipt_token) VALUES (` + q(owner) + "," + q(r.Store) + "," + q(r.Code+"-B") + `,'Paid','USD',0,0,0,'other')`)
			r.SQL("UPDATE product_variant SET license_duration_days = 365, updates_duration_days = 30 WHERE id = " + q(ID(20, r.N)))
			r.SQL("INSERT INTO license (id, store_id, order_id, order_line_id, app_key, license_key, expires_at) VALUES (" + q(ID(50, r.N)) + "," + q(r.Store) + "," + q(owner) + "," + q(r.line(0)) + ",'one','KEY','2090-01-01')")
			r.SQL("INSERT INTO subscription (id, store_id, stripe_subscription_id, order_id, license_id, status) VALUES (" + q(ID(52, r.N)) + "," + q(r.Store) + ",'sub_1'," + q(ID(6, r.N)) + "," + q(ID(50, r.N)) + ",'active')")
			r.Hook("evt_1", "invoice.paid", r.invoice("in_2", "subscription_cycle", 6500))
			r.Hook("evt_2", "invoice.paid", r.invoice("in_2", "subscription_cycle", 6500))
			r.Count("extensions", 1, "audit_log WHERE action = 'subscription_renewed' AND store_id = "+q(r.Store))
		}},
	}
}

// invoice is a Stripe invoice of subscription sub_1.
func (r *R) invoice(id, reason string, paid int) string {
	return fmt.Sprintf(`{"id":%q,"subscription":"sub_1","customer":"cus_1","payment_intent":"pi_%s","amount_paid":%d,"currency":"usd","billing_reason":%q,"status_transitions":{"paid_at":1500000000},"lines":{"data":[{"price":{"id":"price_1"},"period":{"end":4080000000}}]},"subscription_details":{"metadata":{"storeId":%q,"orderCode":%q}},"metadata":{"storeId":%q}}`,
		id, id, paid, reason, r.Store, r.Code, r.Store)
}

// Agent gives the store an agent seat and returns the header that names it.
func (r *R) Agent(permissions string) Header {
	id, token := ID(8, r.N), fmt.Sprintf("sra_synthetic-%d", r.N)
	r.SQL("INSERT INTO admin_user (id, email, kind) VALUES (" + q(id) + "," + q(fmt.Sprintf("bot%d@agents.invalid", r.N)) + ",'agent')")
	r.SQL("INSERT INTO admin_user_store (admin_user_id, store_id, role, permissions) VALUES (" + q(id) + "," + q(r.Store) + ",'staff'," + q(permissions) + ")")
	r.SQL("INSERT INTO admin_api_token (id, admin_user_id, store_id, name, token_hash, last_used_at) VALUES (" + q(ID(9, r.N)) + "," + q(id) + "," + q(r.Store) + ",'bot', encode(sha256(convert_to(" + q(token) + ",'UTF8')),'hex'), now())")
	return Header{"Authorization": "Bearer " + token}
}

// agentStories are #534: an agent refunds what was paid in test mode, and never real money.
func agentStories() []Scenario {
	return []Scenario{
		{Name: "refunds/agent in test mode", Case: "agent refunds", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			agent := r.Agent("{}")
			refund := func(label, body string) { r.Do(label, "POST", "/v1/admin/orders/"+r.Code+"/refund", body, agent) }
			refund("no permission", `{"idempotencyKey":"a"}`)
			r.SQL("UPDATE admin_user_store SET permissions = '{\"refunds\":true}' WHERE admin_user_id = " + q(ID(8, r.N)))
			refund("store credit back", `{"idempotencyKey":"a","creditMerchandiseReturn":true}`)
			r.Want(0, 0)
			refund("one unit", `{"idempotencyKey":"a"`+r.lines(1, `,"restock":true`)+`}`)
			refund("one unit again", `{"idempotencyKey":"a"`+r.lines(1, `,"restock":true`)+`}`)
			r.State("PartiallyRefunded")
			refund("the rest", `{"idempotencyKey":"b","restock":true}`)
			r.State("Refunded")
			r.Want(0, 2)
		}},
		{Name: "refunds/agent and real money", Case: "agent refunds", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			agent := r.Agent(`{"refunds":true}`)
			refund := func(label, key string) {
				r.Do(label, "POST", "/v1/admin/orders/"+r.Code+"/refund", `{"idempotencyKey":"`+key+`","amount":100}`, agent)
			}
			mode := func(v string) { r.SQL("UPDATE payment SET gateway_mode = " + v + " WHERE id = " + q(ID(7, r.N))) }
			mode("'live'")
			refund("live payment", "a")
			mode("NULL")
			refund("payment without a mode", "a")
			mode("'test'")
			r.Refund("owner", `,"amount":100`)
			mode("'live'")
			refund("the owner's live refund again", "owner")
			mode("'test'")
			r.SQL("INSERT INTO payment (id, store_id, order_id, amount, method, state, currency) VALUES (" + q(ID(70, r.N)) + "," + q(r.Store) + "," + q(ID(6, r.N)) + ",100,'manual','Settled','USD')")
			refund("a manual payment beside it", "a")
			r.SQL("DELETE FROM payment WHERE id = " + q(ID(70, r.N)))
			r.credited(100, 100, 100)
			refund("store credit beside it", "a")
			r.Do("approve a return", "POST", "/v1/admin/returns/"+ID(97, r.N)+"/approve", `{}`, agent)
			r.State("PartiallyRefunded")
			r.Want(0, 1)
		}},
	}
}

func refundStories() []Scenario {
	return []Scenario{
		{Name: "refunds/partial then rest", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", customer: true})
			r.SQL("UPDATE order_line SET fulfilled_qty = 1 WHERE id = " + q(r.line(0)))
			r.SQL("INSERT INTO license (id, store_id, order_id, app_key, license_key) VALUES (" + q(ID(50, r.N)) + "," + q(r.Store) + "," + q(ID(6, r.N)) + ",'one','KEY')")
			r.Refund("a", r.lines(2, `,"restock":true`)+`,"shippingAmount":200,"reason":"damaged"`)
			r.State("PartiallyRefunded")
			r.Refund("a", r.lines(2, `,"restock":true`)+`,"shippingAmount":200,"reason":"damaged"`)
			r.Refund("a", r.lines(1, `,"restock":true`))
			r.Refund("more", r.lines(1, ""))
			r.Refund("b", `,"amount":99999`)
			r.Refund("b", `,"amount":0`)
			r.Refund("b", `,"amount":300`)
			r.Refund("b2", `,"amount":1,"restock":true`)
			r.Refund("rest", "")
			r.State("Refunded")
			r.Refund("over", "")
			r.Want(0, 3)
		}},
		{Name: "refunds/stripe full", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Refund("all", `,"restock":true`)
			r.State("Refunded")
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.Hook("evt_2", "charge.refunded", `{"id":"ch_1","payment_intent":"pi_seed","refunds":{"data":[`+r.RefundEvent(0)+`]}}`)
			r.Refund("all", `,"restock":true`)
			r.Want(0, 1)
		}},
		{Name: "refunds/staff at the same time", Case: "cap under concurrent staff", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Mask(`refund:s\d`, "refund:s")
			r.Together("four staff, 2000 each of 6500", 4, "POST", "/v1/admin/orders/"+r.Code+"/refund",
				func(i int) string { return fmt.Sprintf(`{"idempotencyKey":"s%d","amount":2000}`, i) }, Header{"Authorization": "Bearer " + adminToken})
			r.State("PartiallyRefunded")
			r.Want(0, 3)
		}},
		{Name: "refunds/same key at the same time", Case: "cap under concurrent staff", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Together("two clicks", 2, "POST", "/v1/admin/orders/"+r.Code+"/refund", func(int) string { return `{"idempotencyKey":"s","amount":2000}` }, Header{"Authorization": "Bearer " + adminToken})
			r.Want(0, 1)
		}},
		{Name: "refunds/nmi lost after", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Fake().Fail("nmi refund", DropAfter, 1)
			r.Refund("k", r.lines(1, ""))
			r.State("Paid")
			r.Refund("k", r.lines(1, "")) // looked at, never sent again
			r.Refund("too much", `,"amount":5000`)
			r.AdminVerify("refund")
			r.State("PartiallyRefunded")
			r.AdminVerify("refund")
			r.Refund("k", r.lines(1, ""))
			r.Want(0, 1)
		}},
		{Name: "refunds/nmi lost before", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Fake().Fail("nmi refund", DropBefore, 1)
			r.Refund("k", "")
			r.AdminVerify("refund")
			r.Refund("k", "")
			r.Refund("other", "")
			r.State("Paid")
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Want(0, 0)
		}},
		{Name: "refunds/nmi declined", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Fake().Fail("nmi refund", Decline, 1)
			r.Refund("k", "")
			r.Refund("k", "")
			r.Refund("k2", "")
			r.State("Refunded")
			r.Want(0, 1)
		}},
		{Name: "refunds/nmi crash after", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Crash("nmi refund", HoldAfter, func() { r.Refund("k", "") })
			r.State("Paid")
			r.Refund("k", "")
			r.AdminVerify("refund")
			r.State("Refunded")
			r.Refund("k", "")
			r.Want(0, 1)
		}},
		{Name: "refunds/nmi crash before", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Crash("nmi refund", HoldBefore, func() { r.Refund("k", "") })
			r.Refund("k", "")
			r.AdminVerify("refund")
			r.Refund("new", "")
			r.State("Paid")
			r.Want(0, 0)
		}},
		{Name: "refunds/stripe crash after", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Crash("POST /v1/refunds", HoldAfter, func() { r.Refund("k", r.lines(1, "")) })
			r.Refund("k", r.lines(1, ""))
			r.AdminVerify("refund")
			r.State("PartiallyRefunded")
			r.Hook("evt_1", "refund.created", r.RefundEvent(0))
			r.Want(0, 1)
		}},
		{Name: "refunds/stripe crash before", Case: "crash before and after commit", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Crash("POST /v1/refunds", HoldBefore, func() { r.Refund("k", "") })
			r.AdminVerify("refund")
			r.Refund("k", "")
			r.State("Paid")
			r.Want(0, 0)
		}},
		{Name: "refunds/stripe retried", Case: "timeout before and after provider acceptance", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropAfter, 1)
			r.Refund("k", "")
			r.State("Refunded")
			r.Want(0, 1)
		}},
		{Name: "refunds/stripe pending", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", Pending, 1)
			r.Refund("k", "")
			r.AdminVerify("refund")
			r.Fake().SetRefund(0, "succeeded")
			r.Fake().Fail("stripe GET /v1/refunds", DropBefore, 2)
			r.AdminVerify("refund")
			r.State("Paid")
			r.AdminVerify("refund")
			r.State("Refunded")
			r.Want(0, 1)
		}},
		{Name: "refunds/stripe lookup is ambiguous", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropBefore, 2)
			r.Refund("k", `,"amount":1000`)
			r.Fake().AddRefund("re_1", "pi_seed", 1000, "succeeded", nil)
			r.Fake().AddRefund("re_2", "pi_seed", 1000, "succeeded", nil)
			r.AdminVerify("refund")
			r.State("Paid")
		}},
		{Name: "refunds/stripe lookup finds one", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropBefore, 2)
			r.Refund("k", `,"amount":1000`)
			r.Fake().AddRefund("re_1", "pi_seed", 1000, "succeeded", nil)
			r.AdminVerify("refund")
			r.State("PartiallyRefunded")
		}},
		{Name: "refunds/shipping replay from before #475", Case: "refund fingerprints", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			body := r.lines(1, "") + `,"shippingAmount":200`
			r.Refund("k", body)
			legacy := fmt.Sprintf(`{"orderId":"%s","paymentId":null,"amount":null,"lines":[{"orderLineId":"%s","quantity":1,"restock":false}],"restock":false,"reason":null,"returnId":null,"source":null}`, ID(6, r.N), r.line(0))
			r.SQL("UPDATE payment_attempt SET fingerprint = encode(sha256(convert_to(" + q(legacy) + ",'UTF8')),'hex') WHERE store_id = " + q(r.Store))
			r.Refund("k", body)
			r.Refund("k", r.lines(1, "")+`,"shippingAmount":201`)
			r.Refund("k", r.lines(1, ""))
			r.Want(0, 1)
		}},
		{Name: "refunds/returns", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.SQL("UPDATE order_line SET fulfilled_qty = quantity WHERE store_id = " + q(r.Store))
			open := func(quantity int) string {
				id, _ := r.Admin("open return", "POST", "/orders/"+r.Code+"/returns", fmt.Sprintf(`{"lines":[{"orderLineId":"%s","quantity":%d}],"reason":"too small"}`, r.line(0), quantity)).JSON["id"].(string)
				return id
			}
			a := open(1)
			open(5)
			b := open(1)
			r.Mask(`("requestDigest": ?"|"fingerprint": ?")[0-9a-f]{64}`, "$1<digest>") // it hashes the return's id
			r.Admin("list returns", "GET", "/returns", "")
			r.Admin("list bad", "GET", "/returns?status=odd", "")
			r.Admin("list bad page", "GET", "/returns?page=0", "")
			r.Admin("approve", "POST", "/returns/"+a+"/approve", `{"restock":false}`)
			r.Admin("approve again", "POST", "/returns/"+a+"/approve", `{}`)
			r.Admin("reject refunded", "POST", "/returns/"+a+"/reject", "")
			r.Admin("reject", "POST", "/returns/"+b+"/reject", `{"reason":"Worn <outside>, sorry."}`)
			r.declinedReturn(b, "Worn <outside>, sorry.")
			r.Admin("approve rejected", "POST", "/returns/"+b+"/approve", `{}`)
			r.Admin("approve nothing", "POST", "/returns/"+ID(97, r.N)+"/approve", `{}`)
			r.Admin("approve bad id", "POST", "/returns/x/approve", `{}`)
			r.Admin("list approved", "GET", "/returns?status=refunded&pageSize=1", "")
			r.State("PartiallyRefunded")
			r.Want(0, 1)
		}},
		{Name: "refunds/manual payment", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "manual"})
			r.Refund("a", r.lines(1, ""))
			r.Refund("b", "")
			r.State("Refunded")
			r.Want(0, 0)
		}},
		{Name: "refunds/gift card payment", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "gift_card"})
			r.SQL("INSERT INTO gift_card (id, store_id, code, initial_balance, balance) VALUES (" + q(ID(60, r.N)) + "," + q(r.Store) + ",'GC',7000,500)")
			r.SQL("INSERT INTO gift_card_transaction (id, store_id, gift_card_id, order_id, amount) VALUES (" + q(ID(61, r.N)) + "," + q(r.Store) + "," + q(ID(60, r.N)) + "," + q(ID(6, r.N)) + ",-6500)")
			r.Refund("a", `,"amount":1500`)
			r.State("PartiallyRefunded")
			r.Want(0, 0)
		}},
		{Name: "refunds/two payments", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.SQL(fmt.Sprintf(`INSERT INTO payment (id, store_id, order_id, amount, method, state, metadata, currency) VALUES (%s, %s, %s, 700, 'manual', 'Settled', '{}', 'USD')`, q(ID(8, r.N)), q(r.Store), q(ID(6, r.N))))
			r.Refund("which", "")
			r.Refund("a", `,"paymentId":"`+ID(8, r.N)+`","amount":800`)
			r.Refund("a", `,"paymentId":"`+ID(8, r.N)+`","amount":200`)
			r.Refund("b", `,"paymentId":"`+ID(96, r.N)+`","amount":200`)
			r.Want(0, 0)
		}},
		{Name: "refunds/unknown account", Case: "unclear refund", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", noMode: true})
			r.Refund("a", "")
			r.SQL("UPDATE payment SET gateway_mode = 'test' WHERE store_id = " + q(r.Store))
			r.Refund("a", "")
			r.SQL("UPDATE payment SET gateway_account = 'gone' WHERE store_id = " + q(r.Store))
			r.Refund("a", "")
			r.SQL(`UPDATE payment SET gateway_account = 'acct', metadata = '{"gateway":{"nmiEnvironment":"production"}}' WHERE store_id = ` + q(r.Store))
			r.Refund("a", "")
			r.Want(0, 0)
		}},
		{Name: "refunds/refusals", Case: "input", Run: func(r *R) {
			r.Seed(seed{})
			r.Refund("unpaid", "")
			r.Admin("no key", "POST", "/orders/"+r.Code+"/refund", `{}`)
			r.Admin("bad line", "POST", "/orders/"+r.Code+"/refund", `{"idempotencyKey":"k","lines":[{"orderLineId":"x","quantity":1}]}`)
			r.Admin("bad quantity", "POST", "/orders/"+r.Code+"/refund", `{"idempotencyKey":"k","lines":[{"orderLineId":"`+r.line(0)+`","quantity":0}]}`)
			r.Admin("bad amount", "POST", "/orders/"+r.Code+"/refund", `{"idempotencyKey":"k","amount":1.5}`)
			r.Admin("bad json", "POST", "/orders/"+r.Code+"/refund", `{`)
			r.Admin("no order", "POST", "/orders/NOPE/refund", `{"idempotencyKey":"k"}`)
			r.Do("no session", "POST", "/v1/admin/orders/"+r.Code+"/refund", `{"idempotencyKey":"k"}`, nil)
			r.Do("no permission", "POST", "/v1/admin/orders/"+r.Code+"/refund", `{"idempotencyKey":"k"}`, Header{"Authorization": "Bearer " + staffToken})
			r.Order("deleted_at = now()")
			r.Refund("deleted", "")
			r.Want(0, 0)
		}},
		{Name: "refunds/points", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{customer: true, config: `{"loyalty":{"enabled":true,"earnRatePerDollar":10}}`, metadata: `{"contact":{"email":"buyer@example.com"},"loyalty":{"pointsRedeemed":100,"pointsDiscount":100}}`})
			r.SQL("INSERT INTO loyalty_ledger (id, store_id, customer_id, kind, points) VALUES (" + q(ID(70, r.N)) + "," + q(r.Store) + "," + q(ID(5, r.N)) + ",'adjust',500)")
			r.Charge("k")
			r.Refund("a", `,"amount":3000`)
			r.Refund("b", "")
			r.State("Refunded")
			r.Want(1, 2)
		}},
		{Name: "refunds/edited order", Case: "balance payment on an edited order", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.SQL("UPDATE order_line SET edit_removed_qty = 1, cancelled_qty = 1, line_total = 2500 WHERE id = " + q(r.line(0)))
			r.Order("grand_total = 4000, subtotal = 3500")
			r.SQL(fmt.Sprintf(`INSERT INTO refund (id, store_id, order_id, payment_id, amount, state, metadata) VALUES (%s, %s, %s, %s, 2500, 'Settled', '{"source":"order_edit"}')`, q(ID(80, r.N)), q(r.Store), q(ID(6, r.N)), q(ID(7, r.N))))
			r.Refund("two", r.lines(2, ""))
			r.Refund("one", r.lines(1, ""))
			r.State("PartiallyRefunded")
			r.Refund("rest", "")
			r.State("Refunded")
			r.Want(0, 2)
		}},
		{Name: "refunds/store credit comes back", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", lineMeta: `{"vendure":{"quantity":2,"placedQuantity":2,"listPrice":2000,"listPriceIncludesTax":true,"adjustments":[],"taxLines":[]}}`})
			r.SQL(`UPDATE order_line SET metadata = '{"vendure":{"quantity":1,"placedQuantity":1,"listPrice":1000,"listPriceIncludesTax":true,"adjustments":[],"taxLines":[]}}' WHERE id = ` + q(r.line(1)))
			r.credited(500, 300, 200)
			r.Refund("a", r.lines(1, ""))
			r.Refund("a", r.lines(1, ""))
			r.Refund("b", r.lines(2, ""))
			r.Refund("rest", "")
			r.Want(0, 2)
		}},
		{Name: "refunds/store credit, lost answer", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", lineMeta: `{"vendure":{"quantity":2,"placedQuantity":2,"listPrice":2000,"listPriceIncludesTax":true,"adjustments":[],"taxLines":[]}}`})
			r.credited(500, 300, 200)
			r.Fake().Fail("nmi refund", DropAfter, 1)
			r.Refund("a", r.lines(1, ""))
			r.Refund("b", r.lines(1, "")) // takes the other unit
			r.Fake().SetSales(func(s *sale) {})
			r.SQL("SELECT 1")
			r.Admin("verify the first", "POST", "/payment-reconciliation/"+r.Value("SELECT id::text FROM payment_attempt WHERE store_id = "+q(r.Store)+" ORDER BY created_at LIMIT 1")+"/verify", "{}")
			r.Want(0, 2)
		}},
		{Name: "refunds/store credit without cash", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", lineMeta: `{"vendure":{"quantity":2,"placedQuantity":2,"listPrice":0,"listPriceIncludesTax":true,"adjustments":[],"taxLines":[]}}`})
			r.credited(2500, 2500, 0)
			r.Refund("lines wanted", `,"creditMerchandiseReturn":true`)
			r.Refund("a", r.lines(1, "")+`,"creditMerchandiseReturn":true`)
			r.Refund("a", r.lines(1, "")+`,"creditMerchandiseReturn":true`)
			r.Refund("b", r.lines(1, `,"restock":true`)+`,"creditMerchandiseReturn":true`)
			r.Refund("c", r.lines(1, "")+`,"creditMerchandiseReturn":true`)
			r.Want(0, 0)
		}},
		{Name: "refunds/priced order", Case: "partial refund", Run: func(r *R) {
			r.Seed(seed{})
			r.Priced(0)
			r.Charge("k")
			r.Refund("a", r.lines(1, ""))
			r.Refund("rest", "")
			r.State("Refunded")
			r.Want(1, 2)
		}},
		{Name: "refunds/priced order paid with store credit", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{})
			r.Mask(`("requestDigest": ?")[0-9a-f]{64}`, "$1<digest>") // it hashes the redemption's id; the next story pins it
			r.Priced(1500)
			r.Charge("k")
			r.State("Paid")
			r.Fake().Fail("nmi refund", DropAfter, 1)
			r.Refund("a", r.lines(1, ""))
			r.Refund("b", r.lines(1, `,"restock":true`))
			r.AdminVerify("refund")
			r.Refund("a", r.lines(1, ""))
			r.Admin("verify the first", "POST", "/payment-reconciliation/"+r.Value("SELECT id::text FROM payment_attempt WHERE operation = 'refund' AND store_id = "+q(r.Store)+" ORDER BY created_at LIMIT 1")+"/verify", "{}")
			r.Refund("rest", "")
			r.State("Refunded")
			r.Count("credit back on the account", 1, "account_credit WHERE balance = 9000 AND store_id = "+q(r.Store))
			r.Want(1, 3)
		}},
		{Name: "refunds/goods bought with store credit alone", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{})
			r.Mask(`("requestDigest": ?")[0-9a-f]{64}`, "$1<digest>") // it hashes the redemption's id; the next story pins it
			r.Priced(9000)
			r.Charge("k")
			r.State("Paid")
			r.Refund("lines", r.lines(1, "")) // no cash in them
			r.Refund("a", r.lines(1, "")+`,"creditMerchandiseReturn":true`)
			r.Refund("a", r.lines(1, "")+`,"creditMerchandiseReturn":true`)
			r.Refund("b", r.lines(2, "")+`,"creditMerchandiseReturn":true`)
			r.Refund("c", fmt.Sprintf(`,"lines":[{"orderLineId":"%s","quantity":1},{"orderLineId":"%s","quantity":1}],"creditMerchandiseReturn":true`, r.line(0), r.line(1)))
			r.Refund("shipping", "")
			r.Want(1, 1)
		}},
		{Name: "refunds/priced order redeemed before", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Priced(1500)
			r.SQL(`UPDATE payment SET amount = (SELECT grand_total FROM "order" o WHERE o.id = order_id) WHERE store_id = ` + q(r.Store))
			r.SQL(`UPDATE account_credit_transaction t SET kind = 'REDEEM', status = 'POSTED', delta = -amount, balance_after = 7500, allocation = '{}',
				operational_allocation = (SELECT o.pricing_snapshot->'selectedCredit'->'allocation' FROM "order" o WHERE o.id = t.order_id) WHERE store_id = ` + q(r.Store))
			r.SQL("UPDATE account_credit SET balance = 7500 WHERE store_id = " + q(r.Store))
			r.Refund("a", r.lines(1, ""))
			r.Refund("money only", `,"amount":100`)
			r.Refund("rest", "")
			r.Refund("rest of it", `,"amount":100,"restock":true`)
			r.Want(0, 3)
		}},
		{Name: "refunds/store credit history is broken", Case: "credit restoration", Run: func(r *R) {
			r.Seed(seed{paid: "nmi", lineMeta: `{"vendure":{"quantity":2,"placedQuantity":2,"listPrice":2000,"listPriceIncludesTax":true,"adjustments":[],"taxLines":[]}}`})
			r.credited(500, 300, 200)
			r.SQL(`UPDATE account_credit_transaction SET operational_allocation = '{"` + r.line(0) + `":[1,1]}' WHERE store_id = ` + q(r.Store))
			r.Refund("lines", r.lines(1, ""))
			r.Refund("money only", `,"amount":100`)
			r.Want(0, 1)
		}},
	}
}

func disputeStories() []Scenario {
	return []Scenario{
		{Name: "disputes/stripe", Case: "dispute and chargeback incl. #395 auto-cancel", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			d := `{"id":"dp_1","amount":6500,"reason":"fraudulent","status":"needs_response","payment_intent":"pi_seed"}`
			r.Hook("evt_1", "charge.dispute.created", d)
			r.Hook("evt_2", "charge.dispute.created", d)
			r.Hook("evt_3", "charge.dispute.created", `{"id":"dp_2","amount":10,"reason":"general","status":"needs_response","payment_intent":{"id":"pi_seed"}}`)
			r.State("Paid")
			r.Admin("list", "GET", "/disputes", "")
			r.Admin("list nmi", "GET", "/disputes?provider=nmi", "")
			r.Admin("list bad", "GET", "/disputes?provider=odd", "")
		}},
		{Name: "disputes/nmi cancels an open order", Case: "dispute and chargeback incl. #395 auto-cancel", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.SQL("INSERT INTO order_reservation (id, store_id, order_id, kind, owner_key) VALUES (" + q(ID(90, r.N)) + "," + q(r.Store) + "," + q(ID(6, r.N)) + ",'credit','alpha')")
			r.Chargeback("b1", "nmi_seed", "acct", nmiSigningKey, time.Now())
			r.State("Cancelled")
			r.Chargeback("b1", "nmi_seed", "acct", nmiSigningKey, time.Now())
			r.Chargeback("b2", "nmi_seed", "acct", nmiSigningKey, time.Now())
			r.Admin("list", "GET", "/disputes?provider=nmi", "")
			r.Want(0, 0)
		}},
		{Name: "disputes/nmi leaves a shipped order", Case: "dispute and chargeback incl. #395 auto-cancel", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.SQL("INSERT INTO fulfillment (id, store_id, order_id, state) VALUES (" + q(ID(91, r.N)) + "," + q(r.Store) + "," + q(ID(6, r.N)) + ",'Pending')")
			r.Chargeback("b1", "nmi_seed", "acct", nmiSigningKey, time.Now())
			r.State("Paid")
		}},
		{Name: "disputes/nmi other states", Case: "dispute and chargeback incl. #395 auto-cancel", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Order("state = 'PartiallyRefunded'")
			r.Chargeback("b1", "nmi_seed", "acct", nmiSigningKey, time.Now())
			r.State("PartiallyRefunded")
		}},
		{Name: "disputes/nmi signatures", Case: "bad/stale signatures", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Chargeback("b1", "nmi_seed", "acct", "wrong", time.Now())
			r.Chargeback("b1", "nmi_seed", "acct", nmiSigningKey, time.Now().Add(-6*time.Minute))
			r.Chargeback("b1", "nmi_seed", "gone", nmiSigningKey, time.Now())
			r.Chargeback("b1", "nmi_seed", "livea", nmiSigningKey+"-live", time.Now()) // another account owns that payment
			r.State("Paid")
			body := `{"event_type":"other"}`
			stamp := fmt.Sprint(time.Now().Unix())
			h := func(b string) Header {
				return Header{"Webhook-Signature": "t=" + stamp + ",s=" + sign(nmiSigningKey, stamp, b)}
			}
			r.Do("other event", "POST", "/v1/webhooks/nmi/"+r.Store+"/acct", body, h(body))
			r.Do("not json", "POST", "/v1/webhooks/nmi/"+r.Store+"/acct", "{", h("{"))
			bad := `{"event_body":{"chargebacks":[{"id":true}]}}`
			r.Do("not an event", "POST", "/v1/webhooks/nmi/"+r.Store+"/acct", bad, h(bad))
			r.Do("no store", "POST", "/v1/webhooks/nmi/x/acct", body, h(body))
			big := strings.Repeat("x", 300<<10)
			r.Do("too large", "POST", "/v1/webhooks/nmi/"+r.Store+"/acct", big, h(big))
		}},
		{Name: "disputes/nmi account unreadable", Case: "outage 503 (#489)", Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.storeSecret("nmi", "test", "securityKey", "synthetic")
			r.storeSecret("nmi", "test", "privateKey", "db-signing")
			r.SQL("UPDATE payment SET gateway_account = 'db' WHERE store_id = " + q(r.Store))
			r.SQL("UPDATE store_secret SET ciphertext = 'AAAA' || ciphertext WHERE field = 'privateKey' AND store_id = " + q(r.Store))
			r.Chargeback("b1", "nmi_seed", "db", "db-signing", time.Now())
			r.State("Paid")
			r.SQL("UPDATE store_secret SET ciphertext = substr(ciphertext, 5) WHERE field = 'privateKey' AND store_id = " + q(r.Store))
			r.Chargeback("b1", "nmi_seed", "db", "db-signing", time.Now())
			r.State("Cancelled")
		}},
	}
}

func adminStories() []Scenario {
	return []Scenario{
		{Name: "payments/reconciliation page", Case: "input", Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			store, order := q(r.Store), q(ID(6, r.N))
			r.SQL("INSERT INTO gateway_event (id, store_id, method, account_id, mode, event_id, event_type, provider_ref, status, details) VALUES (" + q(ID(92, r.N)) + "," + store + `,'stripe','stripe','test','e','t','p','manual','{"b":1,"a":"é"}')`)
			r.SQL("INSERT INTO order_reservation (id, store_id, order_id, kind, owner_key) VALUES (" + q(ID(93, r.N)) + "," + store + "," + order + ",'credit','k')")
			r.SQL(`INSERT INTO settlement_operation (id, store_id, operation_kind, operation_id) VALUES (` + q(ID(94, r.N)) + "," + store + ",'order_refunded'," + order + ")")
			r.SQL(`INSERT INTO order_pending_effect (id, store_id, operation_kind, operation_id, effect_kind, payload, status, last_error, first_failed_at) VALUES (` + q(ID(95, r.N)) + "," + store + ",'order_refunded'," + order +
				`,'entitlement_reversal','{"orderId":"x"}','terminal','boom', now())`)
			r.SQL("INSERT INTO financial_payment_archive (id, store_id, source_key, source_id, source_digest, import_currency_context, source_record, amount, source_refunds) VALUES (" + q(ID(89, r.N)) + "," + store + ",'dd','1','d','USD','{}',5,'{a,b}')")
			r.Admin("list", "GET", "/payment-reconciliation", "")
			r.Admin("archives", "GET", "/payment-archives?limit=1", "")
			r.Admin("archives bad", "GET", "/payment-archives?limit=0", "")
			r.Do("no permission", "GET", "/v1/admin/payment-reconciliation", "", Header{"Authorization": "Bearer " + staffToken})
			override := "/payment-reconciliation/reservations/" + ID(93, r.N) + "/override-release"
			r.Admin("override too short", "POST", override, `{"reason":"because"}`)
			r.Admin("override a paid order", "POST", override, `{"reason":"provider is gone for good"}`)
			r.Order("state = 'Cancelled'")
			r.Admin("override", "POST", override, `{"reason":" provider is gone for good "}`)
			r.Admin("override again", "POST", override, `{"reason":"provider is gone for good"}`)
			r.Admin("override nothing", "POST", "/payment-reconciliation/reservations/"+ID(88, r.N)+"/override-release", `{"reason":"provider is gone for good"}`)
			r.Admin("event retry", "POST", "/payment-reconciliation/events/"+ID(92, r.N)+"/retry", "")
			r.Admin("event retry again", "POST", "/payment-reconciliation/events/"+ID(92, r.N)+"/retry", "")
			r.Admin("effect retry", "POST", "/payment-reconciliation/effects/"+ID(95, r.N)+"/retry", "")
			r.Admin("effect retry again", "POST", "/payment-reconciliation/effects/"+ID(95, r.N)+"/retry", "")
			r.Admin("effect bad id", "POST", "/payment-reconciliation/effects/x/retry", "")
			r.Admin("approve", "POST", "/payment-reconciliation/effects/"+ID(95, r.N)+"/approve-issuance", "")
			r.Admin("approve nothing", "POST", "/payment-reconciliation/effects/"+ID(87, r.N)+"/approve-issuance", "")
			r.Admin("verify nothing", "POST", "/payment-reconciliation/"+ID(86, r.N)+"/verify", "{}")
			r.Admin("reconcile nothing", "POST", "/payment-reconciliation/orders/NOPE/stripe-reconcile", "")
		}},
		{Name: "payments/verify what cannot be", Case: "input", Run: func(r *R) {
			r.Seed(seed{})
			r.Intent()
			r.AdminVerify("intent")
			r.Admin("bad body", "POST", "/payment-reconciliation/"+r.Attempt("intent")+"/verify", `{"x":1}`)
			r.Admin("bind to stripe", "POST", "/payment-reconciliation/"+r.Attempt("intent")+"/verify", `{"providerRef":"x"}`)
		}},
	}
}

// differences are the places where the Go engine does something else on purpose.
func differences() []Scenario {
	return []Scenario{
		{Name: "refunds/lookup reads every page", Case: "Stripe refund lookup follows has_more", GoOnly: true, Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().PageSize(2)
			for i := range 5 {
				r.Fake().AddRefund(fmt.Sprintf("re_old_%d", i), "pi_seed", 10, "failed", nil)
			}
			r.Fake().Fail("stripe POST /v1/refunds", DropAfter, 2)
			r.Refund("k", r.lines(1, ""))
			r.State("Paid")
			r.Fake().Fail("starting_after=re_old_3", DropBefore, 1)
			r.AdminVerify("refund") // a page that cannot be read is not "no refund"
			r.State("Paid")
			r.AdminVerify("refund")
			r.State("PartiallyRefunded")
			r.Want(0, 1)
		}},
		{Name: "payments/looked-up duplicate keeps no billing details", Case: "stored charge", GoOnly: true, Run: func(r *R) {
			r.Seed(seed{paid: "nmi"})
			r.Fake().Add(Intent{ID: "pi_dup", Amount: 6500, Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
			r.Refresh()
			r.Count("duplicate with a charge id", 1, `payment WHERE metadata->>'latest_charge' = 'ch_pi_dup' AND metadata ? 'duplicate' AND store_id = `+q(r.Store))
		}},
		{Name: "payments/lookup answered with nothing", Case: "unreadable Stripe answer (#488)", GoOnly: true, Run: func(r *R) {
			r.Seed(seed{})
			id := r.Intent()
			r.Confirm(id)
			r.Fake().Fail("stripe GET", EmptyObject, 1)
			r.Admin("reconcile", "POST", "/payment-reconciliation/orders/"+r.Code+"/stripe-reconcile", "")
			r.Count("untouched open attempt", 1, "payment_attempt WHERE status = 'open' AND provider_observed_at IS NULL AND store_id = "+q(r.Store))
			r.Refresh()
			r.State("Paid")
		}},
		{Name: "payments/sezzle without an account", Case: "input", GoOnly: true, Run: func(r *R) {
			r.Seed(seed{config: `{"payments":{"sezzle":true}}`})
			got := r.shop("sezzle", "/gateway-payment", `{"method":"sezzle"}`, Header{"Idempotency-Key": "k"})
			if got.Status != 503 {
				r.fail("sezzle answered %d", got.Status)
			}
			r.Count("attempts", 0, "payment_attempt WHERE store_id = "+q(r.Store))
			r.Want(0, 0)
		}},
	}
}

// moreDifferences stands last: a story's number is part of what was recorded.
func moreDifferences() []Scenario {
	return []Scenario{
		{Name: "webhooks/two refunds of one amount", Case: "dashboard refund beside one under way", GoOnly: true, Run: func(r *R) {
			r.Seed(seed{paid: "stripe"})
			r.Fake().Fail("stripe POST /v1/refunds", DropAfter, 2)
			r.Refund("k", `,"amount":1000`)
			r.Fake().AddRefund("re_dash", "pi_seed", 1000, "succeeded", nil)
			r.Hook("evt_1", "refund.created", r.RefundEvent(1)) // it takes the place of the one whose answer was lost
			r.Hook("evt_2", "refund.created", r.RefundEvent(0))
			r.Hook("evt_3", "refund.updated", r.RefundEvent(0))
			r.Count("both refunds", 2, "refund WHERE state = 'Settled' AND amount = 1000 AND provider_ref IS NOT NULL AND store_id = "+q(r.Store))
			r.State("PartiallyRefunded")
			r.Want(0, 1)
		}},
		{Name: "refunds/a second attempt under way is not asked again", Case: "commit repeated after a retry", GoOnly: true, Run: func(r *R) {
			r.paidOrder("stripe", true)
			r.Fake().Fail("stripe POST /v1/refunds", Refused, 1)
			r.edit("e", r.line(0), 1, back)
			r.Fake().Fail("stripe POST /v1/refunds", Pending, 1)
			r.retryEdit("retry")
			r.commit("commit again")
			r.retryEdit("retry")
			r.Count("refunds asked for", 2, "refund WHERE store_id = "+q(r.Store))
			r.Fake().SetRefund(1, "succeeded")
			r.Hook("evt_1", "refund.updated", r.RefundEvent(1))
			r.quantity(r.line(0), 1)
			r.Want(1, 1)
		}},
	}
}

// declinedReturn checks that the customer is told of a declined return once, in the words of staff (#664). The recorded engine told
// nobody and kept no reason, so both are then taken out of the comparison.
func (r *R) declinedReturn(id, reason string) {
	from := "email_outbox WHERE kind = 'return_declined' AND store_id = " + q(r.Store)
	r.Count("declined return mails", 1, from)
	text := r.Value("SELECT recipient || E'\\n' || (payload->>'subject') || E'\\n' || (payload->>'text') FROM " + from)
	for _, want := range []string{"@", "Your return request for order " + r.Code, "1 × ", reason, "/orders/" + r.Code} {
		if !strings.Contains(text, want) {
			r.fail("the mail about a declined return does not say %q:\n%s", want, text)
		}
	}
	if strings.Contains(r.Value("SELECT payload->>'html' FROM "+from), "<outside>") {
		r.fail("the words of staff stand in the mail as markup")
	}
	log := "audit_log WHERE action = 'reject' AND entity_id = " + q(id)
	if got := r.Value("SELECT data->>'reason' FROM " + log); got != reason {
		r.fail("the log keeps %q as the reason", got)
	}
	r.SQL("DELETE FROM " + from)
	r.SQL("UPDATE audit_log SET data = NULL WHERE action = 'reject' AND entity_id = " + q(id))
}
