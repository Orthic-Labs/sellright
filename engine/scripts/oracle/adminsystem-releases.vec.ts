/** Generator for internal/releases: POST /v1/admin/apps/releases by every kind of staff, by nobody and by a release pipeline's
 *  token, with no policy, with named policies and with a catch-all one. The policies here are made up; their twin is in
 *  releases_test.go. The scenario's note names its mode. */
import { test, vi } from 'vitest';

import { buildHttpApp } from '../src/app.js';
import { _clearApiPluginsForTest, registerApiPlugin } from '../src/plugins.js';
import { _setPurgeRetryPolicyForTest } from '../src/cache/purge-hook.js';
import { chance, generate, insert, int, json, pick, sha, stubFetch, type World } from './admincatalog-lib.vec.js';

vi.mock('node:dns/promises', async (real) => ({ ...(await real<object>()), lookup: async () => [{ address: '93.184.216.34', family: 4 }] }));

function policies(mode: string, w: World) {
  _clearApiPluginsForTest();
  if (mode === 'none') return;
  if (mode === 'any') {
    registerApiPlugin({ name: 'every', releaseRegistration: { serviceCredential: { sha256: sha('release-token-every'), storeSlug: w.slugB } } });
    return;
  }
  registerApiPlugin({ name: 'first', releaseRegistration: {
    apps: ['alpha', 'beta'], channels: ['stable', 'beta'], repointArtifacts: true,
    serviceCredential: { sha256: sha('release-token-a').toUpperCase(), storeSlug: w.slugA },
    validate: (body: any, by) => {
      if (body.signature === 'bad' || body.manifest?.reject) throw new Error('private reason ' + body.appKey);
      if (body.manifest?.rename) return { ...body, appKey: 'other' };
      if (body.manifest?.normalise) return { ...body, version: `${body.version}+n`, manifest: { by: by.auth, signature: body.signature ?? null, own: by.storeId === w.a } };
      return body;
    },
  } });
  registerApiPlugin({ name: 'second', releaseRegistration: { apps: ['gamma'] } });
  registerApiPlugin({ name: 'third', releaseRegistration: { apps: ['delta'], serviceCredential: { sha256: sha('release-token-d'), storeSlug: 'nowhere-shop' } } });
}

const VERSIONS = ['1.0.0', '1.0.1', '2.0', 'écru 😀', 'v"1'];
const manifest = () => pick<unknown>([{ notes: 'first' }, { notes: 'second', files: [1, 2] }, [], 'text', 7, true, false, {}, { '10': 'a', '2': 'b', z: 1e21, y: -0, x: 1.5e-7 }, { reject: true }, { rename: true }, { normalise: true }, null, undefined]);
const artifact = () => {
  const a: Record<string, unknown> = { artifactKey: pick(['mac', 'win', 'linux', 'mac']), path: pick(['apps/a.dmg', 'https://cdn.example.com/a.exe', 'x']) };
  if (chance(0.5)) a.sha256 = pick(['a'.repeat(64), 'short', '', null]);
  if (chance(0.5)) a.sizeBytes = pick([1, 1234, 9007199254740991, null]);
  if (chance(0.06)) Object.assign(a, pick<object>([{ artifactKey: '' }, { path: '' }, { sizeBytes: 0 }, { sizeBytes: -5 }, { sizeBytes: 1.5 }, { sizeBytes: '7' }, { sizeBytes: 9007199254740993 }, { sha256: 5 }, { artifactKey: 9 }, { path: undefined }]));
  if (chance(0.1)) a.unknown = 'dropped';
  return a;
};
function release(): Record<string, unknown> {
  const body: Record<string, unknown> = { appKey: pick(['alpha', 'alpha', 'beta', 'gamma', 'delta', 'zeta']), version: pick(VERSIONS) };
  const m = manifest();
  if (m !== undefined) body.manifest = m;
  if (chance(0.6)) body.channel = pick(['stable', 'stable', 'beta', 'nightly', '']);
  if (chance(0.6)) body.platform = pick(['mac', 'mac', 'win', '', null]);
  if (chance(0.55)) body.artifacts = Array.from({ length: int(0, 3) }, artifact);
  if (chance(0.15)) body.signature = pick(['good', 'bad']);
  if (chance(0.06)) Object.assign(body, pick<object>([{ appKey: '' }, { appKey: 5 }, { appKey: null }, { version: '' }, { version: 2 }, { channel: null }, { channel: 3 }, { platform: 4 }, { artifacts: {} }, { artifacts: null }, { artifacts: [null] }, { artifacts: ['x'] }, { appKey: undefined }, { version: undefined }]));
  return body;
}

