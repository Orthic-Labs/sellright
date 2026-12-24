package warehouse

import "testing"

// What the live warehouse has answered, 2026-11-30 to 2026-12-23: the element structure of a real order lookup, and the fault
// texts and the error page as the sync logged them (the log keeps the first 300 characters). Every order, part, number and
// date is replaced. The envelopes around the faults and the stock and order-made replies are the previous engine's test
// shapes, not recordings.
const (
	outage  = `System.Web.Services.Protocols.SoapException: Server was unable to process request. ---&gt; System.Data.SqlClient.SqlException: A network-related or instance-specific error occurred while establishing a connection to SQL Server. The server was not found or was not accessible. Verify that the instance name is correct and that SQL Server is configured to allow remote connections.`
	refused = `System.Web.Services.Protocols.SoapException: Server was unable to process request. ---&gt; System.Exception: Invalid Offer: PART-1 at ProMail.OMS.Orders.WSOrderSaver.validate() at ProMail.OMS.Orders.WSOrderSaver.Save(Order order) at ProMail.Objects.Updates.Updater` + "`" + `1.Update(Boolean process, Boolean commit)`
)

func recordedPackage(tracking, shipped, voided, carrier string) string {
	return `<PackagesType><PackageType /><DatePacked>0001-01-01T00:00:00</DatePacked><DateShipped>` + shipped + `</DateShipped><DateVoided>` + voided + `</DateVoided><Carrier>` + carrier +
		`</Carrier><Service>STANDARD</Service><ActualService>First-Class Mail</ActualService><TrackingId>` + tracking + `</TrackingId></PackagesType>`
}

func recordedOrder(packages string) string {
	return soapBody(`<GetOrderInfoResponse xmlns="http://omscom/"><GetOrderInfoResult><OrdHead><OrderId>DD1</OrderId><Carrier>RATE SHOP GROUP</Carrier></OrdHead><ShippingOrders><PickPackType><Packages>` +
		packages + `</Packages></PickPackType></ShippingOrders></GetOrderInfoResult></GetOrderInfoResponse>`)
}

func TestRecordedReplies(t *testing.T) {
	const never, day = "0001-01-01T00:00:00", "2026-12-02T00:00:00"
	mixed := recordedPackage("9400 1111 0550", day, never, "USPS") + recordedPackage("9400 1111 0550", day, never, "USPS") + recordedPackage("1ZVOID", day, "2026-12-03T00:00:00", "UPS") +
		recordedPackage("1ZNOTYET", never, never, "UPS") + recordedPackage("", day, never, "USPS") + recordedPackage("1Z999", "2026-12-04T00:00:00", never, "UPS Ground")
	levels := `<GetProductAvailabilitiesResponse xmlns="http://omscom/"><GetProductAvailabilitiesResult><ProductAvailabilities><Warehouses><WarehouseLevels><Warehouse><ID>W</ID></Warehouse><PartNumber>P</PartNumber>` +
		`<OnHand>37</OnHand><Available>35</Available></WarehouseLevels></Warehouses></ProductAvailabilities></GetProductAvailabilitiesResult></GetProductAvailabilitiesResponse>`
	for _, f := range []replyFixture{
		{name: "order with shipped, repeated, voided, waiting and unnumbered packages", status: 200, body: recordedOrder(mixed), send: "unknown", look: "held 940011110550/USPS 1Z999/UPS", stock: "missing"},
		{name: "order with nothing shipped", status: 200, body: recordedOrder(""), send: "unknown", look: "held", stock: "missing"},
		{name: "order made", status: 200, body: soapBody(addResponse(`<OrderSeqID>7</OrderSeqID><OrderID>DD1</OrderID>`)), send: "accepted:DD1", look: "unclear", stock: "missing"},
		{name: "order not known", status: 500, body: soapFault(`System.Exception: Invalid Order ID DD1 at ProMail`), send: "rejected", look: "missing", stock: "unclear"},
		// "was not found" is about its database server. The order may be there: sending it again would make a second one.
		{name: "its database is down", status: 500, body: soapFault(outage), send: "rejected", look: "unclear", stock: "unclear"},
		{name: "part it does not sell", status: 500, body: soapFault(refused), send: "rejected", look: "unclear", stock: "unclear"},
		{name: "page of its load balancer", status: 503, body: "<html><body><h1>503 Service Unavailable</h1>\nNo server is available to handle this request.\n</body></html>\n", send: "unknown", look: "unclear", stock: "unclear"},
		{name: "stock", status: 200, body: soapBody(levels), send: "unknown", look: "unclear", stock: "held:37"},
		{name: "part not known", status: 500, body: soapFault(`ValidationException: Invalid Search Criteria. Can not retrieve any information.`), send: "rejected", look: "unclear", stock: "missing"},
	} {
		t.Run(f.name, func(t *testing.T) {
			send, look, stock := readings(t, canned{f.status, f.body})
			if send != f.send || look != f.look || stock != f.stock {
				t.Errorf("got  send: %q, look: %q, stock: %q\nwant send: %q, look: %q, stock: %q", send, look, stock, f.send, f.look, f.stock)
			}
		})
	}
}
