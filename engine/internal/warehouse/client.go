// Package warehouse links one store to VeraCore, the system of the warehouse that ships its orders: paid orders go out,
// tracking numbers and stock counts come back.
//
// AddOrder makes the warehouse pack a real parcel, so an order must never be sent twice. Before a send the warehouse is
// asked whether it holds the order, and the order is marked as "being sent" in a committed transaction. Whatever happens
// then, a lost answer or a crash, the next pass asks again before it would send.
package warehouse

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/catalog/jsval"
	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// Config is a deployment's link. The sync exists only when address, user, password and store are all set.
type Config struct {
	BaseURL, Username, Password string
	StoreSlug                   string
	// OrdersSince: older orders reached the warehouse another way and are never sent. nil turns the sending off.
	OrdersSince *time.Time
	// Without these each pass only says what it would do.
	OrdersApply, TrackingApply, StockApply bool
	SendPrices                             bool
	FreightCodes                           map[string]string // by the store's shipping method code
}

// ConfigFromLookup returns nil when the link is not set up. Only an https address counts: the password is in every request.
func ConfigFromLookup(get func(string) (string, bool)) *Config {
	value := func(name string) string { v, _ := get("VERACORE_" + name); return jsnum.Trim(v) }
	password, _ := get("VERACORE_PASSWORD")
	c := &Config{BaseURL: strings.TrimRight(value("BASE_URL"), "/"), Username: value("USERNAME"), Password: password, StoreSlug: value("STORE_SLUG"),
		OrdersApply: value("ORDERS_APPLY") == "1", TrackingApply: value("TRACKING_APPLY") == "1", StockApply: value("STOCK_APPLY") == "1", SendPrices: value("SEND_PRICES") == "1",
		FreightCodes: map[string]string{}}
	if c.BaseURL == "" || c.Username == "" || c.Password == "" || c.StoreSlug == "" || !strings.HasPrefix(strings.ToLower(c.BaseURL), "https://") {
		return nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02T15:04", time.DateOnly} {
		if t, err := time.Parse(layout, value("ORDERS_SINCE")); err == nil {
			c.OrdersSince = &t
			break
		}
	}
	if codes, ok := jsval.Parse(json.RawMessage(value("FREIGHT_CODES"))).(map[string]any); ok {
		for k, v := range codes {
			if s, _ := v.(string); jsnum.Trim(s) != "" {
				c.FreightCodes[k] = s
			}
		}
	}
	return c
}

// Doer sends a request. It must not follow redirects: the password would go along.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// NewHTTPClient is the client for production.
func NewHTTPClient() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("the warehouse sent a redirect") }}
}

type client struct {
	Config
	http    Doer
	timeout time.Duration
}

const class = `[` + jsval.SpaceClass + `]`

var (
	spaces        = regexp.MustCompile(class + `+`)
	passwordTag   = regexp.MustCompile(`(?i)<Password>[^<]*</Password>`)
	bearerToken   = regexp.MustCompile(`(?i)bearer` + class + `+[^` + jsval.SpaceClass + `]+`)
	mailAddress   = regexp.MustCompile(`[^` + jsval.SpaceClass + `"@<>]+@[^` + jsval.SpaceClass + `"@<>]+`)
	orderHead     = regexp.MustCompile(`<(?:\w+:)?OrdHead[\s>]`)
	addressLevels = regexp.MustCompile(`(?s)<WarehouseLevels>(.*?)</WarehouseLevels>`)
	packages      = regexp.MustCompile(`(?s)<PackagesType>(.*?)</PackagesType>`)

	// The warehouse's own words, as observed. Only these mean "not held"; anything unclear is an error.
	orderMissing = regexp.MustCompile(`(?i)invalid` + class + `+order` + class + `+id|order[^.]{0,40}not` + class + `+found|does` + class + `+not` + class + `+exist`)
	partMissing  = regexp.MustCompile(`(?i)invalid search criteria`)
)

