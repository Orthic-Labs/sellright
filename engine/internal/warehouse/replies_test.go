package warehouse

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Every reply here is made up. The shapes follow what internal/fulfilment/fulfiltest's warehouse answers.

func soapBody(inner string) string {
	return `<?xml version="1.0" encoding="utf-8"?><soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance"><soap:Body>` + inner + `</soap:Body></soap:Envelope>`
}

func soapFault(words string) string {
	return soapBody(`<soap:Fault><faultcode>soap:Server</faultcode><faultstring>` + words + `</faultstring></soap:Fault>`)
}

func addResponse(inner string) string {
	return `<AddOrderResponse xmlns="http://omscom/"><AddOrderResult>` + inner + `</AddOrderResult></AddOrderResponse>`
}

const (
	head    = `<OrdHead><ID>1</ID></OrdHead>`
	parcel1 = `<PackagesType><TrackingId>1Z 999</TrackingId><Carrier>UPS Ground</Carrier><DateShipped>2026-05-01T00:00:00</DateShipped><DateVoided>0001-01-01T00:00:00</DateVoided></PackagesType>`
	level5  = `<WarehouseLevels><PartNumber>P</PartNumber><OnHand>5</OnHand><Available>4</Available></WarehouseLevels>`
	level2  = `<WarehouseLevels><PartNumber>P</PartNumber><OnHand>2</OnHand><Available>2</Available></WarehouseLevels>`
)

type doer func(*http.Request) (*http.Response, error)

func (d doer) Do(q *http.Request) (*http.Response, error) { return d(q) }

// readings is what the three readers make of one answer.
func readings(t *testing.T, h Doer) (send, look, stock string) {
	c := client{Config: Config{BaseURL: "https://w.example", Username: "u", Password: "secret"}, http: h, timeout: 50 * time.Millisecond}
	words := [...]string{unclear: "unclear", held: "held", missing: "missing"}
	o, id, _ := c.send(t.Context(), "")
	send = [...]string{unknown: "unknown", accepted: "accepted", rejected: "rejected"}[o]
	if o == accepted {
		send += ":" + id
	}
	p, parcels, _ := c.look(t.Context(), "x")
	look = words[p]
	for _, one := range parcels {
		carrier := ""
		if one.carrier != nil {
			carrier = *one.carrier
		}
		look += " " + one.tracking + "/" + carrier
	}
	p, n, _ := c.onHand(t.Context(), "x")
	stock = words[p]
	if p == held {
		stock += fmt.Sprint(":", n)
	}
	return send, look, stock
}

type replyFixture struct {
	name              string
	status            int
	body              string
	send, look, stock string
}

