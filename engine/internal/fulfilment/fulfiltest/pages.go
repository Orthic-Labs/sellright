package fulfiltest

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/accounttest"
	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

// The order pages: the list, its tabs, one order, and a note on it.

func (s *shop) show(code string) accounttest.Response {
	return s.staff("GET", "/v1/admin/orders/"+code, nil)
}

func (s *shop) list(query string) accounttest.Response {
	return s.staff("GET", "/v1/admin/orders"+query, nil)
}

func pageList(r *R) {
	s := open(r, nil)
	s.stock(0, 30)
	codes := exported(s)
	s.shipments(codes)
	unpaid := s.order(false, item(plain, 1), item(short, 2))
	s.set(unpaid, `placed_at = '2026-03-20T00:00:00Z', shipping_address = '{"fullName": " Al%_ice ", "phone": "0999"}'`)
	never := s.order(false, item(plain, 1))
	s.set(never, "placed_at = NULL, created_at = '2026-03-21T23:59:59.999999Z', shipping_method_code = NULL")
	r.SQL("UPDATE order_line SET cancelled_qty = 1 WHERE id = '" + s.line(codes[1], plain) + "'")
	s.list("")
	for _, q := range []string{"state=Paid", "status=open", "status=completed", "status=cancelled", "status=archived", "status=active", "paymentStatus=paid", "paymentStatus=pending", "paymentStatus=balance_due", "paymentStatus=refunded",
		"fulfillmentStatus=unfulfilled", "fulfillmentStatus=partially_fulfilled", "fulfillmentStatus=fulfilled", "fulfillmentStatus=delivered", "preOrder=1", "preOrder=false", "excludeDemo=1", "trashed=1", "trashed=true", "trashed=0",
		"shippingMethod=ground", "shippingMethod=__none__", "shippingMethod=x", "from=2026-03-02&to=2026-03-04", "to=2026-03-01", "from=2026-03-21&to=2026-03-21", "from=2024-02-29", "q=tomer", "q=GUEST.", "q=" + codes[2], "q=%25_ice", "q=0999", "q=nobody",
		"pageSize=2", "pageSize=2&page=2", "pageSize=2&page=99", "page=%201%20", "q=e&pageSize=1&page=2", "q=e&page=99"} {
		s.list("?" + q)
	}
	for _, tab := range tabs() {
		s.list("?tab=" + tab)
		s.list("?pageSize=1&excludeDemo=1&tab=" + tab)
		s.list("?page=50&tab=" + tab)
		s.list("?q=guest&status=active&tab=" + tab)
	}
}

func tabs() []string {
	return []string{"tofulfil", "pre", "partial", "unpaid", "shipped", "refunded", "cancelled"}
}

// pageTabs makes orders in every state with units open, waiting, shipped and removed and with every kind of payment, and
// holds each tab's count against the rows it lists.
func pageTabs(r *R) {
	s := open(r, nil)
	s.stock(0, 500)
	lines := []string{"", "fulfilled_qty = 1", "fulfilled_qty = 2", "cancelled_qty = 1", "cancelled_qty = 2", "fulfilled_qty = 1, cancelled_qty = 1", "variant_id = '" + r.ID(4, 2) + "'", "variant_id = '" + r.ID(4, 2) + "', fulfilled_qty = 1", "variant_id = NULL"}
	n := 0
	for _, state := range []string{"PendingPayment", "Paid", "PartiallyRefunded", "Refunded", "Cancelled"} {
		for i, change := range lines {
			code := s.order(state != "PendingPayment" && i%4 != 3, item(plain, 2))
			s.set(code, "state = '"+state+"', created_at = '2026-03-01T00:00:00Z'::timestamptz + "+fmt.Sprint(n)+" * interval '1 hour'")
			if change != "" {
				r.SQL("UPDATE order_line SET " + change + " WHERE order_id = '" + s.id(code) + "'")
			}
			switch n % 9 {
			case 1:
				r.Insert("payment", M{"id": r.ID(20, n), "order_id": s.id(code), "amount": 5, "method": "nmi", "state": "Declined", "created_at": old})
			case 2:
				r.Insert("payment", M{"id": r.ID(20, n), "order_id": s.id(code), "amount": 5, "method": "nmi", "state": "Authorized", "created_at": "2126-01-01T00:00:00Z"})
			case 3:
				s.set(code, "is_demo = true")
			case 4:
				s.set(code, "deleted_at = '"+old+"'")
			case 5:
				s.set(code, "grand_total = grand_total + 100")
			case 6:
				s.set(code, "grand_total = grand_total + 100, "+unreconciled)
			case 7: // an edit gave money back, which is not owed again
				payment := r.Value("SELECT coalesce((SELECT id::text FROM payment WHERE order_id = '" + s.id(code) + "' LIMIT 1), '')")
				if payment != "" {
					r.Insert("refund", M{"id": r.ID(22, n), "order_id": s.id(code), "amount": 50, "state": "Settled", "payment_id": payment, "created_at": old, "metadata": M{"source": "order_edit"}})
				}
			case 8:
				r.SQL("UPDATE payment SET metadata = '{\"duplicate\": true}' WHERE order_id = '" + s.id(code) + "'")
			}
			n++
		}
	}
	for _, demo := range []string{"", "excludeDemo=1"} {
		counts := s.staff("GET", "/v1/admin/orders/tab-counts?"+demo, nil)
		for _, tab := range append(tabs(), "all") {
			q := "?pageSize=100&" + demo
			if tab != "all" {
				q += "&tab=" + tab
			}
			s.Note("%s: counted %v, listed %v", tab, counts.JSON[tab], s.list(q).JSON["total"])
		}
	}
}

