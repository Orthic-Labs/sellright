/** Shared by licensing*.vec.ts, storekit*.vec.ts and subscriptions*.vec.ts: seeds a store, sends requests to the real app,
 *  calls the functions plugins use, and writes what came back, what was mailed, what went to Stripe and every row that
 *  was left. Go (internal/licensing/replay) plays the same steps against its own services.
 *
 *  A step can keep a value of its answer under a name and a later one can use it as {{name}}: activation tokens, lease
 *  ids and keys are random in both engines.
 *
 *  Environment, besides DATABASE_URL, OWNER_DATABASE_URL, FUZZ_SEED, FUZZ_N and FUZZ_OUT (all values synthetic, and the
 *  same as in internal/licensing/replay/app.go): RATE_LIMIT_BACKEND=memory STOREFRONT_URL=https://default.example.com/
 *  SMTP_FROM=orders@default.example.com EMAIL_FROM_BY_APP=acme=acme@mail.example.com EMAIL_NAME_BY_APP="acme=Acme & Co"
 *  STOREFRONT_URL_BY_APP=acme=https://acme.example.com/shop/ DOWNLOAD_URL_SECRET=synthetic-download-secret DOWNLOAD_DIR=<a
 *  new directory> ARTIFACT_EXTERNAL_HOST_ALLOWLIST="cdn.example.com, Files.Example.net" STOREKIT_ONLINE_CHECKS=0
 *  STOREKIT_CA=<a directory for the synthetic authority> STRIPE_SECRET_KEY_TEST=sk_test_synthetic
 *  STRIPE_PUBLISHABLE_KEY_TEST=pk_test_synthetic STRIPE_WEBHOOK_SECRET_TEST=whsec_synthetic_test, and LICENSE_SIGNING_KEY,
 *  the PKCS#8 PEM of the Ed25519 seed sha256("sellright engine synthetic signing seed"). */
import { vi } from 'vitest';
import { closeSync, openSync, writeSync } from 'node:fs';
import { createHash, createHmac } from 'node:crypto';
import http from 'node:http';
import https from 'node:https';
import { syncBuiltinESMExports } from 'node:module';
import pg from 'pg';

export const seen = { mails: [] as any[], stripe: [] as any[], turnstile: [] as any[], failMail: false };
vi.mock('../src/email/mailer.js', async (real) => ({ ...(await real() as object), sendEmail: async (m: any) => { if (seen.failMail) throw new Error('smtp is down'); seen.mails.push({ to: m.to, from: m.from ?? '', subject: m.subject, html: m.html, text: m.text }); } }));

// Everything that would leave the machine goes to a fake: Cloudflare's check says yes to "good" only, and Stripe numbers its answers.
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: any, init: any) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  if (url.hostname !== 'challenges.cloudflare.com') { if (url.hostname === '127.0.0.1') return realFetch(input, init); throw new Error('blocked ' + url.hostname); }
  const form = Object.fromEntries(new URLSearchParams(String(init.body))); seen.turnstile.push(form);
  if (form.response === 'down') throw new Error('unreachable');
  return new Response(JSON.stringify({ success: form.response === 'good' ? true : form.response === 'odd' ? 'true' : false }), { status: form.response === 'broken' ? 500 : 200 });
}) as typeof fetch;
let port = 0;
const plainRequest = http.request;
(https as any).request = (...args: any[]) => {
  const o = args[0];
  if (String(o.hostname ?? o.host).replace(/:\d+$/, '') !== 'api.stripe.com') throw new Error('blocked ' + (o.hostname ?? o.host));
  return plainRequest({ method: o.method, headers: o.headers, hostname: '127.0.0.1', port, path: o.path, agent: false } as any, ...args.slice(1).filter((a) => typeof a === 'function'));
};
syncBuiltinESMExports();

export const sha = (s: string) => createHash('sha256').update(s).digest('hex');
export const q = (v: unknown): string => v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v)
  : `'${(typeof v === 'object' ? JSON.stringify(v) : String(v)).replaceAll("'", "''")}'`;
export const insert = (table: string, row: Record<string, unknown>) => `INSERT INTO "${table}" (${Object.keys(row).join(', ')}) VALUES (${Object.values(row).map(q).join(', ')})`;
export const OLD = '2026-01-01T00:00:00Z', FAR = '2090-01-01T00:00:00Z';
/** SQL for a time relative to now, for a seeded column. */
export const soon = (interval: string) => ({ raw: `now() + interval '${interval}'` });
export const ADMIN = 'ad' + '0'.repeat(62), STAFF = 'ab' + '0'.repeat(62), READER = 'ac' + '0'.repeat(62), LIMITED = 'ae' + '0'.repeat(62);

