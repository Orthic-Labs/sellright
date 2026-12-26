package fulfiltest

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Orthic-Labs/sellright/engine/internal/account/accounttest"
)

type (
	R   = accounttest.R
	M   = accounttest.M
	Req = accounttest.Req
)

const old = "2026-01-02T03:04:05Z"

// shop is a story's store with its goods and its owner.
type shop struct {
	*R
	owner string
}

// The goods. Their stock comes only through the admin's own routes.
const (
	plain    = "KNIFE"  // 10 on hand
	short    = "SHIRT"  // 1 on hand, 5 incoming
	waiting  = "PRE"    // on pre-order
	licence  = "APP"    // issues a licence
	gone     = "GONE"   // disabled
	bare     = "BARE"   // no stock row
	knifeTwo = "KNIFE2" // of the same product as KNIFE, on sale
)

func home() M {
	return M{"fullName": "Ann <b> Buyer", "company": "A & B", "line1": "1 Road", "line2": "Flat 2", "city": "Town", "province": "CA", "postalCode": "90001", "country": "US", "phone": "+1 555 0100"}
}

func open(r *R, config M) *shop {
	c := M{"loyalty": M{"enabled": true, "earnRatePerDollar": 3, "pointsPerDollarOff": 100}}
	for k, v := range config {
		c[k] = v
	}
	r.Shop(c)
	fixLineIDs(r)
	s := &shop{R: r, owner: r.Staff(0, "owner", nil)}
	r.Insert("webhook_endpoint", M{"id": r.ID(10, 0), "url": "https://hooks.example.com", "topics": []string{"*"}, "secret": "s", "created_at": old})
	r.Insert("tax_zone", M{"id": r.ID(11, 0), "name": "Canada", "countries": []string{"CA"}, "rate": 1300, "priority": 1})
	r.Insert("shipping_method", M{"id": r.ID(12, 0), "code": "ground", "name": "Ground", "calculator": M{"flat": 700}})
	r.Insert("shipping_method", M{"id": r.ID(12, 1), "code": "off", "name": "Off", "enabled": false, "calculator": M{"flat": 1}})
	for i, name := range []string{"Knife", "Shirt", "App"} {
		r.Insert("product", M{"id": r.ID(3, i), "slug": strings.ToLower(name), "name": name, "status": "active", "created_at": old, "updated_at": old})
	}
	for i, v := range []M{
		{"sku": plain, "product_id": 0, "name": "Knife - Black", "price": 1000},
		{"sku": short, "product_id": 1, "name": "Medium - Blue", "price": 2500, "backorder_label": " Ships in May "},
		{"sku": waiting, "product_id": 1, "name": "Large", "price": 3000, "is_pre_order": true, "pre_order_price": 2000},
		{"sku": licence, "product_id": 2, "name": "App", "price": 4900, "fulfillment_type": "license", "app_key": "viewright"},
		{"sku": gone, "product_id": 1, "name": "Gone", "price": 1, "enabled": false},
		{"sku": bare, "product_id": 1, "name": "Bare", "price": 500},
		{"sku": knifeTwo, "product_id": 0, "name": "Knife - Red", "price": 1500, "sale_price": 1200},
	} {
		v["id"], v["product_id"], v["created_at"], v["updated_at"] = r.ID(4, i), r.ID(3, v["product_id"].(int)), old, old
		r.Insert("product_variant", v)
	}
	s.stock(0, 10)
	s.stock(1, 1)
	s.stock(6, 4)
	s.staff("PATCH", "/v1/admin/variants/"+r.ID(4, 1)+"/incoming", M{"incoming": 5})
	return s
}

// fixLineIDs gives this story's order lines fixed ids. The ids are random, and papers, mails, exports and the warehouse take
// the lines by id. They fall from line to line, so that no list is right only because the rows lie in that order.
func fixLineIDs(r *R) {
	r.SQL(`CREATE SEQUENCE IF NOT EXISTS story_line;
		CREATE OR REPLACE FUNCTION story_line_id() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $$ BEGIN
			NEW.id := ('00000052-0000-4000-8000-' || lpad(to_hex(` + fmt.Sprint(int64(1)<<30) + ` - nextval('public.story_line')), 12, '0'))::uuid; RETURN NEW; END $$;
		CREATE OR REPLACE TRIGGER story_line_id BEFORE INSERT ON order_line FOR EACH ROW WHEN (NEW.id::text NOT LIKE '%-0000-4000-8000-0000%') EXECUTE FUNCTION story_line_id();
		ALTER SEQUENCE story_line RESTART WITH ` + fmt.Sprint(r.N*1000+1))
}

// FreeLineIDs undoes fixLineIDs. The test database is shared with other packages, whose order lines keep their own ids.
const FreeLineIDs = `DROP FUNCTION IF EXISTS story_line_id() CASCADE; DROP SEQUENCE IF EXISTS story_line`

// staff sends a request as the owner.
func (s *shop) staff(method, path string, body any) accounttest.Response {
	return s.Do(Req{Method: method, Path: path, Body: body, As: s.owner})
}

func (s *shop) stock(variant, n int) {
	s.staff("PATCH", "/v1/admin/variants/"+s.ID(4, variant)+"/stock", M{"onHand": n})
}

// item is count of a SKU.
func item(sku string, count int) M { return M{"sku": sku, "quantity": count} }

// order takes an order by phone, paid or not, and returns its code.
func (s *shop) order(paid bool, items ...M) string {
	return s.staff("POST", "/v1/admin/draft-orders", M{"items": items, "markPaid": paid, "shippingAddress": home(), "shippingMethodCode": "ground"}).Text("code")
}

func (s *shop) id(code string) string {
	return s.Value(`SELECT id::text FROM "order" WHERE code = '` + code + `' AND store_id = '` + s.Store + `'`)
}

func (s *shop) line(code, sku string) string {
	return s.Value("SELECT id::text FROM order_line WHERE order_id = '" + s.id(code) + "' AND variant_sku = '" + sku + "' LIMIT 1")
}

// set changes a placed order the way another part of the engine, or an import, would have left it.
func (s *shop) set(code, assignments string) {
	s.SQL(`UPDATE "order" SET ` + assignments + ` WHERE id = '` + s.id(code) + `'`)
}

func (s *shop) guest(code string) {
	s.set(code, `metadata = '{"contact": {"email": " Guest.`+code+`@Example.com "}}'`)
}

const unreconciled = `metadata = '{"vendure": {"financialReconciliationV1": null}}'`

func order(code, action string) string { return "/v1/admin/orders/" + code + "/" + action }

// Fulfilment are the stories of internal/fulfilment.
func Fulfilment() []accounttest.Story {
	return []accounttest.Story{
		{Name: "roles", Run: roles}, {Name: "input", Run: input},
		{Name: "draft/orders", Run: drafts}, {Name: "draft/tax included", Run: draftsTaxed},
		{Name: "lines/edit", Run: editLines}, {Name: "lines/promotions", Run: editPromotions},
		{Name: "ship/whole", Run: shipWhole}, {Name: "ship/rest", Run: shipRest}, {Name: "ship/part", Run: shipPart}, {Name: "ship/backorder", Run: shipBackorder}, {Name: "ship/many", Run: shipMany}, {Name: "ship/edited", Run: shipEdited},
		{Name: "ship/carriers", Run: carriers},
		{Name: "cancel/one", Run: cancelOne}, {Name: "cancel/many", Run: cancelMany},
		{Name: "trash", Run: trash}, {Name: "purge", Run: purge}, {Name: "purge/expired", Run: purgeExpired},
		{Name: "documents", Run: documents}, {Name: "tracking/preview", Run: trackingPreview}, {Name: "tracking/import", Run: trackingImport}, {Name: "tracking/batches", Run: trackingBatches},
		{Name: "open orders", Run: openOrders}, {Name: "export", Run: export}, {Name: "export/page", Run: exportPage}, {Name: "export/large", Run: exportLarge},
		{Name: "page/list", Run: pageList}, {Name: "page/tabs", Run: pageTabs}, {Name: "page/order", Run: pageOrder}, {Name: "page/refunds", Run: pageRefunds}, {Name: "page/credit", Run: pageCredit},
		{Name: "carts", Run: carts}, {Name: "deliver", Run: deliver}, {Name: "returns", Run: returns}, {Name: "quote", Run: quote},
		{Name: "together", Run: together}, {Name: "race/cancel", Run: raceCancel}, {Name: "race/edit", Run: raceEdit}, {Name: "race/parts", Run: raceParts}, {Name: "race/stock", Run: raceStock},
	}
}

