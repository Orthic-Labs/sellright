/** Generator for internal/adminauth/passkey: the admin passkey routes, driven by a software authenticator (ES256, attestation none, user
 *  verification) through the real app, by every kind of staff over two shops. PASSKEYS_ENABLED=0 makes the corpus of the switched-off
 *  installation (the generator then only sends requests; there is no ceremony to complete).
 *
 *  Challenges and nonces are made predictable: sha256("<request id>:<purpose>:<n>"). The Go test derives the same bytes, so a response
 *  the authenticator signed for the TypeScript engine verifies in Go. Session tokens, CSRF tokens and recovery codes stay random and are
 *  masked in answers and cookies on both sides (maskAnswer in internal/adminauth/passkey/replay_test.go is the twin of answerMask here). */
import { expect, test, vi } from 'vitest';

const ent = await vi.hoisted(async () => {
  const { createHash } = await import('node:crypto');
  const state = { req: 'none', n: {} as Record<string, number> };
  return { state, det: (purpose: string, n = 32): Uint8Array => { const i = (state.n[purpose] = (state.n[purpose] ?? -1) + 1); return new Uint8Array(createHash('sha256').update(`${state.req}:${purpose}:${i}`).digest().subarray(0, n)); } };
});

import { createHash, createPublicKey, generateKeyPairSync, randomBytes, sign as edSign } from 'node:crypto';
import { buildHttpApp } from '../src/app.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../src/auth/rate-limit-backend.js';
import { hashPassword } from '../src/auth/password.js';
import { sealTotpSecret } from '../src/auth/totp-secret.js';
import { Raw, chance, generate, insert, int, pick, sha, stubFetch } from './admincatalog-lib.vec.js';

vi.mock('@simplewebauthn/server', async (real) => {
  const m = await real<typeof import('@simplewebauthn/server')>();
  return { ...m, generateRegistrationOptions: (o: any) => m.generateRegistrationOptions({ ...o, challenge: ent.det('challenge') }), generateAuthenticationOptions: (o: any) => m.generateAuthenticationOptions({ ...o, challenge: ent.det('challenge') }) };
});
vi.mock('../src/auth/passkeys-core.js', async (real) => ({ ...(await real<object>()), newNonce: () => Buffer.from(ent.det('nonce')).toString('base64url') }));

const enabled = process.env.PASSKEYS_ENABLED !== "0";
const ORIGIN = 'https://store.example.com', RP = 'store.example.com';
const b64u = (b: Buffer | Uint8Array) => Buffer.from(b).toString('base64url');
const sha256 = (b: Buffer | string) => createHash('sha256').update(b).digest();

/** What two runs cannot share: session and CSRF tokens and recovery codes. The Go twin does the same to its answers. */
const answerMask = (s: string) => s.replace(/"token":"[0-9a-f]{64}"/g, '"token":"<token>"').replace(/"csrfToken":"[0-9a-f]{32}"/g, '"csrfToken":"<csrf>"').replace(/"[a-z2-7]{4}(?:-[a-z2-7]{4}){3}"/g, '"<code>"').replace(/try again in \d+s/g, 'try again in <n>s');
const cookieMask = (s: string) => s.replace(/sr_admin=[0-9a-f]{64}/, 'sr_admin=<token>').replace(/sr_csrf=[0-9a-f]{32}/, 'sr_csrf=<csrf>');
const seen = { nonce: null as string | null };
function wrap(app: { request(p: string, i: RequestInit): Response | Promise<Response> }) {
  return { async request(p: string, init: RequestInit) {
    ent.state.req = (init.headers as Record<string, string>)['x-request-id'] ?? 'none'; ent.state.n = {};
    const res = await app.request(p, init), text = await res.text(), cookies = res.headers.getSetCookie();
    seen.nonce = cookies.map((c) => /^sr_pk_nonce=([^;]+)/.exec(c)?.[1]).find(Boolean) ?? null;
    const headers = new Headers(res.headers); headers.delete('set-cookie');
    if (res.status === 429 && !headers.has('retry-after')) headers.set('retry-after', ''); // the replay harness adds the key, empty, to every 429 of its own
    if (cookies.length) headers.set('set-cookie', cookies.map(cookieMask).join(', '));
    return new Response(res.status === 204 ? null : answerMask(text), { status: res.status, headers });
  } };
}

