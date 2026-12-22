package fulfiltest

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/account/accounttest"
)

// depot plays the warehouse. It remembers what it was sent, so an order that arrives twice is noticed.
type depot struct {
	orders map[string]string // id -> the packages it answers with
	stock  map[string]string // part -> the levels it answers with
	sent   map[string]int
	// say decides the answer to a request before the usual one; "" leaves it to that.
	say func(action, id string) string
}

var idInRequest = regexp.MustCompile(`<(?:orderId|partNumber|ID)>([^<]*)<`)

const lost = "lost" // the connection breaks and no answer comes

func (d *depot) answer(w http.ResponseWriter, r *http.Request, body string) {
	action := strings.Trim(r.Header.Get("Soapaction"), `"`)
	action = action[strings.LastIndex(action, "/")+1:]
	id := ""
	if m := idInRequest.FindStringSubmatch(body); m != nil {
		id = m[1]
	}
	reply := ""
	if d.say != nil {
		reply = d.say(action, id)
	}
	held, known := d.orders[id]
	if action == "AddOrder" && !strings.HasPrefix(reply, "refuse ") {
		d.sent[id]++
		d.orders[id] = ""
	}
	switch {
	case reply == lost:
		c, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			c.Close()
		}
		return
	case reply == "slow":
		time.Sleep(2200 * time.Millisecond)
	case strings.HasPrefix(reply, "refuse "), strings.HasPrefix(reply, "answer "):
		status := 500
		_, text, _ := strings.Cut(reply, " ")
		if n, rest, ok := strings.Cut(text, " "); ok {
			_, _ = fmt.Sscan(n, &status)
			text = rest
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
		return
	}
	switch action {
	case "AddOrder":
		_, _ = fmt.Fprintf(w, `<s:Envelope><AddOrderResponse xmlns="http://omscom/"><AddOrderResult><OrderID>V%s</OrderID></AddOrderResult></AddOrderResponse></s:Envelope>`, id)
	case "GetOrderInfo":
		if !known {
			w.WriteHeader(500)
			_, _ = fmt.Fprintf(w, `<soap:Fault><faultstring>System.Web.Services.Protocols.SoapException: Invalid Order ID %s</faultstring></soap:Fault>`, id)
			return
		}
		_, _ = fmt.Fprintf(w, `<GetOrderInfoResult><OrdHead><ID>%s</ID></OrdHead>%s</GetOrderInfoResult>`, id, held)
	case "GetProductAvailabilities":
		levels, known := d.stock[id]
		if !known {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`<faultstring>Invalid Search Criteria</faultstring>`))
			return
		}
		_, _ = w.Write([]byte(levels))
	default:
		w.WriteHeader(404)
	}
}

func level(part string, onHand, available any) string {
	return fmt.Sprintf(`<WarehouseLevels><PartNumber>%s</PartNumber><OnHand>%v</OnHand><Available>%v</Available></WarehouseLevels>`, part, onHand, available)
}

func box(tracking, carrier, shipped, voided string) string {
	return fmt.Sprintf(`<PackagesType><TrackingId>%s</TrackingId><Carrier>%s</Carrier><DateShipped>%s</DateShipped><DateVoided>%s</DateVoided></PackagesType>`, tracking, carrier, shipped, voided)
}

const (
	shippedOn = "2026-05-01T00:00:00"
	never     = "0001-01-01T00:00:00"
)

// openDepot opens the one store that is linked to the warehouse. Every story uses the same store, as a deployment does.
func openDepot(r *R) (*shop, *depot) {
	r.Store, r.Slug = accounttest.ID(1, 999), "warehouse"
	d := &depot{orders: map[string]string{}, stock: map[string]string{}, sent: map[string]int{}}
	r.Host(accounttest.Warehouse, d.answer)
	return open(r, nil), d
}

// paid is an order paid with real money.
func (s *shop) paid(i int, placed string, items ...M) string {
	code := s.order(true, items...)
	s.guest(code)
	s.set(code, "placed_at = '"+placed+"'")
	s.attempt(code, i, M{})
	return code
}

