/** The concurrent scenarios of internal/checkout/races_test.go, run through the real app. How the requests interleave is
 *  free, so only what every correct run reaches is written; each race runs FUZZ_N times and has to agree with itself. */
import { it, vi } from 'vitest';
import { writeFileSync } from 'node:fs';
vi.mock('../src/manifest/stock-hook.js', async (real) => ({ ...(await real() as object), onStockChanged: () => {} }));
import pg from 'pg';
import { createApp } from '../src/app.js';
import { closePools } from '../src/db/client.js';
import * as registry from '../src/payments/policy/registry.js';
import { installDefaultPaymentPolicy } from '../src/payments/policy/default-policy.js';
import { sha } from './checkout-lib.js';

it('writes the outcomes', async () => {
  const app = createApp(), owner = new pg.Client({ connectionString: process.env.OWNER_DATABASE_URL }), out: Record<string, { answers: Record<string, number>; rows: string }> = {}; await owner.connect();
  const one = async (sql: string, args: unknown[] = []) => String(Object.values((await owner.query(sql, args)).rows[0] ?? {})[0] ?? '');
  installDefaultPaymentPolicy();
  for (let round = 0; round < Number(process.env.FUZZ_N ?? 6); round++) {
    const race = async (name: string, setup: (store: string) => Promise<void>, request: (i: number) => { path?: string; method?: string; body: object; headers?: Record<string, string> }, rows: string) => {
      const slug = `race-${name}-${round}`.replaceAll(' ', '-'), store = await one("INSERT INTO store (slug, name, currency, config) VALUES ($1, 'R', 'USD', $2) RETURNING id::text", [slug, { loyalty: { enabled: true, earnRatePerDollar: 1, pointsPerDollarOff: 10, minRedeemPoints: 0 } }]);
      const product = await one("INSERT INTO product (store_id, slug, name, status) VALUES ($1, 'p', 'P', 'active') RETURNING id::text", [store]);
      for (const sku of ['A', 'B']) { const v = await one('INSERT INTO product_variant (store_id, product_id, sku, name, price) VALUES ($1, $2, $3, $3, 1000) RETURNING id::text', [store, product, sku]); await one('INSERT INTO stock (variant_id, store_id, on_hand) VALUES ($1, $2, 100)', [v, store]); }
      await one(`INSERT INTO shipping_method (store_id, code, name, calculator) VALUES ($1, 'std', 'Std', '{"flat":0}')`, [store]); await setup(store);
      const answers: Record<string, number> = {};
      await Promise.all(Array.from({ length: 12 }, async (_, i) => { const q = request(i); if (q.path) await new Promise((done) => setTimeout(done, round % 3 * 12)); // who wins has to vary
        const r = await app.request(q.path ?? '/v1/shop/checkout', { method: q.method ?? 'POST', headers: { 'content-type': 'application/json', 'x-store-slug': slug, 'x-real-ip': `203.0.113.${i}`, ...q.headers }, body: JSON.stringify(q.body) });
        const b: any = await r.json(), k = name === 'cart edit' ? String(r.status) : `${r.status} ${b.error?.code ?? ''}`.trim(); answers[k] = (answers[k] ?? 0) + 1; }));
      const got = { answers: Object.fromEntries(Object.entries(answers).sort()), rows: await one(rows, [store]) };
      if (out[name] && JSON.stringify(out[name]) !== JSON.stringify(got)) throw new Error(`${name}: ${JSON.stringify(got)} after ${JSON.stringify(out[name])}`); out[name] = got;
    };
    const item = (sku: string) => ({ sku, quantity: 1 }), base = { shippingMethodCode: 'std' }, none = async () => {};
    const ORDERS = `(SELECT count(*) FROM "order" WHERE store_id = $1)`, ALLOCATED = `(SELECT string_agg(k.allocated::text, ',' ORDER BY v.sku) FROM stock k JOIN product_variant v ON v.id = k.variant_id WHERE k.store_id = $1)`;
    const shopper = (store: string) => one(`WITH c AS (INSERT INTO customer (store_id, email, email_verified) VALUES ($1::uuid, 'c@example.com', true) RETURNING id), s AS (INSERT INTO session (store_id, customer_id, token_hash, expires_at) SELECT $1::uuid, id, $2, '2090-01-01' FROM c) INSERT INTO loyalty_ledger (store_id, customer_id, kind, points) SELECT $1::uuid, id, 'import', 250 FROM c`, [store, sha('race')]).then(() => {});
    const cart = (store: string) => one(`WITH c AS (INSERT INTO cart (store_id, token) VALUES ($1::uuid, $1::text || '-cart') RETURNING id) INSERT INTO cart_line (store_id, cart_id, sku, quantity) SELECT $1::uuid, id, 'A', 1 FROM c`, [store]).then(() => {});
    let token = ''; const withCart = async (store: string) => { token = store + '-cart'; await cart(store); };
    await race('same key', none, () => ({ body: { ...base, items: [item('A')] }, headers: { 'idempotency-key': 'k' } }), `SELECT concat_ws('|', ${ORDERS}, ${ALLOCATED})`);
    await race('same cart', withCart, () => ({ body: { ...base, items: [item('B')], cartToken: token, expectedRevision: 0 } }), `SELECT concat_ws('|', ${ORDERS}, ${ALLOCATED}, (SELECT concat(status, revision) FROM cart WHERE store_id = $1))`);
    await race('last unit', (s) => one(`UPDATE stock SET on_hand = 1 WHERE store_id = $1`, [s]).then(() => {}), (i) => ({ body: { ...base, items: [item('A')] }, headers: { 'idempotency-key': 'k' + i } }), `SELECT concat_ws('|', ${ORDERS}, ${ALLOCATED})`);
    await race('cart edit', withCart, (i) => i === 5 ? { body: { ...base, items: [item('B')], cartToken: token, expectedRevision: 0 } } : { method: 'PATCH', path: `/v1/shop/cart/${token}/lines`, body: { lines: [{ sku: 'A', quantity: 2 + i }], expectedRevision: 0 } },
      `SELECT concat_ws('|', (SELECT revision FROM cart WHERE store_id = $1), ((SELECT count(*) FROM cart WHERE store_id = $1 AND status = 'converted') = ${ORDERS}), coalesce((SELECT bool_and(l.quantity = 1) FROM order_line l WHERE l.store_id = $1), true), ((SELECT coalesce(sum(quantity), 0) FROM order_line WHERE store_id = $1) = (SELECT sum(allocated) FROM stock WHERE store_id = $1)))`);
    await race('opposite carts', none, (i) => ({ body: { ...base, items: i % 2 ? [item('A'), item('B')] : [item('B'), item('A')] } }), `SELECT concat_ws('|', ${ORDERS}, ${ALLOCATED}, (SELECT count(DISTINCT code) FROM "order" WHERE store_id = $1))`);
    await race('points', shopper, () => ({ body: { ...base, items: [item('A')], redeemPoints: 100 }, headers: { authorization: 'Bearer race' } }), `SELECT concat_ws('|', ${ORDERS}, (SELECT sum(points) FROM loyalty_ledger WHERE store_id = $1), ${ALLOCATED})`);
    await race('gift card', (s) => one(`INSERT INTO gift_card (store_id, code, initial_balance, balance) VALUES ($1, $2, 1500, 1500)`, [s, 'race-' + round]).then(() => {}), () => ({ body: { ...base, items: [item('A')], giftCardCode: 'race-' + round } }), `SELECT concat_ws('|', ${ORDERS}, (SELECT count(*) FROM "order" WHERE store_id = $1 AND state = 'Paid'), (SELECT balance FROM gift_card WHERE store_id = $1), (SELECT count(*) FROM payment WHERE store_id = $1))`);
    registry.registerPaymentPolicy({ id: 'alpha', beforePaymentAttempt: async () => ({ allow: true }), checkoutReplayAllowed: async () => true } as any);
    await race('same key replay policy', none, () => ({ body: { ...base, items: [item('A')] }, headers: { 'idempotency-key': 'k' } }), `SELECT concat_ws('|', ${ORDERS}, ${ALLOCATED})`);
    registry._resetPaymentPoliciesForTests(); installDefaultPaymentPolicy(); await one('DELETE FROM session WHERE token_hash = $1', [sha('race')]);
  }
  writeFileSync(process.env.FUZZ_OUT!, JSON.stringify(out, null, 1) + '\n'); console.log(JSON.stringify(out)); await owner.end(); await closePools();
});