// detail is an answer as it may be logged and stored: short, without the password or anything like an e-mail address.
func (c *client) detail(s string) string {
	s = strings.ReplaceAll(spaces.ReplaceAllString(s, " "), c.Password, "***")
	s = passwordTag.ReplaceAllString(s, "<Password>***</Password>")
	s = mailAddress.ReplaceAllString(bearerToken.ReplaceAllString(s, "bearer ***"), "***@***")
	return jsval.Slice(s, 300)
}

var entities = strings.NewReplacer("<", "&lt;", ">", "&gt;", "&", "&amp;", `"`, "&quot;", "'", "&apos;")

// xmlText escapes text and drops what XML 1.0 cannot carry.
func xmlText(s string) string {
	return entities.Replace(strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0xFFFE || r == 0xFFFF {
			return -1
		}
		return r
	}, s))
}

// element is <name>value</name>, or nothing for a blank value.
func element(name, value string) string {
	if value = jsnum.Trim(value); value == "" {
		return ""
	}
	return "<" + name + ">" + xmlText(value) + "</" + name + ">"
}

// tagText is the text of the first element of a name, whatever its prefix. ok is false when there is none.
func tagText(xml, name string) (s string, ok bool) {
	m := regexp.MustCompile(`(?s)<(?:\w+:)?` + name + `(?:\s[^>]*)?>(.*?)</(?:\w+:)?` + name + `>`).FindStringSubmatch(xml)
	if m == nil {
		return "", false
	}
	return unescape(jsnum.Trim(m[1])), true
}

func unescape(s string) string {
	for _, e := range [][2]string{{"&lt;", "<"}, {"&gt;", ">"}, {"&quot;", `"`}, {"&apos;", "'"}, {"&amp;", "&"}} {
		s = strings.ReplaceAll(s, e[0], e[1])
	}
	return s
}

const namespace = "http://omscom/"

func (c *client) envelope(body string) string {
	return `<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">` +
		`<soap:Header><AuthenticationHeader xmlns="` + namespace + `">` + element("Username", c.Username) + `<Password>` + xmlText(c.Password) + `</Password></AuthenticationHeader></soap:Header>` +
		`<soap:Body>` + body + `</soap:Body></soap:Envelope>`
}

// facts are an order as the warehouse is told it. Lines hold only what is still to ship.
type facts struct {
	code, email            string
	address                map[string]any
	methodCode, methodName string
	shipping               int64
	lines                  []parcelLine
}

type parcelLine struct {
	sku       string
	quantity  int64
	unitPrice float64 // cents
}

func dollars(cents float64) string { return jsval.Fixed2(jsnum.Round(cents) / 100) }

// splitName gives the warehouse the last name it insists on: a single word is the last name.
func splitName(full string) (first, last string) {
	parts := strings.FieldsFunc(full, jsval.IsSpace)
	if len(parts) == 0 {
		return "", ""
	}
	if len(parts) == 1 {
		return "", parts[0]
	}
	return parts[0], strings.Join(parts[1:], " ")
}