func (s *shop) pass(name, now string, more ...string) {
	q := url.Values{"apply": {"1"}, "now": {now}}
	for i := 0; i < len(more); i += 2 {
		q.Set(more[i], more[i+1])
	}
	s.Job("/warehouse-"+name, q)
}

func (s *shop) status() { s.staff("GET", "/v1/admin/warehouse", nil) }

func (d *depot) counted(s *shop, codes ...string) {
	for _, c := range codes {
		s.Note("order %s arrived %d times", c, d.sent[c])
	}
}

const noon = "2026-05-02T12:00:00Z"

// Warehouse are the stories of internal/warehouse.
func Warehouse() []accounttest.Story {
	return []accounttest.Story{
		{Name: "send", Run: send}, {Name: "send/who is due", Run: whoIsDue}, {Name: "send/form", Run: sendForm}, {Name: "send/unanswered", Run: sendUnanswered}, {Name: "send/after a crash", Run: sendAfterCrash}, {Name: "send/two at once", Run: sendTwice},
		{Name: "send/gives up", Run: sendGivesUp}, {Name: "tracking", Run: pullTracking}, {Name: "tracking/refused", Run: pullRefused}, {Name: "tracking/down", Run: pullDown},
		{Name: "stock", Run: syncStock}, {Name: "stock/unstated", Run: syncUnstated}, {Name: "stock/leaving", Run: syncLeaving}, {Name: "stock/down", Run: syncDown}, {Name: "status", Run: statusElsewhere},
	}
}

func send(r *R) {
	s, d := openDepot(r)
	a, b := s.paid(0, "2026-05-01T00:00:00Z", item(plain, 2), item(knifeTwo, 1)), s.paid(1, "2026-05-01T01:00:00Z", item(plain, 1))
	d.orders[b] = "" // sent the old way
	s.pass("orders", noon, "apply", "0")
	s.pass("orders", noon, "since", "none")
	s.status()
	s.pass("orders", noon)
	s.pass("orders", noon)
	s.pass("orders", "2026-05-03T12:00:00Z")
	d.counted(s, a, b)
	s.status()
}

func whoIsDue(r *R) {
	s, d := openDepot(r)
	var codes []string
	for i, change := range []string{"is_demo = true", "is_pre_order = true", "deleted_at = now()", "placed_at = NULL", "placed_at = '2025-12-31T23:59:59Z'", "state = 'Refunded'", "metadata = '{\"warehouseHold\": true}'", "metadata = '{\"warehouseOrderId\": \" W1 \"}'",
		"metadata = '{\"warehouseHold\": \"no\", \"warehouseOrderId\": \" \"}'", "state = 'PartiallyRefunded'"} {
		c := s.paid(i, "2026-05-01T00:00:00Z", item(licence, 1))
		s.set(c, change)
		codes = append(codes, c)
	}
	test, both, unpaid, sent, empty := s.order(true, item(licence, 1)), s.paid(20, "2026-05-01T02:00:00Z", item(licence, 1)), s.order(true, item(licence, 1)), s.paid(21, "2026-05-01T03:00:00Z", item(licence, 1)), s.paid(22, "2026-05-01T04:00:00Z", item(licence, 1))
	for i, c := range []string{test, both} {
		s.attempt(c, 30+i, M{"mode": "test"})
	}
	s.staff("POST", order(sent, "fulfill"), M{})
	r.SQL("UPDATE order_line SET cancelled_qty = quantity WHERE order_id = '" + s.id(empty) + "'")
	s.set(test, "placed_at = '2026-05-01T00:00:00Z'")
	s.set(unpaid, "placed_at = '2026-05-01T00:00:00Z'")
	s.pass("orders", noon, "apply", "0")
	s.pass("orders", noon)
	d.counted(s, append(codes, test, both, unpaid, sent, empty)...)
	s.status()
}

