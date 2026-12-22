/** Trials through the real route and database (#503): one per customer and app, whatever else the customer holds, however
 *  many requests arrive together, with a mail that is the store's own. Runs against a *_test database ONLY (TRUNCATEs). */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { sql } from 'drizzle-orm';

const sent = vi.hoisted(() => [] as Array<{ to: string; from?: string; html: string; text: string }>);
vi.mock('../email/mailer.js', async (real) => ({ ...(await real() as object), sendEmail: async (m: (typeof sent)[number]) => { sent.push(m); } }));

import { createApp } from '../app.js';
import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import * as s from '../db/schema.js';
import { invalidateStoreCache } from '../store-context.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'apps.trial.db.test.ts');

const STORE = 'dddddddd-dddd-dddd-dddd-ddddddddd503';
const CUSTOMER = 'dddddddd-dddd-dddd-dddd-ddddddddd504';
const APP = 'trial-503';
const app = createApp();
let peer = 0;

const request = (path: string, body?: unknown, ip = `11.50.3.${++peer}`) => app.request(path, {
  method: 'POST', headers: { 'x-store-slug': APP, ...(body === undefined ? {} : { 'content-type': 'application/json' }) }, ...(body === undefined ? {} : { body: JSON.stringify(body) }),
}, { incoming: { socket: { remoteAddress: ip } } });
const trial = (email: string, ip?: string) => request('/v1/licenses/trial', { app: APP, email }, ip);
const licences = () => withStore(STORE, (tx) => tx.select().from(s.license));
const keyIn = (text: string) => /SR-[A-Z0-9-]+-[0-9A-F]{32}/.exec(text)?.[0];

beforeEach(async () => {
  sent.length = 0;
  await pool.query('TRUNCATE store CASCADE');
  invalidateStoreCache();
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO store (id, slug, name, currency, config) VALUES (${STORE}, ${APP}, 'Trial Shop', 'USD',
      ${JSON.stringify({ storefrontUrl: 'https://trial-shop.example.com', emailFrom: 'hello@trial-shop.example.com', emailTheme: { colors: { button: '#123456' } } })}::jsonb)`);
    await tx.execute(sql`INSERT INTO customer (id, store_id, email) VALUES (${CUSTOMER}, ${STORE}, 'ann@example.com')`);
  });
});
afterAll(async () => { await pool.end(); });

describe('trial', () => {
  it('a customer who holds other admin licences still gets one trial', async () => {
    await withStore(STORE, (tx) => tx.execute(sql`INSERT INTO license (store_id, customer_id, app_key, license_key, source, metadata, created_at)
      SELECT ${STORE}, ${CUSTOMER}, ${APP}, 'COMP-' || i, 'admin', '{"kind":"comp"}'::jsonb, now() - interval '1 year' FROM generate_series(1, 3) i`));
    for (let i = 0; i < 3; i++) expect((await trial('ann@example.com')).status).toBe(200);
    expect(await licences()).toHaveLength(4);
    expect(new Set(sent.map((m) => keyIn(m.text))).size).toBe(1);
  });

  it('the oldest trial decides: once it has ended the customer has used theirs', async () => {
    await withStore(STORE, (tx) => tx.execute(sql`INSERT INTO license (store_id, customer_id, app_key, license_key, source, metadata, expires_at, created_at) VALUES
      (${STORE}, ${CUSTOMER}, ${APP}, 'NEW', 'admin', '{"kind":"trial"}'::jsonb, now() + interval '5 days', now()),
      (${STORE}, ${CUSTOMER}, ${APP}, 'OLD', 'admin', '{"kind":"trial"}'::jsonb, now() - interval '5 days', now() - interval '20 days')`));
    expect((await trial('ann@example.com')).status).toBe(409);
  });

  it.each(['ann@example.com', 'new@example.com'])('requests that arrive together make one trial (%s)', async (email) => {
    const answers = await Promise.all(Array.from({ length: 4 }, () => trial(email)));
    expect(answers.map((r) => r.status)).toEqual([200, 200, 200, 200]);
    expect(await licences()).toHaveLength(1);
  });

  it('the hourly limit holds for requests that arrive together', async () => {
    const answers = await Promise.all(Array.from({ length: 9 }, () => trial('ann@example.com', '11.50.4.1')));
    expect(answers.filter((r) => r.status === 200)).toHaveLength(5);
    expect(answers.filter((r) => r.status === 429)).toHaveLength(4);
  });

  it('the mail has the store\'s sender, links and theme', async () => {
    expect((await trial('ann@example.com')).status).toBe(200);
    expect(sent[0]!.from).toBe('hello@trial-shop.example.com');
    expect(sent[0]!.html).toContain('https://trial-shop.example.com/pricing');
    expect(sent[0]!.html).toContain('#123456');
  });
});

it('activate without a body answers 400', async () => {
  expect((await request(`/v1/apps/${APP}/licenses/activate`)).status).toBe(400);
});

it('of releases published at the same moment the feed always offers the same one, however they are stored', async () => {
  const id = (n: number) => `dddddddd-dddd-4ddd-8ddd-${String(n).padStart(12, '0')}`;
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO license (store_id, app_key, license_key, source) VALUES (${STORE}, ${APP}, 'FEED', 'admin')`);
    for (const n of [2, 3, 1]) await tx.execute(sql`INSERT INTO app_release (id, store_id, app_key, version, channel, manifest, published_at) VALUES (${id(n)}, ${STORE}, ${APP}, ${`1.${n}.0`}, 'stable', ${JSON.stringify({ version: `1.${n}.0` })}::jsonb, '2026-01-01')`);
  });
  const token = ((await (await request('/v1/licenses/activate', { app: APP, licenseKey: 'FEED', deviceId: 'd' })).json()) as { activationToken: string }).activationToken;
  for (const moved of [1, 2, 3]) {
    const res = await app.request('/releases/latest.json', { headers: { 'x-app-key': APP, 'x-viewright-device': 'd', authorization: `Bearer ${token}` } }, { incoming: { socket: { remoteAddress: '11.50.5.1' } } });
    expect([res.status, await res.text()]).toEqual([200, expect.stringContaining('1.3.0')]);
    await withStore(STORE, (tx) => tx.execute(sql`UPDATE app_release SET manifest = manifest WHERE id = ${id(moved)}`)); // stores the row anew
  }
});
