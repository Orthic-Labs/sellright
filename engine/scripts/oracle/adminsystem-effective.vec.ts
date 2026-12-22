/** Generator for internal/adminsystem's config/v1 projection: TypeScript's projectEffectiveConfig over seeded store settings and
 *  environments. Each line is one case: the environment, the stored config as SQL text, and the answer. The two values that
 *  belong to the running process (build, process) are replaced on both sides. Every secret here is made up; the signing key is
 *  derived from its seed by both sides, so that no key is written down.
 *  Not generated: a secret of only spaces under a setting the Go engine reads as unset (it fingerprints it as unset). */
import { createHash } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import pg from 'pg';
import { expect, test } from 'vitest';
import { getEnv, getEnvSource, initEnv } from '../src/env.js';
import { _resetSigningKeyCache } from '../src/licensing/sign.js';
import { projectEffectiveConfig } from '../src/sdk/effective-config.js';
import { pool } from '../src/db/client.js';

const SALT = '5a'.repeat(32), STORE = 'ec000000-0000-4000-8000-000000000001', SLUG = 'effective-shop';
let state = Number(process.env.FUZZ_SEED ?? 1) >>> 0;
const rand = () => { state = (state + 0x6d2b79f5) >>> 0; let t = state; t = Math.imul(t ^ (t >>> 15), t | 1); t ^= t + Math.imul(t ^ (t >>> 7), t | 61); return ((t ^ (t >>> 14)) >>> 0) / 4294967296; };
const pick = <T>(list: T[]): T => list[Math.floor(rand() * list.length)]!;
const chance = (p: number) => rand() < p;

const number = () => pick(['0', '1', '15', '30', '1.5', '-3', '0.1', '1e21', '1e-7', '1e400', '123456789012345678', '"30"', 'null', 'true', '{}']);
const word = () => pick(['"a"', '""', '"  "', '"a/b"', '"/sign-in"', '" spaced "', '"é\u2028<&>"', '"😀"', 'null', '7', '[]']);
const object = (keys: string[], value: () => string) => `{${keys.filter(() => chance(0.55)).map((k) => `${JSON.stringify(k)}:${value()}`).join(',')}}`;
const anything = (): string => pick([number, word, () => `[${number()},${word()}]`, () => object(['z', 'a', 'B', '10', '2', '__proto__', 'é', '！', '😀'], number)])();

function storeConfig(): string {
  if (chance(0.06)) return pick(['null', '[]', '7', '"text"', '{}', '[{"auth":1}]']);
  const fields: string[] = [];
  const add = (k: string, p: number, v: () => string) => { if (chance(p)) fields.push(`${JSON.stringify(k)}:${v()}`); };
  add('hostnames', 0.6, () => pick(['["shop.example.com","WWW.example.com"]', '["a",1,null,{},"b"]', '"shop.example.com"', '{}', '[]']));
  add('legalManifests', 0.6, () => pick([object(['shop', 'app', 'App', '10', '2', '01', '__proto__', 'é', '！', '😀'], anything), '[]', 'null', '"x"']));
  add('auth', 0.7, () => pick([
    `{${['magicLink:b', 'magicLinkTtlMinutes:n', 'magicLinkPath:w', 'sessionTtlDays:n', 'renewable:b', 'sessionRenewWindowDays:n', 'extra:w', 'Zed:n', '10:n', '2:n']
      .filter(() => chance(0.5)).map((p) => { const [k, t] = p.split(':'); return `${JSON.stringify(k)}:${t === 'n' ? number() : t === 'w' ? word() : pick(['true', 'false', '"true"', '1', 'null'])}`; }).join(',')}}`,
    '["a","b","c","d","e","f","g","h","i","j","k"]', '"x"', 'null']));
  add('stripe', 0.5, () => pick(['{"mode":"live"}', '{"mode":"test"}', '{"mode":"LIVE"}', 'null', '"live"']));
  add('payments', 0.5, () => pick(['{"nmi":true,"sezzle":{"mode":"live"}}', '{"nmi":{"mode":"live","enabled":true}}', '{"sezzle":"live"}', 'null', '[]']));
  add('paymentAccounts', 0.5, () => pick(['{"nmi":"main","sezzle":"other"}', '{"nmi":7}', '{"nmi":""}', 'null', '"x"']));
  add('other', 0.5, anything);
  const out = `{${fields.join(',')}}`;
  return chance(0.05) ? JSON.stringify(out) : out;
}

