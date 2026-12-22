/**
 * Rules of the staff account and system routes, through the real app and a disposable database: the order lists come
 * in, the answers of the rate and capacity limits, and what one of two requests at once gets.
 */
import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { afterAll, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { Pool } from 'pg';
import { requireDisposablePostgresUrl } from '../db/test-database-url.js';
import { _resetPoolsForTest, initPools } from '../db/client.js';
import { env } from '../env.js';

const gate = vi.hoisted(() => ({ full: false }));
vi.mock('../auth/password.js', async (orig) => {
  const real = await orig<typeof import('../auth/password.js')>();
  return {
    ...real,
    verifyPasswordBounded: async (p: string, s: string | null) => (gate.full ? 'busy' as const : real.verifyPasswordBounded(p, s)),
    verifyDummyBounded: async (p: string) => (gate.full ? 'busy' as const : real.verifyDummyBounded(p)),
  };
});

import { hashPassword } from '../auth/password.js';
import { createAdminSession } from '../auth/admin-session.js';
import { claimInstallation, hashClaimToken } from '../auth/setup-claim.js';
import { setHubFetchForTests } from '../auth/hub.js';
import { buildHttpApp } from '../app.js';

const DB = process.env.DATABASE_URL ?? env.DATABASE_URL;
requireDisposablePostgresUrl(DB, 'admin-account-rules.db.test.ts');
const owner = new Pool({ connectionString: DB });
_resetPoolsForTest(); initPools({ ...env, DATABASE_URL: env.DATABASE_URL_NONOWNER ?? DB });
const app = buildHttpApp();

const OLDER = 'acc00000-0000-4000-8000-0000000000b2';
const NEWER = 'acc00000-0000-4000-8000-0000000000a1';
const PASSWORD = 'correct horse battery staple rules';
const sha = (v: string) => createHash('sha256').update(v).digest('hex');
const original = { passkeys: env.PASSKEYS_ENABLED };

async function makeCustomer() {
  const email = `c-${randomUUID().slice(0, 8)}@rules.test`;
  await owner.query('INSERT INTO customer(store_id,email,password_hash,email_verified) VALUES($1,$2,$3,true)', [OLDER, email, hash]);
  const r = await call('POST', '/v1/shop/auth/login', undefined, { email, password: PASSWORD }, { 'x-store-slug': 'b-older' });
  return { email, token: ((await r.json()) as { token: string }).token };
}

let ipSeq = Math.floor(Math.random() * 16_000_000);
const freshIp = () => { const n = ++ipSeq; return `10.${(n >> 16) & 255}.${(n >> 8) & 255}.${n & 255}`; };
const call = (method: string, path: string, token?: string, body?: unknown, headers: Record<string, string> = {}, ip = freshIp()) =>
  app.request(path, { method, headers: { ...(token ? { authorization: `Bearer ${token}` } : {}), ...(body === undefined ? {} : { 'content-type': 'application/json' }), ...headers }, body: body === undefined ? undefined : JSON.stringify(body) }, { remoteAddr: ip });
const errCode = async (r: Response) => ((await r.clone().json()) as { error?: { code?: string } }).error?.code;

let hash = '';
async function makeAdmin(o: { stores?: string[]; installation?: boolean; totp?: boolean } = {}) {
  const id = randomUUID(), email = `r-${id.slice(0, 8)}@rules.test`;
  await owner.query('INSERT INTO admin_user(id,email,password_hash,is_installation_admin,totp_secret) VALUES($1,$2,$3,$4,$5)', [id, email, hash, !!o.installation, o.totp ? 'JBSWY3DPEHPK3PXP' : null]);
  for (const st of o.stores ?? [OLDER]) await owner.query("INSERT INTO admin_user_store(admin_user_id,store_id,role) VALUES($1,$2,'owner')", [id, st]);
  return { id, email, token: await createAdminSession(id) };
}
const addPasskey = (adminId: string, id: string, createdAt: string) =>
  owner.query("INSERT INTO admin_passkey_credential(id,admin_user_id,rp_id,credential_id,public_key,device_type,backed_up,label,epoch,created_at) VALUES($1,$2,'localhost',$3,'\\x00','singleDevice',false,'key',0,$4)",
    [id, adminId, `cred-${id.slice(-4)}`, createdAt]);
const stepUp = (token: string) => owner.query('UPDATE "session" SET step_up_at=now(), step_up_epoch=0 WHERE token_hash=$1', [sha(token)]);

async function wipe() {
  await owner.query('DELETE FROM hub_session');
  await owner.query('TRUNCATE store CASCADE');
  await owner.query('DELETE FROM "session"');
  await owner.query('DELETE FROM admin_user');
  await owner.query('DELETE FROM setup_claim_token');
  await owner.query('DELETE FROM rate_limit_attempt');
}
beforeAll(async () => { hash = await hashPassword(PASSWORD); });
beforeEach(async () => {
  gate.full = false;
  env.PASSKEYS_ENABLED = '1';
  await wipe();
  // Inserted newest first, so that no query returns them oldest first by accident.
  await owner.query("INSERT INTO store(id,slug,name,currency,config,created_at) VALUES($1,'a-newer','Newer','USD','{}','2026-02-01')", [NEWER]);
  await owner.query("INSERT INTO store(id,slug,name,currency,config,created_at) VALUES($1,'b-older','Older','USD','{}','2026-01-01')", [OLDER]);
});
afterAll(async () => { env.PASSKEYS_ENABLED = original.passkeys; setHubFetchForTests(null); await wipe(); await owner.end(); });

describe('lists come in one order', () => {
  it('an admin’s stores: oldest first, and the oldest is the default', async () => {
    const a = await makeAdmin({ stores: [NEWER, OLDER] });
    const me = (await (await call('GET', '/v1/admin/me', a.token)).json()) as { stores: Array<{ slug: string }> };
    expect(me.stores.map((s) => s.slug)).toEqual(['b-older', 'a-newer']);
  });

  it('the passkeys offered to a ceremony: by creation time, then id', async () => {
    const a = await makeAdmin();
    await addPasskey(a.id, 'acc00000-0000-4000-8000-00000000c003', '2026-03-01');
    await addPasskey(a.id, 'acc00000-0000-4000-8000-00000000c002', '2026-01-01');
    await addPasskey(a.id, 'acc00000-0000-4000-8000-00000000c001', '2026-01-01');
    const r = await call('POST', '/v1/admin/step-up/passkey/options', a.token, {});
    expect(r.status).toBe(200);
    const { options } = (await r.json()) as { options: { allowCredentials: Array<{ id: string }> } };
    expect(options.allowCredentials.map((c) => c.id)).toEqual(['cred-c001', 'cred-c002', 'cred-c003']);
  });

  it('agent seats: by creation time, then id', async () => {
    const a = await makeAdmin();
    for (const name of ['first', 'second', 'third']) expect((await call('POST', '/v1/admin/agents', a.token, { name })).status).toBe(200);
    await owner.query("UPDATE admin_api_token SET created_at = CASE name WHEN 'third' THEN timestamptz '2026-01-01' WHEN 'second' THEN '2026-02-01' ELSE '2026-03-01' END");
    const { items } = (await (await call('GET', '/v1/admin/agents', a.token)).json()) as { items: Array<{ name: string }> };
    expect(items.map((i) => i.name)).toEqual(['third', 'second', 'first']);
  });

  it('a hub session’s saved accounts: by creation time, then id', async () => {
    const HUB = 'https://hub.example.test';
    const before = { o: env.HUB_ORIGIN, t: env.HUB_TARGETS, k: env.HUB_VAULT_KEYS };
    env.HUB_ORIGIN = HUB;
    env.HUB_TARGETS = JSON.stringify([{ id: 'shop', label: 'Shop', origin: 'https://target.example.test', clientId: 'hub', clientSecret: 's'.repeat(40) }]);
    env.HUB_VAULT_KEYS = `1:${randomBytes(32).toString('base64')}`;
    try {
      const session = await app.request('/v1/hub/session', { method: 'POST', headers: { origin: HUB } }, { remoteAddr: freshIp() });
      const cookie = session.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ');
      const { id: hubSession } = (await owner.query('SELECT id FROM hub_session')).rows[0] as { id: string };
      for (const [n, at] of [['3', '2026-03-01'], ['2', '2026-01-01'], ['1', '2026-01-01']]) {
        await owner.query("INSERT INTO hub_account_slot(id,hub_session_id,target_id,admin_id,admin_email,token_sealed,expires_at,created_at) VALUES($1,$2,'shop',$3,$3,'{}',now()+interval '1 day',$4)",
          [`acc00000-0000-4000-8000-00000000d00${n}`, hubSession, `far-${n}`, at]);
      }
      const r = await app.request('/v1/hub/accounts', { headers: { cookie, origin: HUB } }, { remoteAddr: freshIp() });
      const { accounts } = (await r.json()) as { accounts: Array<{ adminEmail: string }> };
      expect(accounts.map((i) => i.adminEmail)).toEqual(['far-1', 'far-2', 'far-3']);
    } finally {
      env.HUB_ORIGIN = before.o; env.HUB_TARGETS = before.t; env.HUB_VAULT_KEYS = before.k;
    }
  });
});

describe('refused for now says when to come back', () => {
  it('passkey sign-in, both budgets', async () => {
    const options = '198.51.100.7', verify = '198.51.100.8';
    let r = await call('POST', '/v1/admin/passkeys/login/options', undefined, {}, {}, options);
    for (let i = 0; i < 70 && r.status !== 429; i++) r = await call('POST', '/v1/admin/passkeys/login/options', undefined, {}, {}, options);
    expect(r.status).toBe(429);
    expect(Number(r.headers.get('retry-after'))).toBeGreaterThan(0);
    const assertion = { response: { id: 'none', rawId: 'none', type: 'public-key', response: { clientDataJSON: 'e30', authenticatorData: 'AA', signature: 'AA' } } };
    r = await call('POST', '/v1/admin/passkeys/login/verify', undefined, assertion, {}, verify);
    for (let i = 0; i < 40 && r.status !== 429; i++) r = await call('POST', '/v1/admin/passkeys/login/verify', undefined, assertion, {}, verify);
    expect(r.status).toBe(429);
    expect(Number(r.headers.get('retry-after'))).toBeGreaterThan(0);
  });
});

describe('password checks share the bounded gate', () => {
  it('step-up and invite acceptance: a spent budget says when to come back', async () => {
    const plain = await makeAdmin();
    const invited = await makeAdmin({ stores: [] });
    await owner.query("INSERT INTO staff_invite(store_id,email,role,token_hash,expires_at) VALUES($1,$2,'staff',$3,now()+interval '1 day')", [OLDER, invited.email, sha('invite-token')]);
    for (const [path, token, body] of [
      ['/v1/admin/step-up', plain.token, { password: 'not the password' }],
      ['/v1/admin/staff/accept', undefined, { token: 'invite-token', currentPassword: 'not the password' }],
    ] as const) {
      let r = await call('POST', path, token, body);
      for (let i = 0; i < 40 && r.status !== 429; i++) r = await call('POST', path, token, body);
      expect(r.status).toBe(429);
      expect(await r.clone().text()).toContain(`try again in ${r.headers.get('retry-after')}s`);
      expect(await errCode(r)).toBe('RATE_LIMITED');
    }
  });

  it('a full queue is 503 BUSY with Retry-After on every customer check', async () => {
    await owner.query(`UPDATE store SET config = '{"storefrontUrl":"http://localhost:3000"}' WHERE id = $1`, [OLDER]);
    const c = await makeCustomer();
    gate.full = true;
    const checks: Array<[string, string, unknown]> = [
      ['password change', '/v1/shop/account/password', { currentPassword: PASSWORD, newPassword: 'another long passphrase 1' }],
      ['email change', '/v1/shop/auth/request-email-change', { newEmail: 'new@rules.test', password: PASSWORD }],
      ['passkey password grant', '/v1/shop/auth/passkey/grant/password', { password: PASSWORD }],
    ];
    const got: string[] = [];
    for (const [name, path, body] of checks) {
      const r = await call('POST', path, c.token, body, { 'x-store-slug': 'b-older' });
      got.push(`${name} ${r.status} ${await errCode(r)} ${r.headers.get('retry-after')}`);
    }
    expect(got).toEqual(checks.map(([name]) => `${name} 503 BUSY 2`));
  });

  it('a full queue is 503 BUSY with Retry-After on every staff check', async () => {
    const plain = await makeAdmin();
    const totp = await makeAdmin({ totp: true });
    const reviewing = await makeAdmin();
    await owner.query('UPDATE admin_user SET passkey_review_required = true WHERE id = $1', [reviewing.id]);
    const invited = await makeAdmin({ stores: [] });
    await owner.query("INSERT INTO staff_invite(store_id,email,role,token_hash,expires_at) VALUES($1,$2,'staff',$3,now()+interval '1 day')", [OLDER, invited.email, sha('invite-token')]);
    await stepUp(plain.token);
    gate.full = true;
    const checks: Array<[string, string, string | undefined, unknown]> = [
      ['login', '/v1/admin/login', undefined, { email: plain.email, password: PASSWORD }],
      ['login, unknown address', '/v1/admin/login', undefined, { email: 'nobody@rules.test', password: PASSWORD }],
      ['step-up', '/v1/admin/step-up', plain.token, { password: PASSWORD }],
      ['invite', '/v1/admin/staff/accept', undefined, { token: 'invite-token', currentPassword: PASSWORD }],
      ['2fa enable', '/v1/admin/2fa/enable', plain.token, { secret: 'JBSWY3DPEHPK3PXP', code: '000000', password: PASSWORD }],
      ['2fa disable', '/v1/admin/2fa/disable', totp.token, { code: '000000', password: PASSWORD }],
      ['recovery codes', '/v1/admin/2fa/recovery-codes', totp.token, { code: '000000', password: PASSWORD }],
      ['password change', '/v1/admin/password', plain.token, { currentPassword: PASSWORD, newPassword: 'another long passphrase 1' }],
      ['passkey review', '/v1/admin/passkeys/review', reviewing.token, { password: PASSWORD, keep: [] }],
    ];
    const got: string[] = [];
    for (const [name, path, token, body] of checks) {
      await owner.query('DELETE FROM rate_limit_attempt');
      const r = await call('POST', path, token, body);
      got.push(`${name} ${r.status} ${await errCode(r)} ${r.headers.get('retry-after')}`);
    }
    expect(got).toEqual(checks.map(([name]) => `${name} 503 BUSY 2`));
  });
});

describe('with passkeys switched off', () => {
  it('the review route is off like the others, and no review is asked for until they are on again', async () => {
    const a = await makeAdmin();
    await owner.query('UPDATE admin_user SET passkey_review_required = true WHERE id = $1', [a.id]);
    env.PASSKEYS_ENABLED = '0';
    const review = await call('POST', '/v1/admin/passkeys/review', a.token, { password: PASSWORD, keep: [] });
    expect([review.status, await errCode(review)]).toEqual([404, 'FEATURE_DISABLED']);
    expect(await (await call('GET', '/v1/admin/me', a.token)).json()).toMatchObject({ passkeyReviewRequired: false });
    expect((await call('GET', '/v1/admin/2fa', a.token)).status).toBe(200);
    env.PASSKEYS_ENABLED = '1';
    expect(await (await call('GET', '/v1/admin/me', a.token)).json()).toMatchObject({ passkeyReviewRequired: true });
  });
});

describe('a device belongs to the store it registered in last', () => {
  it('moves from the other store, also between operators', async () => {
    const a = await makeAdmin({ stores: [OLDER, NEWER] });
    const b = await makeAdmin({ stores: [OLDER] });
    const device = 'd'.repeat(64);
    const register = (who: { token: string }, store: string) => call('POST', '/v1/admin/devices', who.token, { token: device }, { 'x-store-slug': store });
    const rows = async () => (await owner.query('SELECT store_id, admin_user_id FROM admin_device_token WHERE token = $1', [device])).rows;
    expect((await register(a, 'b-older')).status).toBe(200);
    expect((await register(a, 'a-newer')).status).toBe(200);
    expect(await rows()).toEqual([{ store_id: NEWER, admin_user_id: a.id }]);
    expect((await register(b, 'b-older')).status).toBe(200);
    expect(await rows()).toEqual([{ store_id: OLDER, admin_user_id: b.id }]);
    const [one, two] = await Promise.all([register(a, 'a-newer'), register(b, 'b-older')]);
    expect([one.status, two.status]).toEqual([200, 200]);
    expect(await rows()).toHaveLength(1);
  });
});

describe('two requests at once', () => {
  it('claim links: one claims, the other gets the answer of a used link', async () => {
    await owner.query('TRUNCATE store CASCADE');
    for (const t of ['claim-link-one', 'claim-link-two']) await owner.query("INSERT INTO setup_claim_token(token_hash,expires_at) VALUES($1,now()+interval '1 day')", [hashClaimToken(t)]);
    const out = await Promise.allSettled(['one', 'two'].map((n) => claimInstallation({ token: `claim-link-${n}`, email: `${n}@rules.test`, name: n, password: PASSWORD })));
    expect(out.map((r) => (r.status === 'fulfilled' ? 'claimed' : (r.reason as Error).name)).sort()).toEqual(['InvalidClaimTokenError', 'claimed']);
  });

  it('health canaries: one channel is emitted once a minute', async () => {
    const a = await makeAdmin({ installation: true });
    await owner.query(`UPDATE store SET config = '{"health":{"canary":{"email":"canary@rules.test"}}}' WHERE id = $1`, [OLDER]);
    const emit = () => call('POST', '/v1/admin/system/canary', a.token, { slot: 1, channels: ['email'], kinds: ['password_reset'] }, { 'x-store-slug': 'b-older' });
    const statuses = (await Promise.all([emit(), emit(), emit()])).map((r) => r.status).sort();
    expect(statuses).toEqual([200, 429, 429]);
  });
});

describe('hub: an account that cannot be saved', () => {
  it('has its new session on the target signed out again', async () => {
    const HUB = 'https://hub.example.test', TARGET = 'https://target.example.test';
    const before = { o: env.HUB_ORIGIN, t: env.HUB_TARGETS, k: env.HUB_VAULT_KEYS };
    env.HUB_ORIGIN = HUB;
    env.HUB_TARGETS = JSON.stringify([{ id: 'shop', label: 'Shop', origin: TARGET, clientId: 'hub', clientSecret: 's'.repeat(40) }]);
    env.HUB_VAULT_KEYS = `1:${randomBytes(32).toString('base64')}`;
    const calls: string[] = [];
    setHubFetchForTests(async (input, init) => {
      const u = new URL(String(input));
      calls.push(`${u.pathname} ${new Headers(init?.headers).get('authorization') ?? ''}`.trim());
      if (u.pathname !== '/v1/admin/handoff/token') return new Response('{}', { status: 200 });
      return Response.json({ token: 'target-session-token-0001', tokenType: 'Bearer', expiresInSeconds: 3600, admin: { id: randomUUID(), email: 'far@rules.test' }, issuer: TARGET });
    });
    await owner.query("CREATE OR REPLACE FUNCTION rules_refuse_slot() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'no room'; END $$");
    await owner.query('CREATE TRIGGER rules_refuse_slot BEFORE INSERT ON hub_account_slot FOR EACH ROW EXECUTE FUNCTION rules_refuse_slot()');
    try {
      const session = await app.request('/v1/hub/session', { method: 'POST', headers: { origin: HUB } }, { remoteAddr: freshIp() });
      expect(session.status).toBe(200);
      const jar = session.headers.getSetCookie().map((c) => c.split(';')[0]).join('; ');
      const { csrf } = (await session.json()) as { csrf: string };
      const enrol = await app.request('/v1/hub/enrol', { method: 'POST', headers: { cookie: jar, origin: HUB, 'x-hub-csrf': csrf, 'content-type': 'application/json' }, body: JSON.stringify({ targetId: 'shop' }) }, { remoteAddr: freshIp() });
      const state = new URL(((await enrol.json()) as { redirectTo: string }).redirectTo).searchParams.get('state')!;
      const done = await app.request(`/v1/hub/callback/shop?code=abc&state=${state}&iss=${encodeURIComponent(TARGET)}`, { headers: { cookie: jar } }, { remoteAddr: freshIp() });
      expect(done.headers.get('location') ?? '').not.toContain('enrolled=');
      expect(calls).toContain('/v1/admin/logout Bearer target-session-token-0001');
    } finally {
      await owner.query('DROP TRIGGER rules_refuse_slot ON hub_account_slot');
      await owner.query('DROP FUNCTION rules_refuse_slot()');
      env.HUB_ORIGIN = before.o; env.HUB_TARGETS = before.t; env.HUB_VAULT_KEYS = before.k;
    }
  });
});
