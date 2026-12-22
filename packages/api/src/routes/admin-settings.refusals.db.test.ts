/**
 * #518: what the settings and marketing routes answer to bad input, which used to be a 500, and what they record.
 * Runs against a disposable *_test database only (TRUNCATEs).
 */
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';
import { pool } from '../db/client.js';
import { env } from '../env.js';
import { createAdminSession } from '../auth/admin-session.js';
import { assertTestDatabase } from '../db/rls-test-utils.js';
import { adminSettings } from './admin-settings.js';
import { adminSettingsAdvanced } from './admin-settings-advanced.js';
import { adminPaymentSettings } from './admin-payment-settings.js';
import { adminMarketing } from './admin-marketing.js';
import { adminAccountCredit } from './admin-account-credit.js';

const stripe = vi.hoisted(() => ({ fail: null as null | Record<string, unknown> }));
vi.mock('../payments/stripe-client.js', () => {
  const call = async () => { throw Object.assign(new Error('Invalid API Key provided: sk_test_****leak'), stripe.fail); };
  return { newStripeClient: () => ({ balance: { retrieve: call }, webhookEndpoints: { list: call, create: call, del: call }, paymentMethodDomains: { list: call, create: call, update: call, validate: call } }) };
});

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'admin-settings.refusals.db.test.ts');

const STORE = 'cccccccc-0000-0000-0000-000000005181', OTHER = 'cccccccc-0000-0000-0000-000000005182', OWNER = 'cccccccc-0000-0000-0000-0000000051a1', OWNER2 = 'cccccccc-0000-0000-0000-0000000051a2';
const app = new OpenAPIHono();
for (const routes of [adminSettings, adminSettingsAdvanced, adminPaymentSettings, adminMarketing, adminAccountCredit]) app.route('/', routes);

