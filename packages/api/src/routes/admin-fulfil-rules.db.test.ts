/** #517: what POST /fulfill and bulk-fulfill do with an order that is not simply "paid, nothing shipped"; and what else that issue lists. */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';

vi.mock('../manifest/stock-hook.js', () => ({ onStockChanged: () => {} }));

import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import { createAdminSession } from '../auth/admin-session.js';
import { loadOrderEmailDetails } from '../email/order-details.js';
import { admin } from './admin.js';
import { adminOrderExport } from './admin-order-export.js';
import { adminOrderOps } from './admin-order-ops.js';
import { adminOrders } from './admin-orders.js';
import { sweepRestockEvents } from './restock.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'admin-fulfil-rules.db.test.ts');

const id = (n: number) => `f0517000-0000-4000-8000-${String(n).padStart(12, '0')}`;
const STORE = id(1), ADMIN = id(2), ORDER = id(3), PRODUCT = id(4), PLAIN = id(10), PRE = id(11), SHORT = id(12), L1 = id(21), L2 = id(20);
const app = new OpenAPIHono();
for (const r of [adminOrderOps, adminOrderExport, adminOrders, admin]) app.route('/', r);
let token = '';
const call = async (method: string, path: string, body?: unknown) => {
  const res = await app.request(path, { method, headers: { authorization: `Bearer ${token}`, 'x-store-slug': 'rules', ...(body === undefined ? {} : { 'content-type': 'application/json' }) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }) });
  return { status: res.status, body: await res.json().catch(() => null) as any };
};
const q = async (text: string, ...args: unknown[]) => (await pool.query(text, args)).rows;
const line = (lineId: string, order: string, variant: string, quantity: number) =>
  q(`INSERT INTO order_line (id, store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total) VALUES ($1, $2, $3, $4, $5, $5, $6, 100, 100, 100)`, lineId, STORE, order, variant, 'SKU' + variant.slice(-2), quantity);
const order = (orderId: string, code: string) => q(`INSERT INTO "order" (id, store_id, code, state, grand_total, metadata) VALUES ($1, $2, $3, 'Paid', 100, '{"contact":{"email":"a@b.example"}}')`, orderId, STORE, code);
const stock = async () => Object.fromEntries((await q('SELECT variant_id, on_hand FROM stock')).map((r) => [r.variant_id, r.on_hand]));
const boxes = () => q(`SELECT f.state, f.tracking_code AS t, (SELECT sum(l.quantity)::int FROM fulfillment_line l WHERE l.fulfillment_id = f.id) AS units FROM fulfillment f ORDER BY f.created_at`);