// addOrder builds the request for an order, or says why it cannot be sent. Nothing is ever sent half formed. The order
// of the elements is that of the warehouse's own sample.
func (c *client) addOrder(o *facts) (request, refusal string) {
	word := func(k string) string { s, _ := o.address[k].(string); return jsnum.Trim(s) }
	value := func(k string) string {
		if v := o.address[k]; v != nil {
			return jsval.String(v)
		}
		return ""
	}
	name := word("fullName")
	switch {
	case jsnum.Trim(o.code) == "":
		return "", "order has no code"
	case name == "":
		return "", "shipping address has no name"
	case word("line1") == "" || word("city") == "" || word("country") == "":
		return "", "shipping address is incomplete (street, city and country are required)"
	}
	var offers strings.Builder
	for _, l := range o.lines {
		if l.quantity <= 0 {
			continue
		}
		if jsnum.Trim(l.sku) == "" {
			return "", "a line has no SKU"
		}
		offers.WriteString("<OfferOrdered><Offer><Header>" + element("ID", l.sku) + "</Header></Offer>" + element("Quantity", jsval.Number(float64(l.quantity))))
		if c.SendPrices {
			offers.WriteString(element("UnitPrice", dollars(l.unitPrice)))
		}
		offers.WriteString("<OrderShipTo><Key>1</Key></OrderShipTo></OfferOrdered>")
	}
	if offers.Len() == 0 {
		return "", "nothing left to ship"
	}
	shipping, money := "", "<Money></Money>"
	if code := c.FreightCodes[o.methodCode]; code != "" && o.methodCode != "" {
		shipping = "<Shipping>" + element("FreightCode", code) + "</Shipping>"
	} else if m := jsnum.Trim(o.methodName); m != "" {
		shipping = "<Shipping>" + element("ShipComments", "Ship method: "+m) + "</Shipping>"
	}
	if c.SendPrices {
		money = "<Money>" + element("ShippingHandlingCharge", dollars(float64(o.shipping))) + "</Money>"
	}
	first, last := splitName(name)
	return c.envelope(`<AddOrder xmlns="` + namespace + `"><order><Header>` + element("ID", o.code) + element("ReferenceNumber", o.code) + `</Header>` + shipping + money +
		`<Payment></Payment><OrderedBy>` + element("FirstName", first) + element("LastName", last) + element("CompanyName", value("company")) + element("Address1", value("line1")) +
		element("Address2", value("line2")) + element("City", value("city")) + element("State", value("province")) + element("PostalCode", value("postalCode")) + element("Country", value("country")) +
		element("Phone", value("phone")) + element("Email", o.email) + `</OrderedBy><ShipTo><OrderShipTo><Flag>OrderedBy</Flag><Key>1</Key></OrderShipTo></ShipTo>` +
		`<BillTo><Flag>OrderedBy</Flag></BillTo><Offers>` + offers.String() + `</Offers></order></AddOrder>`), ""
}

// reply is an answer of the warehouse. status 0 means none came, and text then says why.
type reply struct {
	status int
	text   string
}

func (r reply) ok() bool { return r.status >= 200 && r.status < 300 }

func (r reply) fault() (string, bool) { return tagText(r.text, "faultstring") }

func (r reply) name() string {
	if r.status == 0 {
		return "none"
	}
	return jsval.Number(float64(r.status))
}

func (c *client) soap(ctx context.Context, action, xml string) reply {
	timeout := c.timeout
	if timeout == 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	q, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/pmomsws/oms.asmx", strings.NewReader(xml))
	if err != nil {
		return reply{text: "TypeError: fetch failed"}
	}
	q.Header.Set("Content-Type", "text/xml; charset=utf-8")
	q.Header["SOAPAction"] = []string{`"` + namespace + action + `"`} // spelled as the service documents it
	res, err := c.http.Do(q)
	if err != nil {
		// Not the error itself: it holds the address, and the state it is stored in is shown to staff.
		if errors.Is(err, context.DeadlineExceeded) {
			return reply{text: "TimeoutError: The operation was aborted due to timeout"}
		}
		return reply{text: "TypeError: fetch failed"}
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		b = nil // an answer cut short says nothing
	}
	return reply{res.StatusCode, string(b)}
}

type outcome int

const (
	unknown  outcome = iota // no clear answer: the order may or may not be there
	accepted                // the warehouse made the order
	rejected                // it answered and refused
)

// send posts an order. This makes the warehouse pack it.
func (c *client) send(ctx context.Context, request string) (o outcome, orderID, detail string) {
	r := c.soap(ctx, "AddOrder", request)
	if r.status == 0 {
		return unknown, "", "http=none " + c.detail(r.text)
	}
	if fault, ok := r.fault(); ok {
		return rejected, "", "http=" + r.name() + " " + c.detail(fault)
	}
	if r.ok() && strings.Contains(r.text, "AddOrderResponse") {
		id, _ := tagText(r.text, "OrderID")
		return accepted, id, ""
	}
	detail = "http=" + r.name() + " " + c.detail(r.text)
	if r.status >= 400 && r.status < 500 && r.status != http.StatusRequestTimeout && r.status != http.StatusTooManyRequests {
		return rejected, "", detail
	}
	return unknown, "", detail
}

