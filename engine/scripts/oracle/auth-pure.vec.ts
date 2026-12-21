/** Differential corpus for the Go auth and ratelimit packages: pure decisions taken by the real TypeScript functions. No database. */
import { createHash, scryptSync, argon2Sync } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { it, vi } from 'vitest';
import { hashSync, genSaltSync } from 'bcryptjs';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const N = Number(process.env.FUZZ_N ?? 400);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const rows: string[] = [];
const emit = (kind: string, input: unknown, f: () => unknown) => {
  let out: any; try { out = { out: f() ?? null }; } catch (e) { out = { status: (e as any).status, code: (e as any).code, error: (e as Error).message }; }
  rows.push(JSON.stringify({ kind, in: input, ...out }));
};
const BASE = { NODE_ENV: 'test', DATABASE_URL: 'postgres://x@127.0.0.1:1/x_test' };
/** The modules with one environment. Header values are Latin-1 strings, as Node delivers them. */
async function load(over: Record<string, string> = {}) {
  vi.resetModules();
  for (const k of Object.keys(process.env)) if (/^(NODE_ENV|SESSION_|ADMIN_|RATE_|TRUSTED_|BEHIND_|SELLRIGHT_)/.test(k)) delete process.env[k];
  Object.assign(process.env, BASE, over);
  return { cookies: await import('../src/auth/cookies.js'), session: await import('../src/auth/session.js'), order: await import('../src/auth/order-access.js'), pw: await import('../src/auth/password.js'),
    rl: await import('../src/auth/rate-limit.js'), rb: await import('../src/auth/rate-limit-backend.js'), helpers: await import('../src/routes/admin-helpers.js'), agent: await import('../src/auth/agent-policy.js'),
    mfa: await import('../src/auth/mfa-policy.js'), totp: await import('../src/auth/totp-secret.js'), email: await import('../src/auth/email.js') };
}
type Pairs = [string, string][];
const ctx = (h: Pairs) => { const H = new Headers(h); const set: string[] = []; return { set, req: { header: (k: string) => H.get(k) ?? undefined }, header: (_k: string, v: string) => { set.push(v); } }; };

