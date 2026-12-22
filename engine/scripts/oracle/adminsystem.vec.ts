/** Generator for internal/adminsystem: the installation side of the admin (checklist, step-up, recovery kit, canary, build and
 *  configuration reports, the first-run claim, devices, the saved-account hub), requested by every kind of staff over two shops.
 *  FUZZ_OFF=1 makes the second corpus: no hub, no push, and the server's configuration holds the payment accounts and the mail relay.
 *  Not compared here: the body of effective-config, which a stub answers on both sides (it depends on the process;
 *  adminsystem-effective.vec.ts compares it on its own). */
import { expect, test, vi } from 'vitest';

const off = vi.hoisted(() => {
  const off = !!process.env.FUZZ_OFF, seed = Number(process.env.FUZZ_SEED ?? 1);
  const store = (n: number) => { const base = (seed * 1000 + n + 3 * 0x40000000).toString(16).padStart(8, '0'); return `ada00001-${base.slice(0, 4)}-4000-8000-${base.slice(4)}00000001`; };
  Object.assign(process.env, { RECOVERY_KIT_ID: 'kit-synthetic', SELLRIGHT_MASTER_KEY: 'k'.repeat(43) });
  if (off) {
    const accounts = Array.from({ length: Number(process.env.FUZZ_N ?? 6) }, (_, n) => [{ accountId: 'main', storeId: store(n), method: 'nmi', mode: 'live', securityKey: 'synthetic' }]).flat();
    Object.assign(process.env, { SMTP_HOST: 'relay.example.com', STRIPE_SECRET_KEY_LIVE: 'sk_live_managed0002', GATEWAY_ACCOUNTS_JSON: JSON.stringify(accounts) });
  } else {
    const key = Buffer.alloc(32, 7).toString('base64'), key2 = Buffer.alloc(32, 9).toString('base64');
    Object.assign(process.env, { JOBS_PUSH_ENABLED: '1', HUB_ORIGIN: 'https://hub.example.com', HUB_VAULT_KEYS: `1:${key},2:${key2}`,
      HUB_TARGETS: JSON.stringify([{ id: 'target-one', label: 'Target One', origin: 'https://one.example.com', clientId: 'client-one', clientSecret: 's'.repeat(40) }, { id: 'target-two', label: ' Two ', origin: 'https://two.example.com', clientId: 'client-two', clientSecret: 't'.repeat(40) }]) });
  }
  return off;
});

import { buildHttpApp } from '../src/app.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../src/auth/rate-limit-backend.js';
import { hashPassword } from '../src/auth/password.js';
import { sealTotpSecret } from '../src/auth/totp-secret.js';
import { seal } from '../src/auth/hub-vault.js';
import { parseHubVaultKeys } from '../src/auth/hub-config.js';
import { setHubFetchForTests } from '../src/auth/hub.js';
import { _setPurgeRetryPolicyForTest } from '../src/cache/purge-hook.js';
import { askProvider, calls, chance, generate, insert, int, json, net, pick, provider, sha, stubFetch, texts, type Send } from './admincatalog-lib.vec.js';

vi.mock('node:dns/promises', async (real) => ({ ...(await real<object>()), lookup: async (host: string) => {
  if (host.startsWith('missing.')) throw new Error('ENOTFOUND');
  return [{ address: host.startsWith('inside.') ? '10.0.0.7' : '93.184.216.34', family: 4 }];
} }));
vi.mock('../src/store-context.js', async (real) => { const m = await real<any>(); return { ...m, broadcastStoreCacheInvalidation: async (slug: string) => { calls.push(['store', slug]); await m.broadcastStoreCacheInvalidation(slug); } }; });
vi.mock('../src/sdk/effective-config.js', () => ({ CONFIG_SCHEMA_VERSION: 'config/v1', projectEffectiveConfig: async ({ store }: any) => ({ schema: 'config/v1', store: { slug: store.slug }, intended: {}, deployment: {} }) }));

