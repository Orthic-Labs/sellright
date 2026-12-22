/** Shared by the generators of the admin side (it holds no tests of its own): two synthetic shops with every kind of
 *  staff, requests answered by the real app, and after each request every row, file and outside call it left behind. Go seeds
 *  the same SQL, sends the same requests and must answer and leave the same.
 *  - Row ids come from a sequence that both sides reset before every request, so they compare too.
 *  - A time the engine stamped reads <now>, and one of the last weeks counts back from today, so that a corpus does not age. Random values are masked by their shape; see mask().
 *  - A provider's answers are recorded with the request, and the Go test's stand-in repeats them.
 *  - A request the TypeScript engine fails on with a 500 is left out, and named at the end of the run: Go must do better there.
 *  - {{sql:...}} in a request is read from the engine's own database,
 *    {{seen:field}} from its last answer with that field, and {{totp:key}} is the code of the moment. */
import { closeSync, openSync, writeSync, readdirSync, readFileSync, rmSync, mkdirSync, existsSync } from 'node:fs';
import { createHash, createHmac } from 'node:crypto';
import path from 'node:path';
import { vi } from 'vitest';
import { Client } from 'pg';
import { chance, int, pick } from './fuzz-lib.js';
import { q, insert, texts, json, Raw } from './catalog-lib.vec.js';

/** What the app told the outside world during one request. */
export const calls: unknown[] = [];
export const net = { mode: 'ok' as 'ok' | 'refuse' | 'throw', open: 0 };
/** What a provider answers, and what it answered during one request. */
export const provider = { answer: (_: { host: string; method: string; path: string; body: string }): { status: number; body: string } => { throw new Error('no provider here'); }, said: [] as { status: number; body: string }[] };
export function askProvider(url: string, init: RequestInit): Response {
  const u = new URL(url), h = new Headers(init.headers), body = init.body == null ? '' : String(init.body), method = init.method ?? 'GET';
  calls.push(['http', method, u.host + u.pathname + u.search, h.get('authorization'), h.get('content-type'), body]);
  const a = provider.answer({ host: u.host, method, path: u.pathname + u.search, body }); provider.said.push(a);
  if (a.status === 0) throw new TypeError('fetch failed'); // the line broke
  return new Response(a.body, { status: a.status, headers: { 'content-type': 'application/json' } });
}
export const sorted = (ids?: readonly string[] | null) => ids ? [...ids].sort() : [];

export function stubFetch() {
  vi.stubGlobal('fetch', async (url: string | URL, init: RequestInit = {}) => {
    net.open++;
    try {
      const u = new URL(String(url));
      if (/\.(nmi|sezzle)\.com$/.test(u.host)) return askProvider(String(url), init);
      if (!['api.cloudflare.com', 'api.indexnow.org'].includes(u.host)) throw new Error('blocked ' + u.host);
      const h = new Headers(init.headers);
      calls.push(['http', init.method, u.host + u.pathname, h.get('authorization'), h.get('content-type'), JSON.parse(String(init.body))]);
      if (net.mode === 'throw') throw new TypeError('fetch failed');
      return new Response(JSON.stringify({ success: net.mode === 'ok' }), { status: net.mode === 'ok' ? 200 : 403 });
    } finally { net.open--; }
  });
}

const TABLES = ['product', 'product_variant', 'stock', 'stock_movement', 'audit_log', 'webhook_delivery', 'collection', 'collection_product', 'asset', 'product_asset', 'blog_post', 'product_option_group', 'product_option',
  'variant_option', 'location', 'stock_location', 'customer', 'product_review', 'loyalty_ledger', 'email_outbox', 'edge_purge_pending', 'affiliate', 'affiliate_settle', 'promotion', 'restock_event'];
