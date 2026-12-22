/** Differential scenarios for internal/checkout: named cases first, then random shops and shoppers. Run with FUZZ_SEED,
 *  FUZZ_N, FUZZ_OUT, DATABASE_URL (runtime role), OWNER_DATABASE_URL and the mail identity of checkouttest. */
import { it, vi } from 'vitest';
vi.mock('../src/manifest/stock-hook.js', async (real) => ({ ...(await real() as object), onStockChanged: async (slug: string) => { (await import('./checkout-lib.js')).seen.published.push(slug); } }));
vi.mock('../src/payments/stripe-reconcile.js', async (real) => ({ ...(await real() as object), reconcileStripeOrder: async (store: string, ref: { orderId: string }) => (await import('./checkout-lib.js')).reconcile(store, ref.orderId) }));
import { chance, int, pick, price, RATES } from './fuzz-lib.js';
import { OLD, Shop, recorder, sha, type Script } from './checkout-lib.js';

const base = Number(process.env.FUZZ_SEED ?? 1), N = Number(process.env.FUZZ_N ?? 40);
const US = { fullName: 'Ann Lee', streetLine1: ' 1 Main St ', city: 'Reno', state: 'NV', zip: '89501', countryCode: 'US' };
const DE = { firstName: 'Jörg', lastName: 'Groß', line1: 'Weg 5', city: 'Berlin', postalCode: '10115', country: 'de', phoneNumber: '+49 30 1234567' };
const T = { created_at: OLD, updated_at: OLD };
let n = 0;

/** A shop with one of everything a checkout reads. */
function shop(name: string): Shop {
  const s = new Shop(name, base * 1e6 + n++), admin = s.id('e');
  s.seed.push(`INSERT INTO admin_user (id, email) VALUES ('${admin}', 'owner-${s.hex}@example.com')`, `INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('${admin}', '${s.store}', 'owner')`,
    `INSERT INTO session (id, admin_user_id, token_hash, expires_at) VALUES ('${s.id('f')}', '${admin}', 'adm-${s.hex}', '2090-01-01')`);
  s.add('admin_device_token', { admin_user_id: admin, token: 'apns-' + s.hex, session_id: s.id('f'), created_at: OLD }).add('webhook_endpoint', { id: s.id('0'), url: 'https://hooks.example.com', topics: ['*'], secret: 's' })
    .add('product', { id: s.id('6'), slug: 'tee', name: 'Tee & "co"', status: 'active', tags: ['blue'], ...T }).add('product', { id: s.id('6', 1), slug: 'app', name: 'App', status: 'active', ...T });
  [0, 1].forEach((i) => s.add('customer', { id: s.id('1', i), email: ['ann@example.com', 'bob@example.com'][i], first_name: 'Ann', email_verified: true, created_at: OLD, ...(i ? {} : { active_verifications: ['military'] }) })
    .add('session', { id: s.id('9', i), customer_id: s.id('1', i), token_hash: sha(`sess-${s.hex}-${i}`), expires_at: '2090-01-01' }));
  return s;
}
const item = (s: Shop, i: number, sku: string, o: Record<string, unknown> = {}, stock: Record<string, unknown> | null = { on_hand: 50, incoming: 0, allocated: 0 }) => {
  s.add('product_variant', { id: s.id('7', i), product_id: s.id('6', i % 2), sku, name: 'V' + i, price: 2500, fulfillment_type: 'physical', enabled: true, ...T, ...o });
  if (stock) s.add('stock', { variant_id: s.id('7', i), ...stock });
  return s;
};
const ship = (s: Shop, code = 'std', calculator: object = { flat: 500 }, o = {}) => s.add('shipping_method', { code, name: code.toUpperCase(), enabled: true, calculator, ...o });
const cart = (s: Shop, i: number, lines: Array<[string, number]>, o: Record<string, unknown> = {}) => {
  s.add('cart', { id: s.id('b', i), token: `tok-${s.hex}-${i}`, status: 'active', revision: 3, expires_at: '2090-01-01', ...T, coupon_codes: ['none'], ...o });
  s.seed[s.seed.length - 1] = s.seed.at(-1)!.replace("ARRAY['none']::text[]", "'{}'");
  lines.forEach(([sku, quantity], k) => s.add('cart_line', { id: s.id('c', i * 300 + k), cart_id: s.id('b', i), sku, quantity, created_at: `2026-01-01T00:00:${String(k % 60).padStart(2, '0')}Z` }));
  return s;
};
const promo = (s: Shop, i: number, code: string | null, type: string, value: number, o: Record<string, unknown> = {}) => s.add('promotion', { id: s.id('d', i), code, type, value, priority: i, stack_order: i, enabled: true, discount_scope: 'order', ...o });
const credit = (s: Shop, i: number, code: string, balance: number) => promo(s, i, code, 'account_credit', 0, { priority: 90 + i, stack_order: 90 + i })
  .add('account_credit', { id: s.id('3', i), promotion_id: s.id('d', i), currency: 'USD', email_normalized: 'ann@example.com', issuance_key: 'k' + i, initial_amount: balance, balance, ...T });
const points = (s: Shop, i: number, amount: number, o = {}) => s.add('loyalty_ledger', { id: s.id('4', i * 10), customer_id: s.id('1', i), kind: 'import', points: amount, created_at: OLD, ...o });
const card = (s: Shop, i: number, code: string, balance: number, o = {}) => s.add('gift_card', { id: s.id('5', i), code: `${code}-${s.hex}`, balance, initial_balance: balance, enabled: true, ...T, ...o });
const LOYAL = { enabled: true, earnRatePerDollar: 3, pointsPerDollarOff: 10, minRedeemPoints: 50, firstOrderBonusPoints: 100 };
const me = (s: Shop, i = 0) => ({ authorization: `Bearer sess-${s.hex}-${i}` });