var replyFixtures = []replyFixture{
	// normal
	{name: "order made", status: 200, body: soapBody(addResponse(`<OrderID>V1</OrderID>`)), send: "accepted:V1", look: "unclear", stock: "missing"},
	{name: "after a byte order mark", status: 200, body: "\uFEFF" + soapBody(addResponse(`<OrderID>V1</OrderID>`)), send: "accepted:V1", look: "unclear", stock: "missing"},
	{name: "order held and shipped", status: 200, body: soapBody(`<GetOrderInfoResult>` + head + parcel1 + `</GetOrderInfoResult>`), send: "unknown", look: "held 1Z999/UPS", stock: "missing"},
	{name: "order not there", status: 500, body: soapFault(`System.Web.Services.Protocols.SoapException: Invalid Order ID 1`), send: "rejected", look: "missing", stock: "unclear"},
	{name: "refusal", status: 500, body: soapFault(`Offer not found: A &amp; B`), send: "rejected", look: "unclear", stock: "unclear"},
	{name: "stock at two places", status: 200, body: soapBody(level5 + level2), send: "unknown", look: "unclear", stock: "held:7"},
	{name: "part not there", status: 500, body: soapFault(`Invalid Search Criteria`), send: "rejected", look: "unclear", stock: "missing"},
	// namespaced
	{name: "prefixed response", status: 200, body: soapBody(`<a:AddOrderResponse xmlns:a="http://omscom/"><a:OrderID>V2</a:OrderID></a:AddOrderResponse>`), send: "accepted:V2", look: "unclear", stock: "missing"},
	{name: "prefixed fault with attribute", status: 500, body: soapBody(`<s:faultstring xmlns:s="urn:s" xml:lang="en">Invalid Order ID</s:faultstring>`), send: "rejected", look: "missing", stock: "unclear"},
	{name: "prefixed order", status: 200, body: soapBody(`<a:R xmlns:a="urn:a"><a:OrdHead></a:OrdHead><a:PackagesType><a:TrackingId>T1</a:TrackingId><a:DateShipped>2026-05-01</a:DateShipped></a:PackagesType></a:R>`), send: "unknown", look: "held T1/", stock: "missing"},
	{name: "prefixed stock", status: 200, body: soapBody(`<a:WarehouseLevels xmlns:a="urn:a"><a:OnHand>5</a:OnHand><a:Available>5</a:Available></a:WarehouseLevels>`), send: "unknown", look: "unclear", stock: "held:5"},
	{name: "stock with an attribute", status: 200, body: soapBody(`<WarehouseLevels xsi:type="L"><OnHand>5</OnHand><Available>5</Available></WarehouseLevels>`), send: "unknown", look: "unclear", stock: "held:5"},
	// mixed text
	{name: "CDATA fault", status: 500, body: soapFault(`<![CDATA[Invalid Order ID <7>]]>`), send: "rejected", look: "missing", stock: "unclear"},
	{name: "fault with an element inside", status: 500, body: soapFault(`Invalid <b>Order</b> ID`), send: "rejected", look: "unclear", stock: "unclear"},
	{name: "numeric references", status: 200, body: soapBody(addResponse(`<OrderID>V&#45;3</OrderID>`) + head + `<PackagesType><TrackingId><![CDATA[T&1]]></TrackingId><Carrier>DH&#76;</Carrier><DateShipped>2026-05-01</DateShipped></PackagesType>`), send: "accepted:V-3", look: "held T&1/DHL", stock: "missing"},
	{name: "names only in text", status: 200, body: `<html><body><p>AddOrderResponse is unavailable</p></body></html>`, send: "unknown", look: "unclear", stock: "missing"},
	{name: "names only in a comment", status: 200, body: soapBody(`<!-- <AddOrderResponse/> <OrdHead ></OrdHead> ` + level5 + ` <faultstring>no</faultstring> -->`), send: "unknown", look: "unclear", stock: "missing"},
	{name: "package in a comment", status: 200, body: soapBody(head + `<!-- ` + parcel1 + ` -->`), send: "unknown", look: "held", stock: "missing"},
	// self-closing
	{name: "empty stock list", status: 200, body: soapBody(`<R><WarehouseLevels /></R>`), send: "unknown", look: "unclear", stock: "missing"},
	{name: "empty elements", status: 500, body: soapBody(`<faultstring /><OrdHead/><PackagesType />`), send: "unknown", look: "unclear", stock: "unclear"},
	{name: "empty order id", status: 200, body: soapBody(addResponse(`<OrderID />`)), send: "accepted:", look: "unclear", stock: "missing"},
	// malformed
	{name: "cut after the response opened", status: 200, body: `<soap:Envelope><soap:Body><AddOrderResponse><OrderID>V4`, send: "unknown", look: "unclear", stock: "missing"},
	{name: "cut inside the stock list", status: 200, body: `<soap:Envelope><soap:Body>` + level5 + `<WarehouseLevels><OnHand>2`, send: "unknown", look: "unclear", stock: "unclear"},
	{name: "cut after the first package", status: 200, body: `<soap:Envelope><soap:Body>` + head + parcel1 + `<PackagesType><TrackingId>T2`, send: "unknown", look: "unclear", stock: "missing"},
	{name: "cut after the fault text", status: 500, body: `<soap:Envelope><soap:Body><soap:Fault><faultstring>Invalid Order ID</faultstring>`, send: "unknown", look: "unclear", stock: "unclear"},
	{name: "fault never closed", status: 500, body: `<faultstring>Invalid Order ID`, send: "unknown", look: "unclear", stock: "unclear"},
	{name: "a web page", status: 200, body: `<!DOCTYPE html><html><body><br>Down for maintenance&nbsp;</body></html>`, send: "unknown", look: "unclear", stock: "unclear"},
	{name: "tags crossed around stock", status: 200, body: `<a>` + level5 + `</b>`, send: "unknown", look: "unclear", stock: "unclear"},
	{name: "empty", status: 200, body: "", send: "unknown", look: "unclear", stock: "missing"},
	// things XML 1.0 forbids but an answer may still carry
	{name: "control characters in a field", status: 200, body: soapBody(`<OrdHead><ID>1</ID><City>a` + "\x01" + `b&#x1;c&#11;` + "\xff" + `</City></OrdHead>` + parcel1), send: "unknown", look: "held 1Z999/UPS", stock: "missing"},
	{name: "another declared encoding", status: 200, body: `<?xml version="1.0" encoding="ISO-8859-1"?><R>` + head + level5 + `</R>`, send: "unknown", look: "held", stock: "held:5"},
}

