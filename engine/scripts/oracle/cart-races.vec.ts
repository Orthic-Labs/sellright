/** The concurrent scenarios of internal/cart/races_test.go, run through the TypeScript functions. Interleaving is free, so
 *  only the outcome every correct run must reach is written. */
import { it, vi } from 'vitest';
import { writeFileSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { sql } from 'drizzle-orm';
vi.mock('../src/payments/stripe-reconcile.js', async (real) => ({ ...(await real() as object), stripeDiscoverable: async () => false, cancelOrderStripeIntents: async () => {} }));
import { redeem, reserve } from '../src/account-credit/service.js';
import { createApp } from '../src/app.js';
import { closePools, withStore } from '../src/db/client.js';
import { lockedAvailable, reserveRedemption } from '../src/loyalty/ledger.js';
import { resolvePromotionStack } from '../src/money/promotion-resolver.js';

const id = (kind: string, i: number) => `${kind.repeat(8)}-0000-4000-8000-${String(i).padStart(12, '0')}`;
const run = (store: string, s: string) => withStore(store, (tx) => tx.execute(sql.raw(s)));
const one = async (store: string, s: string) => Object.values((await run(store, s)).rows[0] as any).map(String).join('|');
const all = (n: number, f: (i: number) => Promise<unknown>) => Promise.allSettled(Array.from({ length: n }, (_, i) => f(i)));
const won = (xs: PromiseSettledResult<unknown>[]) => xs.filter((x) => x.status === 'fulfilled' && x.value !== false).length;
it('writes the outcomes', async () => {
  const out: Record<string, unknown> = {}, app = createApp();
  const store = async (i: number) => { const s = id('a', i); await run(s, `INSERT INTO store (id, slug, name, currency, config) VALUES ('${s}', 'race-${i}', 'R', 'USD', '{}')`); return s; };
  const orders = async (s: string, n: number, extra = '', values = '') => { for (let i = 0; i < n; i++) await run(s, `INSERT INTO "order" (id, store_id, code, grand_total${extra}) VALUES ('${id('b', i + 100 * Number(s.slice(-3)))}', '${s}', 'O${i}', 1000${values})`); return Array.from({ length: n }, (_, i) => id('b', i + 100 * Number(s.slice(-3)))); };
  for (const [key, n, amount] of [['creditOne', 1, 300], ['creditMany', 2, 100]] as const) { // 12 checkouts want part of one balance of 500
    const s = await store(n), p = id('c', n), a = id('d', n);
    await run(s, `INSERT INTO promotion (id, store_id, code, type, value) VALUES ('${p}', '${s}', 'ACC', 'account_credit', 0)`);
    await run(s, `INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES ('${a}', '${s}', '${p}', 'USD', 'a@example.com', 'k', 500, 500)`);
    const os = await orders(s, 12, ', promotion_id', `, '${p}'`);
    const xs = await all(12, (i) => withStore(s, (tx) => reserve(tx, { storeId: s, orderId: os[i]!, accountId: a, appliedAmount: amount, phase: 'ArrangingPayment' })));
    out[key] = { won: won(xs), rows: await one(s, `SELECT sum(amount), count(*) FROM account_credit_transaction WHERE store_id = '${s}' AND status = 'PENDING'`) };
  }
  { // 12 deliveries of one settlement
    const s = await store(3), p = id('c', 3), a = id('d', 3), line = id('e', 3);
    await run(s, `INSERT INTO promotion (id, store_id, code, type, value) VALUES ('${p}', '${s}', 'ACC', 'account_credit', 0)`);
    await run(s, `INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES ('${a}', '${s}', '${p}', 'USD', 'a@example.com', 'k', 500, 500)`);
    const [o] = await orders(s, 1, ', promotion_id', `, '${p}'`);
    await run(s, `INSERT INTO order_line (id, store_id, order_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name) VALUES ('${line}', '${s}', '${o}', 1, 1000, 1000, 1000, 's', 'n')`);
    await run(s, `INSERT INTO payment (store_id, order_id, amount, method, state) VALUES ('${s}', '${o}', 1000, 'stripe', 'Settled')`);
    await withStore(s, (tx) => reserve(tx, { storeId: s, orderId: o!, accountId: a, appliedAmount: 300, phase: 'ArrangingPayment' }));
    const xs = await all(12, () => withStore(s, (tx) => redeem(tx, { storeId: s, orderId: o!, appliedAmount: 300, allocation: { [line]: [300] } })));
    out.redeem = { won: won(xs), rows: await one(s, `SELECT balance, (SELECT count(*) FROM account_credit_transaction WHERE store_id = '${s}' AND kind = 'REDEEM') FROM account_credit WHERE store_id = '${s}'`) };
  }
  { // 12 checkouts of a coupon with 2 uses left, 1 of its 3 spent uses belonging to a cancelled order
    const s = await store(4), p = id('c', 4), os = await orders(s, 13);
    await run(s, `INSERT INTO promotion (id, store_id, code, type, value, usage_limit, used_count, stack_order) VALUES ('${p}', '${s}', 'LAST', 'percentage', 10, 4, 3, 1)`);
    await run(s, `UPDATE "order" SET state = 'Cancelled' WHERE id = '${os[12]}'`); await run(s, `INSERT INTO promotion_usage (store_id, promotion_id, order_id) VALUES ('${s}', '${p}', '${os[12]}')`);
    const xs = await all(12, (i) => withStore(s, async (tx) => {
      const r = await resolvePromotionStack(tx, { storeId: s, orderId: os[i]!, mode: 'payment', couponCodes: ['last'], phase: 'AddingItems', currency: 'USD', pricesIncludeTax: false, shipping: 0, shippingTaxRateBps: 0, shippingIncludesTax: false, couponContext: { activeVerifications: [], items: [] },
        lines: [{ key: 'l', quantity: 1, placedQuantity: 1, unitListPrice: 1000, priceIncludesTax: false, taxRateBps: 0 }] });
      if (!r.coupons[0]!.applied) return false;
      await tx.execute(sql.raw(`INSERT INTO promotion_usage (store_id, promotion_id, order_id) VALUES ('${s}', '${p}', '${os[i]}')`)); await tx.execute(sql.raw(`UPDATE promotion SET used_count = used_count + 1 WHERE id = '${p}'`)); return true; }));
    out.coupon = { won: won(xs), rows: await one(s, `SELECT used_count, (SELECT count(*) FROM promotion_usage WHERE promotion_id = '${p}') FROM promotion WHERE id = '${p}'`) };
  }
  { // 12 checkouts spend 100 of 250 points each
    const s = await store(5), c = id('f', 5);
    await run(s, `INSERT INTO customer (id, store_id, email, email_verified) VALUES ('${c}', '${s}', 'c@example.com', true)`);
    const os = await orders(s, 12, ', customer_id', `, '${c}'`); // only the rows of the customer's own orders count
    await run(s, `INSERT INTO loyalty_ledger (store_id, customer_id, kind, points) VALUES ('${s}', '${c}', 'import', 250)`);
    const xs = await all(12, (i) => withStore(s, async (tx) => { if (await lockedAvailable(tx, s, c) < 100) return false; await reserveRedemption(tx, { storeId: s, customerId: c, orderId: os[i]!, points: 100, discountCents: 1000 }); return true; }));
    out.points = { won: won(xs), rows: await one(s, `SELECT sum(points), count(*) FROM loyalty_ledger WHERE store_id = '${s}'`) };
  }
  { // 16 tabs add one unit; then two carts of one customer are merged into each other from both sides; then 8 reopen one cart
    const s = await store(6), c = id('f', 6), v = id('7', 6), h = { 'x-store-slug': 'race-6', 'content-type': 'application/json' }, me = { authorization: 'Bearer race' };
    await run(s, `INSERT INTO product (id, store_id, slug, name, status) VALUES ('${id('6', 6)}', '${s}', 'p', 'P', 'active')`); await run(s, `INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES ('${v}', '${s}', '${id('6', 6)}', 'A', 'n', 100)`);
    await run(s, `INSERT INTO stock (variant_id, store_id, on_hand, allocated) VALUES ('${v}', '${s}', 100, 10)`); await run(s, `INSERT INTO customer (id, store_id, email) VALUES ('${c}', '${s}', 'd@example.com')`);
    await run(s, `INSERT INTO session (store_id, customer_id, token_hash, expires_at) VALUES ('${s}', '${c}', '${createHash('sha256').update('race').digest('hex')}', '2090-01-01')`);
    for (const t of ['one', 'two', 'three']) await run(s, `INSERT INTO cart (store_id, token, customer_id) VALUES ('${s}', 'race-${t}', ${t === 'three' ? 'NULL' : `'${c}'`})`);
    const adds = await all(16, (i) => app.request(`/v1/shop/cart/race-${i % 2 ? 'one' : 'two'}/lines`, { method: 'PATCH', headers: h, body: JSON.stringify({ lines: [{ sku: 'A', quantity: 1 }] }) }).then((r) => r.status === 200));
    out.append = { won: won(adds), rows: await one(s, `SELECT string_agg(quantity::text, ',') AS a, (SELECT string_agg(revision::text, ',' ORDER BY token) FROM cart WHERE store_id = '${s}') AS b FROM cart_line WHERE store_id = '${s}'`) };
    const merges = await all(2, (i) => app.request(`/v1/shop/cart/race-${i ? 'one' : 'two'}/merge?expectedRevision=8`, { method: 'POST', headers: { ...h, ...me } }).then((r) => r.status === 200));
    out.merge = { won: won(merges), rows: await one(s, `SELECT count(*) AS a, sum(quantity) AS b, (SELECT count(*) FROM cart WHERE store_id = '${s}' AND status = 'merged') AS c FROM cart_line WHERE store_id = '${s}'`) };
    const [o] = await orders(s, 1); await run(s, `INSERT INTO order_line (store_id, order_id, variant_id, quantity, unit_price, line_subtotal, line_total, variant_sku, variant_name) VALUES ('${s}', '${o}', '${v}', 4, 1, 1, 1, 'A', 'n')`);
    await run(s, `UPDATE cart SET status = 'converted', converted_order_id = '${o}' WHERE token = 'race-three'`);
    const opens = await all(8, () => app.request('/v1/shop/cart/race-three/reopen', { method: 'POST', headers: h }).then((r) => r.status === 200));
    out.reopen = { won: won(opens), rows: await one(s, `SELECT allocated, (SELECT concat(status, revision) FROM cart WHERE token = 'race-three'), (SELECT count(*) FROM audit_log WHERE store_id = '${s}') FROM stock WHERE variant_id = '${v}'`) };
  }
  writeFileSync(process.env.FUZZ_OUT!, JSON.stringify(out, null, 1) + '\n'); console.log(JSON.stringify(out)); await closePools();
}, 120000);
