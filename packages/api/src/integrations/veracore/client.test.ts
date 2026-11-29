import { beforeEach, describe, expect, it } from 'vitest';
import {
  _clearVeracoreTokenForTest, addOrder, buildAddOrder, carrierLabel, detailOf, getInventory, getPackages, orderExists,
  packagesToTrackingRows, parseFreightCodes, splitName, veracoreDate, xmlEscape, type VeracoreConfig, type VeracoreOrderFacts,
} from './client.js';

const cfg: VeracoreConfig = {
  baseUrl: 'https://wh.example.test', username: 'ws-user', password: 'p<ss&word', systemId: null, storeSlug: 'demo',
  ordersSince: new Date('2026-12-01T00:00:00Z'), ordersApply: true, trackingApply: true, sendPrices: false, freightCodes: { express: 'U02' },
};

const order = (over: Partial<VeracoreOrderFacts> = {}): VeracoreOrderFacts => ({
  code: 'DD1001', email: 'ada@example.test',
  shippingAddress: { fullName: 'Ada Lovelace King', line1: '1 Main St & Co', line2: 'Apt <2>', city: 'Gardena', province: 'CA', postalCode: '90248', country: 'US', phone: '310 555 0100' },
  shippingMethodCode: 'standard', shippingMethodName: 'Standard', shippingTotal: 800,
  lines: [{ sku: 'PFBYOKJAD', quantity: 2, unitPrice: 4000 }, { sku: 'PFBFENBLK', quantity: 0, unitPrice: 4000 }],
  ...over,
});

const respond = (status: number, body: string, type = 'text/xml') => async () => new Response(body, { status, headers: { 'content-type': type } });

beforeEach(() => _clearVeracoreTokenForTest());

describe('buildAddOrder', () => {
  it('builds the documented element order with escaped values and only the lines left to ship', () => {
    const b = buildAddOrder(cfg, order());
    if (!b.ok) throw new Error(b.reason);
    expect(b.lineCount).toBe(1);
    expect(b.xml).toContain('<Username>ws-user</Username><Password>p&lt;ss&amp;word</Password>');
    expect(b.xml).toContain('<Header><ID>DD1001</ID><ReferenceNumber>DD1001</ReferenceNumber></Header>');
    expect(b.xml).toContain('<FirstName>Ada</FirstName><LastName>Lovelace King</LastName><Address1>1 Main St &amp; Co</Address1><Address2>Apt &lt;2&gt;</Address2><City>Gardena</City><State>CA</State><PostalCode>90248</PostalCode><Country>US</Country><Phone>310 555 0100</Phone><Email>ada@example.test</Email>');
    expect(b.xml).toContain('<Offers><OfferOrdered><Offer><Header><ID>PFBYOKJAD</ID></Header></Offer><Quantity>2</Quantity><OrderShipTo><Key>1</Key></OrderShipTo></OfferOrdered></Offers>');
    expect(b.xml).not.toContain('PFBFENBLK');
    expect(b.xml).not.toContain('UnitPrice');
    const at = (s: string) => b.xml.indexOf(s);
    expect([at('<Header>'), at('<Shipping>'), at('<Money>'), at('<Payment>'), at('<OrderedBy>'), at('<ShipTo>'), at('<BillTo>'), at('<Offers>')]).toEqual(
      [at('<Header>'), at('<Shipping>'), at('<Money>'), at('<Payment>'), at('<OrderedBy>'), at('<ShipTo>'), at('<BillTo>'), at('<Offers>')].slice().sort((x, y) => x - y));
  });

  it('sends a freight code when the shipping method is mapped, else the method name as a comment', () => {
    const mapped = buildAddOrder(cfg, order({ shippingMethodCode: 'express', shippingMethodName: 'Express' }));
    const unmapped = buildAddOrder(cfg, order());
    expect(mapped.ok && mapped.xml).toContain('<Shipping><FreightCode>U02</FreightCode></Shipping>');
    expect(unmapped.ok && unmapped.xml).toContain('<Shipping><ShipComments>Ship method: Standard</ShipComments></Shipping>');
  });

  it('includes prices in dollars only when asked', () => {
    const b = buildAddOrder({ ...cfg, sendPrices: true }, order());
    expect(b.ok && b.xml).toContain('<Money><ShippingHandlingCharge>8.00</ShippingHandlingCharge></Money>');
    expect(b.ok && b.xml).toContain('<Quantity>2</Quantity><UnitPrice>40.00</UnitPrice>');
  });

  it('refuses an order it cannot describe completely', () => {
    expect(buildAddOrder(cfg, order({ shippingAddress: null }))).toEqual({ ok: false, reason: 'shipping address has no name' });
    expect(buildAddOrder(cfg, order({ shippingAddress: { fullName: 'Ada', city: 'X', country: 'US' } }))).toMatchObject({ ok: false });
    expect(buildAddOrder(cfg, order({ lines: [{ sku: 'A', quantity: 0, unitPrice: 1 }] }))).toEqual({ ok: false, reason: 'nothing left to ship' });
    expect(buildAddOrder(cfg, order({ lines: [{ sku: ' ', quantity: 1, unitPrice: 1 }] }))).toEqual({ ok: false, reason: 'a line has no SKU' });
  });
});

