package paytest

import "fmt"

// These stories join order edits, payments and refunds. An edit moves money in one of two orders. On most orders it is
// live at once and the money follows. On an order paid with store credit it is only prepared, and goes live when its money
// has moved; a crash between the two must lose neither.

// edit previews a new quantity for a line and commits it. settlement says what happens to the difference.
func (r *R) edit(key string, line string, quantity int, settlement string) Response {
	r.preview(key, line, quantity, settlement)
	return r.commit("commit")
}

// preview only prepares the commit, for a crash: Crash kills the engine of one request.
func (r *R) preview(key string, line string, quantity int, settlement string) {
	r.Mask(`\b[0-9a-f]{64}\b`, "<digest>") // over ids and times the database made up
	r.orderLines()
	ops := fmt.Sprintf(`[{"op":"set_quantity","lineId":%q,"quantity":%d}]`, line, quantity)
	p := r.Admin("preview", "POST", "/orders/"+r.Code+"/edit/preview", `{"ops":`+ops+`}`)
	balance, _ := p.JSON["balance"].(map[string]any)
	total, _ := balance["newGrandTotal"].(float64)
	r.committed = fmt.Sprintf(`{"ops":%s,"idempotencyKey":%q,"expectedGrandTotal":%d,"previewAcceptanceHash":%q,"notifyCustomer":false,"settlement":%s}`, ops, key, int64(total), p.JSON["previewAcceptanceHash"], settlement)
}

// shipping gives the store the method the order was placed with; an edit prices the order's shipping again from it.
func (r *R) shipping() {
	r.SQL("INSERT INTO shipping_method (id, store_id, code, name, calculator) VALUES (" + q(ID(8, r.N)) + "," + q(r.Store) + `,'std','Standard','{"flat":500}')`)
}

// commit sends the last edit, again.
func (r *R) commit(label string) Response {
	return r.Admin(label, "POST", "/orders/"+r.Code+"/edit/commit", r.committed)
}

func (r *R) retryEdit(action string) Response {
	id := r.Value("SELECT id::text FROM order_edit WHERE store_id = " + q(r.Store) + " ORDER BY created_at DESC LIMIT 1")
	return r.Admin("edit refund: "+action, "POST", "/orders/"+r.Code+"/edit/"+id+"/refund", `{"action":"`+action+`"}`)
}

// quantity states what the edited line holds now.
func (r *R) quantity(line string, want int) {
	if got := r.Value("SELECT (quantity - edit_removed_qty)::text FROM order_line WHERE id = " + q(line)); got != fmt.Sprint(want) {
		r.fail("the line has %s units, want %d", got, want)
	}
}

// paidOrder is an order with stored prices, paid through method. With credit, 6 dollars of it came from store credit.
func (r *R) paidOrder(method string, credit bool) {
	r.Seed(seed{columns: "shipping_method_code = 'std'"})
	r.shipping()
	if credit {
		r.Priced(600)
	} else {
		r.Priced(0)
	}
	if method == "nmi" {
		r.Charge("placed")
	} else {
		id := r.Intent()
		r.Confirm(id)
		r.Pay(id, nil)
	}
	r.State("Paid")
}

func timing(credit bool) string {
	if credit {
		return "prepared"
	}
	return "live at once"
}

const (
	back   = `{"type":"refund_now"}`
	unpaid = `{"type":"leave_due"}`
)