func TestReplies(t *testing.T) {
	for _, f := range replyFixtures {
		t.Run(f.name, func(t *testing.T) {
			send, look, stock := readings(t, canned{f.status, f.body})
			if send != f.send || look != f.look || stock != f.stock {
				t.Errorf("got  send: %q, look: %q, stock: %q\nwant send: %q, look: %q, stock: %q", send, look, stock, f.send, f.look, f.stock)
			}
		})
	}
}

// broken gives its text and then fails, as a connection does that drops or times out during an answer.
type broken struct{ text io.Reader }

func (b broken) Read(p []byte) (int, error) {
	if n, err := b.text.Read(p); err == nil {
		return n, nil
	}
	return 0, errors.New("connection reset")
}

func TestOversizedAndCutAnswers(t *testing.T) {
	big := soapBody(addResponse(`<OrderID>V1</OrderID>`) + head + level5 + "<!--" + strings.Repeat("x", 32<<20) + "-->" + level2)
	for name, f := range map[string]struct {
		status            int
		body              func() io.Reader
		send, look, stock string
	}{
		"oversized":        {200, func() io.Reader { return strings.NewReader(big) }, "unknown", "unclear", "unclear"},
		"dropped":          {200, func() io.Reader { return broken{strings.NewReader(soapBody(level5))} }, "unknown", "unclear", "unclear"},
		"dropped on a 400": {400, func() io.Reader { return broken{strings.NewReader("")} }, "rejected", "unclear", "unclear"},
		"nested very deeply": {200, func() io.Reader {
			return strings.NewReader(strings.Repeat("<a>", 100000) + head + level5 + strings.Repeat("</a>", 100000))
		}, "unknown", "unclear", "unclear"},
	} {
		t.Run(name, func(t *testing.T) {
			send, look, stock := readings(t, doer(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: f.status, Body: io.NopCloser(f.body())}, nil
			}))
			if send != f.send || look != f.look || stock != f.stock {
				t.Errorf("got  send: %q, look: %q, stock: %q\nwant send: %q, look: %q, stock: %q", send, look, stock, f.send, f.look, f.stock)
			}
		})
	}
}

// No answer in time says nothing: the order may be there, and nothing is known of its stock.
func TestTimeout(t *testing.T) {
	send, look, stock := readings(t, doer(func(q *http.Request) (*http.Response, error) {
		<-q.Context().Done()
		return nil, context.Cause(q.Context())
	}))
	if send != "unknown" || look != "unclear" || stock != "unclear" {
		t.Errorf("send: %q, look: %q, stock: %q", send, look, stock)
	}
}