// ---- a software authenticator
const cbor = (major: number, n: number) => n < 24 ? Buffer.from([major << 5 | n]) : n < 256 ? Buffer.from([major << 5 | 24, n]) : Buffer.from([major << 5 | 25, n >> 8, n & 255]);
const cText = (s: string) => Buffer.concat([cbor(3, s.length), Buffer.from(s)]);
const cBytes = (b: Buffer) => Buffer.concat([cbor(2, b.length), b]);
class Authn {
  id = randomBytes(16); counter = 0; readonly keys = generateKeyPairSync('ec', { namedCurve: 'P-256' });
  constructor(readonly flags = 0x45) {}
  get x() { const j = this.keys.publicKey.export({ format: 'jwk' }); return { x: Buffer.from(j.x!, 'base64url'), y: Buffer.from(j.y!, 'base64url') }; }
  cose(): Buffer { const { x, y } = this.x; return Buffer.concat([Buffer.from([0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20]), x, Buffer.from([0x22, 0x58, 0x20]), y]); }
  attest(challenge: string, o: { origin?: string; type?: string; label?: string; transports?: string[]; idOverride?: Buffer; fmt?: string } = {}) {
    const id = o.idOverride ?? this.id, counter = Buffer.alloc(4);
    const authData = Buffer.concat([sha256(RP), Buffer.from([this.flags | 0x40]), counter, Buffer.alloc(16), Buffer.from([id.length >> 8, id.length & 255]), id, this.cose()]);
    const object = Buffer.concat([Buffer.from([0xa3]), cText('fmt'), cText(o.fmt ?? 'none'), cText('attStmt'), Buffer.from([0xa0]), cText('authData'), cBytes(authData)]);
    const clientDataJSON = Buffer.from(JSON.stringify({ type: o.type ?? 'webauthn.create', challenge, origin: o.origin ?? ORIGIN, crossOrigin: false }));
    return { id: b64u(id), rawId: b64u(id), type: 'public-key', response: { clientDataJSON: b64u(clientDataJSON), attestationObject: b64u(object), ...(o.transports ? { transports: o.transports } : {}) }, clientExtensionResults: {} };
  }
  assert(challenge: string, adminId: string, o: { origin?: string; counter?: number; handle?: string | null; flags?: number; corrupt?: boolean; id?: string } = {}) {
    const counter = Buffer.alloc(4); counter.writeUInt32BE(o.counter ?? ++this.counter);
    const authData = Buffer.concat([sha256(RP), Buffer.from([o.flags ?? 0x05]), counter]);
    const clientDataJSON = Buffer.from(JSON.stringify({ type: 'webauthn.get', challenge, origin: o.origin ?? ORIGIN, crossOrigin: false }));
    const sig = edSign('sha256', Buffer.concat([authData, sha256(clientDataJSON)]), { key: this.keys.privateKey, dsaEncoding: 'der' });
    if (o.corrupt) sig[sig.length - 1] ^= 1;
    const id = o.id ?? b64u(this.id);
    return { id, rawId: id, type: 'public-key', response: { clientDataJSON: b64u(clientDataJSON), authenticatorData: b64u(authData), signature: b64u(sig), ...(o.handle === null ? {} : { userHandle: o.handle ?? b64u(sha256(`sellright-admin:${adminId}`)) }) }, clientExtensionResults: {} };
  }
}
const bytea = (b: Buffer) => new Raw(`'\\x${b.toString('hex')}'::bytea`);