func pageOrder(r *R) {
	s := open(r, nil)
	s.stock(0, 100)
	id := r.Customer(1, M{"first_name": "Cus", "last_name": "Tomer", "phone": "0123"})
	agent := r.Agent(5, "staff")
	both := func(code string) {
		s.show(code)
		r.Do(Req{Method: "GET", Path: "/v1/admin/orders/" + code, As: agent})
	}
	r.SQL(`UPDATE product_variant SET metafields = '{"shipDateLabel": " May "}' WHERE id IN ('` + r.ID(4, 2) + `', '` + r.ID(4, 0) + `')`)
	for i, enabled := range []bool{true, false, true} {
		r.Insert("location", M{"id": r.ID(16, i), "name": fmt.Sprint("Place ", i), "code": fmt.Sprint("p", i), "enabled": enabled, "is_default": i == 2, "created_at": old})
	}

	a := s.order(true, item(plain, 3), item(short, 3), item(waiting, 1), item(licence, 1))
	s.guest(a)
	s.set(a, `billing_address = '{"fullName": " Bill ", "phone": "777", "10": 1, "2": 1.50}'`)
	both(a)
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, plain), "quantity": 2}, {"orderLineId": s.line(a, licence), "quantity": 1}}, "trackingCode": "A1", "carrier": "UPS", "locationId": r.ID(16, 0)})
	s.staff("POST", order(a, "notes"), M{"note": "  Call <b>her</b>\n\"soon\" \U0001F600 "})
	s.staff("POST", order(a, "notes"), M{"note": strings.Repeat("é", 2000)})
	s.staff("POST", order("NONE", "notes"), M{"note": "x"})
	r.Do(Req{Method: "POST", Path: order(a, "notes"), Body: M{"note": "from an agent"}, As: agent})
	both(a)

	// The lines follow the saved prices, whatever was written to them since, and take their boxes with them.
	ids := []string{s.line(a, short), s.line(a, licence), s.line(a, plain)}
	s.set(a, `pricing_snapshot = '{"lines": [{"orderLineId": "`+ids[0]+`"}, {"orderLineId": "`+ids[1]+`"}, {"orderLineId": "`+ids[2]+`"}]}'`)
	s.show(a)
	s.staff("GET", order(a, "invoice"), nil)
	s.set(a, `pricing_snapshot = '{"lines": [{"orderLineId": "`+ids[0]+`"}], "capture": {"lines": [{"id": "`+ids[2]+`"}, {"id": "`+ids[0]+`"}]}}'`)
	s.show(a)
	s.staff("GET", order(a, "packing-slip"), nil)
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, plain), "quantity": 1}}, "trackingCode": "A2"}) // the mail lists them so too

	b := s.order(true, item(plain, 3), item(knifeTwo, 2))
	s.set(b, "customer_id = '"+id+`', metadata = '{"attribution": {"utm_source": " mail ", "utm_term": "", "oppref": 5, "other": "x", "utm_campaign": "a\u0001"}, "contact": {"email": " "}}', shipping_address = NULL, placed_at = NULL, shipping_override = true`)
	r.SQL("UPDATE order_line SET cancelled_qty = 2, edit_removed_qty = 1, product_name = NULL, metadata = '{\"backorder\": true, \"shipLabel\": \" soon \"}' WHERE id = '" + s.line(b, plain) + "'")
	r.SQL("UPDATE order_line SET variant_id = NULL, metadata = '{\"backorder\": \"true\", \"shipLabel\": \"x\"}' WHERE id = '" + s.line(b, knifeTwo) + "'")
	for i, at := range []string{"2026-01-03T00:00:00Z", old} {
		r.Insert("order_adjustment", M{"id": r.ID(17, i), "order_id": s.id(b), "label": fmt.Sprint("Fee ", i), "amount": 300 - 500*i, "created_at": at})
	}
	for i, action := range []string{"note", "edit", "edit_address", "record_payment", "edit_refund", "refund", "fulfill", "tracking_import", "cancel", "nmi_chargeback_note"} {
		r.Insert("audit_log", M{"id": r.ID(31, i), "actor": nil, "entity": "order", "entity_id": s.id(b), "action": action, "from_state": "Paid", "data": M{"b": 1.50, "a": []int{i}, "secret": action}, "at": fmt.Sprintf("2026-02-01T00:00:%02dZ", i)})
	}
	r.Insert("audit_log", M{"id": r.ID(31, 20), "entity": "order", "entity_id": s.id(b), "action": "note", "at": "2026-02-01T00:00:59Z"})
	for i, state := range []string{"Declined", "Authorized", "Pending", "Failed"} {
		r.Insert("payment", M{"id": r.ID(20, i), "order_id": s.id(b), "amount": 1 + i, "method": "nmi", "state": state, "provider_ref": "p" + state, "created_at": fmt.Sprintf("2026-02-01T00:00:%02dZ", i)})
	}
	both(b)
	r.SQL(`INSERT INTO audit_log (store_id, entity, entity_id, action, actor, at) SELECT '` + r.Store + `', 'order', '` + s.id(b) + `', 'x' || n, 'y', '2026-03-01T00:00:00Z'::timestamptz + n * interval '1 second' FROM generate_series(1, 60) n`)
	s.show(b) // the newest fifty only

	for i, change := range []string{unreconciled, "grand_total = grand_total + 500", "grand_total = 0", "state = 'Cancelled'", "deleted_at = '" + old + "'", "metadata = '[]', shipping_address = '\"x\"', billing_address = '[1]'", "is_demo = true, currency = 'JPY'"} {
		c := s.order(i%3 != 2, item(plain, 1))
		s.set(c, change)
		both(c)
	}
}