func roles(r *R) {
	s := open(r, nil)
	paid, unpaid := s.order(true, item(plain, 1)), s.order(false, item(plain, 1))
	who := []string{s.owner, r.Staff(1, "manager", nil), r.Staff(2, "staff", nil), r.Staff(3, "staff", M{"cancel_orders": true, "refunds": false}), r.Staff(4, "read_only", M{"cancel_orders": true}),
		r.Agent(5, "staff"), r.Agent(6, "manager"), r.Agent(7, "read_only"), strings.Repeat("0", 64), "sra_nobody", ""}
	s.set(paid, `billing_address = '{"fullName": "Bill", "phone": "777"}', shipping_address = '{"line1": "x"}'`)
	for _, as := range who {
		for _, q := range []Req{
			{Method: "GET", Path: "/v1/admin/orders"}, {Method: "GET", Path: "/v1/admin/orders/tab-counts"}, {Method: "GET", Path: "/v1/admin/orders/" + paid}, {Method: "GET", Path: "/v1/admin/orders/NONE"},
			{Method: "POST", Path: order("NONE", "notes"), Body: M{"note": "x"}}, {Method: "POST", Path: order(paid, "notes"), Body: M{"note": " seen "}},
			{Method: "POST", Path: order("NONE", "fulfill"), Body: M{}},
			{Method: "POST", Path: order("NONE", "fulfillments"), Body: M{"lines": []M{{"orderLineId": r.ID(99, 1), "quantity": 1}}}},
			{Method: "POST", Path: "/v1/admin/orders/bulk-fulfill", Body: M{"orders": []M{{"code": "NONE"}}}},
			{Method: "POST", Path: order("NONE", "cancel"), Body: M{}},
			{Method: "POST", Path: "/v1/admin/orders/bulk-cancel", Body: M{"codes": []string{"NONE", paid}}},
			{Method: "POST", Path: "/v1/admin/orders/bulk-soft-delete", Body: M{"codes": []string{"NONE"}}},
			{Method: "POST", Path: "/v1/admin/orders/bulk-restore", Body: M{"codes": []string{"NONE", paid}}},
			{Method: "POST", Path: "/v1/admin/orders/bulk-purge", Body: M{"codes": []string{"NONE", paid}}},
			{Method: "POST", Path: "/v1/admin/draft-orders", Body: M{"items": []M{item("NONE", 1)}}},
			{Method: "POST", Path: "/v1/admin/draft-orders", Body: M{"items": []M{item("NONE", 1)}, "markPaid": true}},
			{Method: "PATCH", Path: order(paid, "lines"), Body: M{"lines": []M{item(plain, 1)}}},
			{Method: "GET", Path: order(paid, "invoice")}, {Method: "GET", Path: order(unpaid, "packing-slip")}, {Method: "GET", Path: "/v1/admin/abandoned-carts"},
			{Method: "POST", Path: "/v1/admin/import-tracking/preview", Body: M{"csv": "x,1"}}, {Method: "POST", Path: "/v1/admin/import-tracking", Body: M{"csv": "x,1"}},
			{Method: "GET", Path: "/v1/admin/import-tracking/recent"}, {Method: "GET", Path: "/v1/admin/fulfillment/open-orders"}, {Method: "POST", Path: "/v1/admin/jobs/auto-deliver", Body: M{}},
			{Method: "GET", Path: "/v1/admin/export/orders/columns"}, {Method: "GET", Path: "/v1/admin/export/orders?columns=code,total"}, {Method: "GET", Path: "/v1/admin/export/orders.xlsx?columns=code,total"},
			{Method: "GET", Path: "/v1/admin/order-export/count"}, {Method: "GET", Path: "/v1/admin/order-export?format=csv&columns=orderCode"}, {Method: "GET", Path: "/v1/admin/warehouse"},
		} {
			q.As = as
			r.Do(q)
		}
	}
	// Another store's staff, and a browser without the token that proves the page asked.
	r.Do(Req{Method: "POST", Path: order(paid, "fulfill"), Body: M{}, As: s.owner, H: map[string]string{"X-Store-Slug": "elsewhere"}})
	r.Do(Req{Method: "POST", Path: order(paid, "fulfill"), Body: M{}, H: map[string]string{"Cookie": "sr_admin=" + s.owner}})
	r.Do(Req{Method: "POST", Path: order(paid, "notes"), Body: M{"note": "x"}, H: map[string]string{"Cookie": "sr_admin=" + s.owner}})
	r.Do(Req{Method: "GET", Path: "/v1/admin/orders/" + paid, As: s.owner, H: map[string]string{"X-Store-Slug": "elsewhere"}})
	r.Do(Req{Method: "GET", Path: order(paid, "invoice"), H: map[string]string{"Cookie": "sr_admin=" + s.owner, "X-Store-Slug": "-"}})
	r.Do(Req{Method: "POST", Path: order(paid, "fulfill"), As: s.owner, H: map[string]string{"Content-Type": "-"}}) // no body: ships
}

func input(r *R) {
	s := open(r, nil)
	long := make([]string, 101)
	for i := range long {
		long[i] = fmt.Sprint("C", i)
	}
	for _, q := range []struct {
		method, path string
		bodies       []any
	}{
		{"POST", order("X", "fulfill"), []any{M{"state": "Pending"}, M{"state": nil}, M{"trackingCode": 5}, "[]", "{", M{"carrier": nil}}},
		{"POST", order("X", "fulfillments"), []any{M{}, M{"lines": []M{}}, M{"lines": []M{{"orderLineId": "x", "quantity": 1}}}, M{"lines": []M{{"orderLineId": r.ID(1, 1), "quantity": 0}}},
			M{"lines": []M{{"orderLineId": r.ID(1, 1), "quantity": 1.5}}}, M{"lines": []M{{"orderLineId": r.ID(1, 1), "quantity": 1}}, "locationId": "x"}}},
		{"POST", "/v1/admin/orders/bulk-fulfill", []any{M{}, M{"orders": []M{}}, M{"orders": []M{{"code": ""}}}, M{"orders": []M{{"code": "A", "state": "x"}}}}},
		{"POST", order("X", "notes"), []any{M{}, M{"note": "  "}, M{"note": 5}, M{"note": strings.Repeat("x", 2001)}, M{"note": strings.Repeat("\U0001F600", 2000)}, "{"}},
		{"POST", order("X", "cancel"), []any{M{"reason": 5}, M{"reason": "why"}}},
		{"POST", "/v1/admin/orders/bulk-cancel", []any{M{}, M{"codes": []string{}}, M{"codes": []string{""}}, M{"codes": long}, M{"codes": "A"}, M{"codes": []string{"A", "A", "B"}}}},
		{"POST", "/v1/admin/orders/bulk-soft-delete", []any{M{"codes": long}}}, {"POST", "/v1/admin/orders/bulk-restore", []any{M{"codes": long}}},
		{"POST", "/v1/admin/orders/bulk-purge", []any{M{"codes": long[:51]}, M{"codes": []string{"A"}, "reason": "  "}, M{"codes": []string{"A"}, "force": "yes"}}},
		{"POST", "/v1/admin/draft-orders", []any{M{}, M{"items": []M{}}, M{"items": []M{{"sku": plain}}}, M{"items": []M{item(plain, 0)}}, M{"items": []M{item(plain, 1)}, "email": "x"}, M{"items": []M{item(plain, 1)}, "shipping": 1.5},
			M{"items": []M{item(plain, 1)}, "shippingMethodCode": ""}, M{"items": []M{item(plain, 1)}, "shippingMethodCode": "off"}, M{"items": []M{item(plain, 1)}, "shippingMethodCode": "none"},
			M{"items": []M{item(plain, 1)}, "shippingAddress": "x"}, M{"items": []M{item(plain, 1)}, "shippingAddress": []string{}}, M{"items": []M{item(plain, 1)}, "markPaid": 1}}},
		{"PATCH", order("X", "lines"), []any{M{}, M{"lines": []M{}}, M{"lines": []M{item(plain, 1)}}}},
		{"POST", "/v1/admin/import-tracking/preview", []any{M{}, M{"csv": "  "}, M{"rows": []M{}}, M{"rows": []M{{"code": strings.Repeat("x", 65), "tracking": "1"}}}, M{"rows": []M{{"code": "x", "tracking": strings.Repeat("x", 129)}}},
			M{"rows": []M{{"code": "x", "tracking": "1", "carrier": strings.Repeat("x", 41)}}}, M{"rows": []M{{"code": "x"}}}, M{"csv": "\n\n , \n"}, M{"csv": "order,tracking\n"}}},
		{"POST", "/v1/admin/import-tracking", []any{M{}, M{"csv": "x,1", "source": "mail"}, M{"csv": "x,1", "fileName": strings.Repeat("x", 201)}, M{"csv": "order,tracking\n"}, M{"csv": "\n , \n"}}},
		{"POST", "/v1/admin/jobs/auto-deliver", []any{M{"days": 0}, M{"days": 366}, M{"maxOrders": 0}, M{"maxOrders": 1001}, M{"dryRun": "no"}}},
	} {
		for _, b := range q.bodies {
			s.staff(q.method, q.path, b)
		}
	}
	for _, path := range []string{order("X", "invoice"), order("X", "invoice?format=pdf"), order("X", "packing-slip"), "/v1/admin/abandoned-carts?page=0", "/v1/admin/abandoned-carts?pageSize=101", "/v1/admin/abandoned-carts?page=x",
		"/v1/admin/fulfillment/open-orders?limit=0", "/v1/admin/fulfillment/open-orders?limit=2001", "/v1/admin/fulfillment/open-orders?limit=1.5", "/v1/admin/export/orders?state=Nope", "/v1/admin/order-export?statuses=", "/v1/admin/order-export?statuses=None,x",
		"/v1/admin/export/orders?from=2026-02-30", "/v1/admin/export/orders?from=2026-02-30&to=2026-13-01", "/v1/admin/export/orders?to=0000-01-01", "/v1/admin/export/orders?to=2024-02-29", "/v1/admin/export/orders.xlsx?to=2025-02-29",
		"/v1/admin/order-export/count?fromDate=2026-04-31", "/v1/admin/order-export?toDate=2026-00-10&statuses=", "/v1/admin/order-export?toDate=2026-01-1",
		"/v1/admin/orders/tab-counts?excludeDemo=0", "/v1/admin/orders?state=Nope", "/v1/admin/orders?state=", "/v1/admin/orders?preOrder=yes", "/v1/admin/orders?trashed=", "/v1/admin/orders?excludeDemo=true", "/v1/admin/orders?status=done",
		"/v1/admin/orders?from=2026-02-30", "/v1/admin/orders?from=x&to=y", "/v1/admin/orders?to=0000-01-01", "/v1/admin/orders?paymentStatus=x", "/v1/admin/orders?shippingMethod=" + strings.Repeat("x", 121), "/v1/admin/orders?fulfillmentStatus=x",
		"/v1/admin/orders?tab=all", "/v1/admin/orders?page=0", "/v1/admin/orders?page=1.5", "/v1/admin/orders?page=x", "/v1/admin/orders?pageSize=101", "/v1/admin/orders?pageSize=", "/v1/admin/orders?page=9007199254740991&pageSize=100",
		"/v1/admin/orders?q=a&q=b", "/v1/admin/orders?page=2&page=3", "/v1/admin/orders/%E0%A4", "/v1/admin/orders/a%2Fb"} {
		s.staff("GET", path, nil)
	}
}

