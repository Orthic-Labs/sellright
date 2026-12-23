/** Generator for internal/adminauth: sign-in in two steps, password reset, second factor, recovery codes, password change, the
 *  store's 2FA requirement, agent seats, the hub handoff and the session routes, requested by every kind of caller over two shops.
 *  Run it as internal/adminauth/testdata/README.md says. It never reaches the network: the mailer is replaced and its calls recorded.
 *
 *  What two runs cannot share is masked the same way here and in the Go test (internal/adminauth/replay_test.go, maskAnswer): session
 *  tokens, CSRF tokens, challenge and setup tokens, recovery codes, authenticator secrets and QR codes, agent tokens, handoff
 *  codes, and the random address of an agent. Each one-time item a request needs is seeded with a token this file knows. */
import { expect, test, vi } from 'vitest';

vi.hoisted(() => {
  const hub = { id: 'hub', redirectUri: 'https://hub.example.com/cb', secretSha256: '' };
  hub.secretSha256 = process.getBuiltinModule('node:crypto').createHash('sha256').update('hub-secret').digest('hex');
  Object.assign(process.env, {
    ADMIN_AGENT_TOKEN_TTL_DAYS: '30', PASSKEYS_ENABLED: process.env.FUZZ_PASSKEYS ?? '1', ADMIN_HANDOFF_ISSUER: 'https://admin.example.com', ADMIN_HANDOFF_CLIENTS: JSON.stringify([hub]),
    ADMIN_REQUIRE_TOTP: process.env.FUZZ_REQUIRE_TOTP ?? 'off',
  });
});

import { createHash } from 'node:crypto';
import bcrypt from 'bcryptjs';
import { Client } from 'pg';
import { buildHttpApp } from '../src/app.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../src/auth/rate-limit-backend.js';
import { hashPassword } from '../src/auth/password.js';
import { sealTotpSecret } from '../src/auth/totp-secret.js';
import { credentialDigest } from '../src/auth/admin-auth-challenge.js';
import { calls, chance, generate, insert, int, net, pick, Raw, sha, stubFetch, type Send } from './admincatalog-lib.vec.js';

vi.mock('../src/store-context.js', async (real) => { const m = await real<any>(); return { ...m, broadcastStoreCacheInvalidation: async (slug: string) => { calls.push(['store', slug]); await m.broadcastStoreCacheInvalidation(slug); } }; });
vi.mock('../src/email/mailer.js', async (real) => ({ ...(await real<object>()), invalidateStoreTransport: () => {}, sendEmail: async (m: any, store?: string) => {
  const hide = (s: string) => s.replace(/(reset-password\?token=)[A-Za-z0-9_-]{43}/g, '$1<token>');
  calls.push(['mail', store ?? '', m.to, m.from ?? '', m.subject, hide(m.text), sha(hide(m.html))]);
  if (net.mode === 'throw') throw new Error('synthetic');
  return net.mode === 'ok' ? { delivered: true } : { delivered: false, reason: 'smtp_not_configured' };
} }));