beforeEach(async () => {
  await q('TRUNCATE store CASCADE'); await q('DELETE FROM admin_user WHERE id = $1', ADMIN);
  await q(`INSERT INTO store (id, slug, name) VALUES ($1, 'rules', 'Rules')`, STORE);
  await q(`INSERT INTO admin_user (id, email) VALUES ($1, 'o@rules.example')`, ADMIN);
  await q(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ($1, $2, 'owner')`, ADMIN, STORE);
  await q(`INSERT INTO product (id, store_id, slug, name, status) VALUES ($1, $2, 'p', 'P', 'active')`, PRODUCT, STORE);
  for (const [v, pre, incoming, onHand] of [[PLAIN, false, 0, 10], [PRE, true, 0, 10], [SHORT, false, 5, 0]] as const) {
    await q(`INSERT INTO product_variant (id, store_id, product_id, sku, name, price, is_pre_order) VALUES ($1, $2, $3, $4, 'V', 100, $5)`, v, STORE, PRODUCT, 'SKU' + v.slice(-2), pre);
    await q('INSERT INTO stock (variant_id, store_id, on_hand, incoming) VALUES ($1, $2, $3, $4)', v, STORE, onHand, incoming);
  }
  await order(ORDER, 'R-1');
  token = await createAdminSession(ADMIN);
});
afterAll(() => q('TRUNCATE store CASCADE'));

describe('fulfilling an order as a whole', () => {
  it('ships what a partial shipment left, as a box of its own with its own mail', async () => {
    await line(L1, ORDER, PLAIN, 3);
    expect((await call('POST', '/v1/admin/orders/R-1/fulfillments', { lines: [{ orderLineId: L1, quantity: 1 }], trackingCode: 'A' })).status).toBe(200);
    expect(await call('POST', '/v1/admin/orders/R-1/fulfill', { trackingCode: 'B' })).toMatchObject({ status: 200, body: { fulfillment: 'Shipped' } });
    expect(await boxes()).toEqual([{ state: 'Shipped', t: 'A', units: 1 }, { state: 'Shipped', t: 'B', units: 2 }]);
    expect((await stock())[PLAIN]).toBe(7);
    // Nothing is left: a repeat corrects the newest number, moves no stock and sends no mail.
    expect((await call('POST', '/v1/admin/orders/R-1/fulfill', { trackingCode: 'C' })).status).toBe(200);
    expect((await boxes()).map((b) => b.t)).toEqual(['A', 'C']);
    expect((await stock())[PLAIN]).toBe(7);
    expect(await q('SELECT count(*)::int AS n, count(DISTINCT dedupe_key)::int AS keys FROM email_outbox')).toEqual([{ n: 2, keys: 2 }]);
  });

  it('refuses a line still on pre-order, alone and in a batch', async () => {
    await line(L1, ORDER, PLAIN, 1); await line(L2, ORDER, PRE, 1);
    const message = 'pre-order items cannot be fulfilled until the pre-order ends';
    expect(await call('POST', '/v1/admin/orders/R-1/fulfill', {})).toMatchObject({ status: 409, body: { error: { message } } });
    expect((await call('POST', '/v1/admin/orders/bulk-fulfill', { orders: [{ code: 'R-1' }] })).body.results).toEqual([{ code: 'R-1', ok: false, error: message }]);
    expect(await boxes()).toEqual([]);
  });

  it('never revives a cancelled shipment: the order ships anew and leaves stock', async () => {
    await line(L1, ORDER, PLAIN, 2);
    await q(`INSERT INTO fulfillment (store_id, order_id, state, tracking_code, created_at) VALUES ($1, $2, 'Cancelled', 'OLD', now() - interval '1 day')`, STORE, ORDER);
    expect((await call('POST', '/v1/admin/orders/R-1/fulfill', { state: 'Delivered' })).status).toBe(409);
    expect((await call('POST', '/v1/admin/orders/R-1/fulfill', { trackingCode: 'NEW' })).status).toBe(200);
    expect(await boxes()).toEqual([{ state: 'Cancelled', t: 'OLD', units: null }, { state: 'Shipped', t: 'NEW', units: 2 }]);
    expect((await stock())[PLAIN]).toBe(8);
  });

  it('reports a shipment without stock for its own order and ships the others', async () => {
    await line(L1, ORDER, PLAIN, 1);
    await order(id(31), 'R-2'); await line(id(41), id(31), SHORT, 1);
    await order(id(32), 'R-3'); await line(id(42), id(32), PLAIN, 1);
    const res = await call('POST', '/v1/admin/orders/bulk-fulfill', { orders: [{ code: 'R-1' }, { code: 'R-2' }, { code: 'R-3' }] });
    expect(res).toMatchObject({ status: 200, body: { succeeded: 2, skipped: 1 } });
    expect(res.body.results.map((r: any) => [r.code, r.ok])).toEqual([['R-1', true], ['R-2', false], ['R-3', true]]);
    expect(res.body.results[1].error).toMatch(/^cannot ship 1 x SKU12: only 0 on hand/);
    expect(await stock()).toMatchObject({ [PLAIN]: 8, [SHORT]: 0 });
  });
});

describe('dates and line order', () => {
  it('answers an impossible date with 400', async () => {
    for (const path of ['orders?from=2026-02-30', 'orders?to=2026-13-01', 'export/orders?from=2026-02-30', 'export/orders.xlsx?to=2026-04-31', 'order-export/count?fromDate=2026-99-99', 'order-export?toDate=2025-02-29', 'orders?from=0000-01-01', 'export/orders?to=0000-12-31']) {
      expect((await call('GET', `/v1/admin/${path}`)).status, path).toBe(400);
    }
    expect((await call('GET', '/v1/admin/orders?from=2024-02-29')).status).toBe(200);
    expect((await call('GET', '/v1/admin/order-export/count?fromDate=yesterday')).status).toBe(200); // not a date at all: no filter, as before
  });

  it('keeps the lines of an invoice and a mail in the order of the saved prices, then by id', async () => {
    await line(L1, ORDER, PLAIN, 1); await line(L2, ORDER, PRE, 1); await line(id(22), ORDER, SHORT, 1);
    const skus = async () => {
      const mail = await withStore(STORE, (tx) => loadOrderEmailDetails(tx, ORDER));
      const paper = [(await call('GET', '/v1/admin/orders/R-1/invoice')).body, (await call('GET', '/v1/admin/orders/R-1/packing-slip')).body, (await call('GET', '/v1/admin/orders/R-1')).body];
      const all = [mail!, ...paper].map((d) => d.lines.map((l: { sku: string }) => l.sku).join());
      expect(new Set(all).size).toBe(1);
      return all[0];
    };
    expect(await skus()).toBe('SKU11,SKU10,SKU12');
    await q('UPDATE order_line SET line_tax = 0 WHERE id = $1', L2); // a written row moves on disk
    expect(await skus()).toBe('SKU11,SKU10,SKU12');
    await q(`UPDATE "order" SET pricing_snapshot = $2 WHERE id = $1`, ORDER, JSON.stringify({ lines: [{ orderLineId: id(22) }, { orderLineId: L1 }] }));
    expect(await skus()).toBe('SKU12,SKU10,SKU11');
  });
});

it('claims at most its limit of restock requests, whatever the plan', async () => {
  await q(`INSERT INTO restock_request (store_id, variant_id, email, product_name, variant_name, product_slug) SELECT $1, $2, 'w' || n || '@b.example', 'P', 'V', 'p' FROM generate_series(1, 9) n`, STORE, SHORT);
  await q('DELETE FROM restock_event');
  await q('INSERT INTO restock_event (store_id, variant_id) VALUES ($1, $2)', STORE, SHORT);
  // The plan that broke the claim: a nested loop that runs the limited choice again for every row. The pool hands out the
  // connection it got back last, so the sweep runs on the one that is set here.
  await pool.query('SET enable_hashjoin = off; SET enable_mergejoin = off; SET enable_material = off; SET enable_hashagg = off; SET enable_sort = off');
  try {
    expect((await sweepRestockEvents({ limit: 1, perVariant: 4 })).notified).toBe(4);
    expect(await q(`SELECT count(*)::int AS n FROM restock_request WHERE status = 'notified'`)).toEqual([{ n: 4 }]);
  } finally {
    await pool.query('RESET ALL');
  }
});