let token = '', token2 = '';
const wipe = async () => { await pool.query('TRUNCATE store CASCADE'); await pool.query('DELETE FROM "session"'); await pool.query('DELETE FROM admin_user'); };
const ask = async (method: string, path: string, body?: unknown, as = token) => {
  const res = await app.request(`/v1/admin/${path}`, { method, headers: { authorization: `Bearer ${as}`, 'content-type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });
  const json = await res.json() as any;
  return { status: res.status, json, message: String(json?.error?.message ?? json?.error?.issues?.length ?? '') };
};
const one = async (sql: string) => (await pool.query(sql)).rows[0]?.v;
const audits = async () => (await pool.query('SELECT entity, action, data FROM audit_log ORDER BY at, id')).rows as { entity: string; action: string; data: any }[];

beforeEach(async () => {
  await wipe(); env.SELLRIGHT_MASTER_KEY = env.SELLRIGHT_MASTER_KEY ?? 'a'.repeat(64); stripe.fail = null;
  for (const [id, slug, admin] of [[STORE, 'refusals-a', OWNER], [OTHER, 'refusals-b', OWNER2]]) {
    await pool.query(`INSERT INTO store (id, slug, name, currency, config) VALUES ($1, $2, 'Before', 'USD', '{"hostnames":["${slug}.example.org"]}')`, [id, slug]);
    await pool.query(`INSERT INTO admin_user (id, email) VALUES ($1, $2)`, [admin, `${slug}@example.com`]);
    await pool.query(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ($1, $2, 'owner')`, [admin, id]);
  }
  token = await createAdminSession(OWNER); token2 = await createAdminSession(OWNER2);
});
afterAll(wipe);

describe('bad input is the client\'s error', () => {
  it('an empty change does nothing and records nothing', async () => {
    const ship = (await ask('POST', 'shipping-methods', { code: 'a', name: 'A' })).json.id, zone = (await ask('POST', 'tax-zones', { name: 'Z', countries: ['US'], rate: 1 })).json.id;
    const hook = await one(`INSERT INTO webhook_endpoint (store_id, url, topics, secret) VALUES ('${STORE}', 'https://x.example/', '{*}', 's') RETURNING id AS v`), discount = (await ask('POST', 'discounts', { type: 'fixed', value: 1 })).json.id;
    const card = (await ask('POST', 'gift-cards', { balance: 5 })).json.id;
    await pool.query('DELETE FROM audit_log');
    for (const path of [`shipping-methods/${ship}`, `tax-zones/${zone}`, `webhooks/${hook}`, `discounts/${discount}`, `gift-cards/${card}`]) expect((await ask('PATCH', path, {})).status, path).toBe(200);
    expect(await audits()).toEqual([]);
  });

  it('refuses numbers the database cannot hold, unreadable dates and a negative gift card', async () => {
    const big = 2_147_483_648;
    for (const [path, body] of [['discounts', { type: 'fixed', value: big }], ['discounts', { type: 'fixed', usageLimit: big }], ['discounts', { type: 'fixed', startsAt: 'soon' }], ['gift-cards', { balance: big }], ['gift-cards', { balance: -1 }], ['gift-cards', { balance: 1, expiresAt: 'soon' }], ['tax-zones', { name: 'Z', countries: ['US'], rate: 1, priority: big }]] as const)
      expect((await ask('POST', path, body)).status, JSON.stringify(body)).toBe(400);
    expect((await ask('PUT', 'currency-rates/EUR', { rate: big })).status).toBe(400);
    const card = (await ask('POST', 'gift-cards', { balance: big - 1 })).json.id;
    expect(await ask('PATCH', `gift-cards/${card}`, { adjust: 1 })).toMatchObject({ status: 400, message: 'gift card balance is too large' });
    const discount = (await ask('POST', 'discounts', { type: 'fixed', value: 1 })).json.id;
    expect((await ask('PATCH', `discounts/${discount}`, { endsAt: 'soon' })).json.error).toMatchObject({ code: 'VALIDATION_ERROR', param: 'endsAt' });
  });

  it('names why a webhook or Listmonk address is refused, and takes no webhook without topics', async () => {
    expect(await ask('POST', 'webhooks', { url: 'http://127.0.0.1/x', topics: ['*'] })).toMatchObject({ status: 400, message: 'Outbound URL must not target private network hosts' });
    const hook = await one(`INSERT INTO webhook_endpoint (store_id, url, topics, secret) VALUES ('${STORE}', 'https://x.example/', '{*}', 's') RETURNING id AS v`);
    expect((await ask('PATCH', `webhooks/${hook}`, { url: 'http://10.0.0.1/' })).status).toBe(400);
    expect((await ask('PATCH', `webhooks/${hook}`, { topics: [] })).status).toBe(400);
    expect((await ask('PATCH', 'marketing/config', { url: 'http://169.254.169.254', apiUser: 'a', apiToken: 'b', listId: 1 })).status).toBe(400);
    expect(await one(`SELECT topics::text AS v FROM webhook_endpoint WHERE id = '${hook}'`)).toBe('{*}');
  });

  it('refuses a code that is taken: of a shipping method, of a discount, and of another store\'s gift card', async () => {
    const both = await Promise.all([1, 2, 3].map(() => ask('POST', 'shipping-methods', { code: 'std', name: 'Standard' })));
    expect(both.map((r) => r.status).sort()).toEqual([200, 409, 409]);
    expect((await ask('POST', 'shipping-methods', { code: 'std', name: 'Theirs' }, token2)).status).toBe(200); // codes are per store
    const two = (await ask('POST', 'discounts', { type: 'fixed', value: 1, code: 'TWO' })).json.id;
    expect((await ask('POST', 'discounts', { type: 'fixed', value: 1, code: 'ONE' })).status).toBe(200);
    expect(await ask('PATCH', `discounts/${two}`, { code: 'ONE' })).toMatchObject({ status: 409, message: 'discount code already exists: ONE' });
    expect((await ask('PATCH', `discounts/${two}`, { code: 'TWO', value: 2 })).status).toBe(200); // its own code
    expect((await ask('POST', 'gift-cards', { balance: 5, code: 'SAME' }, token2)).status).toBe(200);
    expect((await ask('POST', 'gift-cards', { balance: 5, code: 'SAME' })).status).toBe(409);
  });

  it('keeps a discount an affiliate depends on', async () => {
    const id = (await ask('POST', 'discounts', { type: 'percentage', value: 5, code: 'AFF' })).json.id;
    await pool.query(`INSERT INTO affiliate (store_id, promotion_id, email, access_token) VALUES ('${STORE}', '${id}', 'a@example.com', 'synthetic-518')`);
    expect(await ask('DELETE', `discounts/${id}`)).toMatchObject({ status: 409, message: 'discount has been used — disable it instead of deleting' });
    expect(await one(`SELECT count(*)::int AS v FROM promotion WHERE id = '${id}'`)).toBe(1);
  });
});

describe('store settings', () => {
  it('saves nothing when the hostname is refused, and everything otherwise', async () => {
    expect((await ask('PATCH', 'settings/store', { name: 'After', hostnames: ['refusals-b.example.org'], storefrontUrl: 'https://a.example' })).status).toBe(409);
    expect(await one(`SELECT name AS v FROM store WHERE id = '${STORE}'`)).toBe('Before');
    expect(await audits()).toEqual([]);
    expect((await ask('PATCH', 'settings/store', { name: 'After', hostnames: ['new.example.org'], storefrontUrl: 'https://a.example' })).status).toBe(200);
    expect(await one(`SELECT name || ' ' || (config->>'storefrontUrl') || ' ' || (config->'hostnames'->>0) AS v FROM store WHERE id = '${STORE}'`)).toBe('After https://a.example new.example.org');
    expect((await audits()).map((a) => a.action).sort()).toEqual(['settings_update', 'settings_update_hostnames', 'settings_update_storefront_url']);
  });
});

describe('audit entries', () => {
  it('records changes and deletions of discounts, and changes of gift cards with the balance', async () => {
    const id = (await ask('POST', 'discounts', { type: 'fixed', value: 100, code: 'ONCE' })).json.id, card = (await ask('POST', 'gift-cards', { balance: 100 })).json.id;
    await pool.query('DELETE FROM audit_log');
    await ask('PATCH', `discounts/${id}`, { value: 200, enabled: false }); await ask('PATCH', `gift-cards/${card}`, { adjust: -300 }); await ask('DELETE', `discounts/${id}`);
    expect(await audits()).toEqual([
      { entity: 'promotion', action: 'update', data: { before: { value: 100, enabled: true }, after: { value: 200, enabled: false } } },
      { entity: 'gift_card', action: 'update', data: { before: { enabled: true, balance: 100 }, after: { enabled: true, balance: 0 } } },
      { entity: 'promotion', action: 'delete', data: { code: 'ONCE', type: 'fixed', value: 200 } },
    ]);
  });
});

describe('providers', () => {
  it.each([[{ statusCode: 401 }, 'Stripe rejected the key'], [{ statusCode: 403 }, 'The Stripe key does not have the permission this needs'], [{ statusCode: 429 }, 'Stripe is busy, try again shortly'], [{ type: 'StripeConnectionError' }, 'Stripe could not be reached'], [{ statusCode: 400 }, 'Stripe refused the request']])('Stripe\'s refusal %j is worded here', async (fail, words) => {
    stripe.fail = fail;
    await ask('PUT', 'payments/settings/stripe/test', { fields: { secretKey: 'sk_test_synthetic' } });
    expect((await ask('POST', 'payments/settings/stripe/test/verify')).json).toEqual({ ok: false, error: words });
    expect(await ask('POST', 'payments/settings/stripe/test/webhook')).toMatchObject({ status: 502, message: `Stripe did not set up the webhook: ${words}` });
    expect((await ask('POST', 'payments/settings/stripe/test/payment-method-domains')).json.domains[0]).toMatchObject({ outcome: 'failed', error: words });
  });

  it.each([['<html>internal page</html>', 'Sezzle verification failed'], ['null', 'Sezzle verification failed'], ['{}', 'Sezzle rejected the public/private key pair']])('Sezzle\'s answer %s is not shown', async (body, words) => {
    await ask('PUT', 'payments/settings/sezzle/sandbox', { fields: { publicKey: 'a', privateKey: 'b' } });
    vi.stubGlobal('fetch', async () => new Response(body));
    try { expect((await ask('POST', 'payments/settings/sezzle/sandbox/verify')).json).toEqual({ ok: false, error: words }); } finally { vi.unstubAllGlobals(); }
  });

  it('a webhook secret typed by hand forgets the endpoint of the earlier setup', async () => {
    await ask('PUT', 'payments/settings/stripe/test', { fields: { webhookSecret: 'whsec_setup' } });
    await pool.query(`UPDATE store_secret SET metadata = '{"webhookEndpointId":"we_1"}'`);
    await ask('PUT', 'payments/settings/stripe/test', { fields: { webhookSecret: 'whsec_typed' } });
    expect(await one('SELECT metadata IS NULL AS v FROM store_secret')).toBe(true);
  });
});