export class Shop {
  seed: string[] = []; ops: any[] = []; at = 0; alike: string[] = []; readonly hex: string; readonly store: string; readonly slug: string;
  constructor(readonly name: string, n: number, slug?: string) { this.hex = n.toString(16).padStart(12, '0'); this.store = this.id('a'); this.slug = slug ?? 'shop-' + this.hex; }
  id(kind: string, i = 0) { return `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${this.hex}`; }
  add(table: string, row: Record<string, any>, scoped = true) {
    const r: Record<string, any> = scoped ? { store_id: this.store, ...row } : row;
    this.seed.push(`INSERT INTO "${table}" (${Object.keys(r).join(', ')}) VALUES (${Object.values(r).map((v) => v && typeof v === 'object' && typeof v.raw === 'string' ? v.raw : q(v)).join(', ')})`);
    return this;
  }
  /** Four people with a session: the owner, two staff members and a reader. */
  staff(permissions: object = {}) {
    [['owner', ADMIN, {}], ['staff', STAFF, permissions], ['read_only', READER, {}], ['staff', LIMITED, {}]].forEach(([role, token, perms], i) => {
      const id = this.id('9', i);
      this.add('admin_user', { id, email: `${i}-${this.hex}@staff.example.com`, password_hash: 'x', created_at: OLD }, false)
        .add('admin_user_store', { admin_user_id: id, store_id: this.store, role, permissions: perms }, false)
        .add('session', { id: this.id('8', i), store_id: null, admin_user_id: id, token_hash: sha(token as string + this.hex), expires_at: FAR, created_at: soon('-1 minute'), last_seen_at: soon('0 minutes') }, false);
    });
    return this;
  }
  customer(i: number, email: string) {
    return this.add('customer', { id: this.id('1', i), email, created_at: OLD }).add('session', { id: this.id('2', i), customer_id: this.id('1', i), token_hash: sha(`cust-${i}-${this.hex}`), expires_at: FAR });
  }
  as(who: string) { return { authorization: 'Bearer ' + who + this.hex }; }
  signedIn(i: number) { return { authorization: `Bearer cust-${i}-${this.hex}` }; }
}

/** What a deployment knows about invoices from before the engine: it is written in the invoice's own id. */
const history: any = {
  async disposition(_tx: any, k: any) { const m = /^in_h-(\w+)-(\w+)-(\w+)-(\w*)-/.exec(k.invoiceId); return m ? { disposition: m[1], moneyAction: m[2], entitlementAction: m[3], ...(m[4] ? { reason: m[4] } : {}) } : { disposition: 'new', entitlementAction: 'normal', moneyAction: 'normal' }; },
  async initialInvoice(_tx: any, k: any) { return k.invoiceId.includes('unknown') ? 'unresolved' : k.local.licenceLinked || k.local.priorFirstCycleForOrder ? 'not_initial' : 'initial'; },
};

const HEADERS = ['content-type', 'cache-control', 'retry-after', 'x-request-id', 'location', 'content-length', 'content-disposition'];
export interface Step { method: string; path: string; body?: unknown; headers?: Record<string, string>; peer?: string; keep?: Record<string, string>; stripe?: boolean; mix?: number }