describe('addOrder', () => {
  const xml = '<x/>';
  it('accepts a 200 AddOrderResponse and reads the order id', async () => {
    const out = await addOrder(cfg, xml, respond(200, '<soap:Envelope><soap:Body><AddOrderResponse xmlns="http://omscom/"><AddOrderResult><OrderSeqID>7</OrderSeqID><OrderID>DD1001</OrderID></AddOrderResult></AddOrderResponse></soap:Body></soap:Envelope>'));
    expect(out).toEqual({ kind: 'accepted', orderId: 'DD1001' });
  });
  it('treats a SOAP fault as a refusal even on http 500, with the password masked', async () => {
    const out = await addOrder(cfg, xml, respond(500, '<soap:Envelope><soap:Body><soap:Fault><faultcode>soap:Server</faultcode><faultstring>Offer X not found for p&lt;ss&amp;word</faultstring></soap:Fault></soap:Body></soap:Envelope>'));
    expect(out).toEqual({ kind: 'rejected', status: 500, detail: 'Offer X not found for ***' });
  });
  it('reports no clear answer for a network error, a 5xx without a fault, or a 200 that is not an AddOrderResponse', async () => {
    expect((await addOrder(cfg, xml, async () => { throw new Error('socket hang up'); })).kind).toBe('unknown');
    expect((await addOrder(cfg, xml, respond(502, 'Bad Gateway', 'text/html'))).kind).toBe('unknown');
    expect((await addOrder(cfg, xml, respond(200, '<html>maintenance</html>', 'text/html'))).kind).toBe('unknown');
  });
  it('refuses on a plain 4xx', async () => {
    expect((await addOrder(cfg, xml, respond(403, 'Forbidden'))).kind).toBe('rejected');
  });
});

describe('orderExists', () => {
  it('distinguishes found, clearly missing and unclear', async () => {
    expect(await orderExists(cfg, 'DD1', respond(200, '<GetOrderInfoResponse><GetOrderInfoResult><OrdHead><OrderId>DD1</OrderId></OrdHead></GetOrderInfoResult></GetOrderInfoResponse>'))).toBe('exists');
    expect(await orderExists(cfg, 'DD1', respond(500, '<soap:Fault><faultstring>Order DD1 not found</faultstring></soap:Fault>'))).toBe('missing');
    expect(await orderExists(cfg, 'DD1', respond(500, '<soap:Fault><faultstring>Invalid login</faultstring></soap:Fault>'))).toBe('error');
    expect(await orderExists(cfg, 'DD1', async () => { throw new Error('timeout'); })).toBe('error');
  });
});