func sendForm(r *R) {
	s, d := openDepot(r)
	id := r.Customer(1, nil)
	var codes []string
	for i, change := range []string{`shipping_address = '{"fullName": " Ada  Lovelace King ", "company": "<&\"''>", "line1": "1\u0001 Street", "city": "Town", "country": "US", "postalCode": 90001, "phone": true}', shipping_method_code = 'express'`,
		`shipping_address = '{"fullName": "Cher", "line1": "x", "city": "y", "country": "z"}', shipping_method_name = NULL`, `shipping_address = NULL`, `shipping_address = '{"fullName": "A B", "line1": "x", "city": " ", "country": "z"}'`,
		`metadata = NULL, customer_id = '` + id + `', shipping_total = 1234`, `metadata = '{"contact": {"email": ""}}', customer_id = '` + id + `', shipping_method_code = 'bad'`} {
		c := s.paid(i, fmt.Sprintf("2026-05-01T0%d:00:00Z", i), item(plain, 1), item(licence, 3))
		s.set(c, change)
		codes = append(codes, c)
	}
	r.SQL("UPDATE order_line SET line_total = 1001, cancelled_qty = 1, edit_removed_qty = 1 WHERE order_id = '" + s.id(codes[0]) + "' AND quantity = 3")
	r.SQL("UPDATE order_line SET variant_sku = ' ' WHERE order_id = '" + s.id(codes[1]) + "' AND quantity = 3")
	s.pass("orders", noon, "prices", "1")
	r.SQL(`UPDATE "order" SET metadata = metadata - 'veracore' WHERE id = '` + s.id(codes[4]) + `'`)
	delete(d.orders, codes[4])
	s.pass("orders", noon)
	s.status()
}

func sendUnanswered(r *R) {
	s, d := openDepot(r)
	var codes []string
	replies := []string{lost, "slow", "answer 503 busy, write to boss@example.com", "answer 200 <html>", "answer 408 x", "answer 429 x", "refuse 400 bearer abc synthetic<&>password <Password>x</Password>", "refuse 200 <faultstring>Offer not found: a&amp;b</faultstring>", "refuse 401 "}
	for i := range replies {
		codes = append(codes, s.paid(i, fmt.Sprintf("2026-05-01T0%d:00:00Z", i), item(licence, 1)))
	}
	d.say = func(action, id string) string {
		for i, c := range codes {
			if action == "AddOrder" && id == c {
				return replies[i]
			}
		}
		return ""
	}
	s.pass("orders", noon)
	s.status()
	s.pass("orders", "2026-05-02T12:04:59Z") // too early to look again
	s.pass("orders", "2026-05-02T12:05:00Z") // those with no answer had arrived
	d.counted(s, codes...)
	s.status()
}

// sendAfterCrash: the warehouse took the order and the process died before it could write that down.
func sendAfterCrash(r *R) {
	s, d := openDepot(r)
	a, b := s.paid(0, "2026-05-01T00:00:00Z", item(licence, 1)), s.paid(1, "2026-05-01T01:00:00Z", item(licence, 1))
	idA := s.id(a)
	d.say = func(action, id string) string {
		if mark := r.Value(`SELECT coalesce(metadata -> 'veracore' ->> 'status', '') FROM "order" WHERE id = '` + idA + `'`); action == "AddOrder" && id == a && mark != "unknown" {
			return "answer 500 the order was not marked before it was sent" // a crash now would leave no trace
		}
		return ""
	}
	s.pass("orders", noon)
	r.SQL(`UPDATE "order" SET metadata = metadata - 'veracore' WHERE id = '` + idA + `'`)
	s.pass("orders", "2026-05-02T12:05:00Z")
	d.counted(s, a, b)
}

// sendTwice: two processes run the pass at once.
func sendTwice(r *R) {
	s, d := openDepot(r)
	r.Loose()
	a, b := s.paid(0, "2026-05-01T00:00:00Z", item(licence, 1)), s.paid(1, "2026-05-01T01:00:00Z", item(licence, 1))
	r.JobsTogether(4, "/warehouse-orders", url.Values{"apply": {"1"}, "now": {noon}})
	r.Forget()
	d.counted(s, a, b)
	r.ForgetCalls()
}