// refund asks for one. The orders of these stories are paid by hand, so the refund settles at once.
func (s *shop) refund(code, key string, body M) {
	body["idempotencyKey"] = key
	s.staff("POST", order(code, "refund"), body)
	s.show(code)
}

func pageRefunds(r *R) {
	s := open(r, nil)
	a := s.order(true, item(plain, 3), item(knifeTwo, 2), item(licence, 1))
	r.SQL("UPDATE order_line SET line_total = 1001 WHERE id = '" + s.line(a, plain) + "'") // three units that do not divide
	s.show(a)
	line := func(sku string, n int, restock bool) M {
		return M{"orderLineId": s.line(a, sku), "quantity": n, "restock": restock}
	}
	s.refund(a, "one", M{"lines": []M{line(knifeTwo, 1, true), line(plain, 1, false)}, "shippingAmount": 100, "reason": "torn"})
	s.staff("POST", order(a, "fulfill"), M{})
	s.refund(a, "two", M{"lines": []M{line(plain, 1, true)}})
	payment := r.Value("SELECT id::text FROM payment WHERE order_id = '" + s.id(a) + "' LIMIT 1")
	r.Insert("refund", M{"id": r.ID(22, 0), "order_id": s.id(a), "amount": 5, "state": "Failed", "payment_id": payment, "created_at": old,
		"metadata": M{"creditRestoration": M{"state": "posted", "amount": 7, "errorCode": "no"}, "stockEffects": M{"state": "pending", "requestDigest": "d", "reason": "Bad Reason"}, "merchandiseCompletion": M{"state": "incomplete", "reason": "why_not"}}})
	r.Insert("refund_line", M{"id": r.ID(22, 1), "refund_id": r.ID(22, 0), "order_line_id": s.line(a, knifeTwo), "quantity": 1, "amount": 5}) // it failed, so it holds nothing
	r.Insert("refund", M{"id": r.ID(22, 2), "order_id": s.id(a), "amount": 6, "state": "Pending", "payment_id": payment, "created_at": "2026-01-04T00:00:00Z", "metadata": M{"source": "order_edit"}})
	r.Insert("refund_line", M{"id": r.ID(22, 3), "refund_id": r.ID(22, 2), "order_line_id": s.line(a, licence), "quantity": 1, "amount": 6}) // units an edit removed
	s.show(a)
	s.refund(a, "rest", M{})

	// An import keeps what was paid per unit on the line, with the quantity first placed.
	b := s.order(true, item(plain, 2), item(knifeTwo, 1))
	fact := func(sku string, v M) {
		j, _ := json.Marshal(M{"vendure": v})
		r.SQL("UPDATE order_line SET metadata = '" + string(j) + "' WHERE id = '" + s.line(b, sku) + "'")
	}
	fact(plain, M{"quantity": 2, "placedQuantity": 4, "listPrice": 999, "listPriceIncludesTax": false, "adjustments": []M{{"amount": -100}}, "taxLines": []M{{"taxRate": 8.25}}})
	s.show(b)
	fact(knifeTwo, M{"quantity": 1}) // incomplete: nothing on the order is quoted
	s.show(b)
}