test('releases', async () => {
  stubFetch(); _setPurgeRetryPolicyForTest({ backoffBaseMs: 1 });
  const app = buildHttpApp();
  // Its kind is the catalogue's so that answers of 500 are recorded too, not only counted.
  await generate('admincatalog', 9, app, () => {}, async (w, seed, ask, note) => {
    const mode = ['named', 'named', 'none', 'named', 'any'][w.n % 5]!;
    note({ managed: `${mode}|${w.slugA}|${w.slugB}` });
    policies(mode, w);
    const sql = [...w.sql];
    // Staff whose role does not carry the permission have it granted here; an owner's session that has run out.
    sql.push(`UPDATE admin_user_store SET permissions = '{"releases":true}' WHERE store_id = '${w.a}' AND role = 'staff' AND permissions IS NOT NULL`);
    sql.push(insert('session', { id: w.id('5', 1), admin_user_id: w.id('2', 1), token_hash: sha(`expired-${w.n}-${w.slugA}`), expires_at: '2020-01-01T00:00:00Z' }));
    await seed(sql);
    const tokens: Record<string, Record<string, string>> = {
      pipeline: { authorization: 'Bearer release-token-a' }, spaced: { authorization: 'bearer \t release-token-a  ' }, every: { authorization: 'Bearer release-token-every' },
      lost: { authorization: 'Bearer release-token-d' }, expired: { authorization: `Bearer expired-${w.n}-${w.slugA}` }, basic: { authorization: 'Basic release-token-a' },
    };
    w.who = { ...w.who, ...tokens };
    const post = (who: string, body: unknown, h?: Record<string, string>) => ask({ m: 'POST', p: '/v1/admin/apps/releases', who, body, h });
    const good = { appKey: 'alpha', version: '9.0', platform: 'mac', manifest: { notes: 'fixed' }, artifacts: [{ artifactKey: 'mac', path: 'a', sizeBytes: 3 }] };
    for (const who of ['owner', 'manager', 'staff', 'reader', 'payer', 'both', 'other', 'agent', 'nobody', 'forged', 'pipeline', 'spaced', 'every', 'lost', 'expired', 'basic']) await post(who, good);
    // The same release again, then its key taken by another version.
    await post('owner', { ...good, manifest: { notes: 'republished' }, artifacts: [{ artifactKey: 'mac', path: 'b', sha256: 'c'.repeat(64) }] });
    await post('owner', { ...good, version: '9.1', artifacts: [{ artifactKey: 'mac', path: 'moved' }, { artifactKey: 'new', path: 'n' }] });
    await post('owner', { ...good, version: '9.2', artifacts: [{ artifactKey: 'twice', path: '1' }, { artifactKey: 'twice', path: '2' }] });
    for (const h of [{ 'x-store-slug': w.slugA }, { 'x-store-slug': w.slugB }, { 'x-store-slug': '' }, { 'x-store-slug': 'nowhere-shop' }, { 'x-store-slug': 'Bad Slug' }]) {
      await post('pipeline', good, h);
      await post('lost', { ...good, appKey: 'delta' }, h);
    }
    for (const who of ['owner', 'nobody', 'forged', 'pipeline', 'reader']) {
      await ask({ m: 'POST', p: '/v1/admin/apps/releases', who, raw: '{"appKey":', h: { 'content-type': 'application/json' } });
      await ask({ m: 'POST', p: '/v1/admin/apps/releases', who });
      await ask({ m: 'POST', p: '/v1/admin/apps/releases', who, raw: 'appKey=alpha', h: { 'content-type': 'text/plain' } });
      await post(who, {});
    }
    await ask({ m: 'POST', p: '/v1/admin/apps/releases', who: 'owner', raw: '{"appKey":"alpha","version":"big","manifest":{"n":1e400}}', h: { 'content-type': 'application/json' } });
    for (let i = 0; i < 90; i++) {
      const body = release();
      const who = pick(['owner', 'owner', 'owner', 'manager', 'payer', 'both', 'other', 'pipeline', 'pipeline', 'every', 'lost', 'staff', 'agent', 'reader']);
      await post(who, body, who === 'both' && chance(0.5) ? { 'x-store-slug': w.slugB } : undefined);
    }
  }, { place: 3, tables: ['app_release', 'download_artifact'] });
  _clearApiPluginsForTest();
});