const SECRETS = ['COOKIE_SECRET', 'LICENSING_HMAC_SECRET', 'DOWNLOAD_URL_SECRET', 'CONTACT_FORM_SECRET', 'SELLRIGHT_MASTER_KEY', 'CLOUDFLARE_API_TOKEN', 'STRIPE_WEBHOOK_SECRET',
  'STRIPE_WEBHOOK_SECRET_TEST', 'STRIPE_WEBHOOK_SECRET_LIVE', 'SMTP_PASS', 'TURNSTILE_SECRET_KEY', 'APNS_KEY_P8', 'GATEWAY_ACCOUNTS_JSON'];
const DATABASES = [undefined, 'postgres://app:p%40ss@DB.Example.com:6432/shop%20db', 'postgres://ro%20le@127.0.0.1/name', 'postgresql://u:secret@[2001:DB8::0:1]:05432/n', 'postgres://u@[::ffff:10.0.0.1]/n',
  'postgres://localhost:5433', 'postgres:///only?host=/var/run/postgresql', 'postgres://u:pw@db.internal:1/a/b'];

function seedPem(seed: string): string {
  const der = Buffer.concat([Buffer.from('302e020100300506032b657004220420', 'hex'), createHash('sha256').update(seed).digest()]);
  return `-----BEGIN PRIVATE KEY-----\n${der.toString('base64')}\n-----END PRIVATE KEY-----\n`;
}

function environment(): Record<string, string> {
  const env: Record<string, string> = {};
  const set = (name: string, p: number, ...values: (string | undefined)[]) => { if (!chance(p)) return; const v = pick(values); if (v !== undefined) env[name] = v; };
  env.NODE_ENV = pick(['test', 'development']);
  set('DATABASE_URL', 0.9, ...DATABASES);
  env.DATABASE_URL ??= process.env.DATABASE_URL!;
  set('STOREFRONT_URL', 0.6, 'https://store.example.com', 'https://Shop.example.org/path/', 'http://localhost:4000');
  set('SESSION_TTL_DAYS', 0.6, '30', '1.5', '1e2', ' 7 ', '0x10', '365');
  set('SESSION_RENEWABLE', 0.5, 'true', 'false', '', '  ');
  set('SESSION_RENEW_WINDOW_DAYS', 0.4, '7', '0.25', '90');
  set('MAGIC_LINK_ENABLED', 0.5, 'true', 'false', '');
  set('MAGIC_LINK_TTL_MINUTES', 0.4, '15', '2.5', '1e3');
  set('MAGIC_LINK_PATH', 0.4, '/account/link', 'x/y', '', '  ');
  set('DEV_DEFAULT_STORE_SLUG', 0.4, 'damned', ' spaced ', 'é');
  set('SMTP_ENABLED', 0.5, 'true', 'false', '', ' ');
  set('SMTP_FROM', 0.4, 'shop@default.example.com', '');
  set('FROM_EMAIL', 0.3, 'from@default.example.com', '');
  set('GMAIL_USER', 0.3, 'gmail@default.example.com');
  set('FORBIDDEN_SENDER_DOMAINS', 0.4, 'blocked.invalid', '', ' a.invalid , b.invalid ');
  set('APPS_APP_KEY_HEADERS', 0.4, 'x-one', '', 'x-a, x-b');
  set('APPS_FALLBACK_STORE_SLUG', 0.5, 'main', '', '  ', ' padded ');
  set('ARTIFACT_EXTERNAL_HOST_ALLOWLIST', 0.4, 'r2.example.com,cdn.example.com', '', ' x ');
  set('PORT', 0.5, '3300', '8080', ' 80 ');
  set('HOST', 0.4, '127.0.0.1', '::', '');
  set('ASSET_DIR', 0.4, '/srv/assets', '');
  set('DOWNLOAD_DIR', 0.4, '/srv/downloads', '');
  set('CATALOG_DIR', 0.4, '/srv/catalog', '');
  set('MAINTENANCE_FLAG_FILE', 0.5, '/proc/self/status', '/nonexistent/flag', '');
  set('JOBS_ENABLED', 0.4, '0'); // '1' is a process that runs the scheduler, which this projection of a bare environment has not
  set('STRIPE_SECRET_KEY', 0.5, 'sk_live_one', 'sk_test_one', 'rk_odd', '');
  set('STRIPE_SECRET_KEY_TEST', 0.5, 'sk_test_two', 'sk_live_wrongslot', '', 'other');
  set('STRIPE_SECRET_KEY_LIVE', 0.5, 'sk_live_two', 'sk_test_wrongslot', '');
  set('CACHE_ADMIN_TOKEN', 0.4, 'synthetic-cache-admin-token-synthetic-cache', '');
  for (const name of SECRETS) set(name, 0.45, `synthetic-${name}`, 'same-made-up-secret', 'unicode é😀 secret', '');
  if (chance(0.5)) {
    const seed = `seed-${Math.floor(rand() * 4)}`;
    env.LICENSE_SIGNING_KEY = pick([`ed25519:${seed}`, `ed25519-escaped:${seed}`, 'not a key', '-----BEGIN PUBLIC KEY-----\\nMCowBQYDK2VwAyEA\\n-----END PUBLIC KEY-----', '']);
  }
  return env;
}