/** The same masks as maskAnswer in replay_test.go. */
const maskBody = (s: string) => s
  .replace(/("csrfToken":")[0-9a-f]{32}"/g, '$1<csrf>"').replace(/("token":")[0-9a-f]{64}"/g, '$1<session>"').replace(/("token":")sra_[A-Za-z0-9_-]{43}"/g, '$1<agent>"')
  .replace(/("challengeToken":")[A-Za-z0-9_-]{43}"/g, '$1<challenge>"').replace(/("setupId":")[A-Za-z0-9_-]{43}"/g, '$1<setup>"').replace(/("secret":")[A-Z2-7]{32}"/g, '$1<secret>"')
  .replace(/("otpauthUri":")(?:[^"\\]|\\.)*"/g, '$1<uri>"').replace(/("qrSvg":")(?:[^"\\]|\\.)*"/g, '$1<svg>"')
  .replace(/\b[a-z2-7]{4}(?:-[a-z2-7]{4}){3}\b/g, '<recovery>').replace(/(code=)[A-Za-z0-9_-]{43}/g, '$1<code>')
  .replace(/-agent-[0-9a-f]{8}@agents\.invalid/g, '-agent-<r>@agents.invalid').replace(/("retryAfterSeconds":)\d+/g, '$1<n>').replace(/(try again in )\d+s/g, '$1<n>s');
const maskCookie = (s: string) => s.replace(/(sr_admin=)[0-9a-f]{64}/g, '$1<session>').replace(/(sr_csrf=)[0-9a-f]{32}/g, '$1<csrf>');

test('adminauth', async () => {
  stubFetch();
  const real = buildHttpApp(), password = 'correct horse battery', passwordHash = await hashPassword(password), legacyHash = bcrypt.hashSync(password, 4);
  // Which time steps are spent depends on how fast the requests come, and the Go test replays faster than this run: the table is emptied before every request on both sides. The replay guard itself is tested in the Go package.
  const clearer = new Client({ connectionString: process.env.OWNER_URL! }); await clearer.connect();
  const app = { async request(p: string, init: RequestInit) {
    await clearer.query('DELETE FROM admin_totp_used_step');
    const res = await real.request(p, init), raw = await res.text();
    if (p.includes('/password/forgot')) await new Promise((r) => setTimeout(r, 300)); // the mail is sent after the answer
    const h = new Headers();
    for (const [k, v] of res.headers.entries()) if (k !== 'set-cookie') h.set(k, v);
    // The Go test cannot see Retry-After of a 429 through the replay (it takes the recorded one), so whether the header is there travels in another.
    if (res.status === 429) { h.set('x-retry-after-present', String(res.headers.has('retry-after'))); if (!h.has('retry-after')) h.set('retry-after', ''); }
    const cookies = res.headers.getSetCookie();
    if (cookies.length) h.set('set-cookie', cookies.map(maskCookie).join(', '));
    return new Response(maskBody(raw), { status: res.status, headers: h });
  } };
  await generate('adminauth', 5, app, () => _setRateLimitBackendForTest(createMemoryRateLimitBackend()), async (w, seed, ask) => {
    const base = w.slugA.slice(4, 12), sql = [...w.sql], secret = 'synthetic-secret-20c', other = 'synthetic-other-secret-9';
    const b32 = (s: string) => { let bits = ''; for (const c of Buffer.from(s)) bits += c.toString(2).padStart(8, '0'); return bits.padEnd(Math.ceil(bits.length / 5) * 5, '0').match(/.{5}/g)!.map((x) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'[parseInt(x, 2)]).join(''); };
    const s256 = (v: string) => createHash('sha256').update(v).digest('base64url');
    const email = (name: string) => `${name}-${base}@example.com`;
    // Agent addresses are random: the shop's copy of them in rows is made constant so that two runs compare.
    sql.push(`CREATE OR REPLACE FUNCTION adminauth_flatten_user() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
      NEW.email := regexp_replace(NEW.email, '-agent-[0-9a-f]{8}@agents\\.invalid$', '-agent-' || nextval('adm_ids') || '@agents.invalid'); RETURN NEW; END $$`,
    `CREATE OR REPLACE FUNCTION adminauth_flatten_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
      IF NEW.data IS NOT NULL THEN NEW.data := regexp_replace(NEW.data::text, '-agent-[0-9a-f]{8}@agents\\.invalid', '-agent-<r>@agents.invalid', 'g')::jsonb; END IF; RETURN NEW; END $$`,
    'DROP TRIGGER IF EXISTS adminauth_flatten_user ON admin_user', 'CREATE TRIGGER adminauth_flatten_user BEFORE INSERT ON admin_user FOR EACH ROW EXECUTE FUNCTION adminauth_flatten_user()',
    'DROP TRIGGER IF EXISTS adminauth_flatten_audit ON audit_log', 'CREATE TRIGGER adminauth_flatten_audit BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION adminauth_flatten_audit()');
    sql.push(`UPDATE admin_user SET password_hash = '${passwordHash}' WHERE email LIKE '%-${base}@example.com' AND kind = 'human'`);
    for (const [i, id] of [[1, w.a], [2, w.b]] as const) {
      const identity = pick<object>([{}, { identity: { storeName: ' Shop & <Co> ', logoImageUrl: 'https://cdn.example.com/l.png', colors: { primary: '#112233', background: '#ffffff', surface: '#eeeeee', text: '#000000', textMuted: '#777777', border: '#cccccc' },
        fonts: { display: 'Inter, sans-serif', body: "Georgia, 'Times New Roman'", logo: 'bad;font' }, fontFaces: [{ family: 'Inter', url: '/fonts/inter.woff2', weight: '400 700', style: 'italic' }, { family: 'X', url: '/fonts/../x.woff2' }, { family: 'Y', url: 'https://x/y.woff2' }, 5, null] } },
        { identity: { colors: { primary: '#12' }, logoImageUrl: '/logo.svg' } }, { published: false, identity: { storeName: 'Hidden' } }, { identity: 'text' }, { identity: { colors: { primary: '#abcdef' }, storeName: '  ' } }]);
      sql.push(`UPDATE store SET config = '${JSON.stringify(identity).replaceAll("'", "''")}' WHERE id = '${id}' /* ${i} */`);
    }
    const person = (n: number, name: string, o: object = {}, roles: [string, string][] = []) => {
      const id = w.id('20', n), token = `synthetic-${base}-${name}`;
      sql.push(insert('admin_user', { id, email: email(name), password_hash: passwordHash, created_at: w.time(), ...o }));
      for (const [s, role] of roles) sql.push(insert('admin_user_store', { admin_user_id: id, store_id: s, role }));
      sql.push(insert('session', { id: w.id('22', n), admin_user_id: id, token_hash: sha(token), expires_at: '2099-01-01' }));
      w.who[name] = { cookie: `sr_admin=${token}; sr_csrf=c5`, 'x-csrf-token': 'c5' };
      return id;
    };
    const plain = person(1, 'plain', {}, [[w.a, 'manager']]);
    const totp = person(2, 'totp', { totp_secret: sealTotpSecret(w.id('20', 2), b32(secret)) }, [[w.a, 'staff']]);
    const pk = person(3, 'pk', {}, [[w.a, 'staff']]);
    const legacy = person(4, 'legacy', { password_hash: legacyHash }, [[w.a, 'read_only']]);
    const lonely = person(5, 'lonely');
    const nopass = person(6, 'nopass', { password_hash: null });
    const mixed = person(7, 'mixed', { totp_secret: sealTotpSecret(w.id('20', 7), b32(other)), is_installation_admin: false }, [[w.a, 'manager'], [w.b, 'staff']]);
    // Added on a fixed day: the reset mail names it.
    sql.push(insert('admin_passkey_credential', { admin_user_id: pk, rp_id: 'example.com', credential_id: `cred-${base}-1`, public_key: new Raw("'\\x01'::bytea"), device_type: 'singleDevice', backed_up: false, label: 'Laptop', epoch: 0, created_at: '2026-01-05T09:45:00.526Z' }),
      insert('admin_passkey_credential', { admin_user_id: mixed, rp_id: 'example.com', credential_id: `cred-${base}-2`, public_key: new Raw("'\\x02'::bytea"), device_type: 'multiDevice', backed_up: true, label: 'Phone', epoch: 0, created_at: '2026-01-05T09:45:00.526Z' }));
    const codes: [string, string, string | null][] = [['abcdefghijklmnop', totp, null], ['usedusedusedused', totp, '2024-01-01'], ['bcdefghijklmnopq', pk, null], ['cdefghijklmnopqr', plain, null], ['defghijklmnopqrs', mixed, null]];
    for (const [n, [c, owner, used]] of codes.entries()) sql.push(insert('admin_recovery_code', { id: w.id('21', n), admin_user_id: owner, code_hash: sha(`sellright-recovery:${c}`), used_at: used }));
    const owner = w.id('2', 1), both = w.id('2', 6), agent = w.id('2', 8), ownerSession = w.id('3', 1), bothSession = w.id('3', 6);
    sql.push(`UPDATE session SET step_up_at = now(), step_up_epoch = 0 WHERE id IN ('${ownerSession}', '${bothSession}', '${w.id('3', 2)}')`);
    // Expired credentials.
    sql.push(insert('session', { id: w.id('22', 20), admin_user_id: owner, token_hash: sha(`expired-${base}`), expires_at: '2020-01-01' }));
    w.who.expired = { cookie: `sr_admin=expired-${base}; sr_csrf=c5`, 'x-csrf-token': 'c5' };
    const gone = w.id('25', 1);
    sql.push(insert('admin_user', { id: gone, email: `lapsed-${base}-bot@agents.invalid`, kind: 'agent', password_hash: null, created_at: w.time() }), insert('admin_user_store', { admin_user_id: gone, store_id: w.a, role: 'staff' }),
      insert('admin_api_token', { id: w.id('26', 1), admin_user_id: gone, store_id: w.a, name: 'lapsed', token_hash: sha(`sra_lapsed-${base}`), expires_at: '2020-01-01' }));
    w.who.expiredAgent = { authorization: `Bearer sra_lapsed-${base}` };
    // One-time items with tokens this file knows.
    const challenge = (t: string, user: string, o: object = {}) => insert('admin_auth_challenge', { token_hash: sha(t), kind: 'login_2fa', admin_user_id: user, credential_digest: credentialDigest(user, passwordHash), epoch: 0, expires_at: new Raw("now() + interval '5 minutes'"), ...o });
    sql.push(challenge(`chal-totp-${base}`, totp), challenge(`chal-totp2-${base}`, totp), challenge(`chal-pk-${base}`, pk), challenge(`chal-mixed-${base}`, mixed), challenge(`chal-stale-${base}`, totp, { credential_digest: 'x'.repeat(64) }),
      challenge(`chal-epoch-${base}`, totp, { epoch: 5 }), challenge(`chal-old-${base}`, totp, { expires_at: '2020-01-01' }), challenge(`chal-used-${base}`, totp, { consumed_at: '2020-01-01' }),
      challenge(`chal-spent-${base}`, totp, { attempts: 5 }), challenge(`chal-agent-${base}`, agent), challenge(`chal-last-${base}`, totp, { attempts: 4 }));
    const reset = (t: string, user: string, o: object = {}) => insert('admin_auth_challenge', { token_hash: sha(t), kind: 'password_reset', admin_user_id: user, credential_digest: credentialDigest(user, passwordHash), epoch: 0, expires_at: new Raw("now() + interval '30 minutes'"), ...o });
    sql.push(reset(`reset-plain-${base}`, plain), reset(`reset-plain2-${base}`, plain), reset(`reset-pk-${base}`, pk), reset(`reset-totp-${base}`, totp), reset(`reset-stale-${base}`, plain, { credential_digest: 'y'.repeat(64) }),
      reset(`reset-old-${base}`, plain, { expires_at: '2020-01-01' }), reset(`reset-agent-${base}`, agent), reset(`reset-lonely-${base}`, lonely));
    const setup = (t: string, user: string, session: string, o: object = {}) => insert('admin_auth_challenge', { token_hash: sha(t), kind: 'totp_enroll', admin_user_id: user, session_hash: sha(session), secret: sealTotpSecret(user, b32(secret)), epoch: 0, expires_at: new Raw("now() + interval '15 minutes'"), ...o });
    sql.push(setup(`setup-owner-${base}`, owner, `synthetic-${base}-owner`), setup(`setup-owner2-${base}`, owner, `synthetic-${base}-owner`, { secret: sealTotpSecret(owner, b32(other)) }), setup(`setup-both-${base}`, both, `synthetic-${base}-both`),
      setup(`setup-plain-${base}`, plain, `synthetic-${base}-plain`), setup(`setup-stale-${base}`, owner, `synthetic-${base}-owner`, { epoch: 4 }), setup(`setup-foreign-${base}`, owner, `synthetic-${base}-manager`));
    const verifier = `v-${'a'.repeat(50)}`, code = (t: string, o: object = {}) => insert('admin_handoff_code', { code_hash: sha(t), client_id: 'hub', redirect_uri: 'https://hub.example.com/cb', code_challenge: s256(verifier), admin_user_id: owner, session_id: ownerSession, epoch: 0, expires_at: new Raw("now() + interval '1 hour'"), ...o });
    sql.push(code(`hcode-1-${base}`), code(`hcode-2-${base}`), code(`hcode-3-${base}`), code(`hcode-old-${base}`, { expires_at: '2020-01-01' }), code(`hcode-epoch-${base}`, { epoch: 3 }), code(`hcode-session-${base}`, { session_id: w.id('22', 20) }), code(`hcode-client-${base}`, { client_id: 'other' }));
    const hubSecret = 'hub-secret';
    sql.push(`UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin`);
    await seed(sql);
    // Every route once as every kind of caller. The bodies and ids change nothing for a caller who is let in.
    const matrix: Send[] = [
      { m: 'GET', p: '/v1/admin/capabilities' },
      { m: 'GET', p: '/v1/admin/branding' },
      { m: 'GET', p: '/v1/admin/me' },
      { m: 'GET', p: '/v1/admin/2fa' },
      { m: 'GET', p: '/v1/admin/settings/security' },
      { m: 'GET', p: '/v1/admin/agents' },
      { m: 'POST', p: '/v1/admin/login', body: { email: 'nobody@example.com', password: 'x' } },
      { m: 'POST', p: '/v1/admin/login/2fa', body: { challengeToken: 'z'.repeat(43), code: '123456' } },
      { m: 'POST', p: '/v1/admin/password/forgot', body: { email: 'nobody@example.com' } },
      { m: 'POST', p: '/v1/admin/password/reset/check', body: { token: 'unknown' } },
      { m: 'POST', p: '/v1/admin/password/reset', body: { token: 'x'.repeat(20), password: 'a new password 1' } },
      { m: 'POST', p: '/v1/admin/2fa/disable', body: { code: '000000', password: 'bad' } },
      { m: 'POST', p: '/v1/admin/2fa/recovery-codes', body: { password: 'bad' } },
      { m: 'POST', p: '/v1/admin/password', body: { currentPassword: 'bad', newPassword: 'a brand new password' } },
      { m: 'POST', p: '/v1/admin/agents', body: { name: 'm', expiresAt: '2020-01-01T00:00:00Z' } },
      { m: 'POST', p: '/v1/admin/agents/ada000ff-0000-4000-8000-000000000001/rotate' },
      { m: 'DELETE', p: '/v1/admin/agents/ada000ff-0000-4000-8000-000000000001' },
      { m: 'POST', p: '/v1/admin/agents/browser-session' },
      { m: 'POST', p: '/v1/admin/handoff/authorize', body: { clientId: 'nope', redirectUri: 'https://hub.example.com/cb', state: 's'.repeat(20), codeChallenge: 'c'.repeat(43), codeChallengeMethod: 'S256' } },
      { m: 'POST', p: '/v1/admin/handoff/token', body: { grantType: 'authorization_code', clientId: 'nope', clientSecret: 'bad', redirectUri: 'https://hub.example.com/cb', code: 'x', codeVerifier: 'short' } },
    ];
    for (const as of ['owner', 'manager', 'staff', 'reader', 'other', 'agent', 'expired', 'nobody']) for (const s of matrix) await ask({ ...s, who: as });

    const person_who = ['plain', 'totp', 'pk', 'legacy', 'lonely', 'mixed'], staff_who = ['owner', 'manager', 'staff', 'reader', 'payer', 'both', 'other', 'agent', 'nobody', 'forged', 'expired', 'expiredAgent'];
    const who = () => pick([...staff_who, 'owner', 'owner', 'both', 'manager', 'agent', ...person_who]);
    const code6 = (s: string) => `{{totp:${s}}}`;
    const pick_email = () => pick([email('plain'), email('totp'), email('pk'), email('legacy'), email('lonely'), email('nopass'), email('mixed'), email('owner'), `Plain-${base}@EXAMPLE.com `, `agent-${base}@example.com`, `nobody-${base}@example.com`, 'bad', '']);
    const factor = () => pick<unknown>([undefined, undefined, code6(secret), code6(other), 'abcd-efgh-ijkl-mnop', 'ABCD-EFGH-IJKL-MNOP', 'abcdefghijklmnop', 'bcdefghijklmnopq', 'cdefghijklmnopqr', 'defghijklmnopqrs', 'usedusedusedused', '000000', '12345', ' ', 'x'.repeat(65)]);
    const flags = { logouts: 0, passwords: 0, removals: 0 };
    const tok = (kind: string, names: string[]) => `${kind}-${pick(names)}-${base}`;
    const some: (() => Send)[] = [
      () => ({ m: 'GET', p: '/v1/admin/me' }), () => ({ m: 'GET', p: '/v1/admin/2fa' }), () => ({ m: 'GET', p: '/v1/admin/capabilities', who: pick(['nobody', 'owner']) }),
      () => ({ m: 'GET', p: '/v1/admin/branding', who: 'nobody', h: pick<Record<string, string>>([{ 'x-store-slug': w.slugA }, { 'x-store-slug': w.slugB }, { 'x-store-slug': 'nope' }, {}]) }),
      () => ({ m: 'GET', p: '/v1/admin/settings/security' }), () => ({ m: 'GET', p: '/v1/admin/agents' }),
      () => ({ m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: pick_email(), password: pick([password, password, password, 'wrong password', '']), totp: factor(), returnToken: pick([undefined, true, false, 'x']) } }),
      () => ({ m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: pick([email('totp'), email('pk'), email('mixed')]), password } }),
      () => ({ m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: email('legacy'), password, returnToken: true } }),
      () => ({ m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: tok('chal', ['totp', 'totp2', 'pk', 'mixed', 'stale', 'epoch', 'old', 'used', 'spent', 'agent', 'last']), code: pick([code6(secret), code6(secret), code6(other), '000000', 'abcdefghijklmnop', 'bcdefghijklmnopq', 'defghijklmnopqrs', 'usedusedusedused', ' ', '1']), returnToken: pick([undefined, true]) } }),
      () => ({ m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: pick(['short', 'x'.repeat(129), 'z'.repeat(43)]), code: '123456' } }),
      () => ({ m: 'POST', p: '/v1/admin/password/forgot', who: 'nobody', body: { email: pick_email() }, net: pick(['ok', 'ok', 'refuse', 'throw']), h: pick<Record<string, string>>([{}, { 'x-store-slug': w.slugB }]) }),
      () => ({ m: 'POST', p: '/v1/admin/password/reset/check', who: 'nobody', body: { token: pick([tok('reset', ['plain', 'pk', 'stale', 'old', 'agent', 'totp', 'lonely']), 'unknown', '']) } }),
      () => ({ m: 'POST', p: '/v1/admin/password/reset', who: 'nobody', body: { token: pick([tok('reset', ['plain', 'plain2', 'pk', 'stale', 'old', 'agent', 'totp', 'lonely']), 'x'.repeat(20)]), password: pick(['a new password 1', 'short', 'another new password']) } }),
      () => (flags.logouts++ < 3 ? { m: 'POST', p: '/v1/admin/logout', who: pick([...staff_who, ...person_who]), h: pick<Record<string, string>>([{}, { 'x-csrf-token': 'bad' }]) } : { m: 'GET', p: '/v1/admin/me' }),
      () => ({ m: 'POST', p: '/v1/admin/logout', who: pick(['nobody', 'forged', 'expired']) }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/setup' }), () => ({ m: 'POST', p: '/v1/admin/2fa/setup', who: pick(person_who) }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/enable', body: { code: code6(secret), setupId: tok('setup', ['owner', 'owner2', 'both', 'plain', 'stale', 'foreign']) + (chance(0.1) ? 'x' : ''), password: pick([undefined, undefined, password, 'wrong password']) } }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/enable', who: pick(['owner', 'both', 'plain', 'manager']), body: { code: pick([code6(secret), code6(other), '123456', '']), setupId: pick([undefined, `setup-owner-${base}`, `setup-both-${base}`, `setup-plain-${base}`]), password: pick([undefined, password]) } }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/enable', body: { code: code6('some-client-secret-key-1'), secret: b32('some-client-secret-key-1'), password: pick([password, undefined, 'bad']) } }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/disable', who: pick(['owner', 'both', 'totp', 'mixed', 'plain', 'pk', 'agent']), body: { code: pick([code6(secret), code6(other), 'abcdefghijklmnop', '000000', 'usedusedusedused']), password: pick([password, password, 'bad']) } }),
      () => ({ m: 'POST', p: '/v1/admin/2fa/recovery-codes', who: pick(['owner', 'both', 'totp', 'mixed', 'pk', 'plain', 'agent']), body: { code: factor(), password: pick([password, password, 'bad']) } }),
      () => (flags.passwords++ < 3 ? { m: 'POST', p: '/v1/admin/password', who: pick(['owner', 'both', 'manager', 'totp', 'agent']), body: { currentPassword: pick([password, password, 'wrong']), newPassword: pick(['a brand new password', password, 'short', 'x'.repeat(257)]) } } : { m: 'GET', p: '/v1/admin/2fa' }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/security', body: { requireTotp: pick([true, false, 'x']) } }), () => ({ m: 'PATCH', p: '/v1/admin/settings/security', who: pick(['owner', 'both', 'manager', 'staff', 'reader', 'other', 'agent']), body: { requireTotp: pick([true, false]) } }),
      () => ({ m: 'POST', p: '/v1/admin/agents', who: pick(['owner', 'manager', 'staff', 'reader', 'other', 'agent', 'both']), body: pick<unknown>([{ name: ' Bot ' }, { name: 'Bot', role: 'manager', expiresAt: '2099-01-01T00:00:00Z' }, { name: 'Bot', role: 'owner' }, { name: '', role: 'staff' }, { name: 'x'.repeat(81) },
        { name: 'Bot', expiresAt: '2020-01-01T00:00:00Z' }, { name: 'Bot', expiresAt: 'tomorrow' }, { name: 'Bot', role: 'read_only', expiresAt: '2099-06-01T10:00:00.123+02:00' }]) }),
      () => ({ m: 'POST', p: `/v1/admin/agents/${pick([agent, w.id('ff', 1), 'nonsense', '{{sql:SELECT id AS v FROM admin_user WHERE kind = \'agent\' AND email LIKE \'%-agent-%\' ORDER BY id DESC LIMIT 1}}', owner])}/rotate`, who: pick(['owner', 'manager', 'staff', 'other', 'agent']) }),
      () => (flags.removals++ < 2 ? { m: 'DELETE', p: `/v1/admin/agents/${pick([agent, w.id('ff', 1), 'nonsense', gone, owner, '{{sql:SELECT id AS v FROM admin_user WHERE kind = \'agent\' AND email LIKE \'%-agent-%\' ORDER BY id DESC LIMIT 1}}'])}`, who: pick(['owner', 'manager', 'staff', 'other', 'agent']) } : { m: 'GET', p: '/v1/admin/agents' }),
      () => ({ m: 'POST', p: '/v1/admin/agents/browser-session', who: pick(['agent', 'agent', 'owner', 'expiredAgent', 'nobody', 'forged']) }),
      () => ({ m: 'POST', p: '/v1/admin/handoff/authorize', who: pick(['owner', 'both', 'manager', 'agent', 'nobody', 'expired', 'plain']), body: { clientId: pick(['hub', 'hub', 'nope']), redirectUri: pick(['https://hub.example.com/cb', 'https://hub.example.com/cb', 'https://evil.example.com/cb']), state: pick(['s'.repeat(20), 'short', 'a~b.c-d_e'.padEnd(20, 'x')]), codeChallenge: pick([s256(verifier), s256(verifier), 'bad']), codeChallengeMethod: pick(['S256', 'S256', 'plain']) } }),
      () => ({ m: 'POST', p: '/v1/admin/handoff/token', who: 'nobody', body: { grantType: 'authorization_code', clientId: pick(['hub', 'hub', 'nope']), clientSecret: pick([hubSecret, hubSecret, 'bad']), redirectUri: pick(['https://hub.example.com/cb', 'https://hub.example.com/cb', 'https://x.example.com']), code: pick(['hcode-1', 'hcode-2', 'hcode-3', 'hcode-old', 'hcode-epoch', 'hcode-session', 'hcode-client', 'hcode-1']) + `-${base}`, codeVerifier: pick([verifier, verifier, 'v'.repeat(43), 'short']) } }),
    ];
    // The paths that succeed, in a fixed order, so that every route has an answer to compare that is not a refusal.
    const hcode = (n: string, v: string = verifier) => ({ m: 'POST', p: '/v1/admin/handoff/token', who: 'nobody', body: { grantType: 'authorization_code', clientId: 'hub', clientSecret: hubSecret, redirectUri: 'https://hub.example.com/cb', code: `hcode-${n}-${base}`, codeVerifier: v } }) as Send;
    const happy: Send[] = [
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-totp-${base}`, code: code6(secret), returnToken: true } },
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-pk-${base}`, code: 'bcdefghijklmnopq' } },
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-mixed-${base}`, code: code6(other) } },
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-totp2-${base}`, code: '000000' } },
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-totp2-${base}`, code: code6(secret) } },
      { m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-totp2-${base}`, code: code6(secret) } },
      { m: 'POST', p: '/v1/admin/handoff/authorize', who: 'owner', body: { clientId: 'hub', redirectUri: 'https://hub.example.com/cb', state: 'state-0123456789-abcdef', codeChallenge: s256(verifier), codeChallengeMethod: 'S256' } },
      hcode('1'), hcode('1'), hcode('2', 'v'.repeat(43)), hcode('3'), hcode('epoch'), hcode('old'), hcode('client'),
      { m: 'PATCH', p: '/v1/admin/settings/security', who: 'both', body: { requireTotp: false } },
      { m: 'POST', p: '/v1/admin/password', who: 'both', body: { currentPassword: password, newPassword: 'a brand new password' } },
      { m: 'GET', p: '/v1/admin/me', who: 'both' },
      { m: 'POST', p: '/v1/admin/2fa/recovery-codes', who: 'totp', body: { code: code6(secret), password } },
      { m: 'POST', p: '/v1/admin/2fa/recovery-codes', who: 'pk', body: { code: 'bcdefghijklmnopq', password } },
      { m: 'POST', p: '/v1/admin/2fa/enable', who: 'owner', body: { code: code6(secret), setupId: `setup-owner-${base}` } },
      { m: 'POST', p: '/v1/admin/2fa/disable', who: 'owner', body: { code: code6(secret), password } },
      { m: 'POST', p: '/v1/admin/2fa/enable', who: 'plain', body: { code: code6(secret), setupId: `setup-plain-${base}`, password } },
      { m: 'POST', p: '/v1/admin/agents', who: 'manager', body: { name: 'Happy', role: 'manager', expiresAt: '2099-01-01T00:00:00Z' } },
      { m: 'POST', p: '/v1/admin/agents/{{sql:SELECT id AS v FROM admin_user WHERE kind = \'agent\' AND email LIKE \'%-agent-%\' ORDER BY id DESC LIMIT 1}}/rotate', who: 'manager' },
      { m: 'POST', p: '/v1/admin/password/reset', who: 'nobody', body: { token: `reset-plain-${base}`, password: 'another new password' } },
      { m: 'POST', p: '/v1/admin/password/reset', who: 'nobody', body: { token: `reset-pk-${base}`, password: 'another new password' } },
      { m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: email('pk'), password: 'another new password', totp: 'bcdefghijklmnopq' } },
    ];
    for (const s of happy) await ask(s);
    for (let i = 0; i < 190; i++) { const s = pick(some)(); await ask({ ...s, who: s.who ?? who() }); }
    // Lockouts: a wrong password over and over for one account, then the right one.
    for (let i = 0; i < 10; i++) await ask({ m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: email('plain'), password: 'wrong password' } });
    await ask({ m: 'POST', p: '/v1/admin/login', who: 'nobody', body: { email: email('plain'), password } });
    for (let i = 0; i < 6; i++) await ask({ m: 'POST', p: '/v1/admin/login/2fa', who: 'nobody', body: { challengeToken: `chal-last-${base}`, code: '000000' } });
    for (let i = 0; i < 12; i++) await ask({ m: 'POST', p: '/v1/admin/password/forgot', who: 'nobody', body: { email: email('plain') } });
    for (let i = 0; i < 32; i++) await ask({ m: 'POST', p: '/v1/admin/password/reset/check', who: 'nobody', body: { token: 'unknown' } });
    for (const [m, p] of [['POST', '/v1/admin/login'], ['POST', '/v1/admin/2fa/enable'], ['PATCH', '/v1/admin/settings/security'], ['POST', '/v1/admin/agents']] as const) await ask({ m, p, who: 'owner', raw: pick(['{', '', '[]', 'null']), h: pick([{ 'content-type': 'application/json' }, {}]) });
    void legacy; void nopass; void lonely;
  }, { place: 3, keyed: ['admin_user', 'session', 'admin_api_token', 'admin_recovery_code'], dumps: (w) => {
    const base = w.slugA.slice(4, 12);
    // Rows that differ only in a hash would be one line to the comparison: the tokens this file seeded are named, the ones the engine issued are not.
    const named = (kind: string, names: string[], pattern: (n: string) => string = (n) => `${kind}-${n}-${base}`) => names.map((n) => ` WHEN '${sha(pattern(n))}' THEN '${kind}-${n}'`).join('');
    const challenges = named('chal', ['totp', 'totp2', 'pk', 'mixed', 'stale', 'epoch', 'old', 'used', 'spent', 'agent', 'last']) + named('reset', ['plain', 'plain2', 'pk', 'stale', 'old', 'agent', 'totp', 'lonely']) + named('setup', ['owner', 'owner2', 'both', 'plain', 'stale', 'foreign']);
    const codes = named('hcode', ['1', '2', '3', 'old', 'epoch', 'session', 'client']);
    const mine = `admin_user_id IN (SELECT id FROM admin_user WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com' OR email LIKE '%agents.invalid')`;
    return [
      `SELECT 'admin_user ' || (to_jsonb(x) - 'password_hash' - 'totp_secret')::text || ' hash=' || coalesce(split_part(password_hash, '$', 2) || split_part(password_hash, '$', 3) || split_part(password_hash, '$', 4), 'none') || ' totp=' || (totp_secret IS NOT NULL)::text FROM admin_user x WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com' OR email LIKE '%agents.invalid'`,
      `SELECT 'session ' || (to_jsonb(x) - 'last_seen_at' - 'expires_at')::text || ' minutes=' || CASE WHEN expires_at <= created_at THEN 'past' WHEN expires_at > created_at + interval '30 days' THEN 'far' ELSE round(extract(epoch FROM expires_at - created_at) / 60)::text END FROM session x WHERE ${mine}`,
      `SELECT 'member ' || to_jsonb(x)::text FROM admin_user_store x WHERE store_id IN ('${w.a}', '${w.b}')`,
      `SELECT 'challenge ' || jsonb_set(to_jsonb(x) - 'secret' - 'credential_digest', '{token_hash}', to_jsonb(CASE token_hash ${challenges} ELSE 'issued' END))::text || ' secret=' || (secret IS NOT NULL)::text || ' digest=' || (credential_digest IS NOT NULL)::text FROM admin_auth_challenge x WHERE ${mine}`,
      `SELECT 'recovery ' || (to_jsonb(x) - 'code_hash')::text FROM admin_recovery_code x WHERE ${mine}`,
      `SELECT 'step ' || (to_jsonb(x) - 'step')::text || ' near=' || (abs(step - floor(extract(epoch FROM used_at) / 30)) <= 1)::text FROM admin_totp_used_step x WHERE ${mine}`,
      `SELECT 'handoff ' || jsonb_set(to_jsonb(x), '{code_hash}', to_jsonb(CASE code_hash ${codes} ELSE 'issued' END))::text FROM admin_handoff_code x WHERE ${mine}`,
      `SELECT 'passkey ' || (to_jsonb(x) - 'public_key')::text FROM admin_passkey_credential x WHERE ${mine}`,
      `SELECT 'token ' || to_jsonb(x)::text FROM admin_api_token x WHERE store_id IN ('${w.a}', '${w.b}')`,
    ];
  } });
  expect(calls).toBeDefined();
}, 3000000);
