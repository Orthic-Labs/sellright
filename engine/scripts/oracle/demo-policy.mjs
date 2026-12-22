/** Asks the real deploy/demo/interactive-policy.mjs what it answers for seeded random inputs, and writes the sample that
 *  internal/demo/corpus_test.go compares the Go port with. It needs no dependency:
 *    node engine/scripts/oracle/demo-policy.mjs <out.json> [seed] [count] */
import { writeFileSync } from 'node:fs';
import * as P from '../../../deploy/demo/interactive-policy.mjs';

const [, , out, seedArg = '20261222', countArg = '2500'] = process.argv;
let state = Number(seedArg) >>> 0;
const rnd = () => { state = (state + 0x6d2b79f5) >>> 0; let t = state; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
const pick = (a) => a[Math.floor(rnd() * a.length)];
const chance = (p) => rnd() < p;
const uuid = 'de000000-0000-4000-8000-000000000001';
const ids = ['abc', 'DEMO-1001', uuid, 'a_b', 'x', 'bad.id', ''];
const templates = ['/v1/admin/loyalty/settings', '/v1/admin/reviews-settings', '/v1/admin/reviews/{u}/approve', '/v1/admin/reviews/{u}/reply', '/v1/admin/orders/{i}/edit/preview',
  '/v1/admin/orders/{i}/edit/commit', '/v1/admin/orders/{i}/address', '/v1/admin/blog', '/v1/admin/blog/{u}', '/v1/shop/cart/estimate', '/v1/shop/shipping-methods', '/v1/admin/products',
  '/v1/admin/products/{i}/variants', '/v1/admin/products/{i}', '/v1/admin/variants/{i}', '/v1/admin/promotions', '/v1/admin/promotions/{i}', '/v1/shop/cart', '/v1/shop/cart/{u}/lines',
  '/v1/shop/checkout', '/v1/admin/variants/{i}/stock', '/v1/admin/variants/{i}/incoming', '/v1/admin/variants/{i}/stock/receive', '/v1/admin/orders/{i}/refund',
  '/v1/admin/orders/{i}/fulfill', '/v1/admin/orders/{i}/cancel', '/v1/admin/system/x', '/v1/admin/step-up', '/v1/admin/me', '/v1/admin/export/orders.xlsx', '/v1/admin/export/customers',
  '/v1/shop/auth/login', '/v1/shop/catalog/products/{i}/reviews', '/v1/admin/reviews/{u}', '/v1/admin/waitlist/report.csv', '/v1/admin/orders/{i}/movements', '/v1/shop/orders/{i}'];
const path = () => pick(templates).replace('{u}', chance(0.9) ? uuid : 'zz').replace('{i}', pick(ids)) + (chance(0.04) ? '/x' : '');

const scalars = () => pick([null, true, false, 0, 1, -1, 2, 5, 10, 11, 100, 101, 1000, 1001, 10000, 100000, 100001, 1000000, 10000001, 1.5, 1e300, '', 'a', ' ', 'admin', ' Admin ', '<b>', 'x'.repeat(33), 'x'.repeat(161), 'x'.repeat(2001),
  '😀'.repeat(17), 'DEMO-A', 'DEMO-A-B', 'demo-a', 'DEMO-1', 'standard', 'express', 'US', 'us', 'IN', 'active', 'draft', 'physical', 'Shipped', 'leave_due', 'record_payment', 'refund_now', 'cash', 'shipping', 'billing', 'preview', uuid, 'a'.repeat(64), 'A'.repeat(64), 'k.1:2_3-',
  '2026-01-01T00:00Z', '2026-13-01T00:00Z', '2026-02-31T23:59:59.999+05:30', '2026-01-01T24:00Z', '2026-01-01T24:01Z', '2026-01-01T25:00Z', '2026-01-01T00:60Z', '2026-01-01T1Z', '2026-01-01T00:00', '2026-01-01T00:00:00.5-23:59', '2026-01-01T00:00+24:00', '2026-00-01T00:00Z', ['DEMO-A'], [uuid], [], {}]);
const keys = ['enabled', 'earnRatePerDollar', 'pointsPerDollarOff', 'signupBonusSince', 'productMultipliers', 'allowGuests', 'reply', 'ops', 'expectedGrandTotal', 'expectedBalance', 'previewAcceptanceHash', 'idempotencyKey', 'settlement', 'notifyCustomer', 'reason',
  'kind', 'address', 'saveToAddressBook', 'title', 'slug', 'body', 'tags', 'isPublished', 'publishDate', 'featuredAssetId', 'id', 'expectedRevision', 'cartToken', 'shippingMethodCode', 'couponCode', 'couponCodes', 'country', 'items', 'lines', 'redeemPoints', 'shipCountry', 'pricingIntent',
  'name', 'description', 'status', 'sku', 'price', 'onHand', 'quantity', 'shipping', 'email', 'shippingAddress', 'billingAddress', 'giftCardCode', 'backorderSkus', 'acceptedQuoteHash', 'vendor', 'metafields', 'code', 'value', 'conditions', 'incoming', 'backorderLabel', 'expectedIncoming', 'expectedOnHand', 'amount', 'restock', 'state', 'trackingCode', 'carrier', 'compareAtPrice', 'fulfillmentType', 'password', 'returnToken', 'nope'];
const obj = (o, drop = 0.3, extra = 0.04) => { const r = {}; for (const [k, v] of Object.entries(o)) if (!chance(drop)) r[k] = chance(0.12) ? scalars() : typeof v === 'function' ? v() : v; if (chance(extra)) r[pick(keys)] = scalars(); return r; };
const many = (f, n = 3) => () => Array.from({ length: chance(0.04) ? 40 : 1 + Math.floor(rnd() * n) }, f);
const address = () => obj({ fullName: 'A B', line1: '1 St', city: 'Town', country: 'US', province: 'CA', postalCode: '90001' }, 0.08);
const line = () => obj({ sku: 'DEMO-A', quantity: () => pick([0, 1, 10, 11, -1, 1.5]) }, 0.04);
const op = () => obj(pick([{ op: 'set_quantity', lineId: uuid, quantity: 2 }, { op: 'remove_line', lineId: uuid }, { op: 'swap_variant', lineId: uuid, sku: 'DEMO-A', quantity: 1 }, { op: 'add_item', sku: 'DEMO-A', quantity: 1, unitPrice: 100 },
  { op: 'apply_coupon', code: 'X' }, { op: 'remove_coupon' }, { op: 'remove_shipping' }, { op: 'set_shipping_method', code: 'standard' }, { op: 'set_shipping_amount', amount: 500 }, { op: 'add_adjustment', label: 'fee', amount: -5 }, { op: 'remove_adjustment', adjustmentId: uuid }, { op: 'set_address', kind: 'shipping', address }, { op: 'other' }]), 0.08);
const shapes = [
  { enabled: true, earnRatePerDollar: 1, pointsPerDollarOff: 10, minRedeemPoints: 0, expiryDays: 30, signupBonusSince: '2026-01-01T00:00:00Z', productMultipliers: many(() => obj({ productId: uuid, multiplier: 2 }, 0.05)) },
  { enabled: true, allowGuests: false, autoApprove: true }, { reply: 'thanks' }, { ops: many(op), expectedGrandTotal: 100, expectedBalance: 0, previewAcceptanceHash: () => pick(['0a'.repeat(32), '0a'.repeat(32), '0A'.repeat(32), '0a', '0a'.repeat(32) + '\n', null, 5]), idempotencyKey: 'k1', settlement: () => obj(pick([{ type: 'leave_due' }, { type: 'record_payment', method: 'cash', reference: 'r', amount: 5 }]), 0.1), reason: 'r', notifyCustomer: true },
  { kind: 'shipping', address, reason: 'r' }, { title: 'T', slug: 'a-b', body: '<p>x</p>', tags: ['a'], isPublished: true, publishDate: '2026-01-01T00:00:00.000Z' }, { id: uuid, expectedRevision: 'a'.repeat(64), title: 'T' },
  { cartToken: uuid, shippingMethodCode: 'standard', couponCode: 'X' }, { country: 'US', items: many(line), couponCodes: ['A'], redeemPoints: 0 }, { name: 'n', slug: 's', description: 'd', status: 'draft' }, { sku: 'DEMO-A', name: 'n', price: 100, onHand: 1 },
  { items: many(line), expectedRevision: 1, couponCodes: ['A'], shipCountry: 'US', shippingMethodCode: 'express', pricingIntent: 'checkout' }, { cartToken: uuid, expectedRevision: 0, shippingMethodCode: 'standard', shippingAddress: address, email: 'a@b.co', items: many(line), backorderSkus: ['DEMO-A'], acceptedQuoteHash: 'a'.repeat(64), shipping: 500 },
  { code: 'X', type: 'percentage', value: 10, conditions: {}, enabled: true }, { incoming: 5, backorderLabel: 'soon', expectedIncoming: 0 }, { quantity: 5 }, { onHand: 5, expectedOnHand: 4 }, { price: 100, name: 'n', sku: 'DEMO-A', fulfillmentType: 'physical' },
  { amount: 5, restock: true, reason: 'r', idempotencyKey: 'k' }, { state: 'Shipped', trackingCode: 't', carrier: 'c', lines: [] }, { email: 'admin', password: 'admin', returnToken: true }, {}];
const body = () => (chance(0.04) ? scalars() : obj(pick(shapes), pick([0, 0, 0.1, 0.5])));
// The shape a path takes is usually sent to it, so that both answers occur.
const fitted = { loyalty: 0, 'reviews-settings': 1, reply: 2, '/edit/': 3, address: 4, 'blog/': 6, blog: 5, estimate: 7, 'shipping-methods': 8, '/variants/': 16, variants: 10, products: 9, checkout: 12, cart: 11, promotions: 13, incoming: 14, receive: 15, '/stock': 16, refund: 18, fulfill: 19 };
const bodyFor = (p) => { if (chance(0.3)) return body(); const k = Object.keys(fitted).find((k) => p.includes(k)); return k === undefined ? (chance(0.5) ? {} : body()) : obj(shapes[/\/variants\/[^/]+$/.test(p) ? 17 : fitted[k]], pick([0, 0, 0.1, 0.4]), 0.03); };

const rows = [];
for (let i = 0; i < Number(countArg); i++) {
  const p = path(), b = bodyFor(p), method = pick(['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE', 'OPTIONS']);
  let bodyOK; try { bodyOK = P.interactiveBody(p, b) ? 1 : 0; } catch { bodyOK = -1; }
  rows.push({ path: p, method, body: JSON.stringify(b), request: !!P.interactiveRequest(method, p), bodyOK, login: !!P.demoAdminCredentials(b) });
}
const heads = [];
for (let i = 0; i < 400; i++) {
  const h = {};
  const set = (k, v) => { if (v !== undefined) h[k] = v; };
  set('origin', pick([undefined, '', 'null', 'http://demo.sellright.cc', 'https://demo.sellright.cc', 'https://demo.sellright.cc:443', 'https://DEMO.sellright.cc', 'http://demo.sellright.cc:80', 'http://demo.sellright.cc:8080', 'https://evil.example', 'ftp://demo.sellright.cc', 'demo.sellright.cc', 'http://127.0.0.1:4310']));
  set('sec-fetch-site', pick([undefined, undefined, 'same-origin', 'cross-site', 'none', 'same-site']));
  set('content-type', pick([undefined, 'application/json', 'Application/JSON ; charset=utf-8', 'application/jsonx', 'text/plain']));
  set('user-agent', pick([undefined, '', '  ', 'Mozilla/5.0', 'curl/8.1', 'Googlebot/2.1', 'Go-http-client/1.1', 'somebot', 'robotics', 'Mozilla/5.0 HeadlessChrome', 'preview']));
  const host = pick(['demo.sellright.cc', '127.0.0.1:4310']), method = pick(['GET', 'HEAD', 'POST']), where = pick(['/v1/admin/login', '/v1/admin/me']);
  heads.push({ headers: h, host, method, path: where, same: !!P.sameOriginMutation(h, host), native: !!P.nativeDemoLogin(h, where, method), probe: !!P.probeRequest(method, h), target: P.demoRouteTarget(where) });
}
writeFileSync(out, JSON.stringify({ seed: Number(seedArg), rows, heads }) + '\n');
const count = (f) => rows.filter(f).length;
console.log(`rows ${rows.length} heads ${heads.length} requestOK ${count((r) => r.request)} bodyOK ${count((r) => r.bodyOK === 1)} refused ${count((r) => r.bodyOK === 0)} threw ${count((r) => r.bodyOK === -1)} login ${count((r) => r.login)}`);
