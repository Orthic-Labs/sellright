/**
 * #508: payouts recorded at the same moment must not each see the full amount as owed, and an order shows its commission after
 * the goods that were refunded, on the staff page and on the affiliate's own page.
 */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it } from 'vitest';
import { pool } from '../db/client.js';
import { env } from '../env.js';
import { createAdminSession } from '../auth/admin-session.js';
import { invalidateStoreCache } from '../store-context.js';
import { buildHttpApp } from '../app.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'admin-affiliate.settle.db.test.ts');

const id = (kind: number) => `eeeeeeee-000${kind}-4000-8000-000000000001`;
const STORE = id(0), ADMIN = id(1), PROMO = id(2), AFFILIATE = id(3), ORDER = id(4), PAYMENT = id(5), ACCESS = 'synthetic-access-token-0001';
const app = buildHttpApp();
let token = '';
const send = (method: string, path: string, body?: unknown) => app.request(path, { method, headers: { authorization: `Bearer ${token}`, 'x-store-slug': 'settle', 'content-type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });

beforeEach(async () => {
  await pool.query('TRUNCATE store CASCADE'); await pool.query('DELETE FROM "session"'); await pool.query('DELETE FROM admin_user');
  await pool.query(`INSERT INTO store (id, slug, name) VALUES ('${STORE}', 'settle', 'Settle');
    INSERT INTO admin_user (id, email) VALUES ('${ADMIN}', 'owner@settle.test');
    INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('${ADMIN}', '${STORE}', 'owner');
    INSERT INTO promotion (id, store_id, code, type, value) VALUES ('${PROMO}', '${STORE}', 'AFF', 'percentage', 10);
    INSERT INTO affiliate (id, store_id, promotion_id, email, access_token) VALUES ('${AFFILIATE}', '${STORE}', '${PROMO}', 'a@example.com', '${ACCESS}');
    INSERT INTO "order" (id, store_id, code, state, subtotal, promotion_id) VALUES ('${ORDER}', '${STORE}', 'SETTLE-1', 'PartiallyRefunded', 10000, '${PROMO}');
    INSERT INTO payment (id, store_id, order_id, amount, method, state) VALUES ('${PAYMENT}', '${STORE}', '${ORDER}', 10000, 'card', 'Settled');
    INSERT INTO refund (store_id, payment_id, order_id, amount, state, items_amount, metadata) VALUES ('${STORE}', '${PAYMENT}', '${ORDER}', 4000, 'Settled', 4000, NULL),
      ('${STORE}', '${PAYMENT}', '${ORDER}', 500, 'Pending', 500, NULL), ('${STORE}', '${PAYMENT}', '${ORDER}', 700, 'Settled', 700, '{"source":"order_edit"}')`);
  invalidateStoreCache();
  token = await createAdminSession(ADMIN);
});
afterAll(() => pool.end());

const settled = async () => (await pool.query('SELECT coalesce(sum(amount_cents), 0)::int AS cents, count(*)::int AS n FROM affiliate_settle')).rows[0];

describe('affiliate payouts (#508)', () => {
  it('records one of two equal payouts sent at once', async () => {
    const answers = await Promise.all([1, 2].map(() => send('POST', `/v1/admin/affiliates/${AFFILIATE}/settle`, { amountCents: 600 })));
    expect(answers.map((r) => r.status).sort()).toEqual([200, 409]);
    expect(await settled()).toEqual({ cents: 600, n: 1 });
  });

  it('never records more than is owed, whatever arrives at once', async () => {
    const answers = await Promise.all([600, undefined, 600, 400, undefined, 200].map((amountCents) => send('POST', `/v1/admin/affiliates/${AFFILIATE}/settle`, { amountCents })));
    expect(answers.every((r) => r.status === 200 || r.status === 409)).toBe(true);
    expect((await settled()).cents).toBeLessThanOrEqual(600);
  });

  it('shows orders after refunds, and the rows add up to the total', async () => {
    const staff = await (await send('GET', `/v1/admin/affiliates/${AFFILIATE}`)).json() as { earned: number; orders: { refundedMerchandise: number; basis: number; commission: number }[] };
    expect(staff.orders).toMatchObject([{ refundedMerchandise: 4000, basis: 6000, commission: 600 }]);
    expect(staff.earned).toBe(600);
    const own = await (await app.request(`/v1/shop/affiliate?t=${ACCESS}`, { headers: { 'x-store-slug': 'settle' } })).json() as { totals: { earnedUsd: number }; orders: { subtotalUsd: number; commissionUsd: number }[] };
    expect(own.orders).toMatchObject([{ subtotalUsd: 60, commissionUsd: 6 }]);
    expect(own.totals.earnedUsd).toBe(6);
  });
});