// pageCredit: an order paid in part with store credit, before and after refunds, and with its proof broken.
func pageCredit(r *R) {
	s := open(r, nil)
	code := s.order(true, item(plain, 2), item(knifeTwo, 1))
	o := s.id(code)
	ids := map[string]string{"a": s.line(code, plain), "b": s.line(code, knifeTwo)}
	name := "CREDIT"
	in := money.StackInput{Phase: "ArrangingPayment", Currency: "USD", Shipping: 500, CouponCodes: []string{name},
		Promotions:    []money.ResolvedPromotion{{ID: r.ID(40, 0), Code: &name, Kind: "account_credit", Scope: "order", Conditions: json.RawMessage("null"), Credit: &money.CreditBudget{AccountID: r.ID(41, 0), AvailableCents: 1501}}},
		CouponContext: money.StackCouponContext{ActiveVerifications: []string{}, Items: []money.CouponItem{}},
		Lines:         []money.StackLine{{Key: "a", Quantity: 2, PlacedQuantity: 2, UnitListPrice: 1000}, {Key: "b", Quantity: 1, PlacedQuantity: 1, UnitListPrice: 1200}}}
	out := must(money.CalculatePromotionStack(in))
	snapshot := must(json.Marshal(must(money.BuildOrderPricingSnapshot(in, out, ids))))
	for i, k := range []string{"a", "b"} {
		l := out.Lines[i]
		r.SQL(fmt.Sprintf("UPDATE order_line SET line_subtotal = %d, line_discount = %d, line_total = %d WHERE id = '%s'", l.LineSubtotal, l.LineDiscount, l.LineTotal, ids[k]))
	}
	r.Insert("promotion", M{"id": r.ID(40, 0), "code": name, "type": "account_credit", "value": 0, "discount_scope": "order", "stack_order": 1})
	r.Insert("account_credit", M{"id": r.ID(41, 0), "promotion_id": r.ID(40, 0), "currency": "USD", "email_normalized": "buyer@example.com", "issuance_key": "k", "initial_amount": 9000, "balance": 7499})
	s.set(code, fmt.Sprintf("subtotal = %d, discount_total = %d, shipping_total = %d, tax_total = %d, grand_total = %d, promotion_id = '%s', coupon_codes = '{CREDIT}', pricing_snapshot = '%s'",
		out.Subtotal, out.DiscountTotal, out.ShippingTotal, out.TaxTotal, out.GrandTotal, r.ID(40, 0), snapshot))
	r.SQL("UPDATE payment SET amount = (SELECT grand_total FROM \"order\" WHERE id = order_id) WHERE order_id = '" + o + "'")
	s.show(code) // no redemption stands behind the snapshot
	r.Insert("account_credit_transaction", M{"id": r.ID(42, 0), "account_credit_id": r.ID(41, 0), "kind": "REDEEM", "status": "POSTED", "amount": 1501, "delta": -1501, "balance_after": 7499, "idempotency_key": "x", "order_id": o,
		"order_code": code, "allocation": M{}})
	r.SQL("UPDATE account_credit_transaction t SET operational_allocation = (SELECT o.pricing_snapshot->'selectedCredit'->'allocation' FROM \"order\" o WHERE o.id = t.order_id) WHERE id = '" + r.ID(42, 0) + "'")
	s.show(code)
	s.refund(code, "a", M{"lines": []M{{"orderLineId": ids["a"], "quantity": 1}}, "restock": true})
	s.refund(code, "b", M{"lines": []M{{"orderLineId": ids["b"], "quantity": 1}}})
	r.SQL(`UPDATE account_credit_transaction SET operational_allocation = '{"` + ids["a"] + `": [1, 1]}' WHERE id = '` + r.ID(42, 0) + `'`)
	s.show(code)
}
