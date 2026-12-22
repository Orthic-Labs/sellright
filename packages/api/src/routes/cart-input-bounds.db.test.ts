/** #495: input the cart cannot use is a 400 and never a 500, an empty coupon code means none, and lines keep the order of
 *  the request. Synthetic disposable fixtures. */
import { beforeEach, describe, expect, it } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';
import { sql } from 'drizzle-orm';
import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import { requireDisposablePostgresUrl } from '../db/test-database-url.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../auth/rate-limit-backend.js';
import { invalidateStoreCache } from '../store-context.js';
import { seedImportedCartSeams } from '../import/cart-stack.testkit.js';
import { cart } from './cart.js';

requireDisposablePostgresUrl(process.env.DATABASE_URL ?? env.DATABASE_URL, 'cart-input-bounds.db.test.ts');
const STORE = 'cccccccc-0495-4000-8000-000000000001', PRODUCT = 'cccccccc-0495-4000-8000-000000000002', VARIANT = 'cccccccc-0495-4000-8000-000000000003', CUSTOMER = 'cccccccc-0495-4000-8000-000000000004';
const app = new OpenAPIHono(); app.route('/', cart);
let auth = '';
const DEAR = 'DEAR'; // 5,000,000 cents, digital: never limited by stock

beforeEach(async () => {
  _setRateLimitBackendForTest(createMemoryRateLimitBackend());
  await pool.query('TRUNCATE store CASCADE');
  auth = await seedImportedCartSeams(STORE, PRODUCT, VARIANT, CUSTOMER);
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO product_variant (store_id, product_id, sku, name, price, fulfillment_type) VALUES (${STORE}, ${PRODUCT}, ${DEAR}, 'Dear', 5000000, 'digital_download')`);
    await tx.execute(sql`INSERT INTO promotion (store_id, code, type, value, stack_order) VALUES (${STORE}, 'TEN', 'percentage', 10, 1)`);
  });
  invalidateStoreCache();
});
const send = (method: string, path: string, body?: unknown, headers: Record<string, string> = {}) => app.request('/v1/shop/cart' + path, {
  method, headers: { 'x-store-slug': 'synthetic-cart-seams', ...(body === undefined ? {} : { 'content-type': 'application/json' }), ...headers }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
const make = async (body: unknown) => { const r = await send('POST', '', body); expect(r.status).toBe(200); return await r.json() as any; };
const quantityOf = (token: string, sku: string) => withStore(STORE, async (tx) => Number((await tx.execute(sql`SELECT l.quantity FROM cart_line l JOIN cart c ON c.id = l.cart_id WHERE c.token = ${token} AND l.sku = ${sku}`)).rows[0]?.quantity));
const refused = async (r: Response, message: string) => { expect(r.status).toBe(400); expect((await r.json() as any).error).toMatchObject({ code: 'VALIDATION_ERROR', message }); };
const zod = async (r: Response, ...paths: string[]) => { expect(r.status).toBe(400); const b = await r.json() as any; expect(b.error.name).toBe('ZodError'); expect(JSON.parse(b.error.message).map((i: any) => i.path.join('.'))).toEqual(paths); };

describe('#495 cart input', () => {
  it('reads an empty couponCode as no code on every route', async () => {
    const made = await make({ items: [{ sku: DEAR, quantity: 1 }], couponCode: '' });
    expect(made).toMatchObject({ couponCodes: [], coupon: null, discountTotal: 0 });
    expect((await (await send('POST', '/estimate', { items: [{ sku: DEAR, quantity: 1 }], couponCode: '' })).json() as any).coupons).toEqual([]);
    const coded = await make({ items: [{ sku: DEAR, quantity: 1 }], couponCode: 'TEN' });
    expect(coded.discountTotal).toBe(500000);
    // It names no code, so it does not fall back to the stored one; without the parameter the stored one applies.
    expect(await (await send('GET', `/${coded.token}?couponCode=`)).json()).toMatchObject({ couponCodes: [], discountTotal: 0 });
    expect((await send('GET', `/${coded.token}?couponCode=&includeShippingMethods=1&shipCountry=US`)).status).toBe(200);
    expect(await (await send('GET', `/${coded.token}`)).json()).toMatchObject({ couponCodes: ['TEN'] });
    const cleared = await send('PATCH', `/${coded.token}/lines`, { lines: [], couponCode: '', expectedRevision: coded.revision });
    expect(await cleared.json()).toMatchObject({ couponCodes: [], discountTotal: 0 });
  });

  it('refuses a code over 255 UTF-16 units with the schema answer', async () => {
    const { token } = await make({}), long = '😀'.repeat(128), fits = 'x'.repeat(255), items = [{ sku: DEAR, quantity: 1 }];
    await zod(await send('POST', '', { couponCode: long }), 'couponCode');
    await zod(await send('POST', '', { couponCode: 'x'.repeat(256) }), 'couponCode');
    await zod(await send('POST', '', { couponCodes: ['ok', long] }), 'couponCodes.1');
    await zod(await send('POST', '/estimate', { items, couponCode: long }), 'couponCode');
    await zod(await send('PATCH', `/${token}/lines`, { lines: [], couponCode: long, expectedRevision: 0 }), 'couponCode');
    await zod(await send('GET', `/${token}?couponCode=${encodeURIComponent(long)}`), 'couponCode');
    await zod(await send('POST', `/${token}/express-quote`, { country: 'US', couponCodes: [long] }), 'couponCodes.0');
    expect((await send('POST', '/estimate', { items, couponCode: fits })).status).toBe(200);
  });

  it('validates a request that has neither a body nor a content type', async () => {
    const { token } = await make({});
    await zod(await send('POST', '/estimate'), 'items');
    await zod(await send('PATCH', `/${token}/lines`), 'lines');
    await zod(await send('PATCH', `/${token}`), 'email');
    await zod(await send('POST', `/${token}/express-quote`), 'country');
    await zod(await send('POST', '/legacy-migration'), 'claimId', 'items');
    expect((await send('POST', '')).status).toBe(200); // a cart may be created from nothing
  });

  it('bounds a line at 9999 units, by request and by adding up', async () => {
    const over = [{ sku: 'UNKNOWN', quantity: 10000 }], most = [{ sku: 'UNKNOWN', quantity: 9999 }];
    await zod(await send('POST', '', { items: over }), 'items.0.quantity');
    await zod(await send('POST', '/estimate', { items: over }), 'items.0.quantity');
    const { token } = await make({ items: most });
    await zod(await send('PATCH', `/${token}/lines`, { lines: over }), 'lines.0.quantity');
    await refused(await send('PATCH', `/${token}/lines`, { lines: [{ sku: 'UNKNOWN', quantity: 1 }] }), 'a cart line holds at most 9999 units');
    await refused(await send('PATCH', `/${token}/lines`, { lines: [{ sku: 'OTHER', quantity: 9000 }, { sku: 'OTHER', quantity: 1000 }] }), 'a cart line holds at most 9999 units');
    expect(await quantityOf(token, 'UNKNOWN')).toBe(9999);
    const kept = await (await send('GET', `/${token}`)).json() as any;
    expect(kept).toMatchObject({ revision: 1, lines: [{ sku: 'UNKNOWN', quantity: 9999 }] });
  });

  it('refuses line and cart totals beyond the integer columns, and changes nothing', async () => {
    await refused(await send('POST', '/estimate', { items: [{ sku: DEAR, quantity: 430 }] }), 'cart line total is too large');
    await refused(await send('POST', '/estimate', { items: [{ sku: DEAR, quantity: 300 }, { sku: DEAR, quantity: 300 }] }), 'cart total is too large');
    await refused(await send('POST', '/estimate', { items: [{ sku: DEAR, quantity: 1 }], shipping: 2147483647 }), 'cart total is too large');
    expect((await send('POST', '/estimate', { items: [{ sku: DEAR, quantity: 300 }] })).status).toBe(200);
    const { token } = await make({ items: [{ sku: DEAR, quantity: 300 }] });
    await refused(await send('PATCH', `/${token}/lines`, { lines: [{ sku: DEAR, quantity: 200 }] }), 'cart line total is too large');
    expect(await quantityOf(token, DEAR)).toBe(300);
  });

  it('#514 stops a merged line at 9999 units instead of refusing the merge', async () => {
    const signedIn = { authorization: 'Bearer ' + auth }, donor = await make({ items: [{ sku: 'UNKNOWN', quantity: 6000 }, { sku: 'OTHER', quantity: 1 }] }), target = await make({ items: [{ sku: 'UNKNOWN', quantity: 6000 }, { sku: 'OLD', quantity: 1 }] });
    await withStore(STORE, async (tx) => { await tx.execute(sql`UPDATE cart SET customer_id = ${CUSTOMER} WHERE token = ${donor.token}`);
      for (const [sku, cart] of [['OTHER', donor], ['OLD', target]] as const) await tx.execute(sql`UPDATE cart_line SET quantity = 2147483647 WHERE sku = ${sku} AND cart_id = (SELECT id FROM cart WHERE token = ${cart.token})`); });
    expect((await send('POST', `/${target.token}/merge?expectedRevision=${target.revision}`, undefined, signedIn)).status).toBe(200);
    for (const sku of ['UNKNOWN', 'OTHER', 'OLD']) expect(await quantityOf(target.token, sku)).toBe(9999);
  });

  it('#514 refuses to price a stored line above the bound, also when it costs nothing', async () => {
    await withStore(STORE, async (tx) => { await tx.execute(sql`UPDATE product_variant SET price = 0 WHERE sku = ${DEAR}`); });
    const { token, revision } = await make({ items: [{ sku: DEAR, quantity: 1 }] });
    await withStore(STORE, async (tx) => { await tx.execute(sql`UPDATE cart_line SET quantity = 10000 WHERE cart_id = (SELECT id FROM cart WHERE token = ${token})`); });
    await refused(await send('GET', `/${token}`), 'a cart line holds at most 9999 units');
    expect((await send('PATCH', `/${token}/lines`, { lines: [{ sku: DEAR, quantity: 9999 }], expectedRevision: revision })).status).toBe(200); // and lets the shopper repair it
  });

  it('keeps lines in the order of the request, and later lines after earlier ones', async () => {
    const skus = Array.from({ length: 40 }, (_, i) => `L${(i * 7) % 40}`), items = skus.map((sku) => ({ sku, quantity: 1 }));
    const made = await make({ items });
    expect(made.lines.map((l: any) => l.sku)).toEqual(skus);
    const more = await send('PATCH', `/${made.token}/lines`, { lines: [{ sku: 'Z', quantity: 1 }, { sku: 'L5', quantity: 1 }, { sku: 'A', quantity: 1 }] });
    expect((await more.json() as any).lines.map((l: any) => l.sku)).toEqual([...skus, 'Z', 'A']);
    expect((await (await send('GET', `/${made.token}`)).json() as any).lines.map((l: any) => l.sku)).toEqual([...skus, 'Z', 'A']);
  });
});

describe('#494 a store credit on a cart with nothing to pay for', () => {
  it('never locks the cart, in preview or at checkout, and applies again once there is something to buy', async () => {
    await withStore(STORE, async (tx) => {
      const promo = await tx.execute(sql`INSERT INTO promotion (store_id, code, type, value, stack_order) VALUES (${STORE}, 'CREDIT-494', 'account_credit', 0, 2) RETURNING id`);
      await tx.execute(sql`INSERT INTO account_credit (store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance)
        VALUES (${STORE}, ${(promo.rows[0] as { id: string }).id}, 'USD', 'synthetic@credit.test', 'credit-494', 500, 500)`);
    });
    for (const pricingIntent of ['preview', 'checkout']) {
      const made = await make({ items: [{ sku: DEAR, quantity: 1 }], couponCode: 'CREDIT-494' });
      expect(made.discountTotal).toBe(500);
      const emptied = await send('PATCH', `/${made.token}/lines`, { lines: [{ sku: DEAR, quantity: 0 }], mode: 'set', pricingIntent, expectedRevision: made.revision });
      expect(emptied.status).toBe(200);
      const empty = await emptied.json() as any;
      expect(empty).toMatchObject({ lines: [], discountTotal: 0, coupons: [{ applied: false, availableAmount: 500, reason: 'Nothing to apply this credit to' }] });
      expect((await send('GET', `/${made.token}?pricingIntent=${pricingIntent}`)).status).toBe(200);
      const again = await send('PATCH', `/${made.token}/lines`, { lines: [{ sku: DEAR, quantity: 1 }], mode: 'set', pricingIntent, expectedRevision: empty.revision });
      expect(await again.json()).toMatchObject({ discountTotal: 500 });
    }
  });
});
