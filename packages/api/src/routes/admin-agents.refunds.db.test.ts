// #534: an agent seat refunds an order that was paid in test mode alone, and never real money.
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { sql } from 'drizzle-orm';
import { Pool } from 'pg';
import { isDisposablePostgresUrl } from '../db/test-database-url.js';

const asked = vi.fn(async (_input: { stripeMode?: string }) => ({ state: 'Settled' as const, providerRef: 're_agent' }));
vi.mock('../payments/provider.js', async (orig) => {
  const actual = await orig<typeof import('../payments/provider.js')>();
  return { ...actual, getProvider: (method: string) => method === 'stripe' ? { method, requiresRedirect: false, createPayment: vi.fn(), refundPayment: asked } : actual.getProvider(method) };
});

import { buildHttpApp } from '../app.js';
import { hashAgentToken } from '../auth/admin-api-token.js';
import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';

const DB = process.env.DATABASE_URL ?? env.DATABASE_URL;
const ownerPool = new Pool({ connectionString: DB });
const STORE = 'cccccccc-5340-4340-8340-000000000001', AGENT = 'cccccccc-5340-4340-8340-000000000002', TOKEN = 'sra_agent-refund-test';
const app = buildHttpApp();
const refund = (key = 'k') => app.request('/v1/admin/orders/AGT-R/refund', { method: 'POST', headers: { authorization: `Bearer ${TOKEN}`, 'x-store-slug': 'agent-refunds', 'content-type': 'application/json' }, body: JSON.stringify({ idempotencyKey: key }) });
const db = (query: ReturnType<typeof sql>) => withStore(STORE, async (tx) => (await tx.execute(query)).rows as Record<string, unknown>[]);
const pay = (method: string, mode: string | null) => db(sql`INSERT INTO payment (store_id, order_id, amount, method, state, provider_ref, gateway_mode, currency) SELECT ${STORE}, id, 2000, ${method}, 'Settled', ${`ref-${method}-${mode}`}, ${mode}, 'USD' FROM "order" WHERE code = 'AGT-R'`);
const wipe = async () => { await ownerPool.query('TRUNCATE store CASCADE'); await ownerPool.query('DELETE FROM admin_user WHERE id = $1', [AGENT]); };

describe.skipIf(!isDisposablePostgresUrl(DB))('agent refunds (#534)', () => {
  beforeEach(async () => {
    asked.mockClear();
    await wipe();
    await db(sql`INSERT INTO store (id, slug, name) VALUES (${STORE}, 'agent-refunds', 'A')`);
    await db(sql`INSERT INTO admin_user (id, email, kind) VALUES (${AGENT}, 'bot@agents.invalid', 'agent')`);
    await db(sql`INSERT INTO admin_user_store (admin_user_id, store_id, role, permissions) VALUES (${AGENT}, ${STORE}, 'staff', '{"refunds":true}')`);
    await db(sql`INSERT INTO admin_api_token (admin_user_id, store_id, name, token_hash) VALUES (${AGENT}, ${STORE}, 'bot', ${hashAgentToken(TOKEN)})`);
    await db(sql`INSERT INTO "order" (store_id, code, state, currency, subtotal, grand_total) VALUES (${STORE}, 'AGT-R', 'Paid', 'USD', 2000, 2000)`);
  });
  afterAll(async () => { await wipe(); await pool.end(); await ownerPool.end(); });

  it('refunds an order paid in test mode, with the test-mode provider', async () => {
    await pay('stripe', 'test');
    const r = await refund();
    expect([r.status, await r.json()]).toMatchObject([200, { code: 'AGT-R', state: 'Refunded' }]);
    expect(asked).toHaveBeenCalledTimes(1);
    expect(asked.mock.calls[0]![0].stripeMode).toBe('test');
  });

  it.each([
    ['a live payment', [['stripe', 'live']]],
    ['a payment without a mode', [['stripe', null]]],
    ['a manual payment', [['manual', null]]],
    ['a live payment beside a test one', [['stripe', 'test'], ['stripe', 'live']]],
    ['no payment', []],
  ] as [string, [string, string | null][]][])('refuses %s and asks no provider', async (_name, payments) => {
    for (const [method, mode] of payments) await pay(method, mode);
    const r = await refund();
    expect(r.status).toBe(403);
    expect(((await r.json()) as { error: { message: string } }).error.message).toBe('agents can refund only orders paid in test mode');
    expect(asked).not.toHaveBeenCalled();
    expect(await db(sql`SELECT id FROM refund`)).toHaveLength(0);
  });

  it('refuses to replay the key of a live refund', async () => {
    await pay('stripe', 'test');
    expect((await refund('owner')).status).toBe(200);
    await db(sql`UPDATE payment SET gateway_mode = 'live'`);
    expect((await refund('owner')).status).toBe(403);
  });
});