const expand = (v: string) => v.startsWith('ed25519:') ? seedPem(v.slice(8)) : v.startsWith('ed25519-escaped:') ? seedPem(v.slice(16)).replace(/\n/g, '\\n') : v;

test('effective-config cases', { timeout: 600_000 }, async () => {
  const owner = new pg.Client({ connectionString: process.env.OWNER_URL });
  await owner.connect();
  await owner.query(`INSERT INTO store (id, slug, name) VALUES ($1, $2, 'Effective')`, [STORE, SLUG]);
  await owner.query(`INSERT INTO installation_setting (key, value) VALUES ('config_fingerprint_salt', $1) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, [SALT]);
  initEnv(process.env);
  await pool.query('SELECT 1'); // the pools keep this connection whatever the cases say the database is
  const base = { ...process.env };
  const lines: string[] = [];
  const cases = Number(process.env.FUZZ_N ?? 600);
  for (let n = 0; n < cases; n++) {
    const env = environment(), config = storeConfig();
    await owner.query('UPDATE store SET config = $1::jsonb WHERE id = $2', [config, STORE]);
    const source = Object.fromEntries(Object.entries(env).map(([k, v]) => [k, k === 'LICENSE_SIGNING_KEY' ? expand(v) : v]));
    for (const name of ['SELLRIGHT_MASTER_KEY', 'LICENSE_SIGNING_KEY', 'LICENSE_SIGNING_KEY_FILE']) {
      delete process.env[name];
      if (source[name] !== undefined) process.env[name] = source[name];
    }
    _resetSigningKeyCache();
    initEnv(source);
    const out: any = await projectEffectiveConfig({ env: getEnv(), source: getEnvSource(), store: { storeId: STORE, slug: SLUG } as any });
    out.deployment.build = '<build>';
    out.deployment.process = '<process>';
    lines.push(JSON.stringify({ env, config, want: JSON.stringify(out) }));
  }
  Object.assign(process.env, base);
  writeFileSync(process.env.FUZZ_OUT!, `${lines.join('\n')}\n`);
  expect(lines.length).toBe(cases);
  await owner.end();
});
