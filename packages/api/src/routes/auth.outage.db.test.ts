/** #506: sign-in regressions, against the whole app where the shared setup matters. */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createHmac, generateKeyPairSync, sign } from 'node:crypto';
process.env.CONTACT_FORM_SECRET = '';
process.env.COOKIE_SECRET = 'synthetic-cookie-secret-of-forty-letters';
const { createApp } = await import('../app.js');
const { pool } = await import('../db/client.js');
const { env } = await import('../env.js');
const { _resetAppleJwksCache } = await import('../auth/apple.js');
const { hashPassword, verifyDummyBounded, verifyPasswordBounded } = await import('../auth/password.js');
const { documentedRoutes, skipsEmptyBody } = await import('../lib/empty-json-body.js');

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'auth.outage.db.test.ts');
const STORE = 'dddddddd-dddd-4ddd-8ddd-000000000506', SLUG = 'outage-store';
const app = createApp();
const send = (path: string, body?: unknown, headers: Record<string, string> = {}) => app.request(path, {
  method: 'POST', headers: { 'x-store-slug': SLUG, ...(body === undefined ? {} : { 'content-type': 'application/json' }), ...headers }, ...(body === undefined ? {} : { body: JSON.stringify(body) }),
});
const wipe = async () => { await pool.query('TRUNCATE store CASCADE'); await pool.query('DELETE FROM session'); };
beforeEach(async () => {
  await wipe(); _resetAppleJwksCache();
  await pool.query(`INSERT INTO store (id, slug, name, currency, config) VALUES ($1, $2, 'S', 'USD', $3::jsonb)`, [STORE, SLUG, JSON.stringify({
    googleClientId: 'g', auth: { appleClientId: 'app' }, loyalty: { enabled: true, signupBonusPoints: 50, signupBonusSince: '2020-01-01T00:00:00Z' } })]);
});
afterEach(() => vi.unstubAllGlobals());
afterAll(wipe);

describe('sign-in', () => {
  it('names the missing fields of an empty request', async () => {
    const res = await send('/v1/shop/auth/login');
    expect(res.status).toBe(400);
    expect(JSON.parse(((await res.json()) as any).error.message).map((i: any) => i.path[0])).toEqual(['email', 'password']);
    expect((await send('/v1/shop/cart')).status).toBeLessThan(300);
  });

  it('answers no documented JSON mutation with 500 for an empty request', async () => {
    const routes = documentedRoutes(app).filter(skipsEmptyBody);
    expect(routes.length).toBeGreaterThan(100);
    const broken: string[] = [];
    for (const r of routes) {
      const path = r.path.replaceAll(/{(\w+)}/g, STORE);
      const res = await app.request(path, { method: r.method.toUpperCase(), headers: { 'x-store-slug': SLUG, authorization: 'Bearer none' } });
      if (res.status === 500) broken.push(`${r.method} ${r.path}`);
    }
    expect(broken).toEqual([]);
  }, 120_000);

  it('calls an unreadable or failing Google an outage, and a refused token a refusal', async () => {
    const google = async (reply: () => Promise<Response>) => {
      vi.stubGlobal('fetch', vi.fn(reply));
      const res = await send('/v1/shop/auth/google', { credential: 'x'.repeat(30) });
      return [res.status, ((await res.json()) as any).error.code];
    };
    const down = [502, 'UPSTREAM_UNAVAILABLE'];
    expect(await google(async () => new Response('<html>'))).toEqual(down);
    expect(await google(async () => new Response('{}', { status: 503 }))).toEqual(down);
    expect(await google(async () => { throw new TypeError('fetch failed'); })).toEqual(down);
    expect(await google(async () => new Response('{}', { status: 400 }))).toEqual([401, 'GOOGLE_TOKEN_INVALID']);
  });

  it('grants the signup bonus on a first Apple sign-in, once', async () => {
    const { privateKey, publicKey } = generateKeyPairSync('rsa', { modulusLength: 2048 });
    vi.stubGlobal('fetch', vi.fn(async () => Response.json({ keys: [{ ...publicKey.export({ format: 'jwk' }), kid: 'k', use: 'sig', alg: 'RS256' }] })));
    const b = (o: object) => Buffer.from(JSON.stringify(o)).toString('base64url');
    const input = `${b({ alg: 'RS256', kid: 'k' })}.${b({ iss: 'https://appleid.apple.com', aud: 'app', sub: 's1', email: 'a@icloud.com', email_verified: true, exp: Math.floor(Date.now() / 1000) + 600 })}`;
    const identityToken = `${input}.${sign('RSA-SHA256', Buffer.from(input), privateKey).toString('base64url')}`;
    for (let i = 0; i < 2; i++) expect((await send('/v1/shop/auth/apple', { identityToken })).status).toBe(200);
    expect((await pool.query('SELECT kind, points FROM loyalty_ledger')).rows).toEqual([{ kind: 'bonus', points: 50 }]);
  });

  it('hashes for an unknown address too, behind the same gate', async () => {
    expect(await verifyDummyBounded('x')).toBe(false);
    const stored = await hashPassword('p');
    const flood = Array.from({ length: 68 }, () => verifyPasswordBounded('x', stored)); // fills the gate and its queue
    const res = await send('/v1/shop/auth/login', { email: 'nobody@acct.test', password: 'x' });
    expect([res.status, res.headers.get('retry-after')]).toEqual([503, '2']);
    await Promise.all(flood);
    expect((await send('/v1/shop/auth/login', { email: 'nobody@acct.test', password: 'x' })).status).toBe(401);
  });

  it('never signs contact links with an empty CONTACT_FORM_SECRET', async () => {
    const link = (key: string) => {
      const ts = Date.now(), sig = createHmac('sha256', key).update(`${STORE}:${ts}`).digest('hex');
      return app.request(`/v1/shop/contact/confirm?id=${STORE}&ts=${ts}&sig=${sig}`, { headers: { 'x-store-slug': SLUG } });
    };
    expect((await link('')).status).toBe(403);
    expect((await link('synthetic-cookie-secret-of-forty-letters')).status).toBe(200);
  });
});