func editStories() []Scenario {
	var out []Scenario
	add := func(name, about string, run func(*R)) {
		out = append(out, Scenario{Name: name, Case: about, Run: run})
	}
	for _, credit := range []bool{false, true} {
		kind := timing(credit)
		// waiting is how many units the line has while the money is still on its way.
		waiting := func(live, prepared int) int {
			if credit {
				return prepared
			}
			return live
		}
		for _, method := range []string{"stripe", "nmi"} {
			refund := "stripe POST /v1/refunds"
			if method == "nmi" {
				refund = "nmi refund"
			}
			add("refunds/edit gives money back, "+method+", "+kind, "edit that needs a refund", func(r *R) {
				r.paidOrder(method, credit)
				r.edit("e", r.line(0), 1, back)
				r.quantity(r.line(0), 1)
				r.commit("commit again")
				r.retryEdit("retry") // there is nothing to retry
				r.Want(1, 1)
			})
			add("refunds/edit refund answer lost, "+method+", "+kind, "provider timeout during an edit refund", func(r *R) {
				r.paidOrder(method, credit)
				r.Fake().Fail(refund, DropAfter, 2)
				r.edit("e", r.line(0), 1, back)
				r.quantity(r.line(0), waiting(1, 2))
				if credit {
					r.Refund("meanwhile", r.lines(1, "")) // refused: the prepared edit comes first
				}
				r.AdminVerify("refund")
				r.quantity(r.line(0), 1)
				r.commit("commit again")
				r.Want(1, 1)
			})
			add("refunds/edit refund never arrived, "+method+", "+kind, "provider timeout during an edit refund", func(r *R) {
				r.paidOrder(method, credit)
				r.Fake().Fail(refund, DropBefore, 2)
				r.edit("e", r.line(0), 1, back)
				r.AdminVerify("refund")
				r.commit("commit again") // looked at, never sent again
				r.retryEdit("retry")
				r.retryEdit("credit")
				r.quantity(r.line(0), waiting(1, 2))
				r.Want(1, 0)
			})
			add("refunds/crash after the edit's refund, "+method+", "+kind, "crash between money and activation", func(r *R) {
				r.paidOrder(method, credit)
				r.preview("e", r.line(0), 1, back)
				r.Crash(refund, HoldAfter, func() { r.commit("commit") })
				r.quantity(r.line(0), waiting(1, 2))
				r.AdminVerify("refund")
				r.quantity(r.line(0), 1)
				r.commit("commit again")
				r.Want(1, 1)
			})
			add("refunds/crash before the edit's refund, "+method+", "+kind, "crash between money and activation", func(r *R) {
				r.paidOrder(method, credit)
				r.preview("e", r.line(0), 1, back)
				r.Crash(refund, HoldBefore, func() { r.commit("commit") })
				r.quantity(r.line(0), waiting(1, 2))
				r.AdminVerify("refund")
				r.commit("commit again")
				r.quantity(r.line(0), waiting(1, 2))
				r.Want(1, 0)
			})
		}
		add("refunds/edit refund fails, then succeeds, "+kind, "refund fails then succeeds", func(r *R) {
			r.paidOrder("stripe", credit)
			r.Fake().Fail("stripe POST /v1/refunds", Refused, 1)
			r.edit("e", r.line(0), 1, back)
			r.quantity(r.line(0), waiting(1, 2))
			r.retryEdit("retry")
			r.quantity(r.line(0), 1)
			r.commit("commit again")
			r.retryEdit("retry")
			r.Want(1, 1)
		})
		add("refunds/edit refund fails and is left as credit, "+kind, "refund fails then succeeds", func(r *R) {
			r.paidOrder("stripe", credit)
			r.Fake().Fail("stripe POST /v1/refunds", Refused, 1)
			r.edit("e", r.line(0), 1, back)
			r.retryEdit("credit")
			r.quantity(r.line(0), 1)
			r.retryEdit("retry")
			r.Want(1, 0)
		})
		add("payments/edit costs more, stripe, "+kind, "edit that needs a payment", func(r *R) {
			r.paidOrder("stripe", credit)
			r.edit("e", r.line(0), 3, unpaid)
			r.quantity(r.line(0), waiting(3, 2))
			id := r.Intent()
			r.Confirm(id)
			r.Pay(id, nil)
			r.quantity(r.line(0), 3)
			r.Pay(id, nil)
			r.commit("commit again")
			r.State("Paid")
			r.Want(2, 0)
		})
		add("payments/edit costs more, nmi, "+kind, "edit that needs a payment", func(r *R) {
			r.paidOrder("nmi", credit)
			r.edit("e", r.line(0), 3, unpaid)
			r.quantity(r.line(0), waiting(3, 2))
			r.Charge("more")
			r.quantity(r.line(0), 3)
			r.Charge("more")
			r.commit("commit again")
			r.State("Paid")
			r.Want(2, 0)
		})
		add("payments/webhook, then browser, finish an edit, "+kind, "webhook and browser finishing the same edit payment", func(r *R) {
			r.paidOrder("stripe", credit)
			r.edit("e", r.line(0), 3, unpaid)
			id := r.Intent()
			r.Confirm(id)
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.quantity(r.line(0), 3)
			r.Pay(id, nil)
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.Refresh()
			r.Want(2, 0)
		})
		add("payments/webhook and browser finish an edit at once, "+kind, "webhook and browser finishing the same edit payment", func(r *R) {
			r.paidOrder("stripe", credit)
			r.edit("e", r.line(0), 3, unpaid)
			id := r.Intent()
			r.Confirm(id)
			event := r.IntentEvent(id)
			done := make(chan struct{})
			for i := range 4 {
				go func() {
					if i%2 == 0 {
						r.quietHook(fmt.Sprintf("evt_%d", i), "payment_intent.succeeded", event)
					} else {
						r.quietPay(id)
					}
					done <- struct{}{}
				}()
			}
			for range 4 {
				<-done
			}
			r.note("two events and two clicks")
			r.chance = true
			r.quantity(r.line(0), 3)
			r.Count("payments", 2, "payment WHERE state = 'Settled' AND store_id = "+q(r.Store))
			r.Count("edits", 1, "order_edit WHERE store_id = "+q(r.Store))
			r.Count("added units reserved", 1, "stock WHERE allocated = 3 AND variant_id = "+q(ID(20, r.N)))
			r.State("Paid")
			r.Want(2, 0)
		})
		add("payments/crash after the edit's payment, "+kind, "crash between money and activation", func(r *R) {
			r.paidOrder("nmi", credit)
			r.edit("e", r.line(0), 3, unpaid)
			r.Crash("nmi sale", HoldAfter, func() { r.Charge("more") })
			r.quantity(r.line(0), waiting(3, 2))
			r.Charge("more") // known, not charged again
			r.AdminVerify("charge")
			r.quantity(r.line(0), 3)
			r.commit("commit again")
			r.State("Paid")
			r.Want(2, 0)
		})
		add("payments/crash before the edit's payment, "+kind, "crash between money and activation", func(r *R) {
			r.paidOrder("nmi", credit)
			r.edit("e", r.line(0), 3, unpaid)
			r.Crash("nmi sale", HoldBefore, func() { r.Charge("more") })
			r.Charge("more")
			r.AdminVerify("charge")
			r.quantity(r.line(0), waiting(3, 2))
			r.Want(1, 0)
		})
		add("payments/crash while the browser confirms an edit, "+kind, "crash between money and activation", func(r *R) {
			r.paidOrder("stripe", credit)
			r.edit("e", r.line(0), 3, unpaid)
			id := r.Intent()
			r.Confirm(id)
			r.Crash("stripe GET /v1/payment_intents/"+id, HoldAfter, func() { r.Pay(id, nil) })
			r.quantity(r.line(0), waiting(3, 2))
			r.Hook("evt_1", "payment_intent.succeeded", r.IntentEvent(id))
			r.quantity(r.line(0), 3)
			r.Pay(id, nil)
			r.Want(2, 0)
		})
	}
	add("refunds/imported order paid with credit", "imported order paid with credit", func(r *R) {
		a, _ := r.imported("nmi")
		r.Mask(`\b[0-9a-f]{64}\b`, "<digest>")
		one := fmt.Sprintf(`,"lines":[{"orderLineId":%q,"quantity":1}]`, a)
		r.Refund("money", `,"amount":100`) // even this one first proves the import
		r.Count("anchored orders", 1, `"order" WHERE pricing_snapshot->>'kind' = 'vendure-retained-credit-v1' AND store_id = `+q(r.Store))
		r.Refund("a", one)
		r.Refund("a", one)
		r.Refund("rest", "")
		r.Want(0, 3)
	})
	add("refunds/imported order, answer lost", "imported order paid with credit", func(r *R) {
		a, _ := r.imported("stripe")
		r.Mask(`\b[0-9a-f]{64}\b`, "<digest>")
		r.Fake().Fail("stripe POST /v1/refunds", DropAfter, 2)
		r.Refund("a", fmt.Sprintf(`,"lines":[{"orderLineId":%q,"quantity":2}]`, a))
		r.AdminVerify("refund")
		r.Refund("a", fmt.Sprintf(`,"lines":[{"orderLineId":%q,"quantity":2}]`, a))
		r.Want(0, 1)
	})
	add("refunds/imported order whose proof fails", "imported order paid with credit", func(r *R) {
		a, _ := r.imported("nmi")
		r.SQL("UPDATE account_credit_transaction SET source_digest = repeat('0', 64) WHERE store_id = " + q(r.Store))
		r.Refund("a", fmt.Sprintf(`,"lines":[{"orderLineId":%q,"quantity":1}]`, a))
		r.Refund("money", `,"amount":100`)
		r.Want(0, 0)
	})
	for _, method := range []string{"stripe", "nmi"} {
		add("refunds/imported order is edited and refunded, "+method, "imported order paid with credit", func(r *R) {
			a, b := r.imported(method)
			r.edit("e", a, 1, back)
			r.quantity(a, 1)
			r.commit("commit again")
			r.Refund("b", fmt.Sprintf(`,"lines":[{"orderLineId":%q,"quantity":1}]`, b))
			r.Want(0, 2)
		})
	}
	add("payments/imported order costs more after an edit", "imported order paid with credit", func(r *R) {
		a, _ := r.imported("stripe")
		r.edit("e", a, 3, unpaid)
		r.quantity(a, 2)
		id := r.Intent()
		r.Confirm(id)
		r.Pay(id, nil)
		r.quantity(a, 3)
		r.Want(1, 0)
	})
	add("payments/requests without a body", "empty body (#506)", func(r *R) {
		r.Seed(seed{})
		order := "/v1/shop/orders/" + r.Code
		r.Do("pay", "POST", order+"/pay", "", Header{"X-Receipt-Token": receipt})
		r.Do("gateway payment", "POST", order+"/gateway-payment", "", Header{"X-Receipt-Token": receipt, "Idempotency-Key": "k"})
		r.Do("no key", "POST", order+"/gateway-payment", "", Header{"X-Receipt-Token": receipt})
		r.Do("intent", "POST", order+"/payment-intent", "", Header{"X-Receipt-Token": receipt})
		r.Do("refresh", "POST", order+"/payment/refresh", "", Header{"X-Receipt-Token": receipt})
		r.Admin("release", "POST", "/payment-reconciliation/reservations/"+ID(88, r.N)+"/override-release", "")
		r.Admin("verify", "POST", "/payment-reconciliation/"+r.Attempt("intent")+"/verify", "")
		r.Admin("reconcile", "POST", "/payment-reconciliation/orders/"+r.Code+"/stripe-reconcile", "")
		r.Do("webhook", "POST", "/v1/webhooks/stripe", "", nil)
		r.Do("a type and no body", "POST", order+"/pay", "", Header{"X-Receipt-Token": receipt, "Content-Type": "application/json"})
		r.Want(0, 0)
	})
	add("refunds/requests without a body", "empty body (#506)", func(r *R) {
		r.Seed(seed{paid: "stripe"})
		r.Mask(`\b[0-9a-f]{64}\b`, "<digest>")
		order := "/orders/" + r.Code
		r.Admin("refund", "POST", order+"/refund", "")
		r.Admin("open", "POST", order+"/returns", "")
		r.Admin("preview", "POST", order+"/edit/preview", "")
		r.Admin("commit", "POST", order+"/edit/commit", "")
		r.Admin("address", "PUT", order+"/address", "")
		r.Admin("edit refund", "POST", order+"/edit/"+ID(89, r.N)+"/refund", "")
		r.Want(0, 0)
		r.Admin("open", "POST", order+"/returns", fmt.Sprintf(`{"lines":[{"orderLineId":%q,"quantity":1}]}`, r.line(0)))
		id := r.Value("SELECT id::text FROM return_request WHERE store_id = " + q(r.Store))
		r.Admin("reject nothing", "POST", "/returns/"+ID(90, r.N)+"/reject", "")
		r.orderLines()
		r.Admin("approve", "POST", "/returns/"+id+"/approve", "") // approving is the decision; every field is optional
		r.Admin("approve again", "POST", "/returns/"+id+"/approve", "")
		r.State("PartiallyRefunded")
		r.Want(0, 1)
	})
	return out
}