it('writes the corpus', async () => {
  let m = await load();
  // ── request transport ──
  const AUTHZ = ['Bearer abc', 'bearer abc', 'BEARER  a b', 'Bearer', 'Bearer ', 'Bearer  ', 'Bearer tok', 'Bearer\ttok', 'x', 'Basic abc', 'Bearer sra_x', 'Bearerabc', 'Bearer té', ' Bearer abc '];
  const VALS = ['tok', 'a%20b', '%E0%A4%A', '%C3%A9', '%FF', 'a=b', '', '"q"', 'sp ace', 'café', 'Ã©', '%00', '%zz', ' pad ', 'deadbeef'];
  const NAMES = ['sr_admin', 'sr_csrf', 'sr_cust', 'sr_cust_csrf', 'authToken', '__vendure_session', 'other', ' sr_cust', '__proto__', ''];
  const b64 = (v: unknown) => Buffer.from(typeof v === 'string' ? v : JSON.stringify(v)).toString('base64');
  const WRAPPED = [b64({ token: 'legacy_tok-1' }), b64({ token: 'bad tok' }), b64({ token: 5 }), b64([1]), b64('null'), b64('{'), b64({ token: 'x'.repeat(2048) }), b64({ token: 'x'.repeat(2049) }), b64({ token: 'legacyA' }).replace(/=+$/, ''),
    b64({ a: '>>>???', token: 'z' }).replace(/\+/g, '-').replace(/\//g, '_'), b64({ token: 'q' }) + '==', 'x'.repeat(8193), b64({ token: 'abc' }).slice(0, 7) + '!' + b64({ token: 'abc' }).slice(7), b64('{"token":"a","token":"b"}'), b64('{"Token":"a"}')];
  const headers = (): Pairs => {
    const h: Pairs = [];
    if (chance(0.45)) h.push(['authorization', pick(AUTHZ)]); if (chance(0.04)) h.push(['authorization', pick(AUTHZ)]);
    if (chance(0.7)) h.push(['x-csrf-token', pick(VALS)]); if (chance(0.03)) h.push(['x-csrf-token', pick(VALS)]);
    const ck = () => Array.from({ length: int(0, 4) }, () => { const n = pick(NAMES); return n + (chance(0.95) ? '=' : '') + (n === '__vendure_session' ? encodeURIComponent(pick(WRAPPED)) : chance(0.3) ? 'tok' : pick(VALS)); }).join(pick(['; ', ';', ';  ']));
    if (chance(0.85)) h.push(['cookie', ck()]); if (chance(0.05)) h.push(['cookie', ck()]);
    if (chance(0.3)) h.push(['x-vendure-session-token', pick(['vt_1-a', 'bad token', 'y'.repeat(2049), ''])]);
    return h;
  };
  for (let i = 0; i < N * 5; i++) { const h = headers(); const c = ctx(h);
    emit('transport', h, () => ({ bearer: m.session.bearer(c.req.header('authorization')) ?? '', customer: m.session.customerToken(c) ?? '', csrf: m.cookies.csrfValid(c), customerCsrf: m.cookies.customerCsrfValid(c), legacy: m.cookies.legacyCustomerToken(c) ?? '', admin: m.session.bearer(c.req.header('authorization')) ?? m.cookies.cookie(c, 'sr_admin') ?? '' })); }
  for (const w of WRAPPED) { const h: Pairs = [['cookie', '__vendure_session=' + encodeURIComponent(w)]]; const c = ctx(h); emit('legacy', h, () => m.cookies.legacyCustomerToken(c) ?? ''); }

  // ── policy, orders, e-mail ──
  const NUM: unknown[] = [1, 30, 365, 0.5, 0.0001, 0, -1, '30', null, 1e9, 1e-9, true, undefined];
  const cfg = () => pick([() => null, () => 5, () => [], () => ({}), () => ({ auth: null }), () => ({ auth: 'x' }), () => ({ auth: [] }), () => ({ auth: { sessionTtlDays: pick(NUM), renewable: pick([true, false, 'true', null, undefined, 1]), sessionRenewWindowDays: pick(NUM) } })])();
  for (let i = 0; i < N * 2; i++) { const config = cfg(), now = 1766318400000 + int(0, 1e6), exp = now + pick([0, 1, -1, 86400000 * 7, 86400000 * 7 + 1, 86400000 * 7 - 1, 86400000 * 30, int(-1e9, 5e9)]);
    emit('policy', { config, now, exp }, () => { const p = m.session.sessionPolicy(config); return { ttl: p.ttlMs, renewable: p.renewable, window: p.renewWindowMs, next: m.session.renewedSessionExpiry(new Date(exp), now, p)?.getTime() ?? null }; }); }
  const MAILS = ['a@example.test', ' A@Example.TEST ', ' a@example.test﻿', 'İ@example.test', 'ΟΔΟΣ@example.test', '', ' ', 'b@example.test'];
  for (const e of MAILS) emit('email', e, () => m.email.normalizeEmail(e));
  for (let i = 0; i < N * 2; i++) { const customer = chance(0.05) ? null : { id: pick(['c1', 'c2']), email: pick(MAILS), emailVerified: chance(0.7) };
    const order = { customerId: pick(['c1', 'c1', 'c2', null]), metadata: pick([() => null, () => 'x', () => [], () => ({}), () => ({ linked_via: pick(['email_match', 'other', 1, null]), contact: pick([null, 'x', {}, { email: null }, { email: 5 }, { email: pick(MAILS) }, { email: pick(MAILS) }]) }), () => ({ linked_via: 'email_match' }), () => ({ linked_via: 'email_match', contact: { email: pick(MAILS) } })])() };
    emit('owns', { customer, order }, () => m.order.customerOwnsOrder(customer, order)); }

  // ── passwords ──
  const PW = ['correct horse', '', 'pässwörd', '😀'.repeat(20), 'x'.repeat(72), 'x'.repeat(73), 'x'.repeat(72) + 'y', 'nul\0in', 'p'.repeat(300)];
  const phc = (p: string, o: { m?: number; t?: number; p?: number; salt?: number; tag?: number }) => { const nonce = createHash('sha512').update(String(int(0, 1e9))).digest().subarray(0, o.salt ?? 16); const M = o.m ?? 19456, T = o.t ?? 2, P = o.p ?? 1;
    const d = argon2Sync('argon2id', { message: p, nonce, memory: M, passes: T, parallelism: P, tagLength: o.tag ?? 32 } as any); const b = (x: Buffer) => x.toString('base64').replace(/=+$/, ''); return `$argon2id$v=19$m=${M},t=${T},p=${P}$${b(nonce)}$${b(d)}`; };
  const good: [string, string][] = [];
  for (const p of PW) { good.push([p, await m.pw.hashPassword(p)]); good.push([p, phc(p, { m: pick([8, 64, 100, 4097]), t: pick([1, 3]) })]); good.push([p, hashSync(p, 4)]);
    const salt = Buffer.from('00112233445566778899aabbccddeeff', 'hex'); good.push([p, `scrypt$${salt.toString('hex')}$${scryptSync(p, salt, 64).toString('hex')}`]); }
  for (const o of [{ m: 65536, t: 1 }, { p: 8, m: 64 }, { p: 4, m: 133 }, { tag: 16 }, { tag: 64 }, { salt: 8 }, { salt: 64 }, { t: 10, m: 8 }]) good.push(['pw', phc('pw', o)]);
  good.push(['pw', hashSync('pw', genSaltSync(5)).replace('$2b$', '$2y$')], ['pw', hashSync('pw', 6).replace('$2b$', '$2a$')]);
  const [, aGood] = good[1]!, [, bGood] = good[2]!, [, sGood] = good[3]!;
  const bad = ['', '$', 'plain', aGood + '\n', aGood.replace('v=19', 'v=16'), aGood.replace('v=19', 'v=019'), aGood.replace(/m=\d+/, 'm=7'), aGood.replace(/m=\d+/, 'm=65537'), aGood.replace(/m=\d+/, 'm=99999999999999999999999'), aGood.replace(/m=(\d+)/, 'm=000$1'), aGood.replace(/t=\d+/, 't=0'), aGood.replace(/t=\d+/, 't=11'), aGood.replace('p=1', 'p=0'), aGood.replace('p=1', 'p=9'), aGood.slice(0, -1), aGood + 'A', aGood + '=', aGood.replace('argon2id', 'argon2i'),
    bGood.slice(0, -1), bGood + 'a', bGood.replace('$04$', '$03$'), bGood.replace('$04$', '$15$'), bGood.replace('$04$', '$31$'), bGood.replace('$2b$', '$2x$'), ...['a', 'b', 'O', '/', '.', 'e', 'f', 'u', 'v'].map((ch) => bGood.slice(0, 28) + ch + bGood.slice(29)), ...['a', 'b', '.', 'O'].map((ch) => bGood.slice(0, 59) + ch),
    sGood + '0', sGood + '00', sGood.toUpperCase(), sGood.replace('scrypt', 'SCRYPT'), sGood.replace(/\$[0-9a-f]+\$/, (x) => x.toUpperCase()), sGood + '$extra', 'scrypt$', 'scrypt$$', 'scrypt$0$' + 'a'.repeat(128), 'scrypt$zz$' + 'a'.repeat(128), 'scrypt$' + '001'.padEnd(33, '2') + '$' + sGood.split('$')[2], sGood.replace(/\$([0-9a-f]+)\$/, '$$$17$$')];
  const pwRow = async (p: string, stored: string) => { const ok = await m.pw.verifyPassword(p, stored); emit('password', { p, stored }, () => ({ ok, rehash: m.pw.passwordNeedsRehash(stored) })); };
  for (const [p, h] of good) { await pwRow(p, h); await pwRow(p + '!', h); }
  for (const h of bad) { await pwRow(PW[0]!, h); }
  for (let i = 0; i < Math.min(N, 400); i++) { const [p, h] = pick(good.filter(([, x]) => !x.includes('m=65536') )); const at = int(0, h.length - 1); await pwRow(p, h.slice(0, at) + pick(['$', 'A', '0', '9', '', 'é', '.', '=', '+', 'g']) + h.slice(at + int(0, 1))); }

  // ── TOTP secret at rest ──
  for (const key of ['ab'.repeat(32), Buffer.alloc(33, 7).toString('base64'), Buffer.alloc(32, 0xfb).toString('base64url')]) { m = await load({ SELLRIGHT_MASTER_KEY: key });
    const sealed = m.totp.sealTotpSecret('admin-1', 'JBSWY3DPEHPK3PXP');
    for (const [id, st] of [['admin-1', sealed], ['admin-2', sealed], ['admin-1', 'PLAINSECRET'], ['admin-1', ''], ['admin-1', 'enc1:'], ['admin-1', 'enc1:e30'], ['admin-1', sealed.slice(0, -6)], ['admin-1', 'enc1:' + Buffer.from('null').toString('base64url')]] as const)
      { let out: string | null; try { out = m.totp.openTotpSecret(id, st) ?? ''; } catch { out = null; } emit('totp', { key, id, stored: st }, () => out); } }

  // ── cookies as written, per environment ──
  for (const over of [{}, { NODE_ENV: 'production', ADMIN_REQUIRE_TOTP: 'all', SESSION_TTL_DAYS: '365', ADMIN_SESSION_TTL_DAYS: '0.3', SESSION_RENEWABLE: 'true' }, { ADMIN_SESSION_TTL_DAYS: '1e2', SESSION_TTL_DAYS: '0.0000001' }] as Record<string, string>[]) {
    if (over.NODE_ENV === 'production') Object.assign(over, { TURNSTILE_DISABLED: 'true', DATABASE_URL: 'postgres://x@127.0.0.1:1/shop', STOREFRONT_URL: 'https://shop.invalid' });
    try { m = await load(over); m.cookies.customerCookieMaxAgeSeconds(); } catch (e) { throw new Error('env ' + JSON.stringify(over) + (e as Error).message); }
    for (const proto of [null, 'https', 'http', 'HTTPS', 'https,http']) { const h: Pairs = proto === null ? [] : [['x-forwarded-proto', proto]];
      for (const age of [null, 0, 60, 86400, 31536000, 1.5]) emit('setcookie', { env: over, h, age }, () => { const c = ctx(h); const K = m.cookies;
        K.setAuthCookies(c, 'T', 'C'); K.clearAuthCookies(c); age === null ? K.setCustomerCookies(c, 'T', 'C') : K.setCustomerCookies(c, 'T', 'C', age); K.clearCustomerCookies(c);
        K.setFederatedNonceCookie(c, 'N', age ?? 9); K.clearFederatedNonceCookie(c); K.setPasskeyNonceCookie(c, 'N', age ?? 9); K.clearPasskeyNonceCookie(c); K.clearReadableLegacyToken(c); return c.set; }); }
    for (const config of [null, { auth: { renewable: false } }, { auth: { sessionTtlDays: 2 } }]) emit('envpolicy', { env: over, config }, () => { const p = m.session.sessionPolicy(config); return { ttl: p.ttlMs, renewable: p.renewable, window: p.renewWindowMs }; });
  }

  // ── roles, permissions, step-up: every combination ──
  m = await load(); const H = m.helpers;
  const ROLES = ['owner', 'manager', 'staff', 'read_only', 'mystery', ''];
  const ACTIONS = ['account_credit', 'affiliate_payouts', 'cancel_orders', 'giftcards', 'licenses', 'loyalty', 'refunds', 'releases', 'webhooks', 'unknown', 'constructor', '0'];
  for (const role of ROLES) for (const action of ACTIONS) for (const permissions of [null, {}, { [action]: true }, { [action]: false }, { [action]: 'true' }, { [action]: 1 }, { [action]: null }, { other: true }, ['x'], 'text', true]) {
    const st = { role, permissions } as any; emit('permission', { role, action, permissions }, () => { H.requirePermission(st, action); return H.hasPermission(st, action); }); }
  for (const role of ROLES) for (const [name, f] of Object.entries({ write: H.requireWrite, manage: H.requireManage, owner: H.requireOwner })) emit('role', { role, need: name }, () => { f({ role } as any); return true; });
  const NOW = 1766318400123; vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(NOW);
  for (const kind of ['human', 'agent']) for (const inst of [true, false]) for (const at of [null, 0, -299999, -300000, -300001, 5000]) for (const epoch of [null, 0, 3]) for (const [need, f] of Object.entries({ human: H.requireHuman, installation: H.requireInstallationAdmin, stepup: H.requireStepUp, epoch: H.requireStepUpEpoch })) {
    const a = { kind, isInstallationAdmin: inst, stepUpAt: at === null ? null : new Date(NOW + at), stepUpEpoch: epoch, securityEpoch: 3 } as any; emit('admin', { kind, inst, at: at === null ? null : NOW + at, epoch, need, now: NOW }, () => { f(a); return true; }); }
  vi.useRealTimers();
  for (const slugs of [[], ['a'], ['a', 'b'], ['b', 'a']]) for (const h of [[], [['x-store-slug', 'a']], [['x-store-slug', 'b']], [['x-store-slug', '']], [['x-store-slug', 'A']], [['x-store-slug', 'café  x']], [['x-store-slug', 'a'], ['x-store-slug', 'b']], [['x-store-slug', 'z'.repeat(90)]]] as Pairs[])
    emit('store', { slugs, h }, () => H.requireStore({ stores: slugs.map((slug) => ({ slug })) } as any, ctx(h)).slug);
  for (const kind of ['human', 'agent']) for (const inst of [true, false]) for (const mode of ['off', 'privileged', 'all'] as const) for (const a of ROLES.slice(0, 4)) for (const b of [null, ...ROLES.slice(0, 4)]) for (const ra of [true, false]) for (const rb of [true, false]) {
    const stores = [{ role: a, requireTotp: ra }, ...(b === null ? [] : [{ role: b, requireTotp: rb }])]; emit('totpreq', { kind, inst, mode, stores }, () => m.mfa.totpRequiredFor({ kind, isInstallationAdmin: inst, stores } as any, mode)); }
  for (const q of [true, false]) for (const t of [true, false]) for (const p of [true, false]) emit('enroll', { q, t, p }, () => m.mfa.secondFactorEnrollmentRequired({ totpRequired: q, totpEnabled: t, passkeyEnabled: p }));

  // ── agent deny set: every key it names, with every method, engine-owned, plugin-owned and unknown ──
  const keys = [...m.agent.AGENT_DENIED.keys(), ...m.agent.AGENT_DENY_EXCEPTIONS, 'POST /v1/admin/plugin/x', 'POST /v1/admin/plugin/deny', 'POST /v1/:surface/x', 'PUT /v1/admin/products/:id', 'POST /v1/shop/cart'];
  const policies = [{ name: 'p', policy: { deny: { 'POST /v1/admin/plugin/deny': 'plugin' as const, 'PUT /v1/admin/plugin/money': 'money_out' as const }, allow: ['POST /v1/admin/plugin/x'] } }];
  const builtin = keys.filter((k) => !k.includes('plugin') && !k.includes(':surface')); const rc = m.agent.buildAgentRouteContext(new Set(builtin), policies);
  rows.push(JSON.stringify({ kind: 'agentctx', in: { builtin, policies: policies.map((p) => ({ Name: p.name, Deny: p.policy.deny, Allow: p.policy.allow })) }, out: null }));
  let nthAgent = 0;
  for (const t of [...new Set([...keys, 'PUT /v1/admin/plugin/money'].map((k) => k.split(' ')[1]!))]) for (const method of ['GET', 'HEAD', 'OPTIONS', 'POST', 'PUT', 'PATCH', 'DELETE', 'post', 'delete', 'QUERY']) for (const path of [t, '/v1/admin', '/v1/administer', '/v1/shop/x']) {
    if (N < 200 && nthAgent++ % 3) continue; // the checked-in sample
    emit('agent', { method, t, path }, () => m.agent.agentDenied(method, t, rc, path) ?? ''); }
  for (const allow of ['POST /v1/admin/plugin/deny', 'DELETE /v1/admin/products/:id', 'POST /v1/admin/fine']) emit('agentbuild', { deny: { 'POST /v1/admin/plugin/deny': 'plugin' }, allow: [allow] }, () => { m.agent.buildAgentRouteContext(new Set(), [{ name: 'q', policy: { deny: { 'POST /v1/admin/plugin/deny': 'plugin' }, allow: [allow] } }]); return true; });

  // ── client addresses ──
  const hexg = () => int(0, 65535).toString(16).padStart(chance(0.3) ? 4 : 1, '0'); const v4 = () => pick(['127.0.0.1', '10.1.2.3', '172.16.0.1', '172.32.0.1', '192.168.1.1', '100.64.0.1', '100.128.0.1', '169.254.1.1', '203.0.113.9', '01.2.3.4', '256.1.1.1', '1.2.3', `${int(0, 255)}.${int(0, 255)}.${int(0, 255)}.${int(0, 255)}`]);
  const v6 = () => { const full = Array.from({ length: 8 }, hexg); if (chance(0.3)) return full.join(':'); const cut = int(0, 7), len = int(1, 8 - cut); const s = full.slice(0, cut).join(':') + '::' + full.slice(cut + len).join(':'); return chance(0.2) ? s.toUpperCase() : s; };
  const ip = () => pick([v4, v4, v6, v6, v6, () => '::ffff:' + v4(), () => '::FFFF:' + v4(), () => v6() + '%eth0', () => v6() + '%', () => v6() + '%a b', () => '::1', () => '::', () => 'fe80::1', () => 'febf::1', () => 'fc00::1', () => 'fd12:3456::1', () => '::1.2.3.4', () => '1:2:3:4:5:6:7::', () => '1:2:3:4:5:6:7::8', () => '1:2:3:4:5:6:1.2.3.4', () => ' 1.2.3.4 ', () => 'unknown', () => '*', () => '', () => '::ffff:999.1.1.1', () => '1::2::3', () => '12345::', () => v4() + '%1'])();
  for (let i = 0; i < N * 5; i++) { const a = ip(); emit('ip', a, () => ({ key: m.rl.rateLimitIpKey(a), local: m.rl.isLocalProxyAddress(a) })); }
  // An IPv6 CIDR written with a dotted quad is left out: the source misreads it (reported), and only operators write one.
  // A zone right after '::' is left out too: inCidrs throws on it (reported), and no socket reports such a peer.
  const cidr = () => pick([() => v4() + '/' + int(0, 40), () => v4(), () => v6() + '/' + int(0, 140), () => v6(), () => v4() + '/', () => v4() + '/0x8', () => ' ' + v4() + '/8 ', () => 'x/8', () => ''])();
  for (let i = 0; i < N * 4; i++) { const a = pick([v4, v6])(), list = Array.from({ length: int(0, 3) }, () => chance(0.3) ? a + '/' + int(0, 40) : cidr()); emit('cidr', { a, list }, () => m.rl.inCidrs(a, list)); }
  for (let i = 0; i < N * 4; i++) { const h: Pairs = []; if (chance(0.5)) h.push(['cf-connecting-ip', ip()]); if (chance(0.5)) h.push(['x-real-ip', ip()]); if (chance(0.3)) h.push(['x-forwarded-for', ip()]);
    const o = { cf: chance(0.5), header: pick(['x-real-ip', 'x-real-ip', '', 'x-other']), remote: chance(0.1) ? '' : ip().replace('::%', '::1%'), proxies: chance(0.3) ? Array.from({ length: int(1, 2) }, cidr).map((x) => x.trim()).filter(Boolean) : [] }; const H2 = new Headers(h);
    emit('clientip', { h, ...o }, () => m.rl.pickClientIp({ get: (k) => H2.get(k) ?? undefined }, { behindCloudflare: o.cf, trustedHeader: o.header, remoteAddr: o.remote || undefined, trustedProxies: o.proxies })); }

  // ── limiter: the exact backend calls of every exported function, for scripted backend answers ──
  const ID = ['User@Example.test', 'checkout:abc', 'pay:XYZ', 'x'.repeat(320), 'X'.repeat(321), 'é'.repeat(200), '😀'.repeat(161), 'İ', 'admin:a', ''];
  const FN: Record<string, (a: string, b: string) => Promise<unknown>> = { attemptRetryAfter: m.rl.attemptRetryAfter, checkoutIpRetryAfter: m.rl.checkoutIpRetryAfter, loginRetryAfter: m.rl.loginRetryAfter, recordLoginFailure: m.rl.recordLoginFailure, clearLoginAttempts: m.rl.clearLoginAttempts, customerAuthIpRetryAfter: m.rl.customerAuthIpRetryAfter, recordCustomerAuthIpFailure: m.rl.recordCustomerAuthIpFailure, giftCardLookupRetryAfter: m.rl.giftCardLookupRetryAfter, recordGiftCardMiss: m.rl.recordGiftCardMiss,
    webhookSignatureRetryAfter: (a, b) => m.rl.webhookSignatureRetryAfter(b, a), recordWebhookSignatureFailure: (a, b) => m.rl.recordWebhookSignatureFailure(b, a), checkEmailRetryAfter: m.rl.checkEmailRetryAfter, reserveAdminAuthAttempt: m.rl.reserveAdminAuthAttempt, reserveAdminSecondStepAttempt: (a, b) => m.rl.reserveAdminSecondStepAttempt(a, b || null), reserveAdminResetTokenUse: m.rl.reserveAdminResetTokenUse, reserveAdminResetRequest: m.rl.reserveAdminResetRequest, clearAdminAuthFailures: m.rl.clearAdminAuthFailures, reserveHubSessionCreate: m.rl.reserveHubSessionCreate };
  let nth = 0;
  for (const [fn, f] of Object.entries(FN)) for (const id of ID) for (const a of ['203.0.113.7', '2001:db8:1:2:3::9', '::ffff:10.0.0.1', '*']) for (const answers of [[0, 0, 0], [7, 0, 0], [0, 7, 0], [0, 0, 7], [0, 7, 7]]) {
    if (N < 200 && nth++ % 7) continue; // the checked-in sample
    const calls: unknown[] = []; let i = 0; const ans = () => answers[i++] ?? 0;
    m.rb._setRateLimitBackendForTest({ check: async (...x) => { calls.push(['check', ...x]); return ans(); }, consume: async (...x) => { calls.push(['consume', ...x]); return ans(); }, recordFailure: async (...x) => { calls.push(['record', ...x]); }, clear: async (...x) => { calls.push(['clear', ...x]); } });
    const r = await f(a, id); emit('limiter', { fn, ip: a, id, answers }, () => ({ r: r ?? 0, calls })); }

  // ── window arithmetic of the in-memory backend and the refusal memo, on a fixed clock ──
  vi.useFakeTimers({ toFake: ['Date'] });
  for (let n = 0; n < N / 4; n++) { const fast = chance(0.5), ops: unknown[] = [], out: number[] = []; vi.setSystemTime(NOW); const mem = m.rb.createMemoryRateLimitBackend(); const be = fast ? m.rb.createFastDenyRateLimitBackend(mem) : mem; const limit = int(1, 4), w = pick([1000, 60000, 900000]);
    for (let i = 0; i < 25; i++) { const op = pick(['consume', 'consume', 'consume', 'check', 'record', 'clear']), dt = pick([0, 1, 999, 1000, int(0, w), 10000]), key = pick(['a', 'b']); vi.setSystemTime(Date.now() + dt); ops.push([op, dt, key]);
      out.push(op === 'consume' ? await be.consume('b', key, w, limit) : op === 'check' ? await be.check('b', key, w, limit) : op === 'record' ? (await be.recordFailure('b', key, w), 0) : (await be.clear('b', key), 0)); }
    emit('window', { fast, limit, w, now: NOW, ops }, () => out); }
  vi.useRealTimers();
  // FUZZ_OUT is a directory: one file per Go package.
  const limiter = /^\{"kind":"(ip|cidr|clientip|limiter|window)"/;
  writeFileSync(process.env.FUZZ_OUT! + '/pure.jsonl', rows.filter((r) => !limiter.test(r)).join('\n') + '\n');
  writeFileSync(process.env.FUZZ_OUT! + '/ratelimit.jsonl', rows.filter((r) => limiter.test(r)).join('\n') + '\n');
}, 600000);
