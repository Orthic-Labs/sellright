/** Random inputs for the pure rules of internal/fulfilment and internal/warehouse, answered by the TypeScript functions:
 *  reading a tracking file, judging a row, naming a carrier, and what is sent to and read from the warehouse.
 *    FUZZ_SEED=1 FUZZ_N=20000 OUT=<dir> node --import tsx fulfilment-rules.vec.ts
 *  writes <dir>/fulfilment.jsonl and <dir>/warehouse.jsonl. */
import { writeFileSync } from 'node:fs';
import { classifyTrackingRow, normalizeOrderCode, normalizeTracking, parseTrackingFile, remainingItems, resolveCarrier, suggestOrderCode } from '../src/orders/tracking-import.js';
import { addOrder, buildAddOrder, detailOf, getOrderShipments, getPartStock } from '../src/integrations/veracore/client.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const many = <T>(lo: number, hi: number, f: () => T): T[] => Array.from({ length: int(lo, hi) }, f);
const digits = (n: number) => many(n, n, () => String(int(0, 9))).join('');

const code = () => pick([() => 'DD' + int(30000, 30012), () => 'dd' + int(30000, 30012), () => ' #RH' + int(1, 20) + ' ', () => '#', () => '', () => '111-1234567-1234567', () => 'é' + int(1, 9), () => ' DD1 ', () => 'ß1', () => '😀1'])();
const tracking = () => pick([() => '1Z' + many(16, 16, () => pick([...'0123456789ABCXYZ'])).join(''), () => '1z' + digits(16), () => '9' + pick(['2', '3', '4', '5']) + digits(int(16, 24)), () => '420' + digits(int(17, 30)), () => digits(int(10, 23)), () => 'EA' + digits(9) + 'US',
  () => digits(4) + ' ' + digits(4) + '\t' + digits(4), () => '', () => ' ', () => 'T' + int(1, 5)])();