describe('REST', () => {
  it('logs in once, sends the bearer token, pages packages and maps them to tracking rows', async () => {
    const calls: Array<{ url: string; auth: string | null }> = [];
    const unit = (id: string, tracking: string, extra: Record<string, unknown> = {}) => ({ voidIndicator: 0, order: { orderID: id }, shipping: { trackingNumber: tracking, freightCarrier: 'UPS Ground' }, ...extra });
    const page1 = Array.from({ length: 100 }, (_, i) => unit(`DD${i}`, `1Z${i}`));
    const fetchImpl = async (url: string, init: RequestInit) => {
      calls.push({ url, auth: new Headers(init.headers).get('authorization') });
      if (url.endsWith('/api/Login')) {
        expect(JSON.parse(String(init.body))).toEqual({ userName: 'ws-user', password: 'p<ss&word' });
        return Response.json({ token: 'tok-1', utcExpirationDate: '2027-06-01T00:00:00Z' });
      }
      return Response.json({ shippingUnits: url.includes('request.page=1&') ? page1 : [unit('DD900', '9400 1000 0000 0000 0000 00', { shipping: { trackingNumber: '9400 1000 0000 0000 0000 00', freightCarrier: 'US Postal Service' } }), unit('DD901', 'VOID', { voidIndicator: 1 }), unit('DD902', '')] });
    };
    const units = await getPackages(cfg, new Date('2026-12-01T00:00:00Z'), new Date('2026-12-02T00:00:00Z'), fetchImpl, Date.parse('2026-12-01T00:00:00Z'));
    expect(calls.filter((c) => c.url.endsWith('/api/Login'))).toHaveLength(1);
    expect(calls[1]).toMatchObject({ auth: 'bearer tok-1' });
    expect(calls[1]!.url).toContain('request.startDate=2026-12-01T00%3A00%3A00');
    const rows = packagesToTrackingRows(units);
    expect(rows).toHaveLength(101);
    expect(rows[0]).toEqual({ code: 'DD0', tracking: '1Z0', carrier: 'UPS' });
    expect(rows[100]).toEqual({ code: 'DD900', tracking: '94001000000000000000 00'.replace(/\s/g, ''), carrier: 'USPS' });
  });

  it('logs in again once after a 401 and reads inventory in either property case', async () => {
    let logins = 0; let gets = 0;
    const fetchImpl = async (url: string) => {
      if (url.endsWith('/api/Login')) { logins++; return Response.json({ Token: `tok-${logins}`, UtcExpirationDate: '2027-06-01T00:00:00Z' }); }
      gets++;
      if (gets === 1) return new Response('', { status: 401 });
      return Response.json({ Inventory: [{ ID: 'PFBYOKJAD', Available: 73 }, { id: '', available: 1 }] });
    };
    expect(await getInventory(cfg, fetchImpl, Date.parse('2026-12-01T00:00:00Z'))).toEqual([{ sku: 'PFBYOKJAD', available: 73 }]);
    expect(logins).toBe(2);
  });

  it('raises the API error text without the password', async () => {
    const fetchImpl = async (url: string) => (url.endsWith('/api/Login') ? Response.json({ token: 't', utcExpirationDate: '2027-06-01T00:00:00Z' }) : Response.json({ inventory: null, error: 'bad p<ss&word' }));
    await expect(getInventory(cfg, fetchImpl, Date.parse('2026-12-01T00:00:00Z'))).rejects.toThrow('/api/GetInventory: bad ***');
  });
});

describe('helpers', () => {
  it('escapes, masks, splits and formats', () => {
    expect(xmlEscape(`a<b>&"c'\u0001`)).toBe('a&lt;b&gt;&amp;&quot;c&apos;');
    expect(detailOf('<Password>secret</Password> to ada@example.test', cfg)).toBe('<Password>***</Password> to ***@***');
    expect(splitName('Cher')).toEqual({ first: '', last: 'Cher' });
    expect(veracoreDate(new Date('2026-12-01T05:06:07.890Z'))).toBe('2026-12-01T05:06:07');
    expect(parseFreightCodes('{"express":"U02","bad":3}')).toEqual({ express: 'U02' });
    expect(parseFreightCodes('not json')).toEqual({});
    expect([carrierLabel('FedEx Home'), carrierLabel('DHL Express'), carrierLabel(''), carrierLabel('OnTrac')]).toEqual(['FedEx', 'DHL', null, 'OnTrac']);
  });
});