// parcel is a shipped package.
type parcel struct {
	tracking string
	carrier  *string
}

type presence int

const (
	unclear presence = iota
	held
	missing // the warehouse said so in words
)

// look reads an order at the warehouse and what was shipped of it.
func (c *client) look(ctx context.Context, orderID string) (p presence, shipped []parcel, detail string) {
	r := c.soap(ctx, "GetOrderInfo", c.envelope(`<GetOrderInfo xmlns="`+namespace+`">`+element("orderId", orderID)+`</GetOrderInfo>`))
	if r.status == 0 {
		return unclear, nil, c.detail(r.text)
	}
	if fault, ok := r.fault(); ok {
		if orderMissing.MatchString(fault) {
			return missing, nil, ""
		}
		return unclear, nil, c.detail(fault)
	}
	if r.ok() && orderHead.MatchString(r.text) {
		return held, parcels(r.text), ""
	}
	return unclear, nil, "http=" + r.name() + " " + c.detail(r.text)
}

// parcels are the packages that count: with a ship date and a number, and not voided, for a voided label is replaced by
// a new package. The warehouse's year 0001 means "no date".
func parcels(xml string) (out []parcel) {
	seen := map[string]bool{}
	for _, m := range packages.FindAllStringSubmatch(xml, -1) {
		get := func(name string) string { s, _ := tagText(m[1], name); return s }
		dated := func(name string) bool { s := get(name); return s != "" && !strings.HasPrefix(s, "0001-") }
		number := spaces.ReplaceAllString(get("TrackingId"), "")
		if number == "" || seen[number] || !dated("DateShipped") || dated("DateVoided") {
			continue
		}
		seen[number] = true
		out = append(out, parcel{number, carrier(get("Carrier"))})
	}
	return out
}

var (
	usps  = regexp.MustCompile(`(?i)usps|postal`)
	fedex = regexp.MustCompile(`(?i)fed` + class + `*ex|federal express`)
	dhl   = regexp.MustCompile(`(?i)dhl`)
	ups   = regexp.MustCompile(`(?i)\bups\b|united parcel`)
)

func carrier(raw string) *string {
	c := jsnum.Trim(raw)
	switch {
	case c == "":
		return nil
	case usps.MatchString(c):
		c = "USPS"
	case fedex.MatchString(c):
		c = "FedEx"
	case dhl.MatchString(c):
		c = "DHL"
	case ups.MatchString(c):
		c = "UPS"
	}
	return &c
}

// onHand counts a part over the warehouse's locations. The number is sent exactly as given, so that an id with stray
// spaces at the warehouse can be found.
func (c *client) onHand(ctx context.Context, part string) (p presence, n int64, detail string) {
	r := c.soap(ctx, "GetProductAvailabilities", c.envelope(`<GetProductAvailabilities xmlns="`+namespace+`"><partNumber>`+xmlText(part)+`</partNumber></GetProductAvailabilities>`))
	if r.status == 0 {
		return unclear, 0, c.detail(r.text)
	}
	if fault, ok := r.fault(); ok {
		if partMissing.MatchString(fault) {
			return missing, 0, ""
		}
		return unclear, 0, c.detail(fault)
	}
	if !r.ok() {
		return unclear, 0, "http=" + r.name() + " " + c.detail(r.text)
	}
	levels := addressLevels.FindAllStringSubmatch(r.text, -1)
	if len(levels) == 0 {
		return missing, 0, ""
	}
	for _, m := range levels {
		for _, name := range []string{"OnHand", "Available"} {
			s, found := tagText(m[1], name)
			v, ok := jsnum.Number(s)
			// A level that does not say its count is unreadable, never zero: zero would sell the product out.
			if !found || s == "" || !ok || v != math.Trunc(v) || math.Abs(v) > math.MaxInt32 {
				return unclear, 0, "unreadable stock levels"
			}
			if name == "OnHand" {
				n += int64(v)
			}
		}
	}
	return held, n, ""
}
