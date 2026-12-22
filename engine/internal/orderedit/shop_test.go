package orderedit_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
)

// A shop is one scenario's store. Its rows and its requests follow from its number alone.
type shop struct {
	n           int
	rng         *rand.Rand
	store, slug string
	sql         []string
	skus        []string
	coupons     []string
	creditCode  string
	inclusive   bool
	methods     []string
	customer    bool
	checkout    map[string]any
	pay         bool
	forged      []string // the order's own rows, when it was imported and not placed here
	after       []string // changes to the placed order, with $ORDER for its id
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

func (s *shop) chance(p float64) bool  { return s.rng.Float64() < p }
func (s *shop) between(lo, hi int) int { return lo + s.rng.IntN(hi-lo+1) }

func pick[T any](s *shop, of ...T) T { return of[s.rng.IntN(len(of))] }

func (s *shop) id(kind, i int) string {
	return fmt.Sprintf("%04d%04d-0000-4000-8000-%012x", kind, i, 0x0e0000000000+s.n)
}

func (s *shop) add(format string, args ...any) { s.sql = append(s.sql, fmt.Sprintf(format, args...)) }

const (
	ownerToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	staffToken = "1123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

var home = map[string]any{"fullName": "Ann Buyer", "line1": "1 Road", "city": "Town", "province": "CA", "postalCode": "90001", "country": "US"}

func newShop(seed uint64, n int) *shop {
	s := &shop{n: n, rng: rand.New(rand.NewPCG(seed, uint64(n))), slug: fmt.Sprintf("edit-%d-%d", seed, n)}
	s.store = s.id(1, 0)
	s.inclusive, s.customer = s.chance(0.35), s.chance(0.7)
	credited := s.chance(0.45)
	config := map[string]any{"stripe": map[string]any{"mode": "test"}, "payments": map[string]any{"stripe": true}, "storefrontUrl": "https://shop.example.com",
		"loyalty": map[string]any{"enabled": s.chance(0.7), "earnRatePerDollar": 3, "pointsPerDollarOff": 100, "minRedeemPoints": 0}}
	if s.chance(0.5) {
		config["emailTheme"] = map[string]any{"colors": map[string]any{"button": "#123456", "text": "red;x"}, "footerText": "Shop & <b>Sons</b>", "logoUrl": "https://shop.example.com/logo.png"}
		config["emailFrom"] = "Shop <orders@shop.example.com>"
	}
	b, _ := json.Marshal(config)
	s.add("INSERT INTO store (id, slug, name, currency, config, tax_rate, tax_inclusive, shipping_taxable) VALUES ('%s', '%s', 'Shop & Co', 'USD', %s, %d, %t, %t)", s.store, s.slug, quote(string(b)), pick(s, 0, 725, 1000), s.inclusive, s.chance(0.5))
	for i, who := range []struct{ role, permissions, token string }{{"owner", "NULL", ownerToken}, {"staff", pick(s, "NULL", `'{"refunds": false}'`), staffToken}} {
		s.add("INSERT INTO admin_user (id, email) VALUES ('%s', '%s@example.com')", s.id(2, i), who.role)
		s.add("INSERT INTO admin_user_store (admin_user_id, store_id, role, permissions) VALUES ('%s', '%s', '%s', %s)", s.id(2, i), s.store, who.role, who.permissions)
		s.add("INSERT INTO session (id, admin_user_id, token_hash, expires_at) VALUES ('%s', '%s', encode(sha256(convert_to('%s', 'UTF8')), 'hex'), now() + interval '9 years')", s.id(3, i), s.id(2, i), who.token)
	}
	s.add("INSERT INTO webhook_endpoint (id, store_id, url, topics, secret) VALUES ('%s', '%s', 'https://hooks.example.com', '{*}', 's')", s.id(4, 0), s.store)
	s.add("INSERT INTO tax_zone (id, store_id, name, countries, rate, priority) VALUES ('%s', '%s', 'Canada', '{CA}', 1300, 1)", s.id(5, 0), s.store)
	if s.customer {
		s.add("INSERT INTO customer (id, store_id, email, email_verified) VALUES ('%s', '%s', 'buyer@example.com', true)", s.id(6, 0), s.store)
	}
	for i := range 5 {
		s.add("INSERT INTO product (id, store_id, slug, name, status, tags) VALUES ('%s', '%s', 'p%d', '%s', 'active', '{%s}')", s.id(7, i), s.store, i, pick(s, "Knife", "Shirt", "Mug <b>\"L\"</b> & more"), pick(s, "sale", "new", ""))
		kind, pre := "physical", i == 3 && s.chance(0.5)
		if i == 4 && s.chance(0.5) {
			kind = pick(s, "digital_download", "license")
		}
		sale := "NULL"
		if s.chance(0.3) {
			sale = fmt.Sprint(s.between(500, 1500))
		}
		s.add("INSERT INTO product_variant (id, store_id, product_id, sku, name, price, sale_price, is_pre_order, fulfillment_type, app_key, backorder_label) VALUES ('%s', '%s', '%s', 'SKU-%d', '%s', %d, %s, %t, '%s', %s, %s)",
			s.id(8, i), s.store, s.id(7, i), i, pick(s, "Blue", "Knife - Large", "Default"), s.between(100, 6000), sale, pre, kind, pick(s, "NULL", "NULL", "'app'"), pick(s, "NULL", "'Ships in 3 weeks'"))
		if kind == "physical" {
			s.add("INSERT INTO stock (variant_id, store_id, on_hand, allocated, incoming) VALUES ('%s', '%s', %d, 0, %d)", s.id(8, i), s.store, s.between(3, 9), pick(s, 0, 0, 5))
		}
		s.skus = append(s.skus, fmt.Sprintf("SKU-%d", i))
	}
	for i, calculator := range []string{fmt.Sprintf(`{"flat": %d}`, s.between(300, 900)), pick(s, `{"flat": 1500, "taxRate": 500}`, `{"flat": 0, "freeOver": 5000}`, `{"flat": 1200, "taxInclusive": true}`, `{"flat": 700, "minSubtotal": 4000}`)} {
		s.methods = append(s.methods, pick(s, "std", "express")+fmt.Sprint(i))
		s.add("INSERT INTO shipping_method (id, store_id, code, name, calculator) VALUES ('%s', '%s', '%s', 'Method %d', '%s')", s.id(9, i), s.store, s.methods[i], i, calculator)
	}
	promotion := func(i int, code, kind string, value int, more string) {
		tag := "NULL"
		if code != "" {
			tag = quote(code)
			s.coupons = append(s.coupons, code)
		}
		s.add("INSERT INTO promotion (id, store_id, code, type, value, discount_scope, priority, stack_order, conditions, per_customer_usage_limit) VALUES ('%s', '%s', %s, '%s', %d, '%s', %d, %d, %s)", s.id(10, i), s.store, tag, kind, value,
			pick(s, "order", "line"), s.between(0, 2), i+1, more)
	}
	promotion(0, "TEN", "percentage", 10, "NULL, NULL")
	promotion(1, "Five", "fixed", 500, pick(s, "NULL, NULL", `'[{"code": "minimum_order_amount", "args": [{"name": "amount", "value": "3000"}]}]', NULL`, "NULL, 1"))
	if s.chance(0.4) {
		promotion(2, "SHIP", "free_shipping", 0, "NULL, NULL")
	}
	if s.chance(0.3) {
		promotion(3, "", "percentage", 5, "NULL, NULL")
	}
	codes := []string{}
	for _, c := range s.coupons {
		if s.chance(0.35) {
			codes = append(codes, c)
		}
	}
	if credited {
		s.creditCode = "CREDIT"
		balance := pick(s, 700, 1500, 4000, 100000)
		s.add("INSERT INTO promotion (id, store_id, code, type, value, discount_scope, priority, stack_order) VALUES ('%s', '%s', 'CREDIT', 'account_credit', 0, 'order', 9, 9)", s.id(10, 9), s.store)
		s.add("INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES ('%s', '%s', '%s', 'USD', 'buyer@example.com', 'k', %d, %d)", s.id(11, 0), s.store, s.id(10, 9),
			balance, balance)
		codes = append(codes, "CREDIT")
	}
	items := []map[string]any{}
	for i := range 4 {
		if i == 0 || s.chance(0.45) {
			items = append(items, map[string]any{"sku": s.skus[i], "quantity": s.between(1, 3)})
		}
	}
	s.checkout = map[string]any{"items": items, "shippingMethodCode": s.methods[0], "email": "buyer@example.com", "shippingAddress": home, "couponCodes": codes}
	if s.chance(0.3) {
		s.checkout["billingAddress"] = map[string]any{"fullName": "Bill Payer", "line1": "2 Lane", "city": "Oslo", "postalCode": "0150", "country": "NO"}
	}
	s.pay = s.chance(0.72)
	if s.pay && s.chance(0.35) {
		s.after = append(s.after, `UPDATE order_line SET fulfilled_qty = 1 WHERE id = (SELECT id FROM order_line WHERE order_id = $ORDER ORDER BY variant_sku LIMIT 1)`,
			`UPDATE stock s SET allocated = allocated - 1, on_hand = on_hand - 1 WHERE EXISTS (SELECT 1 FROM order_line l WHERE l.variant_id = s.variant_id AND l.fulfilled_qty = 1)`)
	}
	if !credited && s.chance(0.3) { // an order from before saved prices
		s.after = append(s.after, `UPDATE "order" SET pricing_snapshot = NULL WHERE id = $ORDER`)
	}
	if s.chance(0.25) {
		s.forged, s.after = s.imported(), nil
	} else if s.chance(0.1) {
		s.after = append(s.after, `INSERT INTO order_adjustment (id, store_id, order_id, label, amount) SELECT '`+s.id(12, 0)+`', store_id, id, 'Fee', 100 FROM "order" WHERE id = $ORDER`)
	}
	return s
}

func (s *shop) address() map[string]any {
	return pick(s, home, map[string]any{"fullName": " Ann  Buyer ", "line1": "9 Other St", "line2": nil, "city": "Town", "province": "CA", "postalCode": "90002", "country": "us"},
		map[string]any{"line1": "5 King St", "city": "Toronto", "province": "ON", "postalCode": "M5V 2T6", "country": "CA", "phone": "+1 416 555 0100"}, map[string]any{"line1": "", "city": "X", "country": "USA"})
}

// ops invents the changes of one edit from the order as the admin sees it.
func (s *shop) ops(lines []map[string]any, adjustments []any) []map[string]any {
	out := []map[string]any{}
	line := func() map[string]any { return lines[s.rng.IntN(len(lines))] }
	number := func(v any) int { f, _ := v.(float64); return int(f) }
	for range pick(s, 1, 1, 1, 2, 2, 3) {
		switch kind := s.rng.IntN(100); {
		case kind < 30:
			l := line()
			out = append(out, map[string]any{"op": "set_quantity", "lineId": l["id"], "quantity": max(0, number(l["quantity"])+pick(s, -2, -1, -1, 0, 1, 1, 2, 30))})
		case kind < 38:
			out = append(out, map[string]any{"op": "remove_line", "lineId": line()["id"]})
		case kind < 48:
			op := map[string]any{"op": "swap_variant", "lineId": line()["id"], "sku": pick(s, s.skus...)}
			if s.chance(0.4) {
				op["quantity"] = s.between(1, 2)
			}
			out = append(out, op)
		case kind < 62:
			op := map[string]any{"op": "add_item", "sku": pick(s, append(s.skus, "NOPE")...), "quantity": s.between(1, 2)}
			if s.chance(0.25) {
				op["unitPrice"] = pick(s, 0, 1, 1999)
			}
			out = append(out, op)
		case kind < 70:
			code := pick(s, append(s.coupons, "nope", "CREDIT")...)
			if code == "" {
				code = "TEN"
			}
			out = append(out, map[string]any{"op": "apply_coupon", "code": pick(s, code, strings.ToLower(code))})
		case kind < 76:
			op := map[string]any{"op": "remove_coupon"}
			if s.chance(0.7) {
				op["code"] = pick(s, "ten", "Five", "CREDIT", "credit")
			}
			out = append(out, op)
		case kind < 82:
			out = append(out, map[string]any{"op": "set_shipping_method", "code": pick(s, append(s.methods, "none")...)})
		case kind < 86:
			out = append(out, map[string]any{"op": "set_shipping_amount", "amount": pick(s, 0, 450, 999)})
		case kind < 88:
			out = append(out, map[string]any{"op": "remove_shipping"})
		case kind < 93:
			out = append(out, map[string]any{"op": "add_adjustment", "label": pick(s, " Goodwill ", "Fee <i>"), "amount": pick(s, -300, 250, 0)})
		case kind < 95:
			id := any(s.id(12, 0))
			if len(adjustments) > 0 {
				id = adjustments[0].(map[string]any)["id"]
			}
			out = append(out, map[string]any{"op": "remove_adjustment", "adjustmentId": id})
		default:
			out = append(out, map[string]any{"op": "set_address", "kind": pick(s, "shipping", "shipping", "billing"), "address": s.address(), "saveToAddressBook": s.chance(0.5)})
		}
	}
	return out
}