const carrier = () => pick([null, undefined, '', '  ', 'UPS', ' usps ', 'Fed Ex']);
const cell = (v: string) => (chance(0.2) || /["\n,;\t]/.test(v) ? `"${v.replaceAll('"', '""')}"` : v);
const file = () => {
  const sep = pick([',', ',', ',', ';', '\t']), end = pick(['\n', '\r\n', '\r']);
  const names = [pick(['order code', 'OrderId', 'ORDER_CODE', 'Order', 'code', 'Order Number', 'ref']), pick(['Shpack_TrackingId', 'tracking code', 'Tracking', 'tracking number', 'number']), pick(['Carrier', 'provider', 'via'])];
  if (chance(0.3)) names.reverse();
  const lines: string[] = [];
  if (chance(0.3)) lines.push(pick(['Product Shipment Datasheet - May 2026', 'x,y', '']));
  if (chance(0.7)) lines.push(names.join(sep));
  for (let i = int(0, 8); i > 0; i--) lines.push(chance(0.08) ? pick(['', sep, sep + sep, '"', 'a"b' + sep + 'c', '"a' + end + 'b"' + sep + '1']) : [code(), tracking(), carrier() ?? ''].slice(0, pick([3, 3, 2, 1])).map(cell).join(sep));
  return (chance(0.1) ? '﻿' : '') + lines.join(end) + (chance(0.5) ? end : '');
};
const facts = () => ({
  state: pick(['Paid', 'Paid', 'Paid', 'PartiallyRefunded', 'PendingPayment', 'Refunded', 'Cancelled']), deleted: chance(0.1),
  lines: many(0, 3, () => ({ sku: 'S' + int(1, 3), name: 'N', quantity: int(1, 4), fulfilledQty: int(0, 4), cancelledQty: int(0, 1) })),
  fulfillments: many(0, 3, () => ({ state: pick(['Pending', 'Shipped', 'Shipped', 'Delivered']), trackingCode: pick([null, '', 't1', 'T2', 'ß']) })),
});

const word = () => pick(['Ada', 'O\'Neil & <Co>', ' two  words ', 'x\u0001y', '', ' ', '"q"', 'é😀', '￾', 'a@b.example', 'bearer abc', 'secret', '<Password>p</Password>', '&amp;lt;', 'A B C', ' ']);
const value = () => (chance(0.1) ? pick([5, true, null, 1.5]) : word());
const order = () => ({
  code: pick(['DD1', 'DD1', 'DD1', ' ', 'D&1']), email: pick([null, 'a@b.example', '']),
  shippingAddress: chance(0.05) ? null : { fullName: pick(['Ada Lovelace King', 'Cher', ' a  b ', word(), value()]), line1: pick(['1 Rd', '1 Rd', value()]), line2: value(), city: pick(['Town', 'Town', value()]), country: pick(['US', 'US', value()]), province: value(), postalCode: value(), phone: value(), company: value() },
  shippingMethodCode: pick([null, 'express', 'ground', '']), shippingMethodName: pick([null, 'Express', ' ', 'A & B']), shippingTotal: int(-50, 5000),
  lines: many(0, 3, () => ({ sku: pick(['S1', 'S1', 'S1', 'S&2', ' ', null]), quantity: int(0, 3), unitPrice: pick([0, 100, 1234.5, 333.3333333333333, 0.5, 1.005, 99999.49999]) })),
});
const link = (sendPrices: boolean) => ({ baseUrl: 'https://w.example', username: 'u&', password: 'secret', systemId: null, storeSlug: 's', ordersSince: null, ordersApply: true, trackingApply: true, stockApply: true, sendPrices, freightCodes: { express: 'FX2' } });
const text = () => pick([() => word(), () => '<faultstring>' + pick(['Invalid Order ID 5', 'invalid  order\nid', 'Order 5 was not found', 'Order. not found', 'It does not exist', 'Invalid Search Criteria', 'Timeout', '', 'a&lt;b secret']) + '</faultstring>', () => '<s:faultstring xml:lang="en">x</s:faultstring>', () => '<faultstring>open',
  () => '<AddOrderResponse><OrderID>' + pick(['7', ' ', '7&amp;8']) + '</OrderID></AddOrderResponse>', () => '<AddOrderResponse/>', () => '<OrdHead><ID>1</ID></OrdHead>' + parcels(), () => '<x:OrdHead a="1"/>' + parcels(), () => '<OrdHeader>', () => levels(), () => 'x'.repeat(int(280, 320)) + '😀'.repeat(20)])();
const date = () => pick(['2026-05-01T00:00:00', '2026-05-01', '0001-01-01T00:00:00', '', ' ']);
const parcels = () => many(0, 4, () => `<PackagesType><Carrier>${pick(['UPS Ground', 'ups', 'Startups', 'USPS', 'Postal', 'Fed Ex', 'Federal Express', 'DHL', '', ' Van ', 'United Parcel'])}</Carrier>${chance(0.9) ? `<TrackingId>${pick(['1Z 1', 'T1', 'T2', '', ' ', 'a&amp;b'])}</TrackingId>` : ''}<DateShipped>${date()}</DateShipped>${chance(0.8) ? `<DateVoided>${date()}</DateVoided>` : ''}</PackagesType>`).join('');
// A count the warehouse leaves out or blanks reads as 0 in TypeScript and would sell the product out. The Go engine
// refuses it, so it is no part of the corpus.
const levels = () => many(0, 3, () => `<WarehouseLevels><PartNumber>P</PartNumber><OnHand>${pick(['0', '5', ' 12 ', '-3', '1e2', 'many', '0x10', 'NaN'])}</OnHand><Available>${pick(['0', '5', 'x'])}</Available></WarehouseLevels>`).join('');

const stock = async (cfg: any, say: any) => { const r = await getPartStock(cfg, 'x', say); return r.kind === 'found' ? r.onHand : r; };
const out: Record<string, string[]> = { fulfilment: [], warehouse: [] };
const put = (area: string, fn: string, input: unknown, result: unknown) => out[area]!.push(JSON.stringify({ fn, in: input, out: result ?? null }));
for (let i = Number(process.env.FUZZ_N ?? 2000); i > 0; i--) {
  const f = file(); put('fulfilment', 'file', f, parseTrackingFile(f));
  const c = code(); put('fulfilment', 'code', c, normalizeOrderCode(c));
  const t = tracking(), by = carrier(); put('fulfilment', 'carrier', { tracking: t, carrier: by }, { tracking: normalizeTracking(t), ...resolveCarrier({ code: '', tracking: t, carrier: by }) });
  const known = many(0, 6, code), wanted = code(); put('fulfilment', 'suggest', { code: wanted, known }, suggestOrderCode(wanted, known));
  const o = facts(), n = pick(['T1', 't2', 'SS', 'x']); put('fulfilment', 'judge', { tracking: n, facts: o }, { ...classifyTrackingRow(n, o), left: remainingItems(o.lines) });

  const prices = chance(0.5), a = order(), cfg = link(prices);
  const built = buildAddOrder(cfg, a as any); put('warehouse', 'order', { prices, order: a }, built.ok ? { xml: built.xml } : { reason: built.reason });
  const d = text() + word(); put('warehouse', 'detail', d, detailOf(d, cfg));
  const status = pick([200, 200, 200, 201, 302, 400, 401, 404, 408, 429, 500, 500, 502]), body = text();
  const say = async () => new Response(body, { status });
  put('warehouse', 'reply', { status, body }, { sent: await addOrder(cfg, '', say as any), looked: await getOrderShipments(cfg, 'x', say as any), stock: await stock(cfg, say) });
}
for (const [area, rows] of Object.entries(out)) writeFileSync(`${process.env.OUT}/${area}.jsonl`, rows.join('\n') + '\n');