function manifest(appKey: string) {
  const roles = ['license', 'eula', 'acceptable_use', 'product_schedule', 'privacy_notice', 'third_party_notices'];
  return { schema: 2, suite: 'right-suite-desktop', appKey, productName: 'TestApp', licensor: 'Test Co', effectiveDate: '2026-08-01', acceptanceVersion: `${appKey}-v1`, documents: roles.map((role, i) => ({ id: `${appKey}-${role}`, role, title: role, version: '1.0',
    sha256: 'a'.repeat(64), path: `${role}.md`, publicUrl: `https://${appKey}.example.com/legal/${role}/`, treatment: ['agree', 'agree', 'agree', 'agree', 'acknowledge', 'notice'][i], material: i < 4 })) };
}
const accept = (m: any, o = {}) => ({ acceptanceVersion: m.acceptanceVersion, eligibilityBasis: 'individual', authorityConfirmed: true, agreementStatement: 'I agree to the terms.', documents: m.documents.slice(0, 5).map((d: any) => ({ role: d.role, id: d.id, version: d.version, sha256: d.sha256, url: d.publicUrl })), ...o });

it('writes the scenarios', async () => {
  const r = await recorder(), POST = (body: unknown, h: Record<string, string> = {}, peer?: string) => r.send('POST', '/v1/shop/checkout', // a gift card's code is unique over all stores
    body && typeof body === 'object' && /^[A-Z1]+$/.test((body as any).giftCardCode) ? { ...body, giftCardCode: `${(body as any).giftCardCode}-${r.hex()}` } : body, h, peer);
  const again = async (s: Shop) => { for (const p of ['{code:0}?rt={rt:0}', '{code:0}/state?rt={rt:0}']) await r.send('GET', '/v1/shop/orders/' + p); };
  const named: Array<[string, () => Promise<Shop>]> = [
    ['guest', async () => {
      const s = ship(item(item(shop('guest'), 0, 'A-1'), 1, 'b_2', { price: 999, sale_price: 899 })); await r.open(s, {}, { tax_rate: 875, shipping_taxable: true });
      const body = { items: [{ sku: 'b_2', quantity: 2 }, { sku: 'A-1', quantity: 1 }, { sku: 'b_2', quantity: 1 }], shippingMethodCode: 'std', email: ' Guest@Example.com'.trim(), shippingAddress: US, shipping: 9999 };
      await POST(body, { 'idempotency-key': 'k1' }); await POST({ ...body, items: [body.items[2], body.items[0], body.items[1]], shippingAddress: { ...US, extra: 1, streetLine1: '1 Main St' } }, { 'idempotency-key': 'k1' });
      await POST({ ...body, email: 'x@example.com' }, { 'idempotency-key': 'k1' }); await POST({ ...body, shipping: 1, attribution: { utm_source: 'z' }, backorderSkus: [] }, { 'idempotency-key': 'k1' });
      await again(s); await r.send('GET', '/v1/shop/orders/{code:0}'); return s; }],
    ['cart', async () => {
      const s = cart(cart(cart(ship(item(item(shop('cart'), 0, 'A'), 1, 'B')), 0, [['B', 1], ['A', 2]], { coupon_codes: ['save'], email: 'guest@example.com' }), 1, []), 2, [['A', 1]], { status: 'merged' }); promo(s, 1, 'SAVE', 'percentage', 10);
      cart(cart(s, 3, [['A', 1]], { status: 'converted' }), 4, [['A', 1]], { status: 'abandoned', customer_id: s.id('1') }); await r.open(s);
      const tok = (i: number) => `tok-${s.hex}-${i}`, body = { items: [{ sku: 'nope', quantity: 9 }], cartToken: tok(0), shippingMethodCode: 'std', email: 'guest@example.com', shippingAddress: US };
      await POST(body); await POST({ ...body, expectedRevision: 2, couponCodes: [], redeemPoints: 60 }); await POST({ ...body, expectedRevision: 2, couponCode: '' });
      await r.send('GET', `/v1/shop/cart/${tok(0)}/checkout`); await POST({ ...body, expectedRevision: 3 }, { 'idempotency-key': 'c' }); await POST({ ...body, expectedRevision: 3 }); await POST({ ...body, expectedRevision: 9 }, { 'idempotency-key': 'c' });
      return s; }],
    ['cart2', async () => {
      const s = cart(cart(cart(cart(cart(ship(item(shop('cart2'), 0, 'A')), 0, []), 1, [['A', 1]], { status: 'merged' }), 2, [['A', 1]], { status: 'converted' }), 3, [['A', 1]], { status: 'abandoned', customer_id: s0() }), 4, Array.from({ length: 201 }, (_, i) => ['s' + i, 1] as [string, number]));
      function s0() { return null; } await r.open(s);
      for (const i of [0, 1, 2, 3, 4]) { const b = { items: [{ sku: 'A', quantity: 1 }], cartToken: `tok-${s.hex}-${i}`, expectedRevision: 3, shippingMethodCode: 'std', shippingAddress: US }; await POST(b); if (i === 4) await POST({ ...b, expectedRevision: 1 }); await r.send('GET', `/v1/shop/cart/${b.cartToken}/checkout`); }
      await POST({ items: [{ sku: 'A', quantity: 1 }], cartToken: 'none', expectedRevision: 3 }); return s; }],
    ['coupons', async () => {
      const s = ship(item(item(shop('coupons'), 0, 'A'), 1, 'B', { price: 333 })); promo(promo(promo(promo(s, 0, null, 'percentage', 5), 1, 'Fix', 'fixed', 700, { discount_scope: 'line' }), 2, 'SHIP', 'free_shipping', 0), 3, 'ONCE', 'percentage', 20, { per_customer_usage_limit: 1, usage_limit: 5 });
      promo(s, 4, 'VET', 'percentage', 30, { conditions: [{ code: 'verified_customer', args: [{ name: 'categories', value: '["military"]' }] }] }); await r.open(s, {}, { tax_rate: 1900, tax_inclusive: true });
      const b = { items: [{ sku: 'A', quantity: 2 }, { sku: 'B', quantity: 3 }], shippingMethodCode: 'std', email: 'guest@example.com', shippingAddress: DE };
      await POST({ ...b, couponCodes: ['fix', 'ship', 'ONCE', 'nope'] }); await POST({ ...b, couponCode: 'once' }); await POST({ ...b, couponCode: 'once', email: 'other@example.com' }); await POST({ ...b, couponCode: 'VET' }, me(s)); await POST({ ...b, couponCode: 'VET', email: 'ann@example.com' });
      await POST({ ...b, couponCode: '' }); await r.sql(`UPDATE "order" SET created_at = created_at WHERE store_id = '${s.store}'`); await again(s); return s; }],
    ['credit', async () => {
      const s = card(credit(credit(ship(item(shop('credit'), 0, 'A')), 0, 'CRED', 4000), 1, 'CRED2', 900), 0, 'GC', 100000); promo(s, 3, 'TEN', 'percentage', 10); await r.open(s, {}, { tax_rate: 1000 });
      const b = { items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', email: 'ann@example.com', shippingAddress: US, couponCodes: ['ten', 'cred', 'CRED2'] };
      const first = await POST(b, me(s)); await POST({ ...b, acceptedQuoteHash: '0'.repeat(64) }, me(s)); await POST({ ...b, acceptedQuoteHash: first.body.quoteHash }, { ...me(s), 'idempotency-key': 'cr' });
      const next = await POST({ ...b, giftCardCode: 'GC' }, me(s)); if (next.body.quoteHash) await POST({ ...b, giftCardCode: 'GC', acceptedQuoteHash: next.body.quoteHash }, me(s)); await POST({ ...b, acceptedQuoteHash: first.body.quoteHash }, { ...me(s), 'idempotency-key': 'cr' }); await again(s); return s; }],
    ['credit-free', async () => { // nothing is left to pay, so the credit cannot be held
      const s = cart(credit(item(shop('credit-free'), 1, 'D', { fulfillment_type: 'digital_download' }, null), 0, 'CRED', 9000), 0, [['D', 1]], { coupon_codes: ['CRED'] }); await r.open(s);
      await POST({ items: [{ sku: 'D', quantity: 1 }], couponCodes: ['CRED'] }); await POST({ items: [{ sku: 'D', quantity: 1 }], cartToken: `tok-${s.hex}-0`, expectedRevision: 3 }); return s; }],
    ['quote', async () => {
      const s = ship(item(shop('quote'), 0, 'A')); await r.open(s); const b = { items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', acceptedQuoteHash: 'f'.repeat(64) }; const x = await POST(b); await POST({ ...b, acceptedQuoteHash: x.body.quoteHash }); return s; }],
    ['gift card', async () => {
      const s = card(card(card(card(ship(item(shop('gift card'), 0, 'A')), 0, 'FULL', 100000), 1, 'LOW', 100), 2, 'OFF', 100000, { enabled: false }), 3, 'PAST', 100000, { expires_at: OLD }); await r.open(s, { loyalty: LOYAL });
      const b = { items: [{ sku: 'A', quantity: 2 }], shippingMethodCode: 'std', email: 'guest@example.com', shippingAddress: US };
      await POST({ ...b, giftCardCode: 'FULL' }, { 'idempotency-key': 'g' }); await POST({ ...b, giftCardCode: 'FULL' }, { 'idempotency-key': 'g' }); for (const c of ['LOW', 'OFF', 'PAST', 'none', '']) await POST({ ...b, giftCardCode: c }); await POST({ ...b, giftCardCode: 'FULL', email: 'ann@example.com' }, me(s)); await again(s); return s; }],
    ['points', async () => {
      const s = points(points(ship(item(shop('points'), 0, 'A'), 'free', { flat: 0 }), 0, 400), 1, 700, { expires_at: '2026-02-01' }); await r.open(s, { loyalty: { ...LOYAL, expiryDays: 30, productMultipliers: [{ productId: s.id('6'), multiplier: 2.5 }] } }, { tax_rate: 1000 });
      const b = { items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'free', email: 'ann@example.com', shippingAddress: US, redeemPoints: 120 };
      await POST(b, me(s)); await POST(b); await POST({ ...b, redeemPoints: 20 }, me(s)); await POST({ ...b, redeemPoints: 5000 }, me(s)); await POST(b, me(s, 1)); await POST({ ...b, redeemPoints: 280 }, me(s)); await r.sql(`UPDATE customer SET email_verified = false WHERE id = '${s.id('1')}'`); await POST(b, me(s)); await again(s); return s; }],
    ['points off', async () => { const s = points(ship(item(shop('points off'), 0, 'A')), 0, 400); await r.open(s); await POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', redeemPoints: 60 }, me(s)); return s; }],
    ['free', async () => {
      const s = card(promo(item(item(shop('free'), 0, 'A', { price: 0 }), 1, 'L', { fulfillment_type: 'license', app_key: 'myapp', price: 1000 }, null), 0, 'ALL', 'percentage', 100), 0, 'GC', 5000); ship(s, 'zero', { flat: 0 }); await r.open(s, { loyalty: LOYAL });
      await POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'zero', email: 'free@example.com', giftCardCode: 'GC' }); await POST({ items: [{ sku: 'L', quantity: 2 }], couponCode: 'ALL', email: 'bob@example.com' }); await POST({ items: [{ sku: 'L', quantity: 1 }], couponCode: 'ALL' }, me(s)); await POST({ items: [{ sku: 'L', quantity: 1 }], giftCardCode: 'GC', email: 'new@example.com' }); await again(s); return s; }],
    ['tax', async () => {
      const s = ship(ship(item(shop('tax'), 0, 'A', { price: 1999 })), 'own', { flat: 700, taxRate: 500, taxInclusive: false }); s.add('tax_zone', { name: 'a', countries: ['DE', 'fr'], rate: 1900, priority: 1, enabled: true }).add('tax_zone', { name: 'b', countries: ['de '], rate: 700, priority: 2, enabled: true }).add('tax_zone', { name: 'c', countries: ['US'], rate: 1, priority: 9, enabled: false });
      await r.open(s, {}, { tax_rate: 875, tax_inclusive: true, shipping_taxable: true }); for (const a of [US, DE, { ...DE, country: 'FR', postalCode: '75001' }]) for (const m of ['std', 'own']) await POST({ items: [{ sku: 'A', quantity: 3 }], shippingMethodCode: m, shippingAddress: a }, {}); return s; }],
    ['shipping', async () => {
      const s = item(item(shop('shipping'), 0, 'A', { price: 6000 }), 1, 'D', { fulfillment_type: 'digital_download' }, null); promo(s, 1, 'TEN', 'percentage', 10); ship(ship(ship(ship(s, 'free', { flat: 0, min: 6000 }), 'disc', { flat: 0, min: 6000, subtotalBasis: 'discounted_with_tax' }), 'us', { flat: 5, countries: ['US'], requireCountry: true }), 'off', { flat: 1 }, { enabled: false });
      await r.open(s); const b = { items: [{ sku: 'A', quantity: 1 }], shippingAddress: DE, couponCode: 'TEN' }; for (const m of [undefined, '', 'free', 'disc', 'us', 'off', 'zz']) await POST({ ...b, shippingMethodCode: m });
      await POST({ ...b, couponCode: undefined, shippingMethodCode: 'disc' }, me(s)); await POST({ items: [{ sku: 'D', quantity: 1 }], shippingMethodCode: 'zz' }, me(s)); return s; }],
    ['no shipping', async () => { const s = item(shop('no shipping'), 0, 'A'); await r.open(s); await POST({ items: [{ sku: 'A', quantity: 1 }] }); await POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std' }); return s; }],
    ['stock', async () => {
      const s = ship(shop('stock')); item(s, 0, 'BACK', { backorder_label: ' Ships in 3 weeks ' }, { on_hand: 1, incoming: 10, allocated: 0 }); item(s, 1, 'PRE', { is_pre_order: true, pre_order_price: 1500, ship_date: '2027-03-04T00:00:00Z' }, null); item(s, 2, 'ONE', {}, { on_hand: 1, incoming: 0, allocated: 0 }); item(s, 3, 'NONE', {}, null); item(s, 4, 'OFF', { enabled: false }); item(s, 5, 'PLAIN', { backorder_label: '  ' }, { on_hand: 0, incoming: 5, allocated: 0 });
      await r.open(s); const go = (items: Array<[string, number]>, o = {}, h = {}) => POST({ items: items.map(([sku, quantity]) => ({ sku, quantity })), shippingMethodCode: 'std', ...o }, h);
      await go([['BACK', 3], ['PRE', 1], ['PLAIN', 1]], { backorderSkus: ['PLAIN'] }); await go([['BACK', 3], ['PRE', 1], ['PLAIN', 1]], { backorderSkus: ['PLAIN', 'BACK', 'x'] }); await go([['ONE', 1], ['NONE', 1], ['BACK', 90]]); await go([['OFF', 1], ['gone', 1]]); await go([['ONE', 1]]); await go([['ONE', 1]]); await go([['ONE', 1], ['ONE', 1]], {}, me(s)); await go([['BACK', 1]], {}, me(s)); await again(s); return s; }],
    ['legal', async () => {
      const m = manifest('testapp'), s = shop('legal'); item(s, 1, 'L', { fulfillment_type: 'license', app_key: 'testapp' }, null); item(s, 3, 'P', { fulfillment_type: 'update_pass', app_key: 'other' }, null); item(s, 5, 'U', { fulfillment_type: 'license', app_key: 'unconfigured' }, null); item(s, 7, 'X', { fulfillment_type: 'license', app_key: 'broken' }, null);
      await r.open(s, { legalManifests: { testapp: m, other: manifest('other'), broken: { ...m, documents: [] } } }); const go = (sku: string[], legalAcceptance?: unknown, h = {}) => POST({ items: sku.map((x) => ({ sku: x, quantity: 1 })), email: 'l@example.com', legalAcceptance }, h);
      await go(['L']); await go(['L'], accept(m), { 'idempotency-key': 'l' }); await go(['L'], Object.fromEntries(Object.entries(accept(m)).reverse()), { 'idempotency-key': 'l' }); await go(['L'], accept(m, { note: 1 }), { 'idempotency-key': 'l' }); await go(['L', 'P'], accept(m)); await go(['L'], accept(m, { acceptanceVersion: 'old' }), me(s)); await go(['U'], undefined, me(s)); await go(['X'], accept(m), me(s)); await go(['L'], accept(m, { documents: [] }), me(s)); return s; }],
    ['address', async () => {
      const s = ship(item(shop('address'), 0, 'A')); await r.open(s, { checkout: { phoneRequiredOutside: ['US'] } }); const b = (o: object) => POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', ...o }, pick([{}, me(s), me(s, 1)]));
      await b({ shippingAddress: { ...DE, phoneNumber: '' } }); await b({ shippingAddress: { ...DE, phoneNumber: '12', postalCode: 'x' }, billingAddress: { line1: 'x' } }); await b({ shippingAddress: { country: 'DE', zip: 'abc' } }); await b({ shippingAddress: { country: 'DE' } }); await b({ billingAddress: { ...US, zip: 5, city: '\u0007' } }); await b({ shippingAddress: { ...US, zip: 89501, city: ['Reno'], fullName: true, line2: 1e21, phone: 7755551234 } }); await b({ shippingAddress: {}, billingAddress: { ...US, country: 'USA' } }); await b({ shippingAddress: US, billingAddress: DE }); return s; }],
    ['unpublished', async () => {
      const s = card(ship(item(shop('unpublished'), 0, 'A')), 0, 'GC', 99999); await r.open(s, { published: false, previewTokenHash: sha('peek') }); await POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', email: 'g@example.com', giftCardCode: 'GC' }, { 'x-preview-token': 'peek' }); await POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std' }, { 'x-preview-token': 'peek' }); return s; }],
    ['limits', async () => {
      const s = ship(item(shop('limits'), 0, 'A')); await r.open(s); const b = { items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'zz' };
      for (let i = 0; i < 9; i++) await POST(b); await POST(b, me(s)); await POST(b, { 'x-real-ip': '203.0.113.9' }); await POST(b, { 'x-real-ip': '203.0.113.10' }, '198.51.100.7'); for (let i = 0; i < 45; i++) await POST(b, i % 2 ? me(s) : { authorization: 'Bearer nope' }); return s; }],
    ['csrf', async () => { const s = ship(item(shop('csrf'), 0, 'A')); await r.open(s); const b = { items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std' }; await POST(b, { cookie: `sr_cust=sess-${s.hex}-0` }); await POST(b, { cookie: `sr_cust=sess-${s.hex}-0; sr_cust_csrf=t`, 'x-csrf-token': 't' }); return s; }],
    ['marketing', async () => {
      const s = ship(item(shop('marketing'), 0, 'A')); await r.open(s); const go = (o: object, h = {}) => POST({ items: [{ sku: 'A', quantity: 1 }], shippingMethodCode: 'std', ...o }, { 'user-agent': ' Agent/1 é ', 'x-real-ip': '2001:db8::1', ...h });
      const cut = 'a'.repeat(255) + '😀'; await go({ attribution: { utm_source: ' ' + cut.slice(1), utm_term: '😀'.repeat(128), oppref: '  ' }, tracking: { obref: ' x😀 ', visitorId: 'abcdef-12' } }); await go({ attribution: { utm_source: cut } }); await go({ attribution: { utm_source: '😀'.repeat(200) } }); await go({ attribution: {}, tracking: {} }); await go({ attribution: { x: '1' } }); await go({ tracking: { visitorId: 'short' } }); await go({ attribution: { utm_medium: 'a\u0000b' } }); await go({ tracking: { obref: 'q' } }, { 'user-agent': 'z'.repeat(511) + 'é', 'x-real-ip': 'garbage!' }); return s; }],
    ['bodies', async () => {
      const s = ship(item(shop('bodies'), 0, 'A')); await r.open(s); const ok = { items: [{ sku: 'A', quantity: 1 }] }; const i = 'items';
      const bad: any[] = [null, [], 5, '{', '', '[1', {}, { items: [] }, { items: 'a' }, { items: Array(201).fill(ok.items[0]) }, { items: [{ sku: 'A' }] }, { items: [{ sku: 'A', quantity: 0 }] }, { items: [{ sku: 'A', quantity: 1.5 }] }, { items: [{ sku: 'A', quantity: 2 ** 53 }] }, { items: [{ sku: 'A', quantity: 10000 }] }, { items: Array(100).fill({ sku: 'A', quantity: 9999 }) }, { items: [{ sku: 1, quantity: 1 }] }, { items: [null] }, '{"items":[{"sku":"A","quantity":1e400}]}',
        ...Object.entries({ couponCode: 5, couponCodes: 'x', giftCardCode: null, redeemPoints: 0, cartToken: 1, expectedRevision: 1.5, email: 'nope', shippingAddress: [], billingAddress: null, legalAcceptance: [], extensions: 5, attribution: null, tracking: 'x', backorderSkus: [1], acceptedQuoteHash: 'F'.repeat(64), shipping: -1, shippingMethodCode: null }).map(([k, v]) => ({ ...ok, [k]: v })),
        { ...ok, couponCodes: [''] }, { ...ok, couponCodes: Array(21).fill('a') }, { ...ok, couponCodes: ['x'.repeat(256)] }, { ...ok, couponCode: 'x'.repeat(256) }, { ...ok, couponCode: '😀'.repeat(128) }, { ...ok, couponCodes: ['😀'.repeat(127) + 'é'] }, { ...ok, redeemPoints: 1e9 + 1 }, { ...ok, backorderSkus: Array(201).fill('a') }, { ...ok, extensions: { nope: {} } }]; void i;
      for (const b of bad) await POST(b, {}, pick(['127.0.0.1'])); for (const h of [{ 'content-type': 'text/plain' }, { 'content-type': '' }, { 'content-type': 'application/json; charset=utf-8' }, { 'content-type': 'application/vnd.x+json' }, { 'idempotency-key': '' }, { 'idempotency-key': 'k'.repeat(201) }, { 'x-store-slug': 'nowhere' }] as any[]) await POST(ok, h);
      await POST(undefined); await POST(undefined, { 'idempotency-key': '' }); await POST('{', { 'idempotency-key': 'k'.repeat(201) }); return s; }],
    ['odd values', async () => {
      const s = ship(item(item(shop('odd values'), 0, 'é-"1'), 1, '😀 B')); item(s, 2, 'BIG', { price: 2000000000, is_pre_order: true }); cart(s, 0, [['😀 B', 1]]); await r.open(s); const b = { items: [{ sku: '😀 B', quantity: 1 }, { sku: 'é-"1', quantity: 1 }, { sku: 'é-"1', quantity: 2 }], shippingMethodCode: 'std' };
      await POST({ ...b, legalAcceptance: { b: -0, a: [1e21, 0.1, 1e-7, { z: null, 10: 1, 9: 2, É: 1, e: 2, E: 3, _: 4, '-': 5 }], __proto: 1 }, shippingAddress: { ...US, fullName: ' A  "B" <c>&  ' } }, { 'idempotency-key': 'odd "é' }); await POST(`{"items":[{"sku":"é-\\"1","quantity":1}],"shippingMethodCode":"std","legalAcceptance":{"a":1,"a":2,"__proto__":{"x":1}},"cartToken":""}`, { 'idempotency-key': 'odd2' });
      await POST({ ...b, shippingAddress: { ...US, line2: 'a\u0000b' } }); await POST({ items: [{ sku: 'é-"1', quantity: 3000000000 }], shippingMethodCode: 'std' }); await POST({ items: [{ sku: 'é-"1', quantity: 40 }, { sku: 'BIG', quantity: 2 }], shippingMethodCode: 'std' }); await POST({ ...b, email: 'a..b@example.com' }); await POST({ ...b, giftCardCode: 'x\u0000' }); await POST({ ...b, cartToken: `tok-${s.hex}-0`, expectedRevision: -1 }, me(s)); await r.send('GET', '/v1/shop/cart/%00/checkout'); await r.send('GET', '/v1/shop/cart/a%2Fb/checkout'); return s; }],
    ...policyCases(),
  ];
  function policyCases(): Array<[string, () => Promise<Shop>]> {
    const world = (name: string, config: object = {}) => { const s = points(promo(card(ship(ship(item(item(shop(name), 0, 'A', { price: 5000 }), 1, 'B', { price: 1200 })), 'disc', { flat: 0, min: 4000, subtotalBasis: 'discounted_with_tax' }), 0, 'GC', 100000), 1, 'TEN', 'percentage', 10), 0, 900); cart(s, 0, [['A', 1]], { coupon_codes: ['TEN'] }); return r.open(s, { loyalty: LOYAL, ...config }, { tax_rate: 1000 }).then(() => s); };
    const b = { items: [{ sku: 'A', quantity: 1 }, { sku: 'B', quantity: 2 }], shippingMethodCode: 'std', email: 'guest@example.com', shippingAddress: US };
    const each = (name: string, scripts: Script[][], body: object = {}, head = false): [string, () => Promise<Shop>] => ['policy ' + name, async () => { const s = await world('policy ' + name); for (const p of scripts) { r.policies(p); await POST({ ...b, ...body }, head ? me(s) : {}); } return s; }];
    const no = (o = {}) => ({ status: 422, code: 'NO', message: 'not for you', ...o });
    return [
      each('eligibility', [[{ id: 'alpha', eligibility: {} }], [{ id: 'alpha', eligibility: { refusal: no() } }], [{ id: 'alpha', eligibility: { refusal: no({ status: 409, extra: { state: 'odd', b: { z: 1 }, a: [2] } }) } }], [{ id: 'alpha', eligibility: 'throw' }], [{ id: 'alpha', eligibility: 'sql' }], [{ id: 'alpha', eligibility: { refusal: no({ status: 400 }) } }], [{ id: 'alpha', eligibility: { refusal: no({ code: ' ' }) } }]], { couponCode: 'TEN', giftCardCode: 'zz', redeemPoints: 60 }, true),
      each('order', [[{ id: 'alpha', order: {} }], [{ id: 'alpha', order: { veto: { code: 'HELD', message: 'held' } } }], [{ id: 'alpha', order: { veto: { code: 'HELD', message: 'held', extra: { state: 'busy' } } } }], [{ id: 'alpha', order: { refusal: no() } }], [{ id: 'alpha', order: 'throw' }], [{ id: 'alpha', order: { metadata: { loyalty: 1 } } }], [{ id: 'alpha', order: { metadata: { tag: { a: [1] } } } }, { id: 'beta', order: { metadata: { other: null } } }], [{ id: 'alpha', order: { metadata: { tag: 1 } } }, { id: 'beta', order: { metadata: { tag: 2 } } }]]),
      each('reserve', [[{ id: 'alpha', order: { reserve: [{ kind: 'k', ownerKey: 'o', holder: { by: 'a' }, releaseOnFullRefund: true }] } }], [{ id: 'alpha', order: { reserve: [{ kind: 'k', ownerKey: 'o' }] } }], [{ id: 'alpha', order: { reserve: [{ kind: 'k', ownerKey: 'p' }] } }, { id: 'beta', order: { reserve: [{ kind: 'k', ownerKey: 'p' }] } }], [{ id: 'alpha', order: { reserve: [{ kind: 'k', ownerKey: 'q' }] }, attempt: {} }]], { giftCardCode: 'GC' }),
      each('replace', [[{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 1500 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 0 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 7400 }, metadata: { tag: 1 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 99999 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 1 } } }, { id: 'beta', order: { replacePromotion: { fixedDiscount: 2 } } }]], { couponCode: 'TEN' }),
      each('replace points', [[{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 1500 }, priceAdjustment: { code: 'fee', label: 'Fee', amount: 250 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 7400 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 7395 } } }], [{ id: 'alpha', order: {} }]], { couponCode: 'TEN', redeemPoints: 200 }, true),
      each('replace shipping', [[{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 0 } } }], [{ id: 'alpha', order: { replacePromotion: { fixedDiscount: 4000 } } }], [{ id: 'alpha', order: {} }], [{ id: 'alpha' }]], { items: [{ sku: 'A', quantity: 1 }], couponCode: 'ALL', shippingMethodCode: 'disc' }),
      each('adjust', [[{ id: 'alpha', order: { priceAdjustment: { code: 'fee', label: 'Fee', amount: 250 } } }, { id: 'beta', order: { priceAdjustment: { code: 'off', label: 'Off', amount: -100 }, metadata: { b: 1 } } }], [{ id: 'alpha', order: { priceAdjustment: { code: 'fee', label: ' ', amount: 250 } } }], [{ id: 'alpha', order: { priceAdjustment: { code: 'fee', label: 'x', amount: 0 } } }], [{ id: 'alpha', order: { priceAdjustment: { code: 'fee', label: 'x', amount: -8640 } } }], [{ id: 'alpha', order: { priceAdjustment: { code: 'fee', label: 'x', amount: -99999 } } }]], { giftCardCode: 'GC' }),
      each('placement', [[{ id: 'alpha', attempt: {} }], [{ id: 'alpha', attempt: { veto: { code: 'NOPE', message: 'no', extra: { state: 'x' } } } }], [{ id: 'alpha', attempt: 'throw' }], [{ id: 'alpha', attempt: { reserve: [{ kind: 'k', ownerKey: 'o' }] } }]], { giftCardCode: 'GC' }),
      ['policy extension', async () => { const s = await world('policy extension'); r.policies([{ id: 'alpha', ext: true, eligibility: {}, order: {} }, { id: 'beta', order: {} }]); const h = { 'idempotency-key': 'x' };
        for (const extensions of [undefined, { alpha: { source: 'a', junk: 1 } }, { alpha: { source: 'a' } }, { alpha: { source: 'b' } }, { alpha: {} }, { beta: {} }, {}]) await POST({ ...b, extensions }, extensions === undefined ? {} : h); return s; }],
      ...[true, false, { message: 'stop' }, { message: 'stop', code: 'STOP', status: 409, extra: { why: 'z', because: null } }, 'throw', { message: ' ' }].map((replay, i): [string, () => Promise<Shop>] => ['policy replay ' + i, async () => { const s = await world('policy replay ' + i), h = { 'idempotency-key': 'r' }, c = { ...b, cartToken: `tok-${s.hex}-0`, expectedRevision: 3 };
        await POST(b, h); await POST(c); r.policies([{ id: 'alpha', replay }]); await POST(b, h); await POST({ ...b, email: 'z@example.com' }, h); await POST(c, me(s)); return s; }]),
      ['policy legacy', async () => { const s = await world('policy legacy'), h = { 'idempotency-key': 'r' }; await POST({ ...b, couponCodes: ['TEN'], acceptedQuoteHash: undefined }, h); for (const legacy of ['match', 'other', 'throw', '']) { r.policies([{ id: 'alpha', legacy }]); await POST({ ...b, email: 'z@example.com', couponCodes: [], redeemPoints: 5, legalAcceptance: { b: 1, a: 2 } }, h); } await POST({ ...b, couponCodes: ['TEN'] }, h); await r.sql(`UPDATE "order" SET metadata = metadata - 'checkoutFingerprint' WHERE store_id = '${s.store}'`); await POST(b, h); return s; }],
    ];
  }
  if (process.env.FUZZ_NAMED !== '0') for (const [, f] of named) { await f(); await r.close(); }

  for (let k = 0; k < N; k++) {
    const s = shop('random ' + k), skus: string[] = [], inclusive = chance(0.4), loyal = chance(0.6);
    for (let i = 0; i < 6; i++) { const sku = pick(['SKU-', 'sku_', 'é ', 'Z']) + i; skus.push(sku); const type = pick(['physical', 'physical', 'physical', 'digital_download', 'license']);
      item(s, i, sku, { price: price(), sale_price: pick([null, null, 0, int(1, 900)]), is_pre_order: chance(0.15), pre_order_price: pick([null, 0, int(1, 900)]), enabled: chance(0.96), fulfillment_type: type, app_key: type === 'license' ? 'myapp' : null, backorder_label: pick([null, 'Soon']) }, chance(0.95) ? { on_hand: pick([0, 2, 50, 50, 50]), incoming: pick([0, 0, 20]), allocated: pick([0, 0, 1]) } : null); }
    for (const i of [0, 1, 2]) if (chance(0.5)) s.add('tax_zone', { name: 'z' + i, countries: pick([['DE'], ['US'], ['de', 'US']]), rate: pick(RATES), priority: pick([i, 1]), enabled: chance(0.85) });
    ['std', 'free', 'disc'].forEach((code) => { if (code === 'std' || chance(0.6)) ship(s, code, { flat: code === 'std' ? pick([500, 0, 999]) : 0, ...(code === 'std' ? {} : { min: pick([2000, 9000]) }), ...(code === 'disc' ? { subtotalBasis: 'discounted_with_tax' } : {}), ...(chance(0.2) ? { taxRate: 1900 } : {}), ...(chance(0.2) ? { taxInclusive: chance(0.5) } : {}) }); });
    const codes: string[] = [];
    for (let i = 0, m = int(0, 4); i < m; i++) { const code = i ? pick(['SAVE', 'Ship', 'été']) + i : null, type = pick(['percentage', 'fixed', 'free_shipping', 'percentage']); if (code) codes.push(code); promo(s, i, code, type, type === 'percentage' ? pick([int(1, 60), 100]) : int(1, 3000), { free_shipping: chance(0.1), discount_scope: pick(['line', 'order']), usage_limit: pick([null, null, 2]), used_count: pick([0, 1]), per_customer_usage_limit: pick([null, null, 1]), enabled: chance(0.95),
      conditions: pick([null, null, [{ code: 'minimum_order_amount', args: [{ name: 'amount', value: '1500' }, { name: 'taxInclusive', value: 'false' }] }], [{ code: 'at_least_n_with_tags', args: [{ name: 'tags', value: '["blue"]' }] }]]) }); }
    if (chance(0.5)) { credit(s, 5, 'CREDIT', pick([700, 5000, 100000])); codes.push('CREDIT', 'CREDIT'); }
    card(card(s, 0, 'GC', pick([100, 5000, 9000000])), 1, 'GC1', 9000000);
    points(points(s, 0, int(20, 5000), { expires_at: pick([null, '2090-01-01', '2026-02-01']) }), 1, 300);
    for (let i = 0; i < 3; i++) cart(s, i, Array.from(new Set(Array.from({ length: int(1, 4) }, () => pick(skus)))).map((x) => [x, pick([1, 1, 2, 3])]), { customer_id: pick([null, s.id('1')]), email: pick([null, 'guest@example.com']), status: pick(['active', 'active', 'abandoned']), coupon_codes: codes.length && chance(0.5) ? [pick(codes)] : ['none'] });
    await r.open(s, { ...(loyal ? { loyalty: { ...LOYAL, minRedeemPoints: pick([0, 50]), pointsPerDollarOff: pick([10, 100]), expiryDays: pick([undefined, 90]), ...(chance(0.3) ? { maxRedeemPercentOfSubtotal: 50 } : {}), productMultipliers: chance(0.4) ? [{ productId: s.id('6'), multiplier: 2.5 }] : [] } } : {}), ...(chance(0.3) ? { pricing: { variantRule: 'sale' } } : {}) }, { tax_rate: pick(RATES), tax_inclusive: inclusive, shipping_taxable: chance(0.5) });
    const scripts = (): Script[] => [{ id: 'alpha', ...(chance(0.6) ? { order: pick([{}, {}, { replacePromotion: { fixedDiscount: pick([0, 100, 5000]) } }, { priceAdjustment: { code: 'c', label: 'Fee', amount: pick([-50, 300]) } }, { metadata: { tag: 1 } }]) } : {}), ...(chance(0.3) ? { replay: pick([true, true, false]) } : {}) }];
    for (let j = 0, m = int(5, 9); j < m; j++) {
      if (chance(0.15)) r.policies(chance(0.5) ? scripts() : []);
      const useCart = chance(0.45), c = int(0, 2), country = pick([US, US, DE, undefined]), rev = useCart ? await r.value(`SELECT revision FROM cart WHERE id = '${s.id('b', c)}'`) : 0;
      const body: any = { items: Array.from({ length: int(1, 4) }, () => ({ sku: chance(0.03) ? 'nope' : pick(skus), quantity: pick([1, 1, 1, 2, 3, 40]) })), ...(chance(0.93) ? { shippingMethodCode: pick(['std', 'std', 'free', 'disc']) } : {}), ...(country ? { shippingAddress: country } : {}), ...(chance(0.7) ? { email: pick(['Guest@Example.com', 'ann@example.com', 'bob@example.com']) } : {}), ...(chance(0.2) ? { billingAddress: DE } : {}),
        ...(chance(0.3) ? { couponCodes: Array.from({ length: int(0, 3) }, () => codes.length ? pick([(x: string) => x, (x: string) => x.toLowerCase(), (x: string) => ` ${x} `])(pick(codes)) : 'none') } : chance(0.3) ? { couponCode: codes.length ? pick(codes) : 'none' } : {}), ...(chance(0.3) ? { giftCardCode: pick(['GC', 'GC1', 'GC1']) } : {}), ...(chance(0.25) ? { redeemPoints: pick([10, 60, 150, 4000]) } : {}), ...(useCart ? { cartToken: `tok-${s.hex}-${c}`, expectedRevision: chance(0.05) ? 99 : rev } : {}), ...(chance(0.2) ? { backorderSkus: skus.slice(0, 3) } : {}) };
      const h = { ...pick([{}, me(s), me(s), me(s, 1), { authorization: 'Bearer nope' }]), ...(chance(0.4) ? { 'idempotency-key': 'k' + int(0, 2) } : {}) };
      const first = await POST(body, h); if (first.body?.error?.code === 'QUOTE_CHANGED') await POST({ ...body, acceptedQuoteHash: first.body.quoteHash }, h); else if (chance(0.2)) await POST(body, h);
      if (chance(0.15)) await r.send('GET', `/v1/shop/cart/tok-${s.hex}-${c}/checkout`);
    }
    for (let i = 0; i < Math.min(2, s.made.length); i++) await r.send('GET', `/v1/shop/orders/{code:${i}}?rt={rt:${i}}`);
    await r.close();
  }
  await r.end();
});