const UNKEYED = ['stock', 'collection_product', 'product_asset', 'variant_option', 'stock_location', 'restock_event'];
/** What one generator adds: further tables with an id and a store, rows to compare that need their own SQL, and its place in the id space. */
export interface Extra { place: number; tables?: string[]; dumps?: (w: World) => string[]; keyed?: string[] }
const keyed = (x: Extra) => [...TABLES.filter((t) => !UNKEYED.includes(t)), ...x.tables ?? [], ...x.keyed ?? []];
const setup = (x: Extra) => ['CREATE SEQUENCE IF NOT EXISTS adm_ids', 'GRANT ALL ON SEQUENCE adm_ids TO sellright_app',
  `CREATE OR REPLACE FUNCTION adm_id() RETURNS uuid LANGUAGE sql VOLATILE AS $$ SELECT ('ada00000-0000-4000-8000-' || lpad(to_hex(nextval('adm_ids')), 12, '0'))::uuid $$`,
  ...keyed(x).map((t) => `ALTER TABLE ${t} ALTER id SET DEFAULT adm_id()`)];

const NOWISH = /\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|\+00:00|\+00)/g;
export function mask(s: string, revised: boolean): string {
  const today = Math.floor(Date.now() / 86400000), ago = (day: string) => today - Date.parse(day) / 86400000;
  s = s.replace(NOWISH, (t) => {
    const at = new Date(t.replace(' ', 'T').replace(/\+00$/, 'Z')), age = Date.now() - at.getTime(), ahead = Math.round(-age / 86400000), iso = at.toISOString();
    return Math.abs(age) < 3600000 ? '<now>' : ahead > 0 && ahead <= 60 && Math.abs(age + ahead * 86400000) < 3600000 ? `<in ${ahead} days>` : age > 0 && age < 60 * 86400000 ? `<${ago(iso.slice(0, 10))} days ago ${iso.slice(11)}>` : t;
  }).replace(/"day":"(\d{4}-\d\d-\d\d)"/g, (_, d) => `"day":"<${ago(d)} days ago>"`)
    .replace(/\b(dup(?:-[a-z]+)?|item)-[0-9a-f]{4}(?![0-9a-z-])/g, '$1-<r>').replace(/\b[0-9a-f]{48}\b/g, '<token>')
    .replace(/((?:"token_hash": |"previewTokenHash": |"previewTokenHash":|accept-invite\?token=)"?)[0-9a-f]{64}/g, '$1<hash>').replace(/("token":"|preview_token=)[A-Za-z0-9_-]{43}(?=")/g, '$1<token>')
    .replace(/\bACC-[0-9A-F]{24}\b/g, '<code>').replace(/("expire:[0-9a-f-]{36}:)\d{13}"/g, '$1<now>"').replace(/\bGC(-[0-9A-F]{4}){3}\b/g, '<code>')
    .replace(/\b(?!ada)[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b/g, '<id>').replace(/\/20\d\d-\d\d\/<id>/g, '/<month>/<id>');
  return revised || s.includes('"updatedAt":"<now>"') ? s.replace(/("seoRevision":")[0-9a-f]{64}/g, '$1<rev>') : s;
}

export interface World { n: number; a: string; b: string; slugA: string; slugB: string; id(kind: string, i: number): string; who: Record<string, Record<string, string>>; sql: string[]; time(): string; label(): string }
/** Requests that carry a body give it as a value, or as raw text with a content type. */
export interface Send { m: string; p: string; who?: string; body?: unknown; raw?: string; form?: [string, string | { name: string; type: string; b64: string }][]; h?: Record<string, string>; net?: typeof net.mode; /** The TypeScript engine leaves the order of equal rows to the database: lists are compared as sets. */ tied?: boolean }

export const sha = (s: string | Buffer) => createHash('sha256').update(s).digest('hex');

export function files(dir: string): string[] {
  const out: string[] = [];
  const walk = (d: string) => { if (existsSync(d)) for (const e of readdirSync(d, { withFileTypes: true })) { const f = path.join(d, e.name); if (e.isDirectory()) walk(f); else out.push(mask('/' + path.relative(dir, f), false) + ' ' + sha(readFileSync(f))); } };
  walk(dir); return out.sort();
}

/** The current code of an authenticator whose secret is the base32 text of these ASCII characters. */
function totp(key: string): string {
  const at = Buffer.alloc(8); at.writeBigUInt64BE(BigInt(Math.floor(Date.now() / 30000)));
  const h = createHmac('sha1', Buffer.from(key)).update(at).digest(), o = h[19]! & 15;
  return String((h.readUInt32BE(o) & 0x7fffffff) % 1000000).padStart(6, '0');
}

let serial = 0;
/** Two stores with a webhook each, staff of every role, a person who works in both, and an agent. */
function world(n: number, place: number): World {
  const base = (Number(process.env.FUZZ_SEED ?? 1) * 1000 + n + place * 0x40000000).toString(16).padStart(8, '0');
  const id = (kind: string, i: number) => `ada${kind.padStart(5, '0')}-${base.slice(0, 4)}-4000-8000-${base.slice(4)}${i.toString(16).padStart(8, '0')}`;
  const a = id('1', 1), b = id('1', 2), slugA = `adm-${base}-a`, slugB = `adm-${base}-b`, sql: string[] = [], who: World['who'] = {};
  let clock = Date.UTC(2024, 0, 1) + n * 1000, words = 0;
  const time = () => new Date(clock += int(1, 5) * 3_600_000 + 1234).toISOString().replace('Z', '567Z');
  const WORDS = ['Blade', 'écru', '=SUM(A1)', '日本', 'tea & <b>', 'qu"ote', '100%', 'a_b', 'li\nne', '+plus', 'x,y'];
  const label = () => `${pick(WORDS)} ${String(++words).padStart(3, '0')}`;
  const staff = (name: string, stores: [string, string, unknown][], agent = false) => {
    const i = Object.keys(who).length + 1, user = id('2', i), token = agent ? `sra_agent-${base}-${name}` : `synthetic-${base}-${name}`;
    sql.push(insert('admin_user', { id: user, email: `${name}-${base}@example.com`, kind: agent ? 'agent' : 'human' }));
    for (const [store, role, permissions] of stores) sql.push(insert('admin_user_store', { admin_user_id: user, store_id: store, role, permissions: permissions === null ? null : json(permissions) }));
    if (agent) sql.push(insert('admin_api_token', { id: id('3', i), admin_user_id: user, store_id: stores[0]![0], name, token_hash: sha(token) }));
    else sql.push(insert('session', { id: id('3', i), admin_user_id: user, token_hash: sha(token), expires_at: '2099-01-01T00:00:00Z' }));
    who[name] = chance(0.5) || agent ? { authorization: `Bearer ${token}` } : { cookie: `sr_admin=${token}; sr_csrf=c5`, 'x-csrf-token': 'c5' };
  };
  for (const [s, slug, i] of [[a, slugA, 1], [b, slugB, 2]] as const)
    sql.push(insert('store', { id: s, slug, name: `Shop ${i} & Sons`, currency: i === 1 ? 'USD' : 'EUR', config: {}, created_at: time() }), insert('webhook_endpoint', { id: id('4', i), store_id: s, url: 'https://hook.example.com/', secret: 'x', topics: texts(['*', 'catalog.product_changed']) }));
  staff('owner', [[a, 'owner', null]]); staff('manager', [[a, 'manager', null]]); staff('staff', [[a, 'staff', null]]); staff('reader', [[a, 'read_only', null]]);
  staff('payer', [[a, 'staff', { affiliate_payouts: true }]]); staff('both', [[a, 'owner', null], [b, 'owner', null]]); staff('other', [[b, 'owner', null]]); staff('agent', [[a, 'manager', { affiliate_payouts: true }]], true);
  who.nobody = {}; who.forged = { authorization: 'Bearer forged' };
  for (const [k, h] of Object.entries(who)) if (k === 'both') h['x-store-slug'] = slugA;
  return { n, a, b, slugA, slugB, id, who, sql, time, label };
}

export async function generate(kind: string, fallback: number, app: { request(p: string, i: RequestInit): Response | Promise<Response> }, reset: () => void,
  build: (w: World, seed: (sql: string[]) => Promise<void>, ask: (s: Send) => Promise<string>, note: (step: unknown) => void) => Promise<void>, extra: Extra = { place: kind === 'affiliate' ? 1 : 0 }) {
  const owner = new Client({ connectionString: process.env.OWNER_URL! }); await owner.connect();
  const N = Number(process.env.FUZZ_N ?? fallback), fd = openSync(process.env.FUZZ_OUT!, 'w'), counts: Record<string, number> = {}, routes: Record<string, number> = {}, assets = process.env.ASSET_DIR!;
  for (const s of setup(extra)) await owner.query(s);
  writeSync(fd, JSON.stringify({ steps: [{ sql: setup(extra) }] }) + '\n');
  let rows = 0; const failed: Record<string, number> = {};
  for (let n = 0; n < N; n++) {
    rmSync(assets, { recursive: true, force: true }); mkdirSync(assets, { recursive: true }); reset();
    const w = world(n, extra.place), steps: unknown[] = [], seen: Record<string, string> = {};
    const dumpSQL = [...TABLES, ...extra.tables ?? []].map((t) => `SELECT '${t} ' || to_jsonb(x)::text AS r FROM ${t} x WHERE store_id IN ('${w.a}', '${w.b}')`).join(' UNION ALL ') + ` UNION ALL SELECT 'store ' || to_jsonb(x)::text FROM store x WHERE id IN ('${w.a}', '${w.b}')` + (extra.dumps?.(w) ?? []).map((d) => ' UNION ALL ' + d).join('');
    const dump = async () => (await owner.query(dumpSQL)).rows.map((r) => r.r as string);
    const one = async (sql: string) => String((await owner.query(sql)).rows[0]?.v ?? '');
    let before: string[] = [];
    const seed = async (sql: string[]) => { await owner.query(sql.join(';\n')); steps.push({ sql }); before = await dump(); };
    steps.push({ dump: dumpSQL });
    const fill = async (s: string) => { let out = ''; let at = 0; for (const m of s.matchAll(/\{\{(sql|seen|totp):(.*?)\}\}/g)) { out += s.slice(at, m.index) + (m[1] === 'sql' ? await one(m[2]!) : m[1] === 'totp' ? totp(m[2]!) : seen[m[2]!] ?? 'none'); at = m.index! + m[0].length; } return out + s.slice(at); };
    const ask = async (s: Send): Promise<string> => {
      serial++; calls.length = 0; provider.said = []; net.mode = s.net ?? 'ok';
      await owner.query(`SELECT setval('adm_ids', ${(Number(process.env.FUZZ_SEED ?? 1) + 500 * extra.place) * 1e9 + serial * 1000})`);
      const h: Record<string, string> = { 'x-request-id': `r${serial}`, ...w.who[s.who ?? 'owner'], ...s.h };
      const step: any = { m: s.m, p: s.p, h, seq: (Number(process.env.FUZZ_SEED ?? 1) + 500 * extra.place) * 1e9 + serial * 1000, net: net.mode };
      let body: BodyInit | undefined;
      if (s.form) {
        const boundary = '----synthetic' + serial, parts: Buffer[] = [];
        for (const [k, v] of s.form) parts.push(Buffer.from(`--${boundary}\r\nContent-Disposition: form-data; name="${k}"` + (typeof v === 'string' ? '\r\n\r\n' : `; filename="${v.name}"\r\nContent-Type: ${v.type}\r\n\r\n`)), typeof v === 'string' ? Buffer.from(v) : Buffer.from(v.b64, 'base64'), Buffer.from('\r\n'));
        body = Buffer.concat([...parts, Buffer.from(`--${boundary}--\r\n`)]); h['content-type'] = `multipart/form-data; boundary=${boundary}`; step.b64 = (body as Buffer).toString('base64');
      } else if (s.raw !== undefined) { step.send = s.raw; body = await fill(s.raw); h['content-type'] ??= 'text/plain;charset=UTF-8'; } // what fetch adds itself
      else if (s.body !== undefined) { step.send = JSON.stringify(s.body); body = await fill(step.send); h['content-type'] ??= 'application/json'; }
      const res = await app.request(await fill(s.p), { method: s.m, headers: h, body }), raw = await res.text();
      if (!s.tied) for (const m of raw.matchAll(/"(id|seoRevision|accessToken|nextCursor|updatedAt)":"([^"]*)"/g)) seen[m[1]!] = m[2]!;
      // A moderated review refreshes the catalogue from an unawaited read.
      const moderated = (status: number) => status === 201 && raw.includes('"status":"approved"') || status === 200 && s.m !== 'GET' && /\/reviews\/[^/]+(\/approve|\/reject)?$/.test(s.p);
      // Detached work ends before the next request: its rows are settled and its calls recorded.
      for (let i = 0; i < 400; i++) { await new Promise((r) => setTimeout(r, i < 5 ? 1 : 5)); if (net.open === 0 && (!moderated(res.status) || calls.length > 0) && (await one(`SELECT count(*) AS v FROM edge_purge_pending WHERE attempts = 0 AND store_id IN ('${w.a}', '${w.b}')`)) === '0') break; }
      const after = await dump(), was = new Set(before), is = new Set(after), revised = s.m !== 'GET';
      if (res.status === 500 && kind !== 'admincatalog') { if (after.length !== before.length || after.some((r) => !was.has(r))) throw new Error('a failed request changed rows: ' + s.m + ' ' + s.p); const r = `${s.m} ${s.p} ${String(body ?? '').slice(0, 120)}`; failed[r] = (failed[r] ?? 0) + 1; return raw; }
      step.s = res.status; step.rh = Object.fromEntries(res.headers.entries()); step.b = mask(raw, revised);
      step.rows = [...before.filter((r) => !is.has(r)).map((r) => '-' + mask(r, false)), ...after.filter((r) => !was.has(r)).map((r) => '+' + mask(r, false))].sort();
      step.calls = calls.map((c) => mask(JSON.stringify(c), false)).sort(); step.files = files(assets); if (provider.said.length) step.answers = provider.said; if (s.tied) step.tied = true;
      rows += step.rows.length; before = after; steps.push(step);
      counts[res.status] = (counts[res.status] ?? 0) + 1; const r = `${s.m} ${s.p.split('?')[0]!.replace(/\{\{.*?\}\}|ada[0-9a-f]{5}-[0-9a-f-]{27}|[0-9a-f-]{36}/g, ':id')}`; routes[r] = (routes[r] ?? 0) + (res.status < 300 ? 1 : 0);
      return raw;
    };
    await build(w, seed, ask, (step) => steps.push(step));
    writeSync(fd, JSON.stringify({ steps }) + '\n');
  }
  const back = keyed(extra).map((t) => `ALTER TABLE ${t} ALTER id SET DEFAULT gen_random_uuid()`);
  for (const s of back) await owner.query(s);
  writeSync(fd, JSON.stringify({ steps: [{ sql: back }] }) + '\n');
  closeSync(fd); await owner.end();
  console.log(`rows ${N} ${kind}: ${serial} requests ${JSON.stringify(counts)}, ${rows} changed rows; failed with 500: ${JSON.stringify(failed)}; never succeeded: ${JSON.stringify(Object.keys(routes).filter((r) => !routes[r]).slice(0, 40))}`);
}
export { chance, int, pick, q, insert, texts, json, Raw };