func drafts(r *R) {
	s := open(r, nil)
	r.Customer(1, nil)
	for _, b := range []M{
		{"items": []M{item(plain, 2)}},
		{"items": []M{item(plain, 1), item(plain, 2), item(knifeTwo, 1)}, "shipping": 250, "email": " C1." + fmt.Sprint(r.N) + "@Example.com", "shippingAddress": home(), "markPaid": true},
		{"items": []M{item(short, 3), item(waiting, 1)}, "shippingMethodCode": "ground", "email": r.Mail("nobody"), "shippingAddress": M{"country": "CA", "extra": M{"a": 1.50}}},
		{"items": []M{item(short, 4)}}, {"items": []M{item(gone, 1)}}, {"items": []M{item("NONE", 1), item(plain, 1), item(gone, 1)}}, {"items": []M{item(bare, 1)}},
		{"items": []M{item(licence, 2), item(waiting, 1)}, "markPaid": true, "shipping": 0, "shippingMethodCode": "ground", "email": r.Mail("c1"), "shippingAddress": M{}},
		{"items": []M{item(plain, 1)}, "shipping": -100, "shippingAddress": M{"country": "ca "}},
		{"items": []M{item(plain, 5), item(plain, 5)}, "markPaid": true},
	} {
		s.staff("POST", "/v1/admin/draft-orders", b)
	}
	// Nothing to pay is still an order paid by hand.
	r.SQL("UPDATE product_variant SET price = 0 WHERE id = '" + r.ID(4, 5) + "'")
	s.stock(5, 1)
	s.staff("POST", "/v1/admin/draft-orders", M{"items": []M{item(bare, 1)}, "markPaid": true})
}

func draftsTaxed(r *R) {
	s := open(r, M{"pricing": M{"variantRule": "sale-price"}, "orderNumbering": M{"prefix": "TX-", "minDigits": 5}})
	r.SQL("UPDATE store SET tax_rate = 825, tax_inclusive = true, shipping_taxable = true WHERE id = '" + r.Store + "'")
	for _, to := range []any{nil, "CA", "US", "XX"} {
		s.staff("POST", "/v1/admin/draft-orders", M{"items": []M{item(plain, 1), item(waiting, 1), item(knifeTwo, 3)}, "shippingMethodCode": "ground", "shippingAddress": M{"country": to}})
	}
}

func editLines(r *R) {
	s := open(r, nil)
	a, paid := s.order(false, item(plain, 3), item(short, 1)), s.order(true, item(plain, 1))
	for _, lines := range [][]M{{item(plain, 1)}, {item(short, 6)}, {item(short, 5), item(waiting, 2), item(plain, 9)}, {item(plain, 10)}, {item("NONE", 1), item(gone, 1)}, {item(licence, 1), item(plain, 1), item(plain, 1)}} {
		s.staff("PATCH", order(a, "lines"), M{"lines": lines})
	}
	s.staff("PATCH", order(paid, "lines"), M{"lines": []M{item(plain, 1)}})
	s.set(a, unreconciled)
	s.staff("PATCH", order(a, "lines"), M{"lines": []M{item(plain, 1)}})
}

func editPromotions(r *R) {
	s := open(r, nil)
	s.stock(0, 90)
	r.Insert("collection", M{"id": r.ID(13, 0), "slug": "c", "name": "C"})
	r.Insert("collection_product", M{"collection_id": r.ID(13, 0), "product_id": r.ID(3, 0)})
	student := r.Customer(1, M{"active_verifications": []string{"student"}})
	for i, p := range []M{
		{"type": "percentage", "value": 15, "conditions": []M{{"code": "minimum_order_amount", "args": []M{{"name": "amount", "value": "2000"}}}}},
		{"type": "fixed", "value": 999, "conditions": []M{{"code": "at_least_n_in_collections", "args": []M{{"name": "collectionIds", "value": `["` + r.ID(13, 0) + `"]`}, {"name": "minimum", "value": "2"}}}}},
		{"type": "percentage", "value": 50, "conditions": []M{{"code": "verified_customer", "args": []M{{"name": "categories", "value": `["student"]`}}}}},
		{"type": "percentage", "value": 10, "free_shipping": true, "enabled": false},
		{"type": "fixed", "value": 500, "discount_scope": "order"},
		{"type": "fixed", "value": 5, "conditions": []M{{"code": "unheard_of"}}},
	} {
		p["id"], p["code"], p["stack_order"] = r.ID(14, i), fmt.Sprint("P", i), i
		r.Insert("promotion", p)
		code := s.order(false, item(plain, 3))
		s.set(code, fmt.Sprintf("promotion_id = '%s', customer_id = '%s'", r.ID(14, i), student))
		s.staff("PATCH", order(code, "lines"), M{"lines": []M{item(plain, 1)}})
		s.staff("PATCH", order(code, "lines"), M{"lines": []M{item(plain, 2)}})
	}
	for _, change := range []string{"coupon_codes = '{p0,P1}'", "coupon_codes = '{p0,P0}'", "coupon_codes = '{p4}'", `pricing_snapshot = '{"v": 1}'`} {
		code := s.order(false, item(licence, 1))
		s.set(code, change)
		s.staff("PATCH", order(code, "lines"), M{"lines": []M{item(licence, 2)}})
	}
	code := s.order(false, item(licence, 1))
	r.Insert("promotion_usage", M{"promotion_id": r.ID(14, 4), "order_id": s.id(code)})
	s.staff("PATCH", order(code, "lines"), M{"lines": []M{item(licence, 2)}})
}

func shipWhole(r *R) {
	s := open(r, M{"storefrontUrl": "https://own.example.com/", "emailFrom": "own@example.com"})
	id := r.Customer(1, nil)
	a, b, unpaid := s.order(true, item(plain, 2), item(licence, 1), item(knifeTwo, 1)), s.order(true, item(plain, 1), item(plain, 2)), s.order(false, item(plain, 1))
	s.set(a, "customer_id = '"+id+"'")
	s.guest(b)
	ship := func(code string, body M) { s.staff("POST", order(code, "fulfill"), body) }
	ship(a, M{"state": "Delivered"})
	ship(a, M{"trackingCode": "1Z999AA10123456784", "carrier": "UPS"})
	ship(a, M{})                                     // again: nothing leaves
	ship(a, M{"trackingCode": "NEW", "carrier": ""}) // a corrected number
	ship(a, M{"state": "Delivered"})
	ship(a, M{"state": "Delivered"})
	ship(a, M{})
	ship(b, M{"trackingCode": ""})
	ship(unpaid, M{})
	ship("none", M{})
	ship("%E0%A4", M{})
	c := s.order(true, item(plain, 2))
	r.Insert("fulfillment", M{"id": r.ID(15, 0), "order_id": s.id(c), "tracking_code": "WAIT", "created_at": old, "updated_at": old})
	ship(c, M{"carrier": "DHL"}) // a prepared shipment leaves
	d := s.order(true, item(plain, 1))
	r.Insert("fulfillment", M{"id": r.ID(15, 1), "order_id": s.id(d), "state": "Cancelled", "created_at": old, "updated_at": old})
	ship(d, M{"state": "Delivered"})
	ship(d, M{})
	for i, state := range []string{"Refunded", "PartiallyRefunded", "Cancelled"} {
		e := s.order(true, item(licence, 1+i))
		s.set(e, "state = '"+state+"'")
		ship(e, M{})
	}
	f := s.order(true, item(licence, 1))
	s.set(f, unreconciled)
	ship(f, M{})
}