func sendGivesUp(r *R) {
	s, d := openDepot(r)
	a := s.paid(0, "2026-05-01T00:00:00Z", item(licence, 1))
	d.say = func(action, _ string) string {
		if action == "GetOrderInfo" {
			return "answer 500 <faultstring>Timeout expired</faultstring>"
		}
		return ""
	}
	at, _ := time.Parse(time.RFC3339, noon)
	for range 9 {
		s.pass("orders", at.Format(time.RFC3339))
		s.Note("%s", r.Value(`SELECT (metadata -> 'veracore')::text FROM "order" WHERE id = '`+s.id(a)+`'`))
		at = at.Add(6 * time.Hour)
	}
	s.status()
	d.counted(s, a)
}

func pullTracking(r *R) {
	s, d := openDepot(r)
	a, b, mapped, wrong, held, late := s.paid(0, "2026-05-01T00:00:00Z", item(plain, 2), item(licence, 1)), s.paid(1, "2026-05-01T01:00:00Z", item(plain, 1)), s.paid(2, "2026-05-01T02:00:00Z", item(plain, 1)),
		s.paid(3, "2026-05-01T03:00:00Z", item(plain, 1)), s.paid(4, "2026-05-01T04:00:00Z", item(plain, 1)), s.paid(5, "2026-03-01T00:00:00Z", item(plain, 1))
	s.set(mapped, `metadata = metadata || '{"warehouseOrderId": "W-7"}'`)
	s.set(wrong, `metadata = metadata || '{"warehouseOrderId": "W-8"}'`)
	s.set(held, `metadata = metadata || '{"warehouseHold": true}'`)
	d.orders[a] = box("VOID", "UPS", shippedOn, shippedOn) + box("", "UPS", shippedOn, never) + box("NOT-YET", "UPS", never, never) + box("1Z 999 AA1 0123456784", "UPS Ground", shippedOn, never) + box("SECOND", "x", shippedOn, never)
	d.orders[b] = ""
	d.orders["W-7"] = ""
	for _, c := range []string{wrong, held, late} {
		d.orders[c] = box("X"+c, "x", shippedOn, never)
	}
	s.pass("tracking", noon, "apply", "0")
	s.pass("tracking", noon)
	d.orders[b], d.orders["W-7"] = box("B&amp;1", "Fed Ex", shippedOn, never), box("420900019400100000000000000000", " ", shippedOn, never)
	s.pass("tracking", noon)
	s.pass("tracking", noon)
}

func pullRefused(r *R) {
	s, d := openDepot(r)
	a, b := s.paid(0, "2026-05-01T00:00:00Z", item(short, 3)), s.paid(1, "2026-05-01T01:00:00Z", item(plain, 1))
	d.orders[a], d.orders[b] = box("A1", "Postal", shippedOn, never), box("B1", "DHL Express", shippedOn, never)
	r.SQL("UPDATE stock SET on_hand = 0, incoming = 1 WHERE variant_id = '" + r.ID(4, 1) + "'")
	s.pass("tracking", noon) // a cannot have left from here; b still ships
	s.status()
}

func pullDown(r *R) {
	s, d := openDepot(r)
	for i := range 7 {
		d.orders[s.paid(i, fmt.Sprintf("2026-05-01T0%d:00:00Z", i), item(licence, 1))] = box(fmt.Sprint("T", i), "UPS", shippedOn, never)
	}
	n := 0
	d.say = func(string, string) string {
		if n++; n > 1 {
			return []string{lost, "answer 502 bad", "answer 200 nothing", "answer 500 <faultstring>Login failed</faultstring>"}[n%4]
		}
		return ""
	}
	s.pass("tracking", noon)
}

