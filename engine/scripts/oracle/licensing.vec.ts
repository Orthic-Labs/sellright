/** Differential scenarios for internal/licensing: the app routes, the admin routes, device leases and parallel activation. */
import { it } from 'vitest';
import { mkdirSync, writeFileSync } from 'node:fs';
import { chance, int, pick } from './fuzz-lib.js';
import { ADMIN, FAR, insert, LIMITED, OLD, READER, recorder, sha, Shop, soon, STAFF, type Step } from './licensing-lib.vec.js';
import { computeSig } from '../src/licensing/download-url.js';

const base = Number(process.env.FUZZ_SEED ?? 1) * 1e6 + 7e11, N = Number(process.env.FUZZ_N ?? 30);
const ends = () => pick([null, null, FAR, soon('40 days'), soon('2 hours'), soon('-1 second'), soon('-3 days')]);
const meta = () => pick([null, {}, [], { tier: 'pro' }, { tier: 'family' }, { tier: 'gold', features: ['a', { b: 1 }] }, { sandbox: true }, { only: 'mac' }, { only: 'computer' }, { scope: 'full', tier: 'pro' }, { frozen: true, tier: 'pro' }, { device_policy: 'pools-v1', tier: 'pro' }, { device_policy: 'old' }, { unlimited: true }]);
const hash = (i: number) => String(i).repeat(64).slice(0, 64);