// shipRest: an order that is not simply paid with nothing sent.
func shipRest(r *R) {
	s := open(r, nil)
	s.stock(0, 100)
	ship := func(code string, body M) {
		s.staff("POST", order(code, "fulfill"), body)
		s.staff("GET", "/v1/admin/orders/"+code, nil)
	}
	part := func(code, sku string, n int, tracking string) {
		s.staff("POST", order(code, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(code, sku), "quantity": n}}, "trackingCode": tracking})
	}
	a := s.order(true, item(plain, 3), item(knifeTwo, 1), item(licence, 2))
	s.guest(a)
	part(a, plain, 1, "A1")
	ship(a, M{"trackingCode": "A2", "carrier": "UPS"}) // the rest leaves as a second box
	ship(a, M{"trackingCode": "A3"})                   // nothing is left: the number is corrected
	ship(a, M{"state": "Delivered"})
	ship(a, M{})
	b := s.order(true, item(plain, 2))
	part(b, plain, 1, "B1")
	ship(b, M{"state": "Delivered"})
	ship(b, M{"trackingCode": "B2"}) // the first box arrived, the second leaves now
	c := s.order(true, item(plain, 1), item(waiting, 1))
	s.guest(c)
	ship(c, M{})
	part(c, plain, 1, "C1")
	ship(c, M{"trackingCode": "C2"})
	ship(c, M{"state": "Delivered"})
	r.SQL("UPDATE product_variant SET is_pre_order = false WHERE id = '" + r.ID(4, 2) + "'")
	ship(c, M{"trackingCode": "C3"})
	d := s.order(true, item(plain, 2))
	part(d, plain, 1, "D1")
	r.SQL("UPDATE fulfillment SET state = 'Cancelled', created_at = '" + old + "' WHERE order_id = '" + s.id(d) + "'")
	ship(d, M{"state": "Delivered"})
	ship(d, M{"trackingCode": "D2"})
	e := s.order(true, item(plain, 1))
	r.Insert("fulfillment", M{"id": r.ID(15, 0), "order_id": s.id(e), "state": "Cancelled", "tracking_code": "E0", "created_at": old, "updated_at": old})
	r.SQL("UPDATE order_line SET fulfilled_qty = quantity WHERE order_id = '" + s.id(e) + "'")
	ship(e, M{"trackingCode": "E1"}) // sent once, that shipment was cancelled, and nothing is open
	f := s.order(true, item(plain, 2))
	part(f, plain, 1, "F1")
	r.Insert("fulfillment", M{"id": r.ID(15, 1), "order_id": s.id(f), "tracking_code": "F-WAIT"}) // the next box is prepared
	ship(f, M{})
}

func shipPart(r *R) {
	s := open(r, nil)
	code := s.order(true, item(plain, 3), item(knifeTwo, 1), item(licence, 1), item(waiting, 1))
	other := s.order(true, item(plain, 1))
	s.guest(code)
	for i, enabled := range []bool{true, false} {
		r.Insert("location", M{"id": r.ID(16, i), "name": fmt.Sprint("Place ", i), "code": fmt.Sprint("p", i), "enabled": enabled, "created_at": old})
	}
	r.Insert("stock_location", M{"variant_id": r.ID(4, 0), "location_id": r.ID(16, 0), "on_hand": 1})
	send := func(body M) { s.staff("POST", order(code, "fulfillments"), body) }
	part := func(sku string, n int) M { return M{"orderLineId": s.line(code, sku), "quantity": n} }
	send(M{"lines": []M{part(plain, 4)}})
	send(M{"lines": []M{part(plain, 1), part(plain, 1)}})
	send(M{"lines": []M{{"orderLineId": s.line(other, plain), "quantity": 1}}})
	send(M{"lines": []M{part(plain, 1), part(waiting, 1)}})
	send(M{"lines": []M{part(plain, 1)}, "locationId": r.ID(16, 1)})
	send(M{"lines": []M{part(plain, 1)}, "locationId": r.ID(16, 9)})
	send(M{"lines": []M{part(plain, 2)}, "locationId": r.ID(16, 0), "trackingCode": "9400100000000000000000", "carrier": "USPS"})
	send(M{"lines": []M{part(plain, 1), part(knifeTwo, 1), part(licence, 1)}, "trackingCode": "123456789012"})
	send(M{"lines": []M{part(plain, 1)}})
	r.SQL("UPDATE product_variant SET is_pre_order = false WHERE id = '" + r.ID(4, 2) + "'")
	send(M{"lines": []M{part(waiting, 1)}})
	s.staff("POST", order(code, "fulfill"), M{"state": "Delivered"})
	send(M{"lines": []M{part(plain, 1)}})
	s.staff("POST", order("none", "fulfillments"), M{"lines": []M{part(plain, 1)}})
	s.set(other, unreconciled)
	s.staff("POST", order(other, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(other, plain), "quantity": 1}}})
	unpaid := s.order(false, item(plain, 1))
	s.staff("POST", order(unpaid, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(unpaid, plain), "quantity": 1}}})
}

func shipBackorder(r *R) {
	s := open(r, nil)
	a, b := s.order(true, item(plain, 1), item(short, 3)), s.order(true, item(short, 1))
	s.staff("POST", order(a, "fulfill"), M{}) // two of the three have not arrived
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, short), "quantity": 2}}})
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, short), "quantity": 1}}})
	s.staff("POST", order(b, "fulfill"), M{})
	s.staff("POST", "/v1/admin/variants/"+r.ID(4, 1)+"/stock/receive", M{"quantity": 2, "idempotencyKey": "one"})
	s.staff("POST", order(a, "fulfill"), M{"trackingCode": "T"}) // what is left has not all arrived
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, short), "quantity": 2}, {"orderLineId": s.line(a, plain), "quantity": 1}}})
	s.staff("POST", order(b, "fulfill"), M{})
	r.SQL("UPDATE stock SET incoming = 0, on_hand = 0 WHERE variant_id = '" + r.ID(4, 1) + "'") // a count that drifted
	s.staff("POST", order(b, "fulfill"), M{})
}

func shipMany(r *R) {
	s := open(r, nil)
	a, b, c, unpaid := s.order(true, item(plain, 1)), s.order(true, item(knifeTwo, 2)), s.order(true, item(licence, 1)), s.order(false, item(plain, 1))
	s.guest(a)
	s.set(c, unreconciled)
	many := func(orders ...M) { s.staff("POST", "/v1/admin/orders/bulk-fulfill", M{"orders": orders}) }
	many(M{"code": a, "trackingCode": "X"}, M{"code": "none"}, M{"code": unpaid}, M{"code": c}, M{"code": a, "trackingCode": "LAST", "carrier": "DHL"}, M{"code": b, "state": "Delivered"})
	many(M{"code": a, "state": "Delivered"}, M{"code": b})
	many(M{"code": a}, M{"code": b, "carrier": "UPS"})
	d, e, f, g := s.order(true, item(plain, 1)), s.order(true, item(short, 2)), s.order(true, item(plain, 1)), s.order(true, item(waiting, 1), item(plain, 1))
	many(M{"code": d}, M{"code": e}, M{"code": g}, M{"code": f}) // e has not arrived and g waits: the others leave
}

func shipEdited(r *R) {
	s := open(r, nil)
	code := s.order(true, item(plain, 3), item(knifeTwo, 2))
	// An edit took two units off and added a fee.
	r.SQL("UPDATE order_line SET cancelled_qty = 2, edit_removed_qty = 2 WHERE id = '" + s.line(code, knifeTwo) + "'")
	r.SQL("UPDATE order_line SET cancelled_qty = 1, edit_removed_qty = 1 WHERE id = '" + s.line(code, plain) + "'")
	r.Insert("order_adjustment", M{"id": r.ID(17, 0), "order_id": s.id(code), "label": "Gift <wrap>", "amount": 300, "created_at": old})
	s.staff("GET", order(code, "invoice"), nil)
	s.staff("GET", order(code, "invoice?format=html"), nil)
	s.staff("GET", order(code, "packing-slip"), nil)
	s.staff("POST", order(code, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(code, knifeTwo), "quantity": 1}}})
	s.staff("POST", order(code, "fulfill"), M{})
}

func carriers(r *R) {
	s := open(r, nil)
	for _, c := range [][2]string{{"usps", "9400 1000"}, {"US Postal", "1"}, {"UPS", "1Z&<>"}, {"ups ground", "1"}, {"United Parcel Service", "2"}, {"FedEx Home", "3"}, {"DHL", "4"}, {"Courier", "9205590164917312751089"},
		{"Courier", "1z999aa10123456784"}, {"", "92055901649173127510"}, {"Van", ""}} {
		code := s.order(true, item(licence, 1))
		s.guest(code)
		b := M{"trackingCode": c[1]}
		if c[0] != "" {
			b["carrier"] = c[0]
		}
		s.staff("POST", order(code, "fulfill"), b)
	}
}

func cancelOne(r *R) {
	s := open(r, nil)
	id := r.Customer(1, nil)
	code := s.order(false, item(plain, 2), item(short, 3), item(plain, 1), item(licence, 1), item(waiting, 1))
	s.set(code, "customer_id = '"+id+"'")
	r.Insert("loyalty_ledger", M{"id": r.ID(18, 0), "customer_id": id, "kind": "adjust", "points": 500, "created_at": old})
	r.Insert("loyalty_ledger", M{"id": r.ID(18, 1), "customer_id": id, "order_id": s.id(code), "kind": "redeem", "points": -200, "created_at": old})
	s.staff("POST", order(code, "cancel"), M{"reason": "changed mind"})
	s.staff("POST", order(code, "cancel"), M{})
	s.staff("POST", order("none", "cancel"), M{})
	paid, held, edited, imported := s.order(true, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1))
	s.staff("POST", order(paid, "cancel"), M{})
	s.attempt(held, 0, M{"status": "unknown"})
	s.staff("POST", order(held, "cancel"), M{})
	r.Insert("order_edit", M{"id": r.ID(19, 0), "order_id": s.id(edited), "actor": "x", "created_at": old, "before": M{}, "after": M{}, "settlement": M{"phase": "prepared"}})
	s.staff("POST", order(edited, "cancel"), M{})
	s.set(imported, unreconciled)
	s.staff("POST", order(imported, "cancel"), M{})
	failed := s.order(false, item(plain, 1))
	s.attempt(failed, 1, M{"status": "failed", "operation": "charge"})
	r.Insert("payment", M{"id": r.ID(20, 0), "order_id": s.id(failed), "amount": 1, "method": "nmi", "state": "Declined", "created_at": old})
	s.staff("POST", order(failed, "cancel"), M{})
}