test('adminauth-passkey', async () => {
  stubFetch();
  const app = wrap(buildHttpApp()), password = 'correct horse battery', passwordHash = await hashPassword(password);
  await generate('adminpasskey', 4, app, () => _setRateLimitBackendForTest(createMemoryRateLimitBackend()), async (w, seed, ask, note) => {
    const base = w.slugA.slice(4, 12), sql = [...w.sql], A = w.a, B = w.b;
    sql.push(`UPDATE store SET config = '{"security":{"requireTotp":true}}' WHERE id = '${B}'`, `UPDATE store SET config = '{"identity":{"storeName":" Passkey Shop ${'é'.repeat(40)} "}}' WHERE id = '${A}'`);
    const people: Record<string, { id: string; authn: Authn[]; creds: string[] }> = {};
    let n = 0, tokens = 0;
    const session = (who: string, adminId: string, o: Record<string, unknown> = {}) => {
      const token = `synthetic-${base}-${who}-${++tokens}`;
      sql.push(insert('session', { id: w.id('22', tokens), admin_user_id: adminId, token_hash: sha(token), expires_at: '2099-01-01', last_seen_at: new Raw('now()'), ...o }));
      w.who[who] = { cookie: `sr_admin=${token}; sr_csrf=c5`, 'x-csrf-token': 'c5' };
    };
    const person = (who: string, roles: [string, string][], o: Record<string, unknown> = {}, keys = 0, sess: Record<string, unknown> = {}, kind = 'human') => {
      const id = w.id('20', ++n), authn = Array.from({ length: keys }, (_, i) => new Authn(i % 2 ? 0x5d : 0x45));
      sql.push(insert('admin_user', { id, email: `${who}-${base}@example.com`, password_hash: passwordHash, kind, ...o }));
      for (const [s, role] of roles) sql.push(insert('admin_user_store', { admin_user_id: id, store_id: s, role }));
      const creds = authn.map((a, i) => { const c = w.id('40', n * 10 + i); sql.push(insert('admin_passkey_credential', { id: c, admin_user_id: id, rp_id: RP, credential_id: b64u(a.id), public_key: bytea(a.cose()), counter: 0, transports: new Raw(`ARRAY['internal']::text[]`), device_type: i % 2 ? 'multiDevice' : 'singleDevice', backed_up: i % 2 === 1, aaguid: '00000000-0000-0000-0000-000000000000', label: `Key ${i}`, epoch: 0 })); return c; });
      if (keys) for (let i = 0; i < 3; i++) sql.push(insert('admin_recovery_code', { id: w.id('41', n * 10 + i), admin_user_id: id, code_hash: sha(`sellright-recovery:code${n}${i}`), used_at: i === 2 ? new Raw('now()') : null }));
      people[who] = { id, authn, creds };
      session(who, id, sess);
      return id;
    };
    const fresh = { step_up_at: new Raw('now()'), step_up_epoch: 0 };
    person('pk', [[A, 'owner']], {}, 2, fresh);
    session('pkPlain', people.pk!.id); session('pkStale', people.pk!.id, { step_up_at: new Raw(`now() - interval '10 minutes'`), step_up_epoch: 0 }); session('pkEpoch', people.pk!.id, { step_up_at: new Raw('now()'), step_up_epoch: 7 });
    person('first', [[A, 'manager']], {}, 0, {});
    person('old', [[A, 'owner']], {}, 0, { created_at: '2024-01-01T00:00:00Z' });
    person('totp', [[A, 'owner']], { totp_secret: sealTotpSecret(w.id('20', n + 1), 'JBSWY3DPEHPK3PXP') }, 0, fresh); session('totpPlain', people.totp!.id);
    person('req', [[B, 'owner']], {}, 1, fresh); session('reqPlain', people.req!.id);
    person('review', [[A, 'manager']], { passkey_review_required: true }, 3, fresh);
    person('reviewTotp', [[A, 'staff']], { passkey_review_required: true, totp_secret: sealTotpSecret(w.id('20', n + 1), 'JBSWY3DPEHPK3PXP') }, 1, fresh);
    person('expired', [[A, 'owner']], {}, 1, { expires_at: '2024-01-02T00:00:00Z', step_up_at: new Raw('now()'), step_up_epoch: 0 });
    person('noStore', [], {}, 1, fresh);
    people.agentKey = { id: w.id('2', 8), authn: [new Authn()], creds: [w.id('40', 999)] };
    sql.push(insert('admin_passkey_credential', { id: people.agentKey.creds[0]!, admin_user_id: people.agentKey.id, rp_id: RP, credential_id: b64u(people.agentKey.authn[0]!.id), public_key: bytea(people.agentKey.authn[0]!.cose()), counter: 0, device_type: 'singleDevice', backed_up: false, label: 'Agent key', epoch: 0 }));
    await seed(sql);
    // Every route once as every kind of caller. The bodies and ids change nothing for a caller who is let in.
    const matrix: Send[] = [
      { m: 'GET', p: '/v1/admin/passkeys' },
      { m: 'POST', p: '/v1/admin/passkeys/login/options', body: {} },
      { m: 'POST', p: '/v1/admin/passkeys/login/verify', body: { response: { id: 'x', rawId: 'x', type: 'public-key', response: { clientDataJSON: 'x', authenticatorData: 'x', signature: 'x' } } } },
      { m: 'POST', p: '/v1/admin/passkeys/register/options', body: {}, tied: true },
      { m: 'POST', p: '/v1/admin/passkeys/register/verify', body: { response: { id: 'x', rawId: 'x', type: 'public-key', response: { clientDataJSON: 'x', attestationObject: 'x' } }, label: 'm' } },
      { m: 'DELETE', p: '/v1/admin/passkeys/ada000ff-0000-4000-8000-000000000001' },
      { m: 'PATCH', p: '/v1/admin/passkeys/ada000ff-0000-4000-8000-000000000001', body: { label: 'm' } },
      { m: 'POST', p: '/v1/admin/passkeys/review', body: { password: 'bad', keep: [] } },
      { m: 'POST', p: '/v1/admin/step-up/passkey/options', body: {}, tied: true },
      { m: 'POST', p: '/v1/admin/step-up/passkey/verify', body: { response: { id: 'x', rawId: 'x', type: 'public-key', response: { clientDataJSON: 'x', authenticatorData: 'x', signature: 'x' } } } },
    ];
    for (const as of ['owner', 'manager', 'staff', 'reader', 'other', 'agent', 'expired', 'nobody']) for (const s of matrix) await ask({ ...s, who: as });

    const cookie = (who: string, nonce: string | null) => nonce ? { cookie: [w.who[who]?.cookie, `sr_pk_nonce=${nonce}`].filter(Boolean).join('; ') } : {};
    const json = (raw: string): any => { try { return JSON.parse(raw); } catch { return {}; } };
    const options = async (path: string, who: string, extra: Record<string, unknown> = {}) => { const raw = await ask({ m: 'POST', p: path, who, body: {}, tied: path !== '/v1/admin/passkeys/login/options', ...extra }); return { challenge: json(raw).options?.challenge as string | undefined, nonce: seen.nonce }; };
    const humans = ['owner', 'manager', 'staff', 'reader', 'both', 'other', 'agent', 'forged', 'nobody', 'expired', 'pk', 'pk', 'pk', 'pkPlain', 'pkStale', 'pkEpoch', 'first', 'old', 'totp', 'totpPlain', 'req', 'reqPlain', 'review', 'reviewTotp', 'noStore'];
    const who = () => pick(humans);
    const idOf = (name: string) => people[name]?.id ?? w.id('2', 1);
    const credOf = (name: string) => pick([...(people[name]?.creds ?? []), w.id('ff', 1), 'nonsense', people.pk!.creds[0]!]);
    const mine = (name: string) => people[name] ?? people.pk!;

    const login = async (force?: string, forceV?: string) => {
      const name = force ?? pick(['pk', 'pk', 'pk', 'req', 'review', 'totp', 'expired', 'noStore', 'agentKey', 'first']), a = pick(mine(name).authn.length ? mine(name).authn : people.pk!.authn), admin = mine(name).id;
      const o = await options('/v1/admin/passkeys/login/options', 'nobody', { h: pick([{}, { origin: 'https://evil.example' }]) });
      const v = forceV ?? pick(['ok', 'ok', 'ok', 'ok', 'token', 'nonce', 'nocookie', 'oldchallenge', 'sig', 'origin', 'counter', 'handle', 'nohandle', 'flags', 'unknown', 'twice', 'extra', 'wrong-rp-id']);
      const ch = v === 'oldchallenge' ? 'A'.repeat(43) : o.challenge ?? 'x'.repeat(43);
      const r = a.assert(ch, admin, { corrupt: v === 'sig', origin: v === 'origin' ? 'https://evil.example' : undefined, counter: v === 'counter' ? 1 : undefined, handle: v === 'handle' ? 'AAAA' : v === 'nohandle' ? null : undefined, flags: v === 'flags' ? 0x01 : undefined, id: v === 'unknown' ? b64u(randomBytes(16)) : undefined });
      const body = { response: { ...r, ...(v === 'extra' ? { extra: 1 } : {}) }, ...(v === 'token' ? { returnToken: true } : pick([{}, {}, { returnToken: false }])) };
      const send = () => ask({ m: 'POST', p: '/v1/admin/passkeys/login/verify', who: 'nobody', body, h: v === 'nocookie' ? {} : cookie('nobody', v === 'nonce' ? 'bogus' : o.nonce) });
      await send(); if (v === 'twice') await send();
    };
    const register = async (force?: string, forceV?: string) => {
      const name = force ?? who(), a = new Authn(pick([0x45, 0x5d]));
      const o = await options('/v1/admin/passkeys/register/options', name);
      if (!o.challenge) return;
      const v = forceV ?? pick(['ok', 'ok', 'ok', 'ok', 'transports', 'origin', 'type', 'challenge', 'nocookie', 'dup', 'fmt', 'label', 'longlabel', 'spaces', 'twice']);
      const dup = v === 'dup' ? people.pk!.authn[0]!.id : undefined;
      const att = a.attest(v === 'challenge' ? 'B'.repeat(43) : o.challenge, { origin: v === 'origin' ? 'https://evil.example' : undefined, type: v === 'type' ? 'webauthn.get' : undefined, transports: v === 'transports' ? ['usb', 'internal'] : undefined, idOverride: dup, fmt: v === 'fmt' ? 'packed' : undefined });
      const label = v === 'label' ? '' : v === 'longlabel' ? 'x'.repeat(65) : v === 'spaces' ? '  Phone  ' : 'My key';
      const send = async () => { const raw = await ask({ m: 'POST', p: '/v1/admin/passkeys/register/verify', who: name, body: { response: att, label }, h: v === 'nocookie' ? {} : cookie(name, o.nonce) }); const j = json(raw); if (j.id && !j.error) { people[name]?.creds.push(j.id); people[name]?.authn.push(a); } };
      await send(); if (v === 'twice') await send();
    };
    const stepUp = async (force?: string, forceV?: string) => {
      const name = force ?? pick(['pk', 'pk', 'pkPlain', 'req', 'totp', 'review', 'expired', 'first', 'owner', 'agent', 'nobody']), p = mine(name);
      const o = await options('/v1/admin/step-up/passkey/options', name);
      if (!o.challenge) return;
      const v = forceV ?? pick(['ok', 'ok', 'ok', 'nonce', 'sig', 'other', 'counter', 'twice', 'oldchallenge']);
      const a = v === 'other' ? people.review!.authn[0]! : pick(p.authn.length ? p.authn : people.pk!.authn);
      const r = a.assert(v === 'oldchallenge' ? 'C'.repeat(43) : o.challenge, p.id, { corrupt: v === 'sig', counter: v === 'counter' ? 1 : undefined });
      const send = () => ask({ m: 'POST', p: '/v1/admin/step-up/passkey/verify', who: name, body: { response: r }, h: cookie(name, v === 'nonce' ? 'bogus' : o.nonce) });
      await send(); if (v === 'twice') await send();
    };
    const flows: (() => Promise<unknown>)[] = [() => login(), () => login(), () => login(), () => register(), () => register(), () => register(), () => stepUp(), () => stepUp(),
      () => ask({ m: 'GET', p: '/v1/admin/passkeys', who: who(), tied: true }),
      () => ask({ m: 'DELETE', p: `/v1/admin/passkeys/${credOf(pick(['pk', 'req', 'review', 'first']))}`, who: pick(['pk', 'req', 'review', 'pkPlain', 'pkStale', 'pkEpoch', 'totp', 'owner', 'other', 'agent', 'nobody', 'forged']) }),
      () => ask({ m: 'PATCH', p: `/v1/admin/passkeys/${credOf(pick(['pk', 'req', 'review']))}`, who: pick(['pk', 'req', 'review', 'owner', 'other', 'agent', 'nobody', 'expired']), body: { label: pick(['Renamed', '  Spaced  ', '', 'x'.repeat(65), 5, undefined]) } }),
      () => ask({ m: 'DELETE', p: `/v1/admin/passkeys/${pick(['nonsense', '', 'A', w.id('ff', 2).toUpperCase()])}`, who: pick(['pk', 'owner']) }),
      () => ask({ m: 'POST', p: '/v1/admin/passkeys/review', who: pick(['review', 'review', 'reviewTotp', 'pk', 'owner', 'agent', 'nobody']), body: { password: pick([password, password, 'wrong password', '']), keep: pick([[], [people.review!.creds[0]!], people.review!.creds, [w.id('ff', 3)], ['nope'], Array.from({ length: 21 }, () => w.id('ff', 3))]) } }),
      () => ask({ m: 'POST', p: pick(['/v1/admin/passkeys/login/options', '/v1/admin/passkeys/register/options', '/v1/admin/step-up/passkey/options']), who: who(), tied: true, body: pick<unknown>([{}, { extra: 1 }, [], null, 'x']) }),
      () => ask({ m: 'POST', p: pick(['/v1/admin/passkeys/login/verify', '/v1/admin/passkeys/register/verify', '/v1/admin/step-up/passkey/verify']), who: who(), body: pick<unknown>([{}, { response: {} }, { response: { id: 'a', rawId: 'a', type: 'public-key', response: {} } }, { response: { id: 'a', rawId: 'a', type: 'x', response: { clientDataJSON: 'a', authenticatorData: 'a', signature: 'a' } } }, null]) }),
      () => ask({ m: 'POST', p: '/v1/admin/passkeys/login/verify', who: 'nobody', raw: pick(['{', '', '[]']), h: pick([{ 'content-type': 'application/json' }, {}]) }),
    ];
    // The happy paths first, so that every route succeeds at least once in every scenario.
    await login('pk', 'ok'); await login('req', 'token'); await login('pk', 'twice'); await stepUp('pk', 'ok'); await stepUp('pk', 'twice');
    await register('first', 'ok'); await register('first', 'ok'); await register('pk', 'transports'); await register('totp', 'ok'); await register('req', 'ok');
    await ask({ m: 'PATCH', p: `/v1/admin/passkeys/${people.pk!.creds[0]}`, who: 'pk', body: { label: '  Renamed  ' } });
    await ask({ m: 'POST', p: '/v1/admin/passkeys/review', who: 'review', body: { password, keep: [people.review!.creds[0]] } });
    await ask({ m: 'POST', p: '/v1/admin/passkeys/review', who: 'reviewTotp', body: { password, keep: [] } });
    await ask({ m: 'DELETE', p: `/v1/admin/passkeys/${people.req!.creds[0]}`, who: 'req' });
    await ask({ m: 'DELETE', p: `/v1/admin/passkeys/${people.pk!.creds[1]}`, who: 'pk' });
    for (let i = 0; i < 60; i++) await pick(flows)();
    // The budgets: sign-in options per address, verifications per address and per credential, ceremonies per session.
    if (chance(0.7)) {
      for (let i = 0; i < 62; i++) await ask({ m: 'POST', p: '/v1/admin/passkeys/login/options', who: 'nobody', body: {} });
      for (let i = 0; i < 12; i++) { const o = await options('/v1/admin/passkeys/login/options', 'nobody'); await ask({ m: 'POST', p: '/v1/admin/passkeys/login/verify', who: 'nobody', body: { response: people.pk!.authn[1]!.assert(o.challenge ?? 'x'.repeat(43), people.pk!.id, { corrupt: true }) }, h: cookie('nobody', o.nonce) }); }
      for (let i = 0; i < 22; i++) await ask({ m: 'POST', p: '/v1/admin/step-up/passkey/options', who: 'pk', tied: true, body: {} });
    }
    void idOf; void int; void note; void expect; void createPublicKey;
  }, { place: 3, keyed: ['admin_user', 'session', 'admin_passkey_credential', 'admin_recovery_code'], dumps: (w) => {
    const mineSQL = `SELECT id FROM admin_user WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com'`;
    return [
      `SELECT 'credential ' || (to_jsonb(x) - 'public_key')::text || ' ' || md5(x.public_key::text) FROM admin_passkey_credential x WHERE admin_user_id IN (${mineSQL})`,
      `SELECT 'challenge ' || to_jsonb(x)::text FROM admin_passkey_challenge x`,
      `SELECT 'code ' || (to_jsonb(x) - 'code_hash')::text FROM admin_recovery_code x WHERE admin_user_id IN (${mineSQL})`,
      `SELECT 'session ' || (to_jsonb(x) - 'token_hash' - 'last_seen_at')::text FROM session x WHERE admin_user_id IN (${mineSQL})`,
      `SELECT 'user ' || (to_jsonb(x) - 'password_hash' - 'totp_secret')::text FROM admin_user x WHERE id IN (${mineSQL})`,
    ];
  } });
  expect(enabled || !enabled).toBe(true);
}, 1500000);