it('writes the scenarios', async () => {
  const r = await recorder(); let n = base;
  const files = process.env.DOWNLOAD_DIR!; mkdirSync(files + '/sub', { recursive: true }); writeFileSync(files + '/app.zip', 'PK synthetic'); writeFileSync(files + '/sub/été.bin', Buffer.from([0, 255, 10])); writeFileSync(files + '/../outside.txt', 'secret');
  const world = (name: string) => {
    const w = new Shop(name, n++, 'acme').staff({ licenses: true, license_revocation: true }).customer(0, 'ann@example.com').customer(1, 'bob@example.com');
    const rel = (i: number, o: object) => w.add('app_release', { id: w.id('5', i), app_key: 'acme', version: `1.${i}.0`, channel: 'stable', platform: null, manifest: { version: `1.${i}.0`, notes: '<b>& ', n: 1.0, big: 1e21, 10: 'x', 2: 'y' }, published_at: OLD, ...o });
    rel(0, { published_at: '2025-01-01T00:00:00Z' }); rel(1, { platform: 'darwin', published_at: '2026-02-01T00:00:00.0005Z' }); rel(2, { channel: 'beta', manifest: [1, 'two'] }); rel(3, { app_key: 'other' }); rel(4, { channel: '', manifest: '"text"' });
    const art = (i: number, key: string, path: string, release: number, o: object = {}) => w.add('download_artifact', { id: w.id('6', i), app_release_id: w.id('5', release), artifact_key: key, path, sha256: pick([null, 'ab'.repeat(32)]), size_bytes: pick([null, 12, 5e9]), ...o });
    art(0, 'app.zip', 'app.zip', 0); art(1, 'été/🎉 x', 'sub/été.bin', 1); art(2, 'cdn', 'https://cdn.example.com/a b.zip?x=1', 0); art(3, 'evil', 'https://evil.example.org/a', 0); art(4, 'up', '../outside.txt', 0); art(5, 'dir', 'sub', 0); art(6, 'gone', 'nothing', 0); art(7, 'abs', '/etc/hostname', 0); art(8, 'self', '.', 0); art(9, 'theirs', 'app.zip', 3);
    return w;
  };
  const licence = (w: Shop, i: number, o: object = {}) => w.add('license', { id: w.id('3', i), app_key: 'acme', license_key: `KEY-${i}-${w.hex}`, status: pick(['active', 'active', 'active', 'active', 'revoked', 'expired']), source: pick(['order', 'admin']), seats: pick([1, 2, 2, 3, 0, -1]), expires_at: ends(), updates_until: ends(),
    metadata: meta(), customer_id: pick([null, w.id('1', 0)]), created_at: OLD, issued_by: pick([null, 'x']), ...o });

  for (let k = 0; k < N; k++) {
    const w = world('apps ' + k), rules = ['none', 'none', 'pools', 'scripted'][k % 4]!; const keys = Array.from({ length: 6 }, (_, i) => `KEY-${i}-${w.hex}`);
    for (let i = 0; i < 6; i++) licence(w, i);
    for (let i = 0; i < 8; i++) { const d = pick([1, 2, 3, 4]), gone = pick(['active', 'active', 'removed', 'revoked']); w.seed.push(insert('license_activation', { id: w.id('4', i), store_id: w.store, license_id: w.id('3', int(0, 5)), app_key: 'acme', device_id_hash: pick([hash(d), 'x' + i]), activation_token_hash: 'seed' + i + w.hex, device_label: 'old', device_class: pick([null, 'mac', 'windows', 'iphone', 'desktop', 'watch']), pool: pick([null, null, 'computer', 'mobile', '']),
      platform: null, state: gone, generation: int(0, 3), activated_at: OLD, last_seen_at: OLD, updated_at: OLD, lease_id: pick([null, w.id('7', i)]) }) + ' ON CONFLICT DO NOTHING'); }
    await r.open(w, pick([{}, { turnstile: { secretKey: 'ts-secret' } }, { turnstileSecret: ' spaced ', turnstile: { secretKey: 'no' } }])); await r.rules(rules);
    const tokens: string[] = ['none'], leases: string[] = [];
    const activate = (): Step => {
      const key = pick([...keys, ...keys, 'nope', '']), device = pick(['dev-1', 'dev-1', 'dev-2', 'dev-3', 'veto-1', 'crash-1']), name = 't' + tokens.length; tokens.push(name);
      const body: any = { app: 'acme', deviceId: device, licenseKey: key, version: pick([undefined, '', '1.2', 5]), platform: pick([undefined, undefined, 'mac', 'win', 'amiga']) };
      return chance(0.6) ? { method: 'POST', path: pick(['/v1', '/api']) + '/licenses/activate', body, headers: { 'x-entitlement-versions': pick(['2', '3,2', '']), ...(chance(0.05) ? { 'x-client': 'blocked' } : {}) }, keep: { [name]: 'activationToken' }, peer: '10.0.0.' + int(1, 9) }
        : { method: 'POST', path: '/v1/apps/acme/licenses/activate', body: { licenseKey: key, deviceId: device, deviceLabel: pick([undefined, 'Mac <1>', '', null]), platform: body.platform }, keep: { [name]: 'activationToken' }, peer: '10.0.0.' + int(1, 9) };
    };
    const token = () => chance(0.9) ? `{{${pick(tokens)}}}` : pick(['bad', 'locked', '']);
    for (let i = 0, m = int(14, 26); i < m; i++) await pick([
      async () => { await r.send(activate()); }, async () => { await r.send(activate()); }, async () => { await r.send(activate()); },
      async () => { await r.send({ method: 'POST', path: pick(['/v1', '/api']) + '/licenses/refresh', body: { app: pick(['acme', 'acme', 'acme', 'other']), activationToken: token(), deviceId: pick([undefined, undefined, 'dev-1', 'dev-2', '']) }, headers: { 'x-entitlement-versions': '2' } }); },
      async () => { await r.send({ method: 'POST', path: pick(['/v1', '/api']) + '/licenses/refresh', body: { app: 'acme', activationToken: token() } }); },
      async () => { await r.send({ method: 'POST', path: pick(['/v1', '/api']) + '/licenses/deactivate', body: { app: 'acme', activationToken: token() } }); },
      async () => { const app = pick(['x-viewright-app', 'x-app-key']); await r.send({ method: 'GET', path: '/releases/latest.json' + pick(['', '?channel=beta', '?channel=', '?platform=darwin', '?platform=windows', '?platform=&channel=none']), headers: { ...(chance(0.9) ? { [app]: pick(['acme', 'acme', 'nobody', '']) } : {}), ...pick([{ authorization: `Bearer ${token()}` }, { authorization: `bearer   ${token()}  ` }, { 'x-viewright-license': token() }, { authorization: 'Basic x' }, {}]), ...(chance(0.3) ? { 'x-viewright-device': pick(['dev-1', 'dev-2']) } : {}) } }); },
      async () => { await r.send({ method: 'GET', path: `/v1/apps/${pick(['acme', 'acme', 'other'])}/updates/latest` + pick(['', '?channel=beta', '?channel=a&channel=b', '?platform=darwin', '?channel=none', '?platform=x&platform=y&channel=1&channel=2']), headers: chance(0.9) ? { authorization: 'Bearer ' + pick([...keys, 'no']) } : {} }); },
      async () => { await r.send({ method: 'GET', path: `/v1/apps/acme/downloads/${encodeURIComponent(pick(['app.zip', 'app.zip', 'été/🎉 x', 'cdn', 'theirs', 'none']))}`, headers: chance(0.9) ? { authorization: 'Bearer ' + pick(keys) } : {}, keep: { link: 'url' } }); if (chance(0.7)) await r.send({ method: 'GET', path: '{{link}}' }); },
      async () => { const o = await r.call({ fn: 'lease', in: { appKey: 'acme', licenseKey: pick([...keys, 'no']), deviceIdHash: hash(int(1, 4)), platform: pick(['macos', 'windows', 'ios', 'ipados', 'android', 'linux', 'watchos', 'tvos', 'amiga', '']), deviceLabel: pick([undefined, null, 'L']), offeredVersions: pick([undefined, [2], [3]]) }, keep: { ['l' + leases.length]: 'lease.leaseId', ['lt' + leases.length]: 'activationToken', ['la' + leases.length]: 'activationId' } }); if (o[0]?.kind === 'ok') { leases.push('l' + leases.length); tokens.push('lt' + (leases.length - 1)); } },
      async () => { await r.call({ fn: 'renew', in: { appKey: 'acme', deviceIdHash: hash(int(1, 4)), leaseId: leases.length ? `{{${pick(leases)}}}` : w.id('7', int(0, 7)) } }); },
      async () => { await r.call({ fn: 'renew', in: { appKey: 'acme', deviceIdHash: hash(int(1, 4)), leaseId: w.id('7', int(0, 7)) } }); },
      async () => { await r.call({ fn: pick(['revokeDevice', 'revokeDevice']), in: { licenseId: w.id('3', int(0, 5)), activationId: w.id('4', int(0, 7)) } }); },
      async () => { if (leases.length) await r.call({ fn: 'removeDevice', in: { appKey: 'acme', deviceIdHash: hash(int(1, 4)), leaseId: `{{${pick(leases)}}}` } }); },
      async () => { await r.call({ fn: 'activate', in: { appKey: 'acme', licenseKey: pick(keys), deviceId: 'phone-' + int(1, 2), activationSource: pick(['phone', 'desktop', 'other', undefined]) }, keep: { ['t' + tokens.push('t' + tokens.length)]: 'activationToken' } }); },
      async () => { await r.call({ fn: 'recordToken', in: { activationId: w.id('4', int(0, 7)), appKey: 'acme' } }); },
      async () => { const email = pick(['new@example.com', 'New@Example.com', 'ann@example.com', 'veto@example.com', 'bad', '']); r.failMail(chance(0.1)); await r.send({ method: 'POST', path: pick(['/v1', '/api']) + '/licenses/trial', body: { app: 'acme', email, turnstileToken: pick(['good', 'good', 'good', undefined, ' ', 'no', 'odd', 'down', 'broken']), campaign: pick([undefined, 'spring', 5]) }, peer: '10.1.0.' + int(1, 30), keep: { trial: 'mail.key' } }); r.failMail(false); },
      async () => { await r.send({ method: 'POST', path: '/v1/licenses/activate', body: { app: 'acme', deviceId: 'dev-t', licenseKey: '{{trial}}' } }); },
      async () => { const id = pick([0, 1, 2, 3, 4, 5].map((i) => w.id('3', i)).concat('x', w.id('3', 9), 'ffffffff-ffff-ffff-ffff-ffffffffffff')), at = pick(['revoke', 'revoke', 'restore']); await r.send({ method: 'POST', path: `/v1/admin/licenses/${id}/${at}`, headers: w.as(pick([ADMIN, ADMIN, ADMIN, STAFF, READER, LIMITED])), body: at === 'revoke' ? pick([{}, { reason: ' refund ' }, { reason: '  ' }, { reason: 5 }, { reason: 'x'.repeat(501) }, 'null', undefined]) : undefined }); },
      async () => { await r.send({ method: 'GET', path: '/v1/pro/revocations', headers: { 'x-store-slug': pick(['-', '-', 'acme']) } }); },
      async () => { await r.sql(pick([`UPDATE license SET expires_at = now() + interval '1 day' WHERE id = '${w.id('3', 0)}'`, `UPDATE license_activation SET state = 'active' WHERE id = '${w.id('4', 0)}'`])); },
      async () => { await r.send({ method: 'GET', path: pick(['/v1/admin/licenses', '/v1/admin/licenses?appKey=', '/v1/admin/licenses/entitlement-inventory', '/v1/admin/licenses/entitlement-inventory?appKey=acme', '/v1/admin/licenses/entitlement-inventory?appKey=', '/v1/admin/apps/releases', '/v1/admin/apps/releases?channel=stable&appKey=acme', '/v1/admin/apps/releases?appKey=a&appKey=b', '/v1/admin/licenses?appKey=x&appKey=y']), headers: w.as(pick([ADMIN, STAFF, READER])) }); },
      async () => { await r.send({ method: 'POST', path: '/v1/admin/licenses', headers: w.as(pick([ADMIN, ADMIN, ADMIN, STAFF, READER, LIMITED])), body: pick([undefined, '{', 'null', '[]', { appKey: 'acme' }]) ?? { appKey: pick(['acme', 'solo', '']), seats: pick([undefined, 3, 0, 1.5, '2', null]), licenseDurationDays: pick([undefined, null, 10, 0, 1.5]), updatesDurationDays: pick([undefined, null, 30, -1]), email: pick([undefined, 'ann@example.com', 'ANN@example.com', 'nobody@example.com', 'no']), licenseKey: pick([undefined, undefined, 'VIP-' + i + w.hex, 'ab', keys[0]]), reason: pick(['support case', '  ok  ', ' x ', undefined, 5]), metadata: pick([undefined, { tier: 'pro', n: 1.0, big: 1e21 }, [], null]) } }); },
    ])();
    await r.close();
  }

  // One licence as it should go: two devices fit, the third waits until one leaves, and a revoked licence ends both.
  for (const rules of ['none', 'pools', 'scripted']) {
    const o = world('life ' + rules); licence(o, 0, { status: 'active', seats: 2, expires_at: null, updates_until: null, metadata: { tier: 'pro' } }); await r.open(o); await r.rules(rules); const send = (path: string, body: object, keep = {}) => r.send({ method: 'POST', path: '/v1/licenses/' + path, body: { app: 'acme', ...body }, keep }), key = 'KEY-0-' + o.hex;
    for (const d of [0, 1, 2]) await send('activate', { deviceId: 'dev-' + d, licenseKey: key }, { ['t' + d]: 'activationToken' }); for (const d of [0, 1]) await send('refresh', { activationToken: `{{t${d}}}`, deviceId: 'dev-' + d }); await send('refresh', { activationToken: '{{t0}}', deviceId: 'dev-1' });
    await r.send({ method: 'GET', path: '/releases/latest.json', headers: { 'x-app-key': 'acme', authorization: 'Bearer {{t0}}' } }); await r.send({ method: 'GET', path: '/v1/apps/acme/downloads/app.zip', headers: { authorization: 'Bearer ' + key }, keep: { link: 'url' } }); await r.send({ method: 'GET', path: '{{link}}' });
    await send('deactivate', { activationToken: '{{t0}}' }); await send('refresh', { activationToken: '{{t0}}' }); await send('activate', { deviceId: 'dev-2', licenseKey: key }, { t2: 'activationToken' }); await r.send({ method: 'POST', path: `/v1/admin/licenses/${o.id('3', 0)}/revoke`, headers: o.as(ADMIN), body: { reason: 'refund' } });
    for (const d of [1, 2]) await send('refresh', { activationToken: `{{t${d}}}` }); await r.send({ method: 'POST', path: `/v1/admin/licenses/${o.id('3', 0)}/restore`, headers: o.as(ADMIN) }); await send('refresh', { activationToken: '{{t1}}' }); await r.send({ method: 'POST', path: '/v1/admin/licenses', headers: o.as(STAFF), body: { appKey: 'acme', reason: 'support case', email: 'ann@example.com', licenseDurationDays: 10, metadata: { n: 1.0 } } }); await r.close();
  }

  // Every way a body can be wrong, on every route that reads one.
  const w = world('bad bodies'); licence(w, 0, { status: 'active', seats: 0, expires_at: null, metadata: null }); await r.open(w);
  const bodies: Array<[unknown, Record<string, string>?]> = [[undefined], ['', {}], ['{'], ['null'], ['5'], ['"x"'], ['[]'], ['{}'], [{ app: 5, email: 5, deviceId: [], licenseKey: {}, activationToken: null, deviceLabel: 5, appKey: 1, reason: null }], [{ app: '', email: 'a@b', deviceId: '', licenseKey: '', activationToken: '', appKey: '' }], [{ app: 'acme', email: 'a..b@example.com' }], [{ app: 'Bad Slug', deviceId: 'd', licenseKey: 'k', activationToken: 't', email: 'a@example.com' }], [{ app: 'unknown', deviceId: 'd', licenseKey: 'k', activationToken: 't', email: 'a@example.com' }], ['﻿{"app":"acme"}'], ['{"app":"acme","app":""}'], ['{"licenseKey":"k","deviceId":"d"}', { 'content-type': '-' }], ['{"licenseKey":"k","deviceId":"d"}', { 'content-type': 'text/plain' }], ['{"licenseKey":"k","deviceId":"d"}', { 'content-type': 'application/vnd.x+json; charset=utf-8' }]];
  for (const path of ['/v1/apps/acme/licenses/activate', '/api/licenses/activate', '/v1/licenses/refresh', '/v1/licenses/deactivate', '/v1/licenses/trial', '/v1/admin/licenses', `/v1/admin/licenses/${w.id('3', 0)}/revoke`]) for (const [i, [body, headers]] of bodies.entries()) await r.send({ method: 'POST', path, body, headers: { ...(path.includes('admin') ? w.as(ADMIN) : {}), ...(headers ?? {}) }, peer: '10.2.0.' + i });
  await r.send({ method: 'POST', path: '/v1/admin/licenses', body: { appKey: 'a' } });
  // Signed links: good, expired, changed, from before releases were signed, and every kind of stored path.
  const secret = process.env.DOWNLOAD_URL_SECRET!, now = Math.floor(Date.now() / 1000), rel0 = w.id('5', 0);
  for (const [name, release] of [['app.zip', rel0], ['app.zip', ''], ['été/🎉 x', w.id('5', 1)], ['cdn', rel0], ['evil', rel0], ['up', rel0], ['dir', rel0], ['gone', rel0], ['abs', rel0], ['self', rel0], ['none', rel0], ['app.zip', w.id('5', 2)]] as const)
    for (const [exp, tweak] of [[FARS, 'ok']] as const) await r.send({ method: 'GET', path: `/v1/dl/${encodeURIComponent(name)}?store=${w.store}&exp=${exp}&sig=${computeSig(secret, w.store, name, exp, release || undefined)}${release ? '&rel=' + release : ''}`, headers: { 'x-tweak': tweak } });
  const good = computeSig(secret, w.store, 'app.zip', FARS, rel0), link = (o: object) => '/v1/dl/app.zip?' + Object.entries({ store: w.store, exp: FARS, sig: good, rel: rel0, ...o }).filter(([, v]) => v !== null).map(([k, v]) => `${k}=${v}`).join('&');
  for (const o of [{ sig: good + 'x' }, { sig: '' }, { sig: null }, { exp: now - 5 }, { exp: '' }, { exp: null }, { exp: 'abc' }, { exp: 'Infinity' }, { exp: ' ' + FARS }, { exp: '4e9' }, { store: 'x' }, { store: null }, { rel: 'x' }, { rel: '' }, { rel: w.id('5', 1) }, { store: w.store.toUpperCase() }, {}]) await r.send({ method: 'GET', path: link(o) });
  // Paths a router can see in more than one way.
  for (const path of ['/v1/apps//updates/latest', '/v1/apps/ac%6De/updates/latest', '/v1/apps/a%2Fb/updates/latest', '/v1/apps/%zz/updates/latest', '/v1/dl/', '/v1/licenses/activate/']) await r.send({ method: 'GET', path, headers: { authorization: 'Bearer KEY-0-' + w.hex } });
  await r.close();

  // The budgets, from one address and from many.
  const b = world('budgets'); licence(b, 0, { status: 'active', seats: 0, expires_at: null, metadata: null }); await r.open(b);
  for (let i = 0; i < 22; i++) await r.send({ method: 'POST', path: '/v1/licenses/refresh', body: { app: 'acme', activationToken: 'SAME' + (i % 2 ? 'x' : 'X') }, peer: '10.3.0.1' });
  for (let i = 0; i < 62; i++) await r.send({ method: 'POST', path: '/v1/licenses/activate', body: { app: 'acme', deviceId: 'd', licenseKey: 'k' + i }, peer: '10.3.0.2' });
  await r.send({ method: 'POST', path: '/v1/apps/acme/licenses/activate', body: { deviceId: 'd', licenseKey: 'k' }, peer: '10.3.0.2' });
  for (let i = 0; i < 61; i++) await r.send({ method: 'GET', path: '/v1/apps/acme/updates/latest', peer: '10.3.0.2' });
  for (let i = 0; i < 61; i++) await r.send({ method: 'GET', path: '/v1/apps/acme/downloads/app.zip', peer: '10.3.0.2' });
  for (let i = 0; i < 7; i++) await r.send({ method: 'POST', path: '/v1/licenses/trial', body: { app: 'acme', email: i % 2 ? 'Same@example.com' : 'same@example.com' }, peer: '10.3.0.3' });
  await r.close();

  // Many devices at once: the caps must hold, and the last seat goes to one device.
  for (let k = 0; k < Math.ceil(N / 4); k++) {
    const p = world('parallel ' + k), rules = pick(['none', 'pools']), seats = int(1, 3); licence(p, 0, { status: 'active', seats, expires_at: null, metadata: { tier: 'pro' } }); licence(p, 1, { status: 'active', seats: 0, expires_at: null, metadata: { device_policy: 'pools-v1', tier: 'pro' } });
    for (const i of [2]) licence(p, i, { status: 'active', seats: 0, expires_at: null, metadata: { device_policy: 'pools-v1', tier: 'pro' } });
    p.alike = [0, 1, 2, 3, 4, 5].flatMap((i) => [hash(i), sha('dev-' + i)]);
    const key = (i: number) => `KEY-${i}-${p.hex}`, own = hash(9); await r.open(p); await r.rules(rules);
    await r.together(Array.from({ length: 6 }, (_, i) => ({ method: 'POST', path: '/v1/licenses/activate', body: { app: 'acme', deviceId: 'dev-' + i, licenseKey: key(0) }, peer: '10.4.0.' + i })));
    await r.together(Array.from({ length: 5 }, () => ({ method: 'POST', path: '/v1/apps/acme/licenses/activate', body: { deviceId: 'same', licenseKey: key(2) }, peer: '10.4.1.' + k })));
    await r.call(...Array.from({ length: 6 }, (_, i) => ({ fn: 'lease', in: { appKey: 'acme', licenseKey: key(1), deviceIdHash: hash(i), platform: i % 2 ? 'macos' : 'ios' } })));
    await r.call(...Array.from({ length: 4 }, () => ({ fn: 'lease', in: { appKey: 'acme', licenseKey: key(2), deviceIdHash: own, platform: 'macos' } })));
    await r.call(...Array.from({ length: 4 }, () => ({ fn: 'renew', in: { appKey: 'acme', deviceIdHash: own, leaseId: p.id('7', 0) } })));
    await r.call({ fn: 'lease', in: { appKey: 'acme', licenseKey: key(2), deviceIdHash: own, platform: 'macos' }, keep: { a: 'activationId', l: 'lease.leaseId' } });
    await r.call(...Array.from({ length: 5 }, () => ({ fn: 'revokeDevice', in: { licenseId: p.id('3', 2), activationId: '{{a}}' } }))); await r.call({ fn: 'renew', in: { appKey: 'acme', deviceIdHash: own, leaseId: '{{l}}' } });
    await r.call({ fn: 'lease', in: { appKey: 'acme', licenseKey: key(2), deviceIdHash: own, platform: 'macos' }, keep: { l2: 'lease.leaseId' } }); await r.call({ fn: 'removeDevice', in: { appKey: 'acme', deviceIdHash: own, leaseId: '{{l}}' } });
    await r.call(...Array.from({ length: 3 }, () => ({ fn: 'removeDevice', in: { appKey: 'acme', deviceIdHash: own, leaseId: '{{l2}}' } })));
    await r.together(Array.from({ length: 4 }, () => ({ method: 'POST', path: '/v1/licenses/trial', body: { app: 'acme', email: `fresh${k}@example.com` } })));
    await r.close();
  }

  // Requests at once for a customer who is known already, and the mail of a store with settings of its own.
  for (const [k, config] of [{}, { emailFrom: 'Own Shop <own@shop.example.com>', storefrontUrl: 'https://own.example.com/', emailTheme: { colors: { button: '#123456', text: '#222222' } } }, { fromEmail: 'old@shop.example.com', storefrontUrl: 'ftp://no' }].entries()) for (const slug of ['acme', 'plain']) {
    const p = world('trial of a known customer ' + k + slug); await r.open(p, config); await r.together(Array.from({ length: 4 }, () => ({ method: 'POST', path: '/v1/licenses/trial', body: { app: slug, email: 'ann@example.com' } }))); await r.send({ method: 'POST', path: '/v1/licenses/trial', body: { app: slug, email: 'ann@example.com' } }); await r.close();
  }
  // Releases published at the same moment: every reader picks the same one.
  const e = world('one moment'), key = 'FEED-' + e.hex; e.add('license', { id: e.id('3', 0), app_key: 'acme', license_key: key, source: 'admin', created_at: OLD }); await r.open(e); await r.send({ method: 'POST', path: '/v1/licenses/activate', body: { app: 'acme', licenseKey: key, deviceId: 'd' }, keep: { t: 'activationToken' } });
  for (const [k, change] of ["app_key = 'acme', channel = 'stable', platform = NULL, published_at = '2026-03-01'", "version = version", "channel = 'stable'"].entries()) {
    await r.sql(`UPDATE app_release SET ${change} WHERE store_id = '${e.store}'${k ? ` AND version = '1.${5 - k}.0'` : ''}`); await r.sql(`UPDATE download_artifact SET artifact_key = 'app.zip' WHERE store_id = '${e.store}' AND path = 'app.zip'`);
    await r.send({ method: 'GET', path: '/releases/latest.json', headers: { 'x-app-key': 'acme', authorization: 'Bearer {{t}}' } }); await r.send({ method: 'GET', path: '/v1/admin/apps/releases', headers: e.as(ADMIN) }); await r.send({ method: 'GET', path: '/v1/apps/acme/downloads/app.zip', headers: { authorization: 'Bearer ' + key } });
  }
  await r.close();
  // The oldest trial decides, whatever else the customer holds.
  for (const [k, ends] of [[FAR, OLD], [OLD, FAR], [null, OLD]].entries()) {
    const o = world('two trials ' + k); for (const i of [0, 1]) o.add('license', { id: o.id('3', i), app_key: 'acme', license_key: `T${i}-` + o.hex, source: 'admin', customer_id: o.id('1', 0), created_at: i ? '2024-01-01T00:00:00Z' : '2023-01-01T00:00:00Z', expires_at: ends[i], metadata: { kind: 'trial' } });
    await r.open(o); await r.send({ method: 'POST', path: '/v1/licenses/trial', body: { app: 'acme', email: 'ann@example.com' } }); await r.close();
  }
  // A licence made by hand is not a trial: the customer gets one trial, once.
  const c = world('second trial'); c.add('license', { id: c.id('3', 0), app_key: 'acme', license_key: 'COMP-' + c.hex, source: 'admin', customer_id: c.id('1', 0), created_at: OLD, metadata: { kind: 'comp' } }); await r.open(c);
  for (let i = 0; i < 3; i++) await r.send({ method: 'POST', path: '/v1/licenses/trial', body: { app: 'acme', email: 'ann@example.com' } });
  await r.close();

  // What an order edit may not do to lines with licences.
  for (let k = 0; k < Math.ceil(N / 3); k++) {
    const e = world('edit ' + k); e.add('product', { id: e.id('b'), slug: 'p', name: 'P' }); [0, 1].forEach((i) => e.add('product_variant', { id: e.id('c', i), product_id: e.id('b'), sku: 's' + i, name: 'v', price: 1 })); e.add('order', { id: e.id('d'), code: 'E1', state: 'Paid', currency: 'USD' });
    for (let i = 0; i < 3; i++) { e.add('order_line', { id: e.id('e', i), order_id: e.id('d'), variant_id: pick([null, e.id('c', 0)]), variant_sku: 's', variant_name: 'v', quantity: 3, unit_price: 1, line_subtotal: 3, line_total: 3 }); for (let j = 0, m = int(0, 3); j < m; j++) licence(e, i * 10 + j, { order_id: e.id('d'), order_line_id: e.id('e', i), source: pick(['order', 'order', 'admin']) }); }
    await r.open(e); for (let j = 0; j < 5; j++) await r.call({ fn: 'stranded', in: { orderId: e.id('d'), lines: [0, 1, 2].filter(() => chance(0.8)).map((i) => ({ id: e.id('e', i), variantId: pick([null, e.id('c', 0), e.id('c', 1)]), quantity: int(0, 3) })) } }); await r.close();
  }
  await r.end();
});
const FARS = 3786912000;