func (s *shop) attempt(code string, i int, row M) {
	a := M{"id": s.ID(21, i), "order_id": s.id(code), "operation": "charge", "method": "nmi", "account_id": "a", "mode": "live", "amount": 100, "currency": "USD", "idempotency_key": fmt.Sprint("k", i), "fingerprint": "f",
		"status": "settled", "context": M{"a": M{"b": 1.5}}, "provider_ref": fmt.Sprint("ref", i), "created_at": old, "updated_at": old}
	for k, v := range row {
		a[k] = v
	}
	s.Insert("payment_attempt", a)
}

func cancelMany(r *R) {
	s := open(r, nil)
	a, b, paid, held, edited, imported := s.order(false, item(plain, 2)), s.order(false, item(licence, 1)), s.order(true, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1))
	s.attempt(held, 0, M{"status": "pending"})
	r.Insert("order_edit", M{"id": r.ID(19, 0), "order_id": s.id(edited), "actor": "x", "created_at": old, "before": M{}, "after": M{}, "settlement": M{"phase": "awaiting_tender"}})
	s.set(imported, unreconciled)
	s.staff("POST", "/v1/admin/orders/bulk-cancel", M{"codes": []string{a, "none", paid, held, a, edited, imported, b}})
	s.staff("POST", "/v1/admin/orders/bulk-cancel", M{"codes": []string{a, b}})
}

func trash(r *R) {
	s := open(r, nil)
	a, b := s.order(true, item(plain, 1)), s.order(false, item(plain, 1))
	for _, action := range []string{"bulk-restore", "bulk-soft-delete", "bulk-soft-delete", "bulk-restore"} {
		s.staff("POST", "/v1/admin/orders/"+action, M{"codes": []string{a, "none", b, a}})
	}
}

func purge(r *R) {
	s := open(r, nil)
	id := r.Customer(1, nil)
	codes := []string{}
	do := func(body M) { body["codes"] = codes; s.staff("POST", "/v1/admin/orders/bulk-purge", body) }
	full := s.order(true, item(plain, 3), item(licence, 1), item(short, 2))
	s.set(full, "customer_id = '"+id+"'")
	s.staff("POST", order(full, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(full, plain), "quantity": 1}}})
	o := s.id(full)
	payment := r.Value("SELECT id::text FROM payment WHERE order_id = '" + o + "'")
	s.attempt(full, 0, M{"provider_observed_at": "2026-01-02T03:04:05.6789Z", "result": M{"x": nil}, "payment_id": payment})
	s.attempt(full, 1, M{"status": "failed", "context": nil})
	r.Insert("refund", M{"id": r.ID(22, 0), "order_id": o, "amount": 5, "state": "Settled", "payment_id": payment, "created_at": old})
	r.Insert("refund_line", M{"refund_id": r.ID(22, 0), "order_line_id": s.line(full, plain), "quantity": 1, "amount": 5, "id": r.ID(22, 9)})
	r.Insert("return_request", M{"id": r.ID(23, 0), "order_id": o, "status": "requested", "created_at": old, "updated_at": old})
	r.Insert("return_line", M{"id": r.ID(23, 9), "return_id": r.ID(23, 0), "order_line_id": s.line(full, plain), "quantity": 1})
	r.Insert("gift_card", M{"id": r.ID(24, 0), "code": "G", "initial_balance": 5, "balance": 5, "created_at": old, "updated_at": old})
	r.Insert("gift_card_transaction", M{"id": r.ID(25, 0), "gift_card_id": r.ID(24, 0), "order_id": o, "amount": -5, "created_at": old})
	r.Insert("cart", M{"id": r.ID(27, 0), "token": "t", "converted_order_id": o, "created_at": old, "updated_at": old})
	r.Insert("subscription", M{"id": r.ID(29, 0), "order_id": o, "customer_id": id, "stripe_subscription_id": "sub", "status": "active", "created_at": old, "updated_at": old})
	r.Insert("dispute", M{"id": r.ID(30, 0), "order_id": o, "payment_id": payment, "provider": "stripe", "provider_ref": "dp", "status": "open", "created_at": old, "updated_at": old})
	r.Insert("order_adjustment", M{"id": r.ID(17, 0), "order_id": o, "label": "x", "amount": 1, "created_at": old})
	r.Insert("order_edit", M{"id": r.ID(19, 0), "order_id": o, "actor": "x", "created_at": old, "before": M{}, "after": M{}})
	r.Insert("imported_order_modification", M{"id": r.ID(38, 0), "order_id": o, "source_key": "k", "source_id": "1", "source_digest": "d", "source_record": "{}", "scope_disposition": "selected_channel", "price_change": 0, "note": "n"})
	unpaid, held, credited, imported, kept := s.order(false, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1)), s.order(false, item(plain, 1))
	s.attempt(held, 2, M{"status": "processing"})
	s.set(imported, unreconciled)
	codes = []string{full, unpaid}
	do(M{}) // not trashed
	codes = []string{full, "none", unpaid, held, credited, imported, full}
	s.staff("POST", "/v1/admin/orders/bulk-soft-delete", M{"codes": codes})
	r.Insert("promotion", M{"id": r.ID(14, 0), "code": "CR", "type": "account_credit", "value": 0, "stack_order": 1})
	do(M{})
	do(M{"force": true})
	do(M{"force": true, "reason": " test order "})
	codes = []string{kept}
	do(M{"force": true, "reason": "x"})
}

func purgeExpired(r *R) {
	s := open(r, nil)
	var list []string
	for i := range 6 {
		list = append(list, s.order(false, item(plain, 1), item(licence, 1+i)))
	}
	s.staff("POST", "/v1/admin/orders/bulk-cancel", M{"codes": list[:5]})
	r.SQL("UPDATE audit_log SET at = '" + old + "' WHERE to_state = 'Cancelled'")
	s.attempt(list[1], 0, M{"status": "settled"})
	s.attempt(list[2], 1, M{"status": "failed"})
	s.set(list[3], `metadata = '{"retainCancelled": true}'`)
	r.SQL("UPDATE order_line SET cancelled_qty = 0 WHERE order_id = '" + s.id(list[4]) + "'") // still holds a unit
	clear := func() { r.Job("/purge-cancelled", map[string][]string{"hours": {"24"}}) }
	clear()
	clear()
	// Between the job's look and its lock one order is restored and another is paid. Both stay.
	restored, paid := s.order(false, item(plain, 1)), s.order(false, item(plain, 1))
	s.staff("POST", "/v1/admin/orders/bulk-cancel", M{"codes": []string{restored, paid}})
	r.SQL("UPDATE audit_log SET at = '" + old + "' WHERE to_state = 'Cancelled'")
	r.While([]string{`UPDATE "order" SET state = 'PendingPayment' WHERE id = '` + s.id(restored) + `'`,
		"INSERT INTO payment (id, store_id, order_id, amount, method, state, created_at) VALUES ('" + r.ID(20, 0) + "', '" + r.Store + "', '" + s.id(paid) + "', 1, 'nmi', 'Settled', '" + old + "')"}, clear)
}

func documents(r *R) {
	s := open(r, nil)
	for _, c := range []string{"EUR", "JPY", "KWD", "GBP"} {
		r.SQL("UPDATE store SET currency = '" + c + "' WHERE id = '" + r.Store + "'")
		code := s.order(true, item(plain, 2), item(short, 1), item(licence, 1))
		s.staff("GET", order(code, "invoice"), nil)
		s.staff("GET", order(code, "invoice?format=html"), nil)
		s.staff("GET", order(code, "packing-slip?format=html"), nil)
	}
	a := s.order(false, item(plain, 1))
	for _, change := range []string{`shipping_address = NULL`, `shipping_address = '{"fullName": 5, "line1": true, "city": " ", "country": {"a": 1}, "phone": "<1>"}', placed_at = '2026-02-03T23:59:59.999Z'`,
		`billing_address = '{"fullName": "Bill \"B\"", "postalCode": 90001}', discount_total = 100, grand_total = 123456789, tax_total = -5`, `billing_address = '[]'`} {
		s.set(a, change)
		s.staff("GET", order(a, "invoice?format=html"), nil)
		s.staff("GET", order(a, "invoice"), nil)
		s.staff("GET", order(a, "packing-slip"), nil)
	}
}

