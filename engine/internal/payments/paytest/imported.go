package paytest

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

type object = map[string]any

func digestOf(v any) string {
	d, err := money.EditStoredFingerprint(json.RawMessage(text(v)))
	if err != nil {
		panic(err)
	}
	return d
}

// imported replaces the seeded order by one as the import from Vendure leaves it: 2 x 20.00 and 1 x 10.00 with 5.00
// shipping, of which 6.00 were paid with store credit and 49.00 through method. The metadata carries the source rows that
// prove its prices; nothing has been anchored yet. It returns the ids of the two lines.
func (r *R) imported(method string) (string, string) {
	r.Seed(seed{})
	r.shipping()
	const source = "vendure:edits"
	mapped := func(entity, id string) string { return money.MigrationID(r.Store, source, entity, id) }
	order, a, b := mapped("order", "10"), mapped("order-line", "40"), mapped("order-line", "41")
	r.SQL("DELETE FROM order_line WHERE store_id = " + q(r.Store))
	r.SQL(`DELETE FROM "order" WHERE store_id = ` + q(r.Store))
	line := func(id, list, quantity, credit int, native string) object {
		return object{"sourceId": fmt.Sprint(id), "orderLineId": native, "sourceRecord": text(object{"id": id, "orderId": 10, "quantity": quantity, "orderPlacedQuantity": quantity, "listPrice": list,
			"listPriceIncludesTax": false, "adjustments": []any{object{"amount": -credit, "type": "PROMOTION", "adjustmentSource": "PROMOTION:5"}}, "taxLines": []any{}, "shippingLineId": 60})}
	}
	basis := object{"version": 1, "format": "retained-pg-jsonb-text-v1", "sourceKey": source, "sourceOrderId": "10",
		"sourceOrderRecord": text(object{"id": 10, "currencyCode": "USD", "couponCodes": []string{"CREDIT"}, "subTotal": 999, "subTotalWithTax": 999, "shipping": 1, "shippingWithTax": 1}),
		"channel": object{"sourceId": "1", "projection": "pricing-v1", "sourceRecord": text(object{"id": 1, "defaultCurrencyCode": "USD", "pricesIncludeTax": false, "defaultTaxZoneId": nil}),
			"orderChannelRecord": text(object{"orderId": 10, "channelId": 1})},
		"header": object{"subTotal": "999", "subTotalWithTax": "999", "shipping": "1", "shippingWithTax": "1"}, "lines": []any{line(40, 2000, 2, 500, a), line(41, 1000, 1, 100, b)}, "surcharges": []any{},
		"shippingLines":   []any{object{"sourceId": "60", "sourceRecord": text(object{"id": 60, "orderId": 10, "shippingMethodId": 80, "listPrice": 500, "listPriceIncludesTax": false, "adjustments": []any{}, "taxLines": []any{}})}},
		"shippingMethods": []any{object{"sourceId": "80", "sourceRecord": text(object{"id": 80, "code": "std"})}}}
	basis["sourceDigest"] = digestOf(basis)
	metadata := object{"contact": object{"email": "buyer@example.com"}, "vendure": object{"id": "10", "sourceKey": source, "state": "PaymentSettled", "editBasisV1": basis}}
	r.SQL(fmt.Sprintf(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, discount_total, shipping_total, tax_total, grand_total, receipt_token, metadata, shipping_address, coupon_codes, placed_at)
		VALUES (%s, %s, %s, 'Paid', 'USD', 5000, 600, 500, 0, 4900, %s, %s, '{"fullName":"Ann Buyer","line1":"1 Road","city":"Town","province":"CA","postalCode":"90001","country":"US"}', '{CREDIT}', now())`,
		q(order), q(r.Store), q(r.Code), q(receipt), q(text(metadata))))
	for i, l := range []struct {
		id, source                 string
		quantity, unit, net, gross int
	}{{a, "40", 2, 2000, 3500, 4000}, {b, "41", 1, 1000, 900, 1000}} {
		r.SQL(fmt.Sprintf(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total, metadata)
			VALUES (%s, %s, %s, %s, 'SKU-%d', 'Imported', %d, %d, %d, %d, 0, %d, %s)`, q(l.id), q(r.Store), q(order), q(ID(20+i, r.N)), i, l.quantity, l.unit, l.gross, l.gross-l.net, l.net,
			q(text(object{"vendure": object{"id": l.source}}))))
	}
	account, gateway := "NULL", `{"gateway":{"mode":"test"}}`
	if method == "nmi" {
		account, gateway = "'acct'", `{"gateway":{"accountId":"acct","storeId":"`+r.Store+`","method":"nmi","mode":"test","nmiEnvironment":"sandbox"}}`
	} else {
		r.Fake().Add(Intent{ID: "pi_seed", Amount: 4900, Currency: "usd", Status: "succeeded", Metadata: map[string]string{"orderCode": r.Code, "storeId": r.Store}})
	}
	r.SQL(fmt.Sprintf(`INSERT INTO payment (id, store_id, order_id, amount, method, provider_ref, state, metadata, gateway_account, gateway_mode, currency)
		VALUES (%s, %s, %s, 4900, %s, 'pi_seed', 'Settled', %s, %s, 'test', 'USD')`, q(ID(7, r.N)), q(r.Store), q(order), q(method), q(gateway), account))

	const format = "retained-pg-jsonb-text-v1"
	sourceUnits, units := text(object{"40": []int{300, 200}, "41": []int{100}}), text(object{a: []int{300, 200}, b: []int{100}})
	creditRow := text(object{"id": 1, "promotionId": 5, "currencyCode": "USD", "balance": 0, "disabled": true})
	promotion := text(object{"id": 5, "enabled": false, "actions": []any{object{"code": "account_credit_discount", "args": []any{}}}, "conditions": []any{object{"code": "account_credit_eligible", "args": []any{}}}})
	spent := text(object{"id": 2, "accountCreditId": 1, "orderId": 10, "kind": "REDEEM", "status": "POSTED", "amount": 600, "delta": -600, "allocation": sourceUnits})
	r.SQL(fmt.Sprintf(`INSERT INTO promotion (id, store_id, code, type, value, discount_scope, enabled) VALUES (%s, %s, 'CREDIT', 'account_credit', 0, 'order', false)`, q(mapped("promotion", "5")), q(r.Store)))
	r.SQL(fmt.Sprintf(`INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance, disabled, source_key, source_id, source_record, source_promotion_record, source_digest)
		VALUES (%s, %s, %s, 'USD', 'buyer@example.com', 'imported', 600, 0, true, %s, '1', %s, %s, %s)`, q(mapped("account-credit", "1")), q(r.Store), q(mapped("promotion", "5")), q(source), q(creditRow), q(promotion),
		q(digestOf(object{"format": format, "account": creditRow, "promotion": promotion}))))
	r.SQL(fmt.Sprintf(`INSERT INTO account_credit_transaction (id, store_id, account_credit_id, kind, status, amount, delta, balance_after, idempotency_key, order_id, order_code, allocation, operational_allocation, source_key, source_id, source_record, source_digest, source_order_id)
		VALUES (%s, %s, %s, 'REDEEM', 'POSTED', 600, -600, 0, 'imported:%x', %s, %s, %s, %s, %s, '2', %s, %s, '10')`, q(mapped("account-credit-transaction", "2")), q(r.Store), q(mapped("account-credit", "1")),
		sha256.Sum256([]byte(order)), q(order), q(r.Code), q(sourceUnits), q(units), q(source), q(spent), q(digestOf(object{"format": format, "transaction": spent}))))
	return a, b
}