func syncStock(r *R) {
	s, d := openDepot(r)
	r.SQL("UPDATE product_variant SET sku = 'A&' || sku WHERE id = '" + r.ID(4, 6) + "'")
	d.stock[plain] = level(plain, 6, 5) + level(plain, 1, 1) // less than here
	d.stock[short] = level(short, 9, 9)                      // five arrived and three more
	d.stock[" A&amp;"+knifeTwo] = level("x", 1, 1)           // the warehouse has a space too many
	s.pass("stock", noon, "apply", "0")
	s.status()
	s.pass("stock", noon)
	s.status()
	s.pass("stock", "2026-05-02T12:15:00Z") // the first quiet pass writes a report
	s.pass("stock", "2026-05-02T12:30:00Z") // the next only moves its time
	s.status()
	d.stock[short] = level(short, 7, 7)
	s.stock(5, 3) // a product the warehouse never heard of
	s.pass("stock", "2026-05-02T12:45:00Z")
	d.stock["BARE "] = level("BARE ", "2", "2")
	s.pass("stock", "2026-05-02T13:00:00Z")
	d.stock[plain] = level(plain, "many", 1)
	s.pass("stock", "2026-05-02T13:15:00Z")
	s.status()
}

// syncUnstated: a level that does not say its count is unreadable. It is never zero, which would sell the product out.
func syncUnstated(r *R) {
	s, d := openDepot(r)
	d.stock[short], d.stock[knifeTwo] = level(short, 1, 1), level(knifeTwo, 3, 3)
	for i, counts := range []string{"", "<OnHand></OnHand><Available>7</Available>", "<OnHand> </OnHand><Available>7</Available>", "<OnHand/><Available>7</Available>", "<Available>7</Available>", "<OnHand>7</OnHand>",
		"<OnHand>7</OnHand><Available></Available>", "<OnHand>1.5</OnHand><Available>1</Available>", "<OnHand>9999999999</OnHand><Available>1</Available>", "<OnHand>1e1</OnHand><Available>1</Available>"} {
		d.stock[plain] = "<WarehouseLevels><PartNumber>KNIFE</PartNumber>" + counts + "</WarehouseLevels>"
		s.pass("stock", fmt.Sprintf("2026-05-02T12:%02d:00Z", i))
		s.Note("%s on hand", r.Value("SELECT on_hand::text FROM stock WHERE variant_id = '"+r.ID(4, 0)+"'"))
	}
	d.stock[plain] = level(plain, 4, 4) + "<WarehouseLevels><PartNumber>KNIFE</PartNumber></WarehouseLevels>" // one place of two is unreadable
	s.pass("stock", noon)
	s.status()
}

func syncLeaving(r *R) {
	s, d := openDepot(r)
	a, b := s.paid(0, "2026-05-01T00:00:00Z", item(plain, 1)), s.paid(1, "2026-05-01T01:00:00Z", item(knifeTwo, 1))
	s.pass("orders", noon)
	d.orders[a] = box("LEFT", "UPS", shippedOn, never) // since the last look
	s.set(b, `metadata = '{"warehouseOrderId": "W-1"}'`)
	d.orders["W-1"] = ""
	d.stock[plain], d.stock[knifeTwo], d.stock[short] = level(plain, 9, 9), level(knifeTwo, 3, 3), level(short, 1, 1)
	s.pass("stock", noon)
	d.say = func(action, _ string) string {
		if action == "GetOrderInfo" {
			return lost
		}
		return ""
	}
	s.pass("stock", noon)
	d.say = nil
	s.pass("tracking", noon)
	s.pass("stock", noon)
}

func syncDown(r *R) {
	s, d := openDepot(r)
	for i := range 4 {
		r.Insert("product_variant", M{"id": r.ID(4, 20+i), "product_id": r.ID(3, 0), "sku": fmt.Sprint("MORE", i), "name": "x", "price": 1})
		s.stock(20+i, 1)
	}
	n := 0
	d.stock[plain] = level(plain, 1, 1)
	d.say = func(_, id string) string {
		if id == plain {
			return ""
		}
		n++
		return []string{lost, "answer 503 down", "answer 500 <faultstring>Login failed</faultstring>"}[n%3]
	}
	s.pass("stock", noon)
	s.status()
}

func statusElsewhere(r *R) {
	s := open(r, nil) // a store the warehouse does not serve
	s.status()
}
