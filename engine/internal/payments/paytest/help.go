package paytest

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

func (r *R) note(s string) { r.log = append(r.log, entry{label: "note", text: s}); r.turn++ }

// quietHook and quietPay send without recording, for stories where the order of two answers is chance.
func (r *R) quietHook(eventID, kind, object string) {
	body := fmt.Sprintf(`{"id":"%s_%d","object":"event","type":"%s","data":{"object":%s}}`, eventID, r.N, kind, object)
	stamp := fmt.Sprint(time.Now().Unix())
	_, _, _ = r.send(context.Background(), "POST", "/v1/webhooks/stripe", body, Header{"Stripe-Signature": "t=" + stamp + ",v1=" + sign(webhookSecret, stamp, body)})
}

func (r *R) quietPay(intent string) {
	_, _, _ = r.send(context.Background(), "POST", "/v1/shop/orders/"+r.Code+"/pay", `{"method":"stripe","token":"`+intent+`"}`, Header{"X-Receipt-Token": receipt})
}

// storeSecret seals a credential the way the admin page does.
func (r *R) storeSecret(provider, mode, field, value string) {
	key, err := secrets.ParseKey(masterKey)
	if err != nil {
		r.fail("%v", err)
		return
	}
	e, err := key.Seal(value, "store:"+r.Store+":"+provider+":"+mode+":"+field)
	if err != nil {
		r.fail("%v", err)
		return
	}
	r.SQL(fmt.Sprintf("INSERT INTO store_secret (store_id, provider, mode, field, key_version, iv, ciphertext, auth_tag) VALUES (%s, %s, %s, %s, %d, %s, %s, %s)",
		q(r.Store), q(provider), q(mode), q(field), e.V, q(e.IV), q(e.CT), q(e.Tag)))
}

// lockOrder holds the order's row in an open transaction of the owner until unlockOrder.
func (r *R) lockOrder() {
	r.SQL("BEGIN")
	r.SQL(`SELECT id FROM "order" WHERE id = ` + q(ID(6, r.N)) + " FOR UPDATE")
}

func (r *R) unlockOrder() { r.SQL("ROLLBACK") }

// Priced gives the seeded order the pricing snapshot checkout stores, with credit cents of store credit held for it.
func (r *R) Priced(credit int64) {
	n := r.N
	in := money.StackInput{Phase: "ArrangingPayment", Currency: "USD", Shipping: 500, CouponCodes: []string{}, Promotions: []money.ResolvedPromotion{},
		CouponContext: money.StackCouponContext{ActiveVerifications: []string{}, Items: []money.CouponItem{}},
		Lines:         []money.StackLine{{Key: "a", Quantity: 2, PlacedQuantity: 2, UnitListPrice: 2500, TaxRateBps: 825}, {Key: "b", Quantity: 1, PlacedQuantity: 1, UnitListPrice: 1000, TaxRateBps: 825}}}
	if credit > 0 {
		code := "CREDIT"
		in.CouponCodes = []string{code}
		in.Promotions = []money.ResolvedPromotion{{ID: ID(40, n), Code: &code, Kind: "account_credit", Scope: "order", Conditions: json.RawMessage("null"),
			Credit: &money.CreditBudget{AccountID: ID(41, n), AvailableCents: credit}}}
	}
	out, err := money.CalculatePromotionStack(in)
	if err != nil {
		r.fail("pricing: %v", err)
		return
	}
	snapshot, err := money.BuildOrderPricingSnapshot(in, out, map[string]string{"a": r.line(0), "b": r.line(1)})
	if err != nil {
		r.fail("snapshot: %v", err)
		return
	}
	b, err := json.Marshal(snapshot)
	if err != nil {
		r.fail("%v", err)
		return
	}
	for i, l := range out.Lines {
		r.SQL(fmt.Sprintf("UPDATE order_line SET line_subtotal = %d, line_discount = %d, line_total = %d WHERE id = %s", l.LineSubtotal, l.LineDiscount, l.LineTotal, q(r.line(i))))
	}
	promotion := "NULL"
	if credit > 0 {
		promotion = q(ID(40, n))
		r.SQL("INSERT INTO promotion (id, store_id, code, type, value, discount_scope) VALUES (" + promotion + "," + q(r.Store) + ",'CREDIT','account_credit',0,'order')")
		r.SQL(fmt.Sprintf(`INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES (%s, %s, %s, 'USD', 'buyer@example.com', 'k', 9000, 9000)`,
			q(ID(41, n)), q(r.Store), promotion))
		r.SQL(fmt.Sprintf(`INSERT INTO account_credit_transaction (id, store_id, account_credit_id, kind, status, amount, delta, idempotency_key, order_id, order_code)
			VALUES (%s, %s, %s, 'RESERVE', 'PENDING', %d, 0, 'hold:x', %s, %s)`, q(ID(42, n)), q(r.Store), q(ID(41, n)), credit, q(ID(6, n)), q(r.Code)))
	}
	r.Order(fmt.Sprintf("subtotal = %d, discount_total = %d, shipping_total = %d, tax_total = %d, grand_total = %d, promotion_id = %s, coupon_codes = %s, pricing_snapshot = %s::jsonb",
		out.Subtotal, out.DiscountTotal, out.ShippingTotal, out.TaxTotal, out.GrandTotal, promotion, q("{"+strings.Join(in.CouponCodes, ",")+"}"), q(string(b))))
}
