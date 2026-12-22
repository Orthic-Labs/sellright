package orderedit_test

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/money"
)

const sourceKey = "vendure:edits"

func (s *shop) mapped(entity string, id int) string {
	return money.MigrationID(s.store, sourceKey, entity, strconv.Itoa(id))
}

func digestOf(v any) string {
	d, err := money.EditStoredFingerprint(json.RawMessage(text(v)))
	if err != nil {
		panic(err)
	}
	return d
}

type object = map[string]any

// imported writes an order as the import from the other platform leaves it: the native rows, and in the metadata the
// source rows that prove their prices. Half of them were paid in part with a store credit.
func (s *shop) imported() []string {
	var sql []string
	add := func(format string, args ...any) { sql = append(sql, fmt.Sprintf(format, args...)) }
	order, inclusive, rate := s.mapped("order", 10), s.inclusive, pick(s, 0, 0, 5, 10)
	taxes := []any{}
	if rate > 0 {
		taxes = append(taxes, object{"taxRate": rate})
	}
	factor := float64(100+rate) / 100
	round := func(v float64) int { return int(math.Floor(v + 0.5)) }
	money := func(list, adjusted float64, quantity int) (unit, subtotal, net, gross int) {
		net1, gross1 := adjusted, adjusted*factor
		if inclusive {
			list, net1, gross1 = list/factor, adjusted/factor, adjusted
		}
		q := float64(quantity)
		return round(list), round(list * q), round(net1 * q), round(gross1 * q)
	}
	credited := s.creditCode != "" && s.chance(0.6)
	codes, allocation, native := []string{}, object{}, object{}
	spent := 0
	var totals struct{ subtotal, net, gross int }
	entries, rows := []any{}, []string{}
	for i := range s.between(1, 3) {
		id := 40 + i
		line, quantity := s.mapped("order-line", id), s.between(1, 3)
		placed := quantity + pick(s, 0, 0, 0, 1)
		list := s.between(200, 3000)
		adjustments := []any{}
		off := 0.0
		if s.chance(0.4) {
			amount := -s.between(1, 150)
			off += float64(amount) / float64(placed)
			adjustments = append(adjustments, object{"amount": amount, "type": "PROMOTION", "adjustmentSource": "PROMOTION:9"})
		}
		if credited && (i == 0 || s.chance(0.5)) {
			units := []any{}
			sum := 0
			for range placed {
				cents := s.between(1, 60)
				units, sum = append(units, cents), sum+cents
			}
			off -= float64(sum) / float64(placed)
			adjustments = append(adjustments, object{"amount": -sum, "type": "PROMOTION", "adjustmentSource": "PROMOTION:5"})
			allocation[strconv.Itoa(id)], native[line] = units, units
			spent += sum
		}
		unit, subtotal, net, gross := money(float64(list), float64(list)+off, quantity)
		totals.subtotal, totals.net, totals.gross = totals.subtotal+subtotal, totals.net+net, totals.gross+gross
		entries = append(entries, object{"sourceId": strconv.Itoa(id), "orderLineId": line, "sourceRecord": text(object{"id": id, "orderId": 10, "quantity": quantity, "orderPlacedQuantity": placed, "listPrice": list,
			"listPriceIncludesTax": inclusive, "adjustments": adjustments, "taxLines": taxes, "shippingLineId": 60})})
		shipped := 0
		if s.chance(0.3) {
			shipped = 1
		}
		rows = append(rows, fmt.Sprintf(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_discount, line_tax, line_total, fulfilled_qty, metadata)
			VALUES ('%s', '%s', '%s', '%s', 'SKU-%d', 'Imported', %d, %d, %d, %d, %d, %d, %d, %s)`, line, s.store, order, s.id(8, i), i, quantity, unit, subtotal, subtotal-net, gross-net, gross, shipped,
			quote(text(object{"vendure": object{"id": strconv.Itoa(id)}}))))
	}
	if credited {
		codes = append(codes, "CREDIT")
	}
	fee := s.between(0, 900)
	_, _, shipNet, shipGross := money(float64(fee), float64(fee), 1)
	surcharges := []any{}
	extraNet, extraGross := 0, 0
	if s.chance(0.3) {
		extra := s.between(50, 200)
		_, _, extraNet, extraGross = money(float64(extra), float64(extra), 1)
		surcharges = append(surcharges, object{"sourceId": "70", "sourceRecord": text(object{"id": 70, "orderId": 10, "description": "Gift wrap", "listPrice": extra, "listPriceIncludesTax": inclusive, "taxLines": taxes})})
	}
	basis := object{"version": 1, "format": "retained-pg-jsonb-text-v1", "sourceKey": sourceKey, "sourceOrderId": "10",
		"sourceOrderRecord": text(object{"id": 10, "currencyCode": "USD", "couponCodes": codes, "subTotal": 999, "subTotalWithTax": 999, "shipping": 1, "shippingWithTax": 1}),
		"channel": object{"sourceId": "1", "projection": "pricing-v1", "sourceRecord": text(object{"id": 1, "defaultCurrencyCode": "USD", "pricesIncludeTax": inclusive, "defaultTaxZoneId": nil}),
			"orderChannelRecord": text(object{"orderId": 10, "channelId": 1})},
		"header": object{"subTotal": "999", "subTotalWithTax": "999", "shipping": "1", "shippingWithTax": "1"}, "lines": entries, "surcharges": surcharges,
		"shippingLines":   []any{object{"sourceId": "60", "sourceRecord": text(object{"id": 60, "orderId": 10, "shippingMethodId": 80, "listPrice": fee, "listPriceIncludesTax": inclusive, "adjustments": []any{}, "taxLines": taxes})}},
		"shippingMethods": []any{object{"sourceId": "80", "sourceRecord": text(object{"id": 80, "code": s.methods[0]})}}}
	basis["sourceDigest"] = digestOf(basis)
	metadata := object{"contact": object{"email": "buyer@example.com"}, "vendure": object{"id": "10", "sourceKey": sourceKey, "state": pick(s, "PaymentSettled", "PaymentSettled", "PaymentSettled", "PartiallyShipped", "Delivered"),
		"editBasisV1": basis}}
	total := totals.gross + shipGross + extraGross
	list := "'{}'"
	if credited {
		list = "'{CREDIT}'"
	}
	customer := "NULL"
	if s.customer {
		customer = quote(s.id(6, 0))
	}
	add(`INSERT INTO "order" (id, store_id, code, state, currency, subtotal, discount_total, shipping_total, tax_total, grand_total, receipt_token, metadata, customer_id, shipping_address, coupon_codes, placed_at)
		VALUES ('%s', '%s', '1001', 'Paid', 'USD', %d, %d, %d, %d, %d, 'imported-receipt', %s, %s, %s, %s, now())`, order, s.store, totals.subtotal, totals.subtotal-totals.net, shipNet,
		totals.gross-totals.net+shipGross-shipNet+extraGross-extraNet, total, quote(text(metadata)), customer, quote(text(home)), list)
	sql = append(sql, rows...)
	if extraNet != 0 {
		add(`INSERT INTO order_adjustment (id, store_id, order_id, label, amount) VALUES ('%s', '%s', '%s', 'Gift wrap', %d)`, s.mapped("order-adjustment", 70), s.store, order, extraNet)
	}
	add(`INSERT INTO payment (store_id, order_id, amount, method, provider_ref, state, currency, gateway_mode, metadata) VALUES ('%s', '%s', %d, 'stripe', 'pi_imported', 'Settled', 'USD', 'test', '{"gateway": {"mode": "test"}}')`,
		s.store, order, total)
	add(`UPDATE stock s SET allocated = coalesce((SELECT sum(quantity - fulfilled_qty) FROM order_line l WHERE l.variant_id = s.variant_id), 0)`)
	if !credited {
		return sql
	}
	account := text(object{"id": 1, "promotionId": 5, "currencyCode": "USD", "balance": 0, "disabled": true})
	promotion := text(object{"id": 5, "enabled": false, "actions": []any{object{"code": "account_credit_discount", "args": []any{}}}, "conditions": []any{object{"code": "account_credit_eligible", "args": []any{}}}})
	transaction := text(object{"id": 2, "accountCreditId": 1, "orderId": 10, "kind": "REDEEM", "status": "POSTED", "amount": spent, "delta": -spent, "allocation": text(allocation)})
	const format = "retained-pg-jsonb-text-v1"
	add(`UPDATE promotion SET code = 'OTHER' WHERE code = 'CREDIT'`)
	add(`INSERT INTO promotion (id, store_id, code, type, value, discount_scope, enabled) VALUES ('%s', '%s', 'CREDIT', 'account_credit', 0, 'order', false)`, s.mapped("promotion", 5), s.store)
	add(`INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance, disabled, source_key, source_id, source_record, source_promotion_record, source_digest)
		VALUES ('%s', '%s', '%s', 'USD', 'buyer@example.com', 'imported', %d, 0, true, '%s', '1', %s, %s, '%s')`, s.mapped("account-credit", 1), s.store, s.mapped("promotion", 5), spent, sourceKey, quote(account), quote(promotion),
		digestOf(object{"format": format, "account": account, "promotion": promotion}))
	add(`INSERT INTO account_credit_transaction (id, store_id, account_credit_id, kind, status, amount, delta, balance_after, idempotency_key, order_id, order_code, allocation, operational_allocation, source_key, source_id, source_record, source_digest, source_order_id)
		VALUES ('%s', '%s', '%s', 'REDEEM', 'POSTED', %d, %d, 0, 'imported:%x', '%s', '1001', %s, %s, '%s', '2', %s, '%s', '10')`, s.mapped("account-credit-transaction", 2), s.store, s.mapped("account-credit", 1), spent, -spent,
		sha256.Sum256([]byte(order)), order, quote(text(allocation)), quote(text(native)), sourceKey, quote(transaction), digestOf(object{"format": format, "transaction": transaction}))
	return sql
}