func trackingPreview(r *R) {
	s := open(r, nil)
	a, b, c, unpaid, away := s.order(true, item(plain, 2), item(waiting, 1)), s.order(true, item(plain, 1)), s.order(true, item(licence, 1)), s.order(false, item(plain, 1)), s.order(true, item(plain, 1))
	r.SQL(`UPDATE "order" SET code = 'DD' || (10000 + code::int)::text WHERE store_id = '` + r.Store + `'`)
	dd := func(code string) string { return r.Value("SELECT 'DD' || (10000 + " + code + ")::text") }
	s.guest(dd(b))
	s.staff("POST", order(dd(b), "fulfill"), M{"trackingCode": "SENT"})
	s.staff("POST", "/v1/admin/orders/bulk-soft-delete", M{"codes": []string{dd(away)}})
	s.set(dd(c), unreconciled)
	try := func(body M) { s.staff("POST", "/v1/admin/import-tracking/preview", body) }
	near := dd(a)[:6] + "9"
	try(M{"rows": []M{{"code": " #" + strings.ToLower(dd(a)) + " ", "tracking": " 1Z 999 AA1 0123456784 "}, {"code": dd(a), "tracking": "2"}, {"code": dd(b), "tracking": "sent"}, {"code": dd(b), "tracking": "x"}, {"code": dd(c), "tracking": "1"},
		{"code": dd(unpaid), "tracking": "1"}, {"code": dd(away), "tracking": "1"}, {"code": near, "tracking": "1"}, {"code": "ZZZ", "tracking": "1"}, {"code": "", "tracking": "1"}, {"code": "x", "tracking": " "},
		{"code": "Q1", "tracking": "123456789012", "carrier": "  "}, {"code": "Q2", "tracking": "420900019400100000000000000000", "carrier": " DHL "}}})
	try(M{"csv": "Product Shipment Datasheet - May\nOrderId;Shpack_TrackingId;Provider\n" + dd(a) + ";9400;UPS\n111-1234567-1234567;1;\n;5;\n" + strings.ToLower(dd(a)) + ";9400;\n" + dd(b) + ";7;\n"})
	try(M{"csv": "\uFEFF\"order\"\"s\",x\r\n\"" + dd(a) + "\",\"12\r\n34\",\"Fed\"\"Ex\"\r\n"})
	try(M{"csv": "tracking\tcode\tcarrier\n1\t" + dd(a) + "\n2"})
	try(M{"csv": "carrier\nUPS\n"})
	try(M{"csv": dd(a) + ",1"})
	s.staff("POST", order(dd(b), "fulfill"), M{"state": "Delivered"})
	r.Insert("fulfillment", M{"id": r.ID(15, 0), "order_id": s.id(dd(unpaid)), "tracking_code": "WAIT", "created_at": old, "updated_at": old})
	r.SQL("UPDATE order_line SET fulfilled_qty = quantity WHERE order_id = '" + s.id(dd(unpaid)) + "'")
	r.SQL(`UPDATE "order" SET state = 'PartiallyRefunded' WHERE id = '` + s.id(dd(unpaid)) + `'`)
	try(M{"rows": []M{{"code": dd(b), "tracking": "x"}, {"code": dd(unpaid), "tracking": "wait"}}})
}

func trackingImport(r *R) {
	s := open(r, nil)
	a, b, c, d := s.order(true, item(plain, 2), item(waiting, 1), item(licence, 1)), s.order(true, item(short, 3)), s.order(true, item(plain, 1)), s.order(true, item(plain, 1))
	s.guest(a)
	s.guest(d)
	send := func(body M) { s.staff("POST", "/v1/admin/import-tracking", body) }
	send(M{"rows": []M{{"code": a, "tracking": "1Z999AA10123456784"}, {"code": b, "tracking": "B1", "carrier": "Van"}, {"code": a, "tracking": "again"}, {"code": "none", "tracking": "1"}, {"code": "", "tracking": ""}}})
	send(M{"rows": []M{{"code": a, "tracking": "1Z999AA10123456784"}, {"code": b, "tracking": "B2"}}, "source": "grid"}) // one known, one corrected
	send(M{"csv": "order code,tracking code\n" + a + ",A2\n" + c + ",C1\n", "source": "csv", "fileName": "may.csv"})
	// The count drifted: part of it cannot have come from here or from what is coming.
	e := s.order(true, item(short, 2))
	r.SQL("UPDATE stock SET on_hand = 0, incoming = 1 WHERE variant_id = '" + r.ID(4, 1) + "'")
	send(M{"rows": []M{{"code": e, "tracking": "E1"}, {"code": d, "tracking": "D1"}}})
	f := s.order(true, item(licence, 1))
	r.Insert("fulfillment", M{"id": r.ID(15, 0), "order_id": s.id(f), "created_at": old, "updated_at": old})
	r.SQL("UPDATE order_line SET fulfilled_qty = quantity WHERE order_id = '" + s.id(f) + "'")
	s.guest(f)
	send(M{"rows": []M{{"code": f, "tracking": "F1"}}})
	s.staff("GET", "/v1/admin/import-tracking/recent", nil)
}