export async function recorder() {
  const stripe = http.createServer((req, res) => {
    let body = ''; req.on('data', (c) => { body += c; }).on('end', () => {
      seen.stripe.push({ method: req.method, path: req.url, body: Object.fromEntries(new URLSearchParams(body)), key: req.headers['idempotency-key'] && !String(req.headers['idempotency-key']).startsWith('stripe-node') ? req.headers['idempotency-key'] : null, auth: req.headers.authorization });
      const n = shop.sent = (shop.sent ?? 0) + 1; res.setHeader('content-type', 'application/json');
      const customer = new URLSearchParams(body).get('customer');
      if (customer === 'cus_gone') { res.statusCode = 400; return res.end(JSON.stringify({ error: { type: 'invalid_request_error', message: 'No such customer' } })); }
      res.end(JSON.stringify({ id: `cs_${n}`, object: 'checkout.session', url: `https://stripe.example.com/${n}?a=<b>&c` }));
    });
  });
  await new Promise<void>((ok) => stripe.listen(0, '127.0.0.1', ok)); port = (stripe.address() as any).port;
  const { createApp } = await import('../src/app.js'), client = await import('../src/db/client.js');
  const app = createApp(); // The licence switch and the revocation feed are mounted by a deployment, not by the app.
  app.route('/', (await import('../src/routes/admin-license-revocation.js')).adminLicenseRevocationRoutes);
  app.route('/', (await import('../src/licensing/revocation-feed.js')).createLicenseRevocationFeed({ resolveTenant: async () => ({ id: shop.store }) }));
  (await import('../src/payments/settlement/invoice.js')).setInvoiceHistoryPolicy(history);
  const owner = new pg.Client({ connectionString: process.env.OWNER_DATABASE_URL }), fd = openSync(process.env.FUZZ_OUT!, 'w'), counts: Record<string, number> = {};
  await owner.connect();
  const tables: string[] = (await owner.query(`SELECT c.table_name::text AS t FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
    WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)).rows.map((r) => r.t);
  let shop!: Shop & { sent?: number }, all: Shop[] = [], names: Record<string, string> = {};
  const fill = (s: string) => s.replace(/\{\{([\w.]+)\}\}/g, (_, k) => names[k] ?? 'none');
  const deep = (v: any): any => typeof v === 'string' ? fill(v) : Array.isArray(v) ? v.map(deep) : v && typeof v === 'object' ? Object.fromEntries(Object.entries(v).map(([k, x]) => [k, deep(x)])) : v;
  const keep = (from: any, want?: Record<string, string>) => { for (const [name, path] of Object.entries(want ?? {})) { const v = path.split('.').reduce((o: any, k) => o?.[k], from); if (typeof v === 'string') names[name] = v; } };
  const count = (tag: string) => { counts[tag] = (counts[tag] ?? 0) + 1; };
  // The rate limits live as long as the process, so every scenario has addresses of its own.
  let scenarios = 0, peers: string[] = [];
  const address = (peer = 'shopper') => { if (!peers.includes(peer)) peers.push(peer); return `11.${scenarios >> 8}.${scenarios & 255}.${peers.indexOf(peer) + 1}`; };
  async function request(s: Step, id: string, from?: string) {
    const raw = s.body === undefined ? undefined : fill(typeof s.body === 'string' ? s.body : JSON.stringify(s.body)), peer = from ?? address(s.peer);
    const h: Record<string, string> = { 'x-store-slug': shop.slug, 'x-request-id': id, ...(raw === undefined ? {} : { 'content-type': 'application/json' }), ...deep(s.headers ?? {}) };
    for (const k of Object.keys(h)) if (h[k] === '-') delete h[k];
    if (s.stripe) { const t = Math.floor(Date.now() / 1000); h['stripe-signature'] = `t=${t},v1=${createHmac('sha256', process.env.STRIPE_WEBHOOK_SECRET_TEST!).update(`${t}.${raw}`).digest('hex')}`; }
    const r = await app.request(fill(s.path), { method: s.method, headers: h, ...(raw === undefined ? {} : { body: new TextEncoder().encode(raw) }) }, { incoming: { socket: { remoteAddress: peer } } } as any);
    const text = await r.text(); let json: any = null; try { json = JSON.parse(text); } catch { /* not JSON */ }
    if (json?.error?.code === 'SERVICE_BUSY') throw new Error('the database had no connection left: nothing recorded here is of use');
    const out: Record<string, string> = {}; for (const k of HEADERS) { const v = r.headers.get(k); if (v !== null) out[k] = v; }
    const tag = `${s.method} ${s.path.replace(/\?.*/, '')} ${r.status} ${json?.error?.code ?? json?.status ?? json?.reason ?? (json?.success === false ? 'ZodError' : typeof json?.error === 'string' ? json.error : '')}`.trim();
    count(tag);
    return { tag, status: r.status, out, text, json };
  }
  const effects = () => { const o = { mails: [...seen.mails], stripeCalls: [...seen.stripe], turnstile: [...seen.turnstile] }; seen.mails.length = seen.stripe.length = seen.turnstile.length = 0; return o; };
  return {
    /** Lets another process take turns with this one on the same database (internal/licensing/replay/shared.go). */
    async serve(at: number) {
      const rules = async (name: string) => (await import('./licensing-rules.vec.js')).install(name), lib = await import('./licensing-rules.vec.js'), { invalidateStoreCache } = await import('../src/store-context.js');
      await new Promise<void>((stop) => { const server = http.createServer((req, res) => { let b = ''; req.on('data', (c) => { b += c; }).on('end', async () => {
        try { const m = JSON.parse(b); let out: any = {};
          if (m.op === 'reset') { shop = { store: m.store, slug: m.slug } as Shop; invalidateStoreCache(); await rules('none'); seen.failMail = false; }
          else if (m.op === 'rules') { await rules(m.name); invalidateStoreCache(); } else if (m.op === 'failMail') seen.failMail = m.on;
          else if (m.op === 'http') { shop.sent = m.sent; const { json: _j, ...r } = await request(m.step, m.id, m.step.peer); out = { ...r, ...(m.alone ? effects() : {}), sent: shop.sent }; }
          else if (m.op === 'effects') out = effects();
          else if (m.op === 'call') { try { out = { result: await client.withStore(shop.store, (tx) => lib.call(tx, shop.store, m.fn, m.in)) }; } catch (e: any) { out = { result: { error: e?.cause?.code ?? 'error' } }; } }
          res.end(JSON.stringify(out)); if (m.op === 'stop') server.close(() => stop());
        } catch (e) { res.statusCode = 500; res.end(String((e as Error).stack)); } }); }); server.listen(at, '127.0.0.1', () => console.log('serving')); });
    },
    async open(s: Shop, config: unknown = {}, more: Shop[] = []) {
      shop = s; all = [s, ...more]; names = {}; scenarios++; peers = [];
      for (const x of all) x.seed.unshift(insert('store', { id: x.store, slug: x.slug, name: 'Shop & <Co>', currency: 'USD', config: x === s ? config : {} }));
      s.at = Date.now(); s.seed = all.flatMap((x) => x.seed);
      for (const x of s.seed) await owner.query(x).catch((e) => { throw new Error(e.message + '\n' + x); });
    },
    async sql(text: string) { shop.ops.push({ op: 'sql', sql: text }); await owner.query(fill(text)); },
    /** Installs a named set of deployment rules; both engines know the same names. */
    async rules(name: string) { shop.ops.push({ op: 'rules', name }); (await import('./licensing-rules.vec.js')).install(name); },
    /** Makes every mail fail, or work again. */
    failMail(on: boolean) { shop.ops.push({ op: 'failMail', on }); seen.failMail = on; },
    async send(s: Step) {
      const r = await request(s, `r-${shop.ops.length}`), e = effects(); keep({ ...r.json, mail: e.mails[0] ? { key: /SR-[A-Z]+-[0-9A-F]{32}/.exec(e.mails[0].text)?.[0] } : undefined }, s.keep);
      shop.ops.push({ op: 'http', ...s, peer: address(s.peer), body: s.body === undefined ? null : typeof s.body === 'string' ? s.body : JSON.stringify(s.body), ...r, json: undefined, ...e });
      return r;
    },
    /** Sends all steps at once. The answers are compared without their order. */
    async together(steps: Step[]) {
      const rs = await Promise.all(steps.map((s, i) => request(s, `p-${i}`))), e = effects();
      shop.ops.push({ op: 'together', steps: steps.map((s) => ({ ...s, peer: address(s.peer), body: s.body === undefined ? null : typeof s.body === 'string' ? s.body : JSON.stringify(s.body) })), answers: rs.map((r) => ({ status: r.status, text: r.text, tag: r.tag })), ...e });
      return rs;
    },
    /** Calls functions plugins use, each in a transaction of its own; several run at once. */
    async call(...calls: Array<{ fn: string; in: any; keep?: Record<string, string> }>) {
      const lib = await import('./licensing-rules.vec.js');
      const out = await Promise.all(calls.map(async (c) => { try { return await client.withStore(shop.store, (tx) => lib.call(tx, shop.store, c.fn, deep(c.in))); } catch (e: any) { return { error: e?.cause?.code ?? 'error' }; } }));
      calls.forEach((c, i) => { keep(out[i], c.keep); count(`call ${c.fn} ${out[i]?.kind ?? out[i]?.error ?? 'ok'}`); });
      shop.ops.push({ op: 'call', calls, results: out }); return out;
    },
    async close() {
      const rows: Record<string, unknown[]> = {};
      for (const t of tables) { const r = (await owner.query(`SELECT to_jsonb(x) AS r FROM "${t}" x WHERE store_id = ANY($1)`, [all.map((x) => x.store)])).rows.map((x) => x.r); if (r.length) rows[t] = r; }
      writeSync(fd, JSON.stringify({ name: shop.name, store: shop.store, slug: shop.slug, stores: all.map((x) => x.store), alike: shop.alike, at: shop.at, seed: shop.seed, ops: shop.ops, rows }) + '\n');
      await owner.query('TRUNCATE store, admin_user CASCADE'); (await import('../src/store-context.js')).invalidateStoreCache(); (await import('./licensing-rules.vec.js')).install('none');
    },
    async end() { closeSync(fd); await owner.end(); await client.closePools(); stripe.close(); console.log(Object.entries(counts).sort().map(([k, v]) => `${v}\t${k}`).join('\n')); },
  };
}