/** What a run cannot share with another: the values the engines make up, hidden alike here and in the Go test. Twin: masked() in adminsystem_test.go. */
const HIDE: [RegExp, string][] = [
  [/(sr_hub=)[A-Za-z0-9_-]{43}/g, '$1<hub>'], [/(sr_hub_csrf=)[0-9a-f]{32}/g, '$1<csrf>'], [/(sr_admin=)[0-9a-f]{64}/g, '$1<session>'], [/(sr_csrf=)[0-9a-f]{32}/g, '$1<csrf>'],
  [/("(?:csrf|csrfToken)":")[0-9a-f]{32}"/g, '$1<csrf>"'], [/("token":")[0-9a-f]{64}"/g, '$1<session>"'], [/store-[0-9a-f]{8}\b/g, 'store-<r>'],
  [/(enrolled=)[0-9a-f-]{36}/g, '$1<id>'], [/(state=)[A-Za-z0-9_-]{43}/g, '$1<state>'], [/(code_challenge=)[A-Za-z0-9_-]{43}/g, '$1<challenge>'],
  [/(try again in )\d+s/g, '$1<n>s'], [/TRY_AGAIN_IN_\d+S/g, 'TRY_AGAIN_IN_<N>S'], [/("retryAfterSeconds":)\d+/g, '$1<n>'],
  [/("codeVerifier":")[A-Za-z0-9_-]{64}"/g, '$1<verifier>"'],
];
const hide = (s: string) => HIDE.reduce((t, [re, to]) => t.replace(re, to), s);
function masked(app: { request(p: string, i: RequestInit): Response | Promise<Response> }) {
  return { async request(p: string, i: RequestInit) {
    const res = await app.request(p, i), body = hide(await res.text()), headers = new Headers();
    for (const [k, v] of res.headers.entries()) if (k !== 'set-cookie') headers.set(k, hide(v));
    const cookies = res.headers.getSetCookie();
    if (cookies.length) headers.set('set-cookie', cookies.map(hide).join(', '));
    if (res.status === 429) { headers.set('x-had-retry-after', headers.has('retry-after') ? 'yes' : 'no'); headers.set('retry-after', '<n>'); }
    return new Response([204, 304].includes(res.status) || body === '' ? null : body, { status: res.status, headers });
  } };
}

test('adminsystem', async () => {
  stubFetch(); _setPurgeRetryPolicyForTest({ backoffBaseMs: 1 });
  setHubFetchForTests(async (url: any, init: any) => askProvider(hide(String(url)), { ...init, body: init?.body == null ? init?.body : hide(init.body instanceof ArrayBuffer ? Buffer.from(init.body).toString('utf8') : String(init.body)) }));
  const app = masked(buildHttpApp()), password = 'correct horse battery', passwordHash = await hashPassword(password);
  const keys = parseHubVaultKeys(process.env.HUB_VAULT_KEYS);
  await generate('adminsystem', 6, app, () => _setRateLimitBackendForTest(createMemoryRateLimitBackend()), async (w, seed, ask, note) => {
    if (off) note({ managed: process.env.GATEWAY_ACCOUNTS_JSON });
    const claimWorld = w.n % 3 === 2, base = w.slugA.slice(4, 12), sql = [...w.sql], shops = [w.a, w.b], secret = 'synthetic-secret-30c';
    const b32 = (s: string) => { let bits = ''; for (const c of Buffer.from(s)) bits += c.toString(2).padStart(8, '0'); return bits.match(/.{5}/g)!.map((x) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'[parseInt(x, 2)]).join(''); };
    sql.push('UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin', `UPDATE store SET config = config - 'hostnames' WHERE slug LIKE 'adm-%'`);
    // The two shops: settings that decide the checklist and the canary.
    const canary = pick<object>([{ health: { canary: { webhookUrl: 'https://hook.example.com/canary', pushToken: 'push-token-0' } } }, { health: { canary: { webhookUrl: 'https://hook.example.com/canary', pushToken: 'push-token-0', pushEnvironment: 'sandbox' } } }, {}, { health: { canary: { webhookUrl: 'https://hook.example.com/canary', pushToken: 'push-token-1', pushEnvironment: 'sandbox' } } }, { health: { canary: { webhookUrl: 'http://inside.example.com/x', pushToken: ' ' } } },
      { health: { canary: { webhookUrl: 'https://hook.example.com/canary', pushToken: 'push-token-2' } } }, { health: { canary: { email: 'bad', webhookUrl: 5 } } },
      { health: { canary: { email: ' canary@example.com ', webhookUrl: 'https://hook.example.com/canary' } } }, { health: { canary: { email: 'canary@example.com' } }, storefrontUrl: ' https://shop-a.example.com/ ', emailFrom: 'Shop <shop@example.com>' },
      { health: { canary: { email: 'canary@example.com' } }, fromEmail: 'old@example.com', storefrontUrl: 'ftp://nope', theme: { logoUrl: 'https://cdn.example.com/l.png', footerText: 'A & <B>', colors: { button: '#123456' } } }]);
    for (const [i, store] of shops.entries()) {
      const config = { ...pick<object>([{}, { payments: { stripe: { live: { verifiedAt: '2024-01-01T00:00:00.000Z' } } } }, { payments: { sezzle: { production: { verifiedAt: 'x' } }, nmi: { live: { verifiedAt: '' } } } }, { payments: 'x' }]),
        ...pick<object>([{}, { email: { verifiedAt: '2024-01-01T00:00:00.000Z' } }, { email: null }]), ...pick<object>([{}, { hostnames: ['shop.example.com'] }, { hostnames: [] }, { hostnames: 'x' }]),
        ...pick<object>([{}, { checklist: { offsiteBackupConfirmed: true } }, { checklist: { offsiteBackupConfirmed: false, other: 1 } }, { checklist: 5 }]), ...(i === 0 ? canary : {}),
        ...(off ? { paymentAccounts: pick([{}, { nmi: 'main' }, { nmi: 'gone' }]) } : {}) };
      sql.push(`UPDATE store SET config = '${JSON.stringify(config).replaceAll("'", "''")}', tax_rate = ${pick([0, 875])} WHERE id = '${store}'`);
      if (chance(0.5)) sql.push(insert('product', { id: w.id('31', i), store_id: store, slug: `p${i}`, name: 'P', status: pick(['active', 'draft']) }));
      if (chance(0.5)) sql.push(insert('shipping_method', { id: w.id('32', i), store_id: store, code: 'c', name: 'S', calculator: json({ flat: 1 }) }));
    }
    // People with a password, a second factor, a session of every age.
    const stamp = (cookie: string) => ({ cookie: `sr_admin=${cookie}; sr_csrf=c5`, 'x-csrf-token': 'c5' });
    const person = (n: number, name: string, o: object = {}, roles: [string, string][] = [[w.a, 'owner']]) => {
      const id = w.id('30', n); sql.push(insert('admin_user', { id, email: `${name}-${base}@example.com`, password_hash: passwordHash, created_at: w.time(), ...o }));
      for (const [s, role] of roles) sql.push(insert('admin_user_store', { admin_user_id: id, store_id: s, role }));
      return id;
    };
    const session = (n: number, adminId: string, name: string, o: object = {}) => { sql.push(insert('session', { id: w.id('33', n), admin_user_id: adminId, token_hash: sha(`synthetic-${base}-${name}`), expires_at: '2099-01-01', ...o })); w.who[name] = stamp(`synthetic-${base}-${name}`); };
    const inst = person(1, 'inst', { totp_secret: undefined, is_installation_admin: true, recovery_kit_downloaded_at: pick([null, '2024-01-01']) });
    sql.push(`UPDATE admin_user SET totp_secret = ${chance(0.5) ? `'${sealTotpSecret(inst, b32(secret))}'` : 'NULL'} WHERE id = '${inst}'`);
    const plain = person(2, 'plain'), passkeyOnly = person(3, 'passkeyOnly', {}, [[w.a, 'manager']]), epoched = person(4, 'epoched', { is_installation_admin: false, security_epoch: 3 });
    sql.push(insert('admin_recovery_code', { id: w.id('34', 1), admin_user_id: inst, code_hash: sha('sellright-recovery:abcdefghijklmnop') }), insert('admin_recovery_code', { id: w.id('34', 2), admin_user_id: passkeyOnly, code_hash: sha('sellright-recovery:qrstuvwxyz234567') }),
      insert('admin_recovery_code', { id: w.id('34', 3), admin_user_id: inst, code_hash: sha('sellright-recovery:usedusedusedused'), used_at: '2024-01-01' }),
      insert('admin_passkey_credential', { admin_user_id: passkeyOnly, rp_id: 'x.example', credential_id: `cred-${base}`, public_key: Buffer.from('k'), device_type: 'singleDevice', backed_up: false, label: 'Key', epoch: 0 }));
    const fresh = 'now()', stale = "now() - interval '10 minutes'";
    // insert() quotes values; steps are set with SQL after the rows exist.
    for (const [n, id, name, step, epoch] of [[1, inst, 'inst', null, null], [2, inst, 'instStep', fresh, 0], [3, inst, 'instStale', fresh, 7], [4, inst, 'instOld', stale, 0], [5, plain, 'plain', null, null], [6, plain, 'plainStep', fresh, 0],
      [7, passkeyOnly, 'passkeyOnly', null, null], [8, passkeyOnly, 'passkeyStep', fresh, 0], [9, epoched, 'epoched', fresh, 3], [10, w.id('2', 1), 'expired', null, null]] as const) {
      session(10 + n, id, name, n === 10 ? { expires_at: '2020-01-01' } : {});
      if (step) sql.push(`UPDATE session SET step_up_at = ${step}, step_up_epoch = ${epoch} WHERE id = '${w.id('33', 10 + n)}'`);
    }
    if (chance(0.4)) sql.push(`UPDATE admin_user SET is_installation_admin = false WHERE id = '${inst}'`, `UPDATE admin_user SET is_installation_admin = true WHERE id = '${pick([w.id('2', 1), w.id('2', 6), plain])}'`);
    // Devices.
    sql.push(insert('admin_device_token', { id: w.id('35', 1), admin_user_id: w.id('2', 1), store_id: w.a, token: `device-${base}-owner-0123456789abcdef0123`, session_id: w.id('3', 1) }), insert('admin_device_token', { id: w.id('35', 2), admin_user_id: w.id('2', 2), store_id: w.a, token: `device-${base}-manager-0123456789abcdef01` }));
    // The hub: a hub session of this browser, one saved account sealed with each key, an enrolment per target.
    const cfgKeys = keys, verifier = 'v'.repeat(64), hubToken = `hubtoken-${base}`.padEnd(43, 'x'), hubCsrf = base.padEnd(32, '0').slice(0, 32);
    const sealed = (plain: string, aad: string, key = cfgKeys.length - 1) => ({ ...seal([cfgKeys[key]!], plain, aad) });
    const hubId = w.id('36', 1), slotA = w.id('37', 1), slotB = w.id('37', 2), slotC = w.id('37', 3), otherHub = w.id('36', 2);
    const stateOf = (n: string) => `state-${base}-${n}`.padEnd(43, 's');
    if (!off) {
      sql.push(insert('hub_session', { id: hubId, token_hash: sha(hubToken), expires_at: '2099-01-01' }), insert('hub_session', { id: otherHub, token_hash: sha('other' + hubToken), expires_at: '2099-01-01' }));
      sql.push(insert('hub_account_slot', { id: slotA, hub_session_id: hubId, target_id: 'target-one', admin_id: 'adm-1', admin_email: 'a@one.example', token_sealed: json(sealed(`bearer-a-${base}-xxxxxxxxxxxxxxxx`, `slot|${slotA}|${hubId}|target-one`, 0)), expires_at: '2099-01-01' }),
        insert('hub_account_slot', { id: slotB, hub_session_id: hubId, target_id: 'target-two', admin_id: 'adm-2', admin_email: 'b@two.example', token_sealed: json(sealed(`bearer-b-${base}-xxxxxxxxxxxxxxxx`, `slot|${slotB}|${hubId}|target-two`)), expires_at: '2099-01-01', last_used_at: '2024-01-01' }),
        insert('hub_account_slot', { id: slotC, hub_session_id: hubId, target_id: 'target-gone', admin_id: 'adm-3', admin_email: 'c@gone.example', token_sealed: json(sealed('zzzzzzzzzzzzzzzzzz', `slot|${slotC}|${hubId}|target-gone`)), expires_at: '2099-01-01' }),
        insert('hub_account_slot', { id: w.id('37', 4), hub_session_id: hubId, target_id: 'target-one', admin_id: 'adm-4', admin_email: 'copied@one.example', token_sealed: json(sealed('copied-token-xxxxxxxxxxxxxxxx', `slot|${slotA}|${hubId}|target-one`)), expires_at: '2099-01-01' }),
        insert('hub_account_slot', { id: w.id('37', 5), hub_session_id: hubId, target_id: 'target-two', admin_id: 'adm-5', admin_email: 'old@two.example', token_sealed: json(sealed('old-token-xxxxxxxxxxxxxxxxxxx', `slot|${w.id('37', 5)}|${hubId}|target-two`)), expires_at: '2020-01-01' }),
        insert('hub_account_slot', { id: w.id('37', 6), hub_session_id: otherHub, target_id: 'target-one', admin_id: 'adm-6', admin_email: 'other@one.example', token_sealed: json(sealed('other-token-xxxxxxxxxxxxxxxxxx', `slot|${w.id('37', 6)}|${otherHub}|target-one`)), expires_at: '2099-01-01' }));
      for (const [n, target, life] of [['one', 'target-one', '2099-01-01'], ['two', 'target-two', '2099-01-01'], ['dead', 'target-one', '2020-01-01']] as const) {
        const hash = sha(stateOf(n));
        sql.push(insert('hub_enrolment', { state_hash: hash, hub_session_id: hubId, target_id: target, verifier_sealed: json(sealed(verifier, `enrol|${hash}|${hubId}|${target}`)), expires_at: life }));
      }
      w.who.hub = { cookie: `sr_hub=${hubToken}; sr_hub_csrf=${hubCsrf}`, origin: 'https://hub.example.com', 'x-hub-csrf': hubCsrf };
      w.who.hubNoCsrf = { cookie: `sr_hub=${hubToken}; sr_hub_csrf=${hubCsrf}`, origin: 'https://hub.example.com' };
      w.who.hubForeign = { cookie: `sr_hub=${hubToken}; sr_hub_csrf=${hubCsrf}`, origin: 'https://evil.example.com', 'x-hub-csrf': hubCsrf };
      w.who.hubNoSession = { cookie: `sr_hub_csrf=${hubCsrf}`, origin: 'https://hub.example.com', 'x-hub-csrf': hubCsrf };
      w.who.hubBrowser = { origin: 'https://hub.example.com' };
    }
    // The first-run claim: an install with no admin at all and three claim links.
    const claimTokens = ['claim-valid', 'claim-other', 'claim-expired', 'claim-used'];
    if (claimWorld) {
      sql.push(`UPDATE store SET slug = 'zz-' || slug WHERE id NOT IN ('${w.a}', '${w.b}') AND slug LIKE 'adm-%'`, 'DELETE FROM admin_device_token', 'DELETE FROM session', 'DELETE FROM admin_api_token', 'DELETE FROM admin_user_store', 'DELETE FROM admin_recovery_code', 'DELETE FROM admin_passkey_credential', 'DELETE FROM admin_user',
        'DELETE FROM setup_claim_token');
      for (const [i, t] of claimTokens.entries()) sql.push(insert('setup_claim_token', { id: w.id('38', i), token_hash: sha(t), expires_at: t === 'claim-expired' ? '2020-01-01' : '2099-01-01', used_at: t === 'claim-used' ? '2024-01-01' : null }));
    }
    await seed(sql);

    const who = () => pick(['owner', 'owner', 'manager', 'staff', 'reader', 'both', 'other', 'agent', 'nobody', 'forged', 'expired', 'inst', 'instStep', 'plain']);
    const instWho = () => pick(['inst', 'instStep', 'instStep', 'instStep', 'instStep', 'instStale', 'instOld', 'plain', 'plainStep', 'passkeyOnly', 'epoched', 'owner', 'agent', 'nobody', 'expired', 'forged', 'reader']);
    const code = () => pick<string | undefined>([undefined, undefined, `{{totp:${secret}}}`, 'ABCD-efgh ijkl-mnop', 'abcdefghijklmnop', 'usedusedusedused', 'qrst-uvwx-yz23-4567', '123456', ' ', '000000']);
    const hub = ['hub', 'hub', 'hub', 'hub', 'hub', 'hub', 'hubNoCsrf', 'hubForeign', 'hubNoSession', 'hubBrowser', 'nobody'];
    const slotIds = [slotA, slotB, slotC, w.id('37', 4), w.id('37', 5), w.id('37', 6), w.id('ff', 1), 'nonsense'];
    const answers = () => {
      const J = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v) });
      provider.answer = ({ host, method, path }) => {
        if (path === '/v1/admin/handoff/token') return pick([J({ token: `redeemed-${base}-xxxxxxxxxxxxxx`, tokenType: 'Bearer', expiresInSeconds: 3600, admin: { id: pick(['adm-1', 'adm-new']), email: 'redeemed@example.com' }, issuer: `https://${host}` }),
          J({ token: 'short', tokenType: 'Bearer', expiresInSeconds: 3600, admin: { id: 'a', email: 'e' }, issuer: `https://${host}` }), J({ token: `redeemed-${base}-xxxxxxxxxxxxxx`, tokenType: 'Bearer', expiresInSeconds: 60, admin: { id: 'adm-x', email: 'x@example.com' }, issuer: 'https://evil.example.com' }),
          J({ error: 1 }, 400), { status: 200, body: 'not json' }, J({ token: `redeemed-${base}-xxxxxxxxxxxxxx`, tokenType: 'Bearer', expiresInSeconds: 1.5, admin: { id: 'a', email: 'e' }, issuer: `https://${host}` })]);
        if (path === '/v1/admin/logout') return J({ ok: true }, pick([200, 200, 500]));
        return pick([J({ items: [1, 2] }), J({ ok: true }), J({}, 401), J({ error: 'x' }, 404), J({ done: true }, 201), { status: 302, body: '' }, J({ big: 1 }, 503)]);
      };
    };
    answers();

    // Every route once as every kind of caller. The bodies and ids change nothing for a caller who is let in.
    const matrix: Send[] = [
      { m: 'POST', p: '/v1/admin/step-up', body: { password: 'wrong' } },
      { m: 'GET', p: '/v1/admin/system/recovery-kit' },
      { m: 'GET', p: '/v1/admin/system/build-info' },
      { m: 'GET', p: '/v1/admin/system/effective-config' },
      { m: 'POST', p: '/v1/admin/system/canary', body: { slot: 1, channels: [] } },
      { m: 'POST', p: '/v1/admin/system/canary', body: { slot: 1, channels: ['webhook'] } },
      { m: 'POST', p: '/v1/hub/session', h: { origin: 'https://hub.example.com' } },
      { m: 'GET', p: '/v1/hub/accounts' },
      { m: 'POST', p: '/v1/hub/enrol', body: { targetId: 'target-one' }, h: { origin: 'https://hub.example.com' } },
      { m: 'GET', p: '/v1/hub/callback/target-one' },
      { m: 'DELETE', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001', h: { origin: 'https://hub.example.com' } },
      { m: 'POST', p: '/v1/hub/signout', h: { origin: 'https://hub.example.com' } },
      { m: 'GET', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001/admin/orders' },
      { m: 'POST', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001/admin/orders', body: {}, h: { origin: 'https://hub.example.com' } },
      { m: 'PUT', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001/admin/orders', body: {}, h: { origin: 'https://hub.example.com' } },
      { m: 'PATCH', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001/admin/orders', body: {}, h: { origin: 'https://hub.example.com' } },
      { m: 'DELETE', p: '/v1/hub/accounts/ada000ff-0000-4000-8000-000000000001/admin/orders', h: { origin: 'https://hub.example.com' } },
    ];
    for (const as of ['owner', 'manager', 'staff', 'reader', 'other', 'agent', 'expired', 'nobody']) for (const s of matrix) await ask({ ...s, who: as });
    const claimPaths: (() => Send)[] = [
      () => ({ m: 'GET', p: '/v1/setup/status', who: 'nobody' }),
      () => ({ m: 'POST', p: '/v1/setup/claim', who: 'nobody', body: { token: pick(claimTokens), email: pick([`Claim-${base}@Example.com `, `claim-${base}@example.com`, 'bad']), name: pick(['Pat', ' Pat ', ' ', '', 'x'.repeat(201)]), password: pick([password, 'short', 'long enough password']) } }),
      () => ({ m: 'POST', p: '/v1/setup/claim', who: 'nobody', body: pick<unknown>([{}, { token: 'x' }, { token: 'claim-valid', email: `claim-${base}@example.com`, name: 'Pat', password }, null, []]) }),
    ];
    const some: (() => Send)[] = [
      () => ({ m: 'GET', p: '/v1/setup/status', who: who() }), () => ({ m: 'POST', p: '/v1/setup/claim', who: who(), body: { token: pick(claimTokens), email: `x-${base}@example.com`, name: 'N', password } }),
      () => ({ m: 'GET', p: '/v1/admin/system/checklist', who: who() }),
      () => ({ m: 'PATCH', p: '/v1/admin/system/checklist/offsite-backup-confirmed', who: who(), body: pick<unknown>([{ confirmed: true }, { confirmed: false }, { confirmed: 'yes' }, {}]) }),
      () => ({ m: 'POST', p: '/v1/admin/step-up', who: instWho(), body: pick<unknown>([{ password, totp: code() }, { password: 'wrong', totp: code() }, { password }, { password: '' }, { totp: code() }, {}]) }),
      () => ({ m: 'GET', p: '/v1/admin/system/recovery-kit', who: instWho() }),
      () => ({ m: 'POST', p: '/v1/admin/system/canary', who: instWho(), body: pick<unknown>([{ slot: int(0, 3), channels: pick([['webhook'], ['push'], ['webhook', 'push'], ['push', 'webhook']]) }, { slot: 1, channels: ['email'], kinds: pick([['password_reset'], ['order_confirmation', 'trial_license_key']]) },
        { slot: 2, channels: ['webhook', 'webhook'] }, { slot: 3, channels: ['push'], kinds: ['password_reset'] }, { slot: -1, channels: ['push'] }, { slot: 1.5, channels: ['push'] }, { slot: 1, channels: [] }, { slot: 1, channels: ['sms'] }, { channels: ['push'] }]) }),
      () => ({ m: 'GET', p: '/v1/admin/system/build-info', who: instWho() }), () => ({ m: 'GET', p: '/v1/admin/system/effective-config', who: instWho() }),
      () => ({ m: 'POST', p: '/v1/admin/devices', who: who(), body: pick<unknown>([{ token: `device-${base}-new-0123456789abcdef0123456789` }, { token: `device-${base}-owner-0123456789abcdef0123`, kind: 'live_activity', environment: 'sandbox', topics: ['*', 'x'] }, { token: 'short' }, { token: `device-${base}-new-0123456789abcdef0123456789`, topics: [] }, { token: `device-${base}-new-0123456789abcdef0123456789`, kind: 'x' }, {}]) }),
      () => ({ m: 'DELETE', p: `/v1/admin/devices/${pick([`device-${base}-owner-0123456789abcdef0123`, `device-${base}-manager-0123456789abcdef01`, 'unknown', 'a%20b'])}`, who: who() }),
      ...(off ? [] : [
        () => ({ m: 'POST', p: '/v1/hub/session', who: pick(hub) }), () => ({ m: 'GET', p: '/v1/hub/accounts', who: pick(hub), tied: true }),
        () => ({ m: 'POST', p: '/v1/hub/enrol', who: pick(hub), body: { targetId: pick(['target-one', 'target-two', 'nope', '', 'x'.repeat(65)]) } }),
        () => ({ m: 'GET', p: `/v1/hub/callback/${pick(['target-one', 'target-two', 'target-gone'])}?code=${pick(['code-1', 'x'.repeat(129), ''])}&state=${stateOf(pick(['one', 'two', 'dead', 'none']))}&iss=${pick(['https://one.example.com', 'https://two.example.com', 'https://evil.example.com'])}`, who: pick(hub) }),
        () => ({ m: 'GET', p: `/v1/hub/callback/${pick(['target-one', 'target-two'])}`, who: pick(hub) }),
        () => ({ m: 'DELETE', p: `/v1/hub/accounts/${pick(slotIds)}`, who: pick(hub) }), () => ({ m: 'POST', p: '/v1/hub/signout', who: pick(hub) }),
        () => { const m = pick(['GET', 'GET', 'POST', 'PUT', 'PATCH', 'DELETE']); return { m, p: `/v1/hub/accounts/${pick(slotIds)}/admin/${pick(['orders', 'orders/123?x=1&y=2', 'a/b/c', 'handoff/token', 'login', 'Passkeys/x', '2fa', 'staff/accept', '../x', 'a//b', 'a%2Fb', '.', 'orders/', 'x'.repeat(201)])}`, who: pick(hub), body: m !== 'GET' && chance(0.5) ? { a: 1 } : undefined, h: pick([{}, { 'x-store-slug': 'shop-a', 'idempotency-key': 'k-1' }, { 'x-store-slug': 'BAD SLUG', 'idempotency-key': 'k 1' }]) }; },
      ]),
      () => ({ m: 'POST', p: '/v1/hub/session', who: 'nobody' }), () => ({ m: 'GET', p: '/v1/hub/accounts', who: 'nobody' }), () => ({ m: 'GET', p: `/v1/hub/accounts/${slotA}/admin/orders`, who: 'nobody' }),
    ];
    const steps = claimWorld ? 24 : 150;
    for (let i = 0; i < steps; i++) { const s = pick(claimWorld && chance(0.7) ? claimPaths : some)(); await ask({ ...s, who: s.who ?? who() }); }
    // What the random requests seldom reach: a canary that is accepted, then refused for its rate, and a relay that works.
    await seed([`UPDATE store SET config = jsonb_set(coalesce(config, '{}'), '{health}', '{"canary":{"webhookUrl":"https://hook.example.com/canary","pushToken":"push-final"}}') WHERE id = '${w.a}'`,
      'UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin', `UPDATE admin_user SET is_installation_admin = true WHERE id = '${inst}'`,
      `UPDATE session SET step_up_at = now(), step_up_epoch = 0 WHERE admin_user_id = '${inst}'`]);
    await seed([`UPDATE store SET config = jsonb_set(config, '{health,canary,email}', '"final@example.com"') WHERE id = '${w.a}'`]);
    await ask({ m: 'POST', p: '/v1/admin/system/canary', who: 'inst', body: { slot: 9, channels: ['email'] } });
    await ask({ m: 'POST', p: '/v1/admin/system/canary', who: 'inst', body: { slot: 9, channels: ['email', 'webhook'] } });
    // The other shop has its own minute: two of the four mails there, then the same request again.
    await seed([`UPDATE store SET config = jsonb_set(coalesce(config, '{}'), '{health}', '{"canary":{"email":"other@example.com"}}') WHERE id = '${w.b}'`,
      `INSERT INTO admin_user_store (admin_user_id, store_id, role) SELECT id, '${w.b}', 'owner' FROM admin_user WHERE id = '${inst}' ON CONFLICT DO NOTHING`]);
    for (let i = 0; i < 2; i++) await ask({ m: 'POST', p: '/v1/admin/system/canary', who: 'inst', h: { 'x-store-slug': w.slugB }, body: { slot: 10, channels: ['email'], kinds: ['password_reset', 'trial_license_key', 'password_reset'] } });
    // Back to one shop: without the header, which of two is meant is the database's choice.
    await seed([`DELETE FROM admin_user_store WHERE admin_user_id = '${inst}' AND store_id = '${w.b}'`]);
    for (const channels of [['webhook'], ['push'], ['webhook', 'push'], ['email'], ['push', 'webhook']]) await ask({ m: 'POST', p: '/v1/admin/system/canary', who: 'inst', body: { slot: 4, channels } });
    await ask({ m: 'POST', p: '/v1/admin/system/canary', who: 'instStep', h: { 'x-store-slug': w.slugA }, body: { slot: 5, channels: ['webhook', 'push'] } });
    await ask({ m: 'GET', p: '/v1/admin/system/recovery-kit', who: 'instStep' }); await ask({ m: 'GET', p: '/v1/admin/system/build-info', who: 'inst' }); await ask({ m: 'GET', p: '/v1/admin/system/effective-config', who: 'inst' });
    if (!off) for (const m of ['GET', 'POST', 'PUT', 'PATCH', 'DELETE']) for (const slot of [slotA, slotB]) await ask({ m, p: `/v1/hub/accounts/${slot}/admin/orders?x=1`, who: 'hub', body: m === 'GET' ? undefined : { a: 1 } });
    await ask({ m: 'POST', p: '/v1/admin/step-up', who: 'inst', body: { password, totp: 'abcd-efgh-ijkl-mnop' } });
    await ask({ m: 'POST', p: '/v1/admin/step-up', who: 'passkeyOnly', body: { password, totp: 'qrst-uvwx-yz23-4567' } });
    await ask({ m: 'POST', p: '/v1/admin/step-up', who: 'inst', body: { password, totp: `{{totp:${secret}}}` } });
    for (const [m, p] of [['POST', '/v1/admin/step-up'], ['POST', '/v1/admin/devices'], ['POST', '/v1/admin/system/canary'], ['PATCH', '/v1/admin/system/checklist/offsite-backup-confirmed'], ['POST', '/v1/setup/claim']] as const) await ask({ m, p, who: 'owner', raw: pick(['{', '', '[]', 'null']), h: pick([{ 'content-type': 'application/json' }, {}]) });
    if (!off) {
      // A saved account is made by a callback and used by the relay: what Go sealed, TypeScript opens, and the reverse.
      await ask({ m: 'GET', p: `/v1/hub/callback/target-one?code=code-ok&state=${stateOf('one')}&iss=https://one.example.com`, who: 'hub' });
      await ask({ m: 'GET', p: `/v1/hub/accounts/{{sql:SELECT id::text AS v FROM hub_account_slot WHERE admin_email IN ('redeemed@example.com') LIMIT 1}}/admin/orders`, who: 'hub' });
      await ask({ m: 'POST', p: `/v1/hub/accounts/${slotA}/admin/orders`, who: 'hub', body: { a: 1 } });
    }
  }, { place: 3, tables: ['push_outbox', 'webhook_endpoint', 'admin_device_token'], keyed: ['admin_user', 'session', 'hub_session', 'setup_claim_token', 'admin_recovery_code'], dumps: (w) => {
    const mine = `SELECT id FROM admin_user WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com'`;
    return [`SELECT 'admin_user ' || (to_jsonb(x) - 'password_hash' - 'totp_secret')::text || (x.password_hash IS NOT NULL)::text || (x.totp_secret IS NOT NULL)::text FROM admin_user x WHERE x.id IN (${mine})`,
      `SELECT 'member ' || to_jsonb(x)::text FROM admin_user_store x WHERE store_id IN ('${w.a}', '${w.b}') OR admin_user_id IN (${mine})`,
      `SELECT 'session ' || to_jsonb(x)::text FROM session x WHERE admin_user_id IN (${mine})`,
      `SELECT 'steps ' || admin_user_id::text || ' ' || count(*)::text FROM admin_totp_used_step WHERE admin_user_id IN (${mine}) GROUP BY admin_user_id`,
      `SELECT 'enrolment ' || (to_jsonb(x) - 'verifier_sealed' - 'state_hash')::text FROM hub_enrolment x`, `SELECT 'slot ' || (to_jsonb(x) - 'token_sealed')::text FROM hub_account_slot x`,
      `SELECT 'recovery ' || to_jsonb(x)::text FROM admin_recovery_code x WHERE admin_user_id IN (${mine})`, `SELECT 'claim ' || to_jsonb(x)::text FROM setup_claim_token x`, `SELECT 'hubsession ' || to_jsonb(x)::text FROM hub_session x`,
      `SELECT 'queue ' || to_jsonb(x)::text FROM push_outbox x WHERE store_id IN ('${w.a}', '${w.b}')`];
  } });
  expect(calls).toBeDefined();
}, 1500000);