func trackingBatches(r *R) {
	s := open(r, nil)
	s.stock(0, 300)
	r.SQL(`INSERT INTO "order" (id, store_id, code, state, grand_total, placed_at, created_at) SELECT ('00000050-0000-4000-8000-0000' || lpad(to_hex(` + fmt.Sprint(r.N*1000) + ` + n), 8, '0'))::uuid, '` + r.Store + `', 'B' || n, 'Paid', 1, '` + old + `', '` + old + `' FROM generate_series(1, 230) n`)
	r.SQL(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total)
		SELECT ('00000051' || substr(id::text, 9))::uuid, store_id, id, '` + r.ID(4, 0) + `', 'KNIFE', 'Knife', 1, 1, 1, 1 FROM "order" WHERE store_id = '` + r.Store + `' AND code LIKE 'B%'`)
	var rows []M
	for i := 1; i <= 230; i++ {
		rows = append(rows, M{"code": fmt.Sprint("B", i), "tracking": fmt.Sprint("T", i)})
	}
	rows[150]["code"] = "B7" // known from the first batch
	s.staff("POST", "/v1/admin/import-tracking", M{"rows": rows})
}

func openOrders(r *R) {
	s := open(r, nil)
	id := r.Customer(1, M{"first_name": "Cus", "last_name": "Tomer", "phone": "0123"})
	a, b, c, d, e := s.order(true, item(plain, 2), item(licence, 1)), s.order(true, item(plain, 1)), s.order(true, item(plain, 1)), s.order(false, item(plain, 1)), s.order(true, item(licence, 1))
	s.guest(a)
	s.set(b, "customer_id = '"+id+"', placed_at = '2026-03-01T00:00:00Z', is_pre_order = true")
	s.set(c, "placed_at = NULL, shipping_address = NULL, billing_address = '{\"fullName\": \" Bill \", \"phone\": \"777\"}', created_at = '2026-02-01T00:00:00Z'")
	s.staff("POST", order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, plain), "quantity": 1}}, "trackingCode": "HALF"})
	s.staff("POST", order(e, "fulfill"), M{})
	_ = d
	for _, q := range []string{"", "?limit=1", "?limit=2&q=", "?q=tomer", "?q=GUEST.", "?q=bill", "?q=77", "?q=" + b, "?q=%25", "?q=nobody", "?q=a&q=b"} {
		s.staff("GET", "/v1/admin/fulfillment/open-orders"+q, nil)
	}
}

// exported fills a store with one order of every kind an export tells apart.
func exported(s *shop) []string {
	id := s.Customer(1, M{"first_name": "=Cus", "last_name": "Tomer, \"T\""})
	var codes []string
	for i, change := range []string{"customer_id = '" + id + "'", "state = 'Cancelled'", "state = 'Refunded'", "is_pre_order = true", "is_demo = true", "deleted_at = '" + old + "'", "grand_total = grand_total + 500", "coupon_codes = '{SALE}'", unreconciled + ", grand_total = 1"} {
		code := s.order(true, item(plain, 1), item(licence, 1+i%2))
		s.guest(code)
		s.set(code, change+fmt.Sprintf(", placed_at = '2026-03-%02dT0%d:00:00.123456Z', created_at = '2026-03-%02dT0%d:00:00Z'", i+1, i, i+1, i))
		codes = append(codes, code)
	}
	return codes
}

func (s *shop) shipments(codes []string) {
	s.staff("POST", order(codes[0], "fulfill"), M{"trackingCode": "-T1", "carrier": "UPS"})
	s.staff("POST", order(codes[3], "fulfillments"), M{"lines": []M{{"orderLineId": s.line(codes[3], licence), "quantity": 1}}, "trackingCode": "T2"})
	s.staff("POST", order(codes[7], "fulfill"), M{"trackingCode": "T3"})
	s.staff("POST", order(codes[7], "fulfill"), M{"state": "Delivered"})
}

func export(r *R) {
	s := open(r, nil)
	codes := exported(s)
	s.shipments(codes)
	r.Insert("promotion", M{"id": r.ID(14, 0), "code": "Sale", "type": "percentage", "value": 1, "stack_order": 1})
	s.set(codes[7], "promotion_id = '"+r.ID(14, 0)+"', shipping_method_code = NULL, shipping_method_name = NULL")
	unpaid := s.order(false, item(plain, 1))
	s.set(unpaid, "placed_at = '2026-03-20T00:00:00Z', shipping_address = '{\"fullName\": \"@Sum\", \"country\": \"de\", \"line1\": \"a\\nb\"}'")
	r.SQL("UPDATE order_line SET edit_removed_qty = 1, cancelled_qty = 1, product_name = NULL, line_discount = 5 WHERE id = '" + s.line(codes[1], licence) + "'")
	all := "code,date,email,customerName,customerPhone,state,paymentStatus,fulfillmentStatus,orderStatus,preOrder,fulfillment,tracking,paymentMethod,shippingMethod,coupon,subtotal,discount,shipping,tax,total,currency,shipName,shipLine1,shipLine2,shipCity,shipRegion,shipPostal,country,phone,sku,item,quantity,unitPrice,lineDiscount,lineTotal"
	const from = "from=2026-01-01"
	s.staff("GET", "/v1/admin/export/orders/columns", nil)
	for _, q := range []string{"", from, from + "&rows=line", from + "&columns=" + all, from + "&rows=line&columns=" + all, from + "&columns=sku,quantity", from + "&rows=line&columns=code,,x,code,%20total%20", "from=2026-03-02&to=2026-03-04", "to=2026-03-02",
		"from=x&days=3650", "days=0", "days=-5", "days=x", "days=1.5", from + "&state=Paid", from + "&status=open", from + "&status=active", from + "&status=nope", from + "&paymentStatus=balance_due", from + "&paymentStatus=pending", from + "&fulfillmentStatus=fulfilled",
		from + "&fulfillmentStatus=partially_fulfilled", from + "&fulfillmentStatus=delivered", from + "&preOrder=1", from + "&excludeDemo=true&trashed=0", from + "&trashed=1", from + "&paymentMethod=Manual", from + "&paymentMethod=stripe",
		from + "&shippingMethod=ground", from + "&shippingMethod=__none__", from + "&country=de", from + "&coupon=SALE", from + "&q=tomer", from + "&q=" + codes[2]} {
		s.staff("GET", "/v1/admin/export/orders?"+q, nil)
		if len(q) < 60 || strings.Contains(q, "line&columns") {
			s.staff("GET", "/v1/admin/export/orders.xlsx?"+q, nil)
		}
	}
}

func exportPage(r *R) {
	s := open(r, nil)
	s.stock(0, 30)
	codes := exported(s)
	s.shipments(codes)
	r.Insert("order_edit", M{"id": r.ID(19, 0), "order_id": s.id(codes[3]), "actor": "x", "created_at": old, "before": M{}, "after": M{}, "settlement": M{"phase": "failed"}})
	auth, unpaid := s.order(false, item(plain, 1)), s.order(false, item(plain, 1))
	_ = unpaid
	r.Insert("payment", M{"id": r.ID(20, 0), "order_id": s.id(auth), "amount": 1, "method": "nmi", "state": "Authorized", "created_at": old})
	s.set(auth, `shipping_address = '{"streetLine1": "Old 1", "streetLine2": "Old 2", "countryCode": "NL", "phoneNumber": "9", "fullName": ""}', metadata = NULL, created_at = '2026-04-01T00:00:00Z'`)
	r.SQL("UPDATE order_line SET variant_name = 'Knife', product_name = 'Knife' WHERE id = '" + s.line(auth, plain) + "'")
	r.SQL("UPDATE order_line SET edit_removed_qty = 1, cancelled_qty = 1 WHERE id = '" + s.line(codes[2], plain) + "'")
	const every = "statuses=Processing,Pre-ordered,PaymentAuthorized,PartiallyShipped,Shipped,PartiallyDelivered,Delivered,Modifying,ArrangingAdditionalPayment,Refunded,Cancelled"
	for _, q := range []string{"", every, "statuses=", "statuses=Nope,%20Shipped", every + "&fromDate=2026-03-02&toDate=2026-03-03", every + "&fromDate=x"} {
		s.staff("GET", "/v1/admin/order-export/count?"+q, nil)
	}
	for _, q := range []string{"", every, every + "&rows=order", every + "&columns=orderCode,quantity,sku,orderTotalUsd,quantity,x", every + "&rows=order&columns=quantity,orderCode,sku,trackingNumber", "statuses=Refunded&rows=x&format=x", every + "&toDate=2026-03-03"} {
		s.staff("GET", "/v1/admin/order-export?"+q, nil)
		s.staff("GET", "/v1/admin/order-export?format=csv&"+q, nil)
	}
}

func exportLarge(r *R) { // more than one page of 2000
	s := open(r, nil)
	r.SQL(`INSERT INTO "order" (id, store_id, code, state, grand_total, placed_at, created_at) SELECT ('00000050-0000-4000-8000-0000' || lpad(to_hex(` + fmt.Sprint(r.N*10000) + ` + n), 8, '0'))::uuid, '` + r.Store + `', 'B' || n, 'Paid', n,
		'2026-01-02T00:00:00Z'::timestamptz + (n / 3) * interval '1 microsecond', '` + old + `' FROM generate_series(1, 4100) n`)
	r.SQL(`INSERT INTO order_line (id, store_id, order_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total)
		SELECT ('0000005' || k || substr(id::text, 9))::uuid, store_id, id, 'S' || k, 'x', 1, 1, 1, 1 FROM "order", generate_series(1, 2) k WHERE store_id = '` + r.Store + `' AND code LIKE 'B%'`)
	s.staff("GET", "/v1/admin/export/orders.xlsx?from=2026-01-01&columns=code,total", nil)
	s.staff("GET", "/v1/admin/export/orders.xlsx?from=2026-01-01&rows=line&columns=code,sku", nil)
	r.SQL("DELETE FROM order_line WHERE store_id = '" + r.Store + "'")
	r.SQL(`DELETE FROM "order" WHERE store_id = '` + r.Store + `'`)
}

func carts(r *R) {
	s := open(r, nil)
	id := r.Customer(1, nil)
	code := s.order(true, item(plain, 1))
	for i := range 5 {
		row := M{"id": r.ID(27, i), "token": fmt.Sprint("cart-", i), "created_at": old, "updated_at": fmt.Sprintf("2026-02-0%dT00:00:00Z", i+1)}
		switch i {
		case 1:
			row["customer_id"] = id
		case 2:
			row["email"], row["customer_id"], row["status"] = "own@example.com", id, "abandoned"
		case 3:
			row["converted_order_id"] = s.id(code)
		}
		r.Insert("cart", row)
		if i != 4 {
			r.Insert("cart_line", M{"id": r.ID(28, i), "cart_id": r.ID(27, i), "sku": plain, "quantity": i + 1, "created_at": old})
		}
	}
	for _, q := range []string{"", "?page=1&pageSize=2", "?page=2&pageSize=2", "?page=9"} {
		s.staff("GET", "/v1/admin/abandoned-carts"+q, nil)
	}
}

func deliver(r *R) {
	s := open(r, M{"seo": M{"productUrlPattern": "/p/{slug}/"}})
	id := r.Customer(1, nil)
	var codes []string
	for i := range 8 {
		c := s.order(true, item(plain, 1), item(licence, 1))
		s.guest(c)
		codes = append(codes, c)
		body := M{"trackingCode": fmt.Sprint("T", i), "carrier": "UPS"}
		if i == 1 {
			body["trackingCode"] = "  "
		}
		if i != 2 {
			s.staff("POST", order(c, "fulfill"), body)
		}
	}
	age := "UPDATE fulfillment SET updated_at = '2026-01-02T03:04:05Z'::timestamptz + (SELECT o.code FROM \"order\" o WHERE o.id = order_id)::int * interval '1 second' WHERE store_id = '" + r.Store + "'"
	r.SQL(age + " AND tracking_code <> 'T3'") // T3 is recent
	s.staff("POST", "/v1/admin/orders/bulk-soft-delete", M{"codes": []string{codes[4]}})
	r.Insert("fulfillment", M{"id": r.ID(15, 0), "order_id": s.id(codes[5]), "state": "Shipped", "tracking_code": "A5", "carrier": "DHL", "created_at": old, "updated_at": "2026-01-03T00:00:00Z"})
	r.Insert("fulfillment", M{"id": r.ID(15, 1), "order_id": s.id(codes[5]), "state": "Cancelled", "created_at": old, "updated_at": old})
	r.SQL("UPDATE order_line SET product_name = NULL, variant_id = NULL WHERE order_id = '" + s.id(codes[6]) + "'") // no page left to review
	s.set(codes[7], "metadata = NULL, customer_id = '"+id+"'")
	run := func(body M) { s.staff("POST", "/v1/admin/jobs/auto-deliver", body) }
	run(M{})
	run(M{"days": 1, "maxOrders": 2})
	run(M{"dryRun": false, "maxOrders": 1})
	run(M{"dryRun": false, "days": 30})
	run(M{"dryRun": false})
	r.Job("/deliver", map[string][]string{"store": {r.Store}, "days": {"0.000000001"}})
	r.SQL(`UPDATE store SET config = config || '{"reviews": {"enabled": false}}' WHERE id = '` + r.Store + `'`)
	r.SQL(age)
	r.Job("/deliver", map[string][]string{"store": {r.Store}, "days": {"10"}, "apply": {"1"}})
}

func returns(r *R) {
	s := open(r, nil)
	code := s.order(true, item(plain, 3), item(short, 1))
	s.guest(code)
	s.staff("POST", order(code, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(code, plain), "quantity": 2}}})
	ask := func(n int, restock bool) string {
		return s.staff("POST", order(code, "returns"), M{"lines": []M{{"orderLineId": s.line(code, plain), "quantity": n, "restock": restock}}, "reason": "too sharp"}).Text("id")
	}
	first, second := ask(1, true), ask(1, false)
	ask(9, true)
	s.staff("GET", "/v1/admin/returns", nil)
	s.staff("POST", "/v1/admin/returns/"+first+"/approve", M{}) // comes back on the shelf
	s.staff("POST", "/v1/admin/returns/"+first+"/approve", M{})
	s.staff("POST", "/v1/admin/returns/"+second+"/reject", nil)
	r.SQL("DELETE FROM email_outbox WHERE kind = 'return_declined'") // #664: the recorded engine told nobody
	third := ask(1, false)
	s.staff("POST", "/v1/admin/returns/"+third+"/approve", M{"restock": true})
	s.staff("POST", order(code, "fulfill"), M{"trackingCode": "REST"})
	s.staff("POST", order(code, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(code, short), "quantity": 1}}})
	s.staff("GET", "/v1/admin/returns?status=refunded", nil)
}

func quote(r *R) {
	s := open(r, nil)
	r.Insert("shipping_method", M{"id": r.ID(12, 2), "code": "free", "name": "Free", "calculator": M{"flat": 0, "min": 5000}})
	r.Insert("shipping_method", M{"id": r.ID(12, 3), "code": "ca", "name": "Canada", "calculator": M{"flat": 1500, "countries": []string{"CA"}}})
	r.SQL("UPDATE store SET shipping_taxable = true, tax_rate = 1000 WHERE id = '" + r.Store + "'")
	for i, p := range []M{{"code": "HALF", "type": "percentage", "value": 50}, {"code": "SHIP", "type": "free_shipping", "value": 0}} {
		p["id"], p["stack_order"] = r.ID(14, i), i
		r.Insert("promotion", p)
	}
	ask := func(b M) { r.Post("/v1/shop/shipping-methods", b) }
	for _, b := range []M{
		{}, {"country": "USA", "items": []M{item(plain, 1)}}, {"country": "US", "items": []M{}}, {"country": "US", "items": []M{item("", 1)}}, {"country": "US", "items": []M{item(plain, 0)}}, {"country": "US", "items": []M{item(plain, 10001)}},
		{"country": "US", "items": []M{item(plain, 1)}, "couponCodes": []string{""}}, {"country": "US", "items": []M{item(plain, 1)}, "couponCodes": strings.Split(strings.Repeat("a,", 20)+"b", ",")},
		{"country": "US", "items": []M{item(plain, 1)}, "couponCodes": []string{strings.Repeat("x", 256)}}, {"country": "US", "items": []M{item(plain, 1)}, "couponCodes": []string{strings.Repeat("\U0001F600", 200)}},
		{"country": "US", "items": []M{item(plain, 1)}, "redeemPoints": 0},
		{"country": "US", "items": []M{item(plain, 1)}}, {"country": "ca", "items": []M{item(plain, 1)}}, {"country": "CA", "items": []M{item(plain, 5), item(plain, 1)}}, {"country": "US", "items": []M{item(plain, 6)}, "couponCode": "half"},
		{"country": "US", "items": []M{item(plain, 6)}, "couponCode": "SHIP", "couponCodes": []string{}}, {"country": "US", "items": []M{item(plain, 1)}, "couponCodes": []string{"ship", "HALF"}, "redeemPoints": 5},
		{"country": "US", "items": []M{item(plain, 11)}}, {"country": "US", "items": []M{item("NONE", 1)}}, {"country": "US", "items": []M{item(plain, 1)}, "couponCode": ""},
	} {
		ask(b)
	}
	_ = s
	for range 45 { // more than a minute allows
		ask(M{"country": "US", "items": []M{item("NONE", 1)}})
	}
}

// together: two members of staff do the same thing at once. One wins; which one does not show.
func together(r *R) {
	s := open(r, nil)
	second := r.Staff(1, "owner", nil)
	r.SQL("UPDATE admin_user SET email = replace(email, 'owner', 'same') WHERE id = '" + r.ID(9, 0) + "'")
	twice := func(path string, body any) {
		r.Together(Req{Method: "POST", Path: path, Body: body, As: s.owner}, Req{Method: "POST", Path: path, Body: body, As: s.owner})
	}
	_ = second
	a := s.order(true, item(plain, 1), item(knifeTwo, 1))
	twice(order(a, "fulfillments"), M{"lines": []M{{"orderLineId": s.line(a, plain), "quantity": 1}}})
	b := s.order(false, item(plain, 1), item(knifeTwo, 1))
	twice(order(b, "cancel"), M{})
	c := s.order(true, item(plain, 1), item(licence, 1))
	twice(order(c, "fulfill"), M{"trackingCode": "ONE"})
	s.staff("POST", "/v1/admin/orders/bulk-soft-delete", M{"codes": []string{b}})
	twice("/v1/admin/orders/bulk-purge", M{"codes": []string{b}})
	d := s.order(true, item(plain, 1))
	twice("/v1/admin/import-tracking", M{"rows": []M{{"code": d, "tracking": "D"}}})
}

// sound checks what must hold for the stock whoever won: what is allocated is what open orders wait for, and what left the
// shelf was recorded once.
func (s *shop) sound(onHand map[int]int) {
	for _, i := range slices.Sorted(maps.Keys(onHand)) {
		had, v := onHand[i], s.ID(4, i)
		s.Note("%s: allocated %s, left %s", v,
			s.Value(`SELECT (allocated - (SELECT coalesce(sum(l.quantity - l.fulfilled_qty - l.cancelled_qty), 0) FROM order_line l WHERE l.variant_id = stock.variant_id))::text FROM stock WHERE variant_id = '`+v+`'`),
			s.Value(fmt.Sprintf(`SELECT (%d - on_hand - (SELECT coalesce(sum(l.fulfilled_qty), 0) FROM order_line l WHERE l.variant_id = stock.variant_id))::text FROM stock WHERE variant_id = '%s'`, had, v)))
	}
	s.Note("moved: %s, over: %s", s.Value(`SELECT ((SELECT coalesce(-sum(delta), 0) FROM stock_movement WHERE reason = 'fulfillment' AND store_id = '`+s.Store+`') - (SELECT coalesce(sum(fulfilled_qty), 0) FROM order_line WHERE variant_id IS NOT NULL AND store_id = '`+s.Store+`'))::text`),
		s.Value(`SELECT count(*)::text FROM order_line WHERE store_id = '`+s.Store+`' AND (fulfilled_qty + cancelled_qty > quantity OR fulfilled_qty < 0)`))
}

// answers notes any answer that no one should get.
func (s *shop) answers(list []accounttest.Response, allowed ...int) {
	for _, p := range list {
		if !slices.Contains(allowed, p.Status) {
			s.Note("answer %d %s", p.Status, p.Body)
		}
	}
}

const rounds = 12

// raceCancel: an unpaid order is cancelled, has its lines changed and is shipped at once. Shipping never wins: it is unpaid.
func raceCancel(r *R) {
	s := open(r, nil)
	s.stock(0, 500)
	s.stock(6, 500)
	r.Loose()
	for range rounds {
		code := s.order(false, item(plain, 2), item(knifeTwo, 2))
		s.answers(r.Race(
			Req{Method: "POST", Path: order(code, "cancel"), Body: M{}, As: s.owner},
			Req{Method: "PATCH", Path: order(code, "lines"), Body: M{"lines": []M{item(knifeTwo, 1), item(plain, 3)}}, As: s.owner},
			Req{Method: "POST", Path: "/v1/admin/orders/bulk-cancel", Body: M{"codes": []string{code}}, As: s.owner},
			Req{Method: "POST", Path: order(code, "fulfill"), Body: M{}, As: s.owner}), 200, 409)
		s.Note("cancelled %s, shipped %s", r.Value(`SELECT state::text FROM "order" WHERE id = '`+s.id(code)+`'`), r.Value("SELECT count(*)::text FROM fulfillment WHERE order_id = '"+s.id(code)+"'"))
	}
	r.Forget()
	s.sound(map[int]int{0: 500, 6: 500})
}

// raceEdit: a paid order is edited and shipped at once, in whole and in part.
func raceEdit(r *R) {
	s := open(r, nil)
	s.stock(0, 500)
	s.stock(6, 500)
	r.Loose()
	for i := range rounds {
		code := s.order(true, item(plain, 3), item(knifeTwo, 2))
		total := r.Value(`SELECT (grand_total - 1000)::text FROM "order" WHERE id = '` + s.id(code) + `'`)
		var less int
		_, _ = fmt.Sscan(total, &less)
		s.answers(r.Race(
			Req{Method: "POST", Path: order(code, "edit/commit"), Body: M{"ops": []M{{"op": "set_quantity", "lineId": s.line(code, plain), "quantity": 2}}, "expectedGrandTotal": less, "idempotencyKey": fmt.Sprint("k", i), "settlement": M{"type": "leave_credit"}}, As: s.owner},
			Req{Method: "POST", Path: order(code, "fulfillments"), Body: M{"lines": []M{{"orderLineId": s.line(code, knifeTwo), "quantity": 2}, {"orderLineId": s.line(code, plain), "quantity": 3}}}, As: s.owner},
			Req{Method: "POST", Path: order(code, "fulfillments"), Body: M{"lines": []M{{"orderLineId": s.line(code, plain), "quantity": 1}}}, As: s.owner},
			Req{Method: "POST", Path: "/v1/admin/import-tracking", Body: M{"rows": []M{{"code": code, "tracking": "T"}}}, As: s.owner}), 200, 409)
	}
	r.Forget()
	s.sound(map[int]int{0: 500, 6: 500})
}

// raceParts: several members of staff pack boxes of one order.
func raceParts(r *R) {
	s := open(r, nil)
	s.stock(0, 500)
	r.Loose()
	for range rounds {
		code := s.order(true, item(plain, 3))
		var all []Req
		for range 5 {
			all = append(all, Req{Method: "POST", Path: order(code, "fulfillments"), Body: M{"lines": []M{{"orderLineId": s.line(code, plain), "quantity": 1}}}, As: s.owner})
		}
		won := 0
		for _, p := range r.Race(all...) {
			if p.Status == 200 {
				won++
			}
		}
		s.Note("%d boxes", won)
	}
	r.Forget()
	s.sound(map[int]int{0: 500})
}

// raceStock: orders with the same goods in opposite order are placed, shipped and cancelled at once.
func raceStock(r *R) {
	s := open(r, nil)
	s.stock(0, 900)
	s.stock(6, 900)
	r.Loose()
	for range rounds {
		var all []Req
		for i := range 6 {
			items := []M{item(plain, 1), item(knifeTwo, 1)}
			if i%2 == 1 {
				slices.Reverse(items)
			}
			switch i / 2 {
			case 0:
				all = append(all, Req{Method: "POST", Path: "/v1/admin/draft-orders", Body: M{"items": items}, As: s.owner})
			case 1:
				all = append(all, Req{Method: "POST", Path: order(s.order(true, items...), "fulfill"), Body: M{}, As: s.owner})
			case 2:
				all = append(all, Req{Method: "POST", Path: order(s.order(false, items...), "cancel"), Body: M{}, As: s.owner})
			}
		}
		s.answers(r.Race(all...), 200)
	}
	r.Forget()
	s.sound(map[int]int{0: 900, 6: 900})
}
