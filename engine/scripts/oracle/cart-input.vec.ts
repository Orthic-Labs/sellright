/** Request validation of internal/cart: one field of a valid request is corrupted and the real app's answer recorded. The
 *  express quote of a shop with many equally priced methods also records how their codes sort. */
import { it } from 'vitest';
import { createApp } from '../src/app.js';
import { closePools } from '../src/db/client.js';
import { chance, generate, insert, int, pick } from './cart-lib.js';
import { corrupt, paths, replacements } from './fuzz-lib.js';

const ID = '5f0c6a53-2d0b-4d58-9a39-0d2c1f6f3b11';
const quote = { couponCode: 'a', couponCodes: ['a', 'b'], pricingIntent: 'checkout', shippingMethodCode: 'm', redeemPoints: 5, shipCountry: 'US' };
const BASES: Array<[string, string, any]> = [
  ['POST', '/v1/shop/cart/estimate', { items: [{ sku: 'A', quantity: 1 }, { sku: 'B', quantity: 2 }], shipping: 5, ...quote }], ['POST', '/v1/shop/cart', { items: [{ sku: 'A', quantity: 0 }], email: "o'neil+x@mail.example-shop.com", ...quote }],
  ['PATCH', '/v1/shop/cart/none/lines', { lines: [{ sku: 'A', quantity: 0 }], expectedRevision: 0, ...quote }], ['PATCH', '/v1/shop/cart/none', { email: 'a@b.co', expectedRevision: 0 }],
  ['POST', '/v1/shop/cart/none/express-quote', { country: 'us', shippingMethodCode: 'm', couponCodes: ['a'], redeemPoints: 5 }], ['POST', '/v1/shop/cart/legacy-migration', { claimId: ID, items: [{ variantId: '12', quantity: 3 }], couponCode: 'a', couponCodes: ['a'], countryCode: 'US' }]];
const EMAILS = ['a@b.co', 'a@b', '.a@b.co', 'a.@b.co', 'a..b@b.co', "a'@b.co", "'a@b.co", 'a@-b.co', 'a@b-.co', 'a@b.c1', 'a_b-c+d@x.y.museum', 'é@b.co', 'a@é.co', ' a@b.co', 'a@b.co\n', 'A@B.CO', '-@b.co', '+@b.co', 'a@b..co', ''];
const code = () => Array.from({ length: int(1, 5) }, () => pick([...'abzABZ0129-_ .éÉñß/+&'])).join('');
it('writes the scenarios', async () => {
  const app = createApp();
  await generate('cart-input', 60, (s) => `SELECT jsonb_build_object('carts', (SELECT jsonb_agg(jsonb_build_object('id', id, 'email', email, 'codes', coupon_codes) ORDER BY id) FROM cart WHERE store_id = '${s}'))::text AS dump`, async (sc, _call, start) => {
    const S = sc.store, codes = [...new Set(Array.from({ length: 12 }, code))];
    sc.seed.push(insert('product', { id: sc.id('6', 0), store_id: S, slug: 'p', name: 'P', status: 'active' }), insert('product_variant', { id: sc.id('7', 0), store_id: S, product_id: sc.id('6', 0), sku: 'A', name: 'V', price: 100 }), insert('stock', { variant_id: sc.id('7', 0), store_id: S, on_hand: 5 }),
      insert('cart', { id: sc.id('b', 0), store_id: S, token: `tok-${sc.hex}`, revision: 1 }), insert('cart_line', { store_id: S, cart_id: sc.id('b', 0), sku: 'A', quantity: 1 }), ...codes.map((c) => insert('shipping_method', { store_id: S, code: c, name: 'n', calculator: { flat: 5 } })));
    await start();
    const send = async (method: string, path: string, body: unknown, type = 'application/json') => {
      const raw = JSON.stringify(body), headers = { 'x-store-slug': `port-${sc.hex}`, 'x-request-id': 'r', 'content-type': type }, r = await app.request(path, { method, headers, body: raw }), text = await r.text();
      sc.ops.push({ op: method + ' ' + path.replace('/v1/shop/cart', '').replace(/tok-[^/]*/, ':token'), method, path, body: raw, headers, status: r.status, cache: r.headers.get('cache-control'), text: text.replace(/"token":"[0-9a-f]{8}-[0-9a-f-]{27}"/g, '"token":"*"'), published: [], ...(r.status >= 400 ? { error: String(r.status) } : {}) });
    };
    await send('POST', `/v1/shop/cart/tok-${sc.hex}/express-quote`, { country: 'US' });
    for (let k = 0; k < 50; k++) {
      const [method, path, base] = pick(BASES); let body = base;
      if (body.email && chance(0.3)) body = { ...body, email: pick(EMAILS) };
      for (let c = pick([1, 1, 1, 2, 3]); c > 0; c--) { const p = pick([[], ...paths(body)]); if (!p.length) { body = { ...body, [pick(['zz', '7', '10', 'a"b'])]: 1 }; continue; } let v: any = body; for (const x of p) v = v?.[x]; body = corrupt(body, p, typeof v === 'number' && chance(0.25) ? pick([9999, 10000]) : typeof v === 'string' && chance(0.1) ? pick(['x'.repeat(255), 'x'.repeat(256), '😀'.repeat(128)]) : pick(replacements(v))); }
      await send(method, path, body);
    }
  });
  await closePools();
});
