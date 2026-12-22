/** Sessions, passwords, authenticator secrets, recovery codes, sign-in challenges, agent tokens and passkeys written by one
 *  engine, used on the other. Both engines run on ONE database, seeded with journey.sql and admin.sql, with
 *  STOREFRONT_URL=https://store.example.com. Usage: identity.mjs <baseTS> <baseGo> */
import { createHash, createHmac, generateKeyPairSync, randomBytes, sign } from 'node:crypto';

const [, , TS, GO] = process.argv, engines = { ts: TS, go: GO }, other = { ts: 'go', go: 'ts' };
let checks = 0, bad = 0;
async function call(engine, method, path, { body, token, cookies = {}, headers = {} } = {}) {
  const h = { 'x-store-slug': 'phase0-shop', ...headers };
  if (token) h.authorization = `Bearer ${token}`;
  if (body !== undefined) h['content-type'] = 'application/json';
  if (Object.keys(cookies).length) h.cookie = Object.entries(cookies).map(([k, v]) => `${k}=${v}`).join('; ');
  const res = await fetch(engines[engine] + path, { method, headers: h, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await res.text();
  let json = {}; try { json = JSON.parse(text); } catch { /* not JSON */ }
  const set = Object.fromEntries(res.headers.getSetCookie().map((c) => c.split(';')[0].split(/=(.*)/s).slice(0, 2)));
  return { status: res.status, json, cookies: set, text };
}
function check(name, ok, seen) { checks++; if (!ok) { bad++; console.log(`FAIL ${name}${seen ? `: ${seen.status} ${seen.text.slice(0, 200)}` : ''}`); } else console.log(`ok ${name}`); }
async function must(name, promise, status = 200) { const r = await promise; check(name, r.status === status, r); return r; }

const email = (who) => `journey-${who}@example.com`, first = 'journey password 1';
const signIn = (engine, who, password, more = {}) => call(engine, 'POST', '/v1/admin/login', { body: { email: email(who), password, returnToken: true, ...more } });

// ── passwords and sessions
for (const a of ['ts', 'go']) {
  const b = other[a], s = await must(`${a}: password sign-in`, signIn(a, 'admin', first));
  await must(`a ${a} session works in ${b} (bearer)`, call(b, 'GET', '/v1/admin/me', { token: s.json.token }));
  await must(`a ${a} session works in ${b} (cookie)`, call(b, 'GET', '/v1/admin/me', { cookies: { sr_admin: s.cookies.sr_admin } }));
  await must(`${b} signs the ${a} session out`, call(b, 'POST', '/v1/admin/logout', { token: s.json.token, body: {} }));
  await must(`and ${a} refuses it`, call(a, 'GET', '/v1/admin/me', { token: s.json.token }), 401);
}
let password = first;
for (const a of ['go', 'ts']) {
  const b = other[a], s = await signIn(a, 'admin', password), next = `changed by ${a} 12345`;
  await must(`${a}: step up`, call(a, 'POST', '/v1/admin/step-up', { token: s.json.token, body: { password } }));
  await must(`${a}: change the password (step-up stamped by ${a})`, call(a, 'POST', '/v1/admin/password', { token: s.json.token, body: { currentPassword: password, newPassword: next } }));
  password = next;
  await must(`a password hashed by ${a} signs in on ${b}`, signIn(b, 'admin', password));
}

// ── agent tokens
const boss = (await signIn('go', 'admin', password)).json.token;
for (const a of ['go', 'ts']) {
  const b = other[a], agent = await must(`${a}: an agent seat`, call(a, 'POST', '/v1/admin/agents', { token: boss, body: { name: `made by ${a}`, role: 'manager' } }));
  await must(`an agent token made by ${a} works in ${b}`, call(b, 'GET', '/v1/admin/products', { token: agent.json.token }));
  const browser = await must(`${b}: the ${a} agent token becomes a browser session`, call(b, 'POST', '/v1/admin/agents/browser-session', { token: agent.json.token, body: {} }));
  await must(`which works in ${a}`, call(a, 'GET', '/v1/admin/products', { cookies: { sr_admin: browser.cookies.sr_admin } }));
  await must(`${b} rotates it`, call(b, 'POST', `/v1/admin/agents/${agent.json.adminUserId}/rotate`, { token: boss, body: {} }));
  await must(`and ${a} refuses the old token`, call(a, 'GET', '/v1/admin/products', { token: agent.json.token }), 401);
}

// ── passkeys and the recovery codes that come with the first one
const b64u = (b) => Buffer.from(b).toString('base64url'), sha256 = (b) => createHash('sha256').update(b).digest(), RP = 'store.example.com', ORIGIN = 'https://store.example.com';
const cbor = (major, n) => (n < 24 ? Buffer.from([major << 5 | n]) : n < 256 ? Buffer.from([major << 5 | 24, n]) : Buffer.from([major << 5 | 25, n >> 8, n & 255]));
const cText = (s) => Buffer.concat([cbor(3, s.length), Buffer.from(s)]), cBytes = (b) => Buffer.concat([cbor(2, b.length), b]);
function authenticator() {
  const id = randomBytes(16), keys = generateKeyPairSync('ec', { namedCurve: 'P-256' }), jwk = keys.publicKey.export({ format: 'jwk' });
  const cose = Buffer.concat([Buffer.from([0xa5, 0x01, 0x02, 0x03, 0x26, 0x20, 0x01, 0x21, 0x58, 0x20]), Buffer.from(jwk.x, 'base64url'), Buffer.from([0x22, 0x58, 0x20]), Buffer.from(jwk.y, 'base64url')]);
  const data = (type, challenge) => Buffer.from(JSON.stringify({ type, challenge, origin: ORIGIN, crossOrigin: false }));
  let counter = 0;
  const wrap = (response) => ({ id: b64u(id), rawId: b64u(id), type: 'public-key', response, clientExtensionResults: {} });
  return {
    attest(challenge) {
      const authData = Buffer.concat([sha256(RP), Buffer.from([0x45]), Buffer.alloc(4), Buffer.alloc(16), Buffer.from([0, id.length]), id, cose]);
      const object = Buffer.concat([Buffer.from([0xa3]), cText('fmt'), cText('none'), cText('attStmt'), Buffer.from([0xa0]), cText('authData'), cBytes(authData)]);
      return wrap({ clientDataJSON: b64u(data('webauthn.create', challenge)), attestationObject: b64u(object) });
    },
    assert(challenge, handle) {
      const n = Buffer.alloc(4); n.writeUInt32BE(++counter);
      const authData = Buffer.concat([sha256(RP), Buffer.from([0x05]), n]), client = data('webauthn.get', challenge);
      return wrap({ clientDataJSON: b64u(client), authenticatorData: b64u(authData), signature: b64u(sign('sha256', Buffer.concat([authData, sha256(client)]), { key: keys.privateKey, dsaEncoding: 'der' })), userHandle: handle });
    },
  };
}
const handles = { clerk: b64u(sha256('sellright-admin:eeeeeeee-0000-4000-8000-000000000002')), reader: b64u(sha256('sellright-admin:eeeeeeee-0000-4000-8000-000000000003')) };
for (const [a, who] of [['go', 'clerk'], ['ts', 'reader']]) {
  const b = other[a], key = authenticator(), s = await signIn(a, who, first);
  const options = await must(`${a}: passkey registration options`, call(a, 'POST', '/v1/admin/passkeys/register/options', { token: s.json.token, body: {} }));
  const added = await must(`${b} verifies a registration ${a} began`, call(b, 'POST', '/v1/admin/passkeys/register/verify', { token: s.json.token, cookies: { sr_pk_nonce: options.cookies.sr_pk_nonce, sr_csrf: 'c5' }, headers: { 'x-csrf-token': 'c5' }, body: { response: key.attest(options.json.options.challenge), label: `added via ${b}` } }));
  const codes = added.json.recoveryCodes ?? [];
  check(`${b} issued recovery codes`, codes.length === 10, added);
  for (const c of [a, b]) {
    const o = await call(c, 'POST', '/v1/admin/passkeys/login/options', { body: {} });
    const in_ = await must(`a passkey registered through ${b} signs in on ${c}`, call(c, 'POST', '/v1/admin/passkeys/login/verify', { cookies: { sr_pk_nonce: o.cookies.sr_pk_nonce }, body: { response: key.assert(o.json.options.challenge, handles[who]), returnToken: true } }));
    await must(`the ${c} passkey session works in ${other[c]}`, call(other[c], 'GET', '/v1/admin/me', { token: in_.json.token }));
  }
  const challenge = await must(`${a}: the password now asks for a second step`, signIn(a, who, first));
  await must(`${a} redeems a recovery code issued by ${b}, on a challenge of ${a}`, call(a, 'POST', '/v1/admin/login/2fa', { body: { challengeToken: challenge.json.challengeToken, code: codes[0] } }));
  const second = await signIn(a, who, first);
  await must(`${b} redeems ${a}'s challenge with the next code`, call(b, 'POST', '/v1/admin/login/2fa', { body: { challengeToken: second.json.challengeToken, code: codes[1] } }));
  await must(`and ${a} knows that code is spent`, signIn(a, who, first, { totp: codes[1] }), 401);
}

// ── the authenticator app
function totp(secret, at) {
  let bits = ''; for (const c of secret) bits += 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c).toString(2).padStart(5, '0');
  const key = Buffer.from(bits.match(/.{8}/g).map((x) => parseInt(x, 2))), step = Buffer.alloc(8); step.writeBigUInt64BE(BigInt(Math.floor(at / 30000)));
  const h = createHmac('sha1', key).update(step).digest(), o = h[19] & 15;
  return String((h.readUInt32BE(o) & 0x7fffffff) % 1000000).padStart(6, '0');
}
{
  const s = await signIn('go', 'admin', password);
  const setup = await must('go: authenticator setup', call('go', 'POST', '/v1/admin/2fa/setup', { token: s.json.token, body: {} }));
  await must('ts opens the pending secret go sealed, and enables it', call('ts', 'POST', '/v1/admin/2fa/enable', { token: s.json.token, body: { code: totp(setup.json.secret, Date.now()), setupId: setup.json.setupId, password } }));
  const c = await must('go asks for the second step', signIn('go', 'admin', password));
  await must('go opens the secret ts sealed', call('go', 'POST', '/v1/admin/login/2fa', { body: { challengeToken: c.json.challengeToken, code: totp(setup.json.secret, Date.now() + 30000) } }));
  await must('ts refuses the time step go spent', signIn('ts', 'admin', password, { totp: totp(setup.json.secret, Date.now() + 30000) }), 401);
}
console.log(`${checks} cross-engine checks, ${bad} failed`);
process.exit(bad ? 1 : 0);
