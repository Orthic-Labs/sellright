/** Shared by checkout*.vec.ts and orders*.vec.ts: seeds a store, sends HTTP requests to the real app and writes what it
 *  answered and every row it left. Go (internal/checkout/checkouttest) sends the same requests to its own handlers.
 *  The importing file mocks the stock hook and the Stripe reconciliation: both are other packages. */
import { closeSync, openSync, writeSync } from 'node:fs';
import { createHash } from 'node:crypto';
import { sql } from 'drizzle-orm';
import pg from 'pg';
import { createApp } from '../src/app.js';
import { closePools, withStore } from '../src/db/client.js';
import * as registry from '../src/payments/policy/registry.js';
import { installDefaultPaymentPolicy } from '../src/payments/policy/default-policy.js';

export const seen = { published: [] as string[], reconciled: [] as string[] };
/** The stand-in for Stripe: order metadata says what it knew. */
export async function reconcile(store: string, order: string) {
  seen.reconciled.push(order);
  await withStore(store, async (tx) => { await tx.execute(sql`UPDATE "order" SET state = 'Paid' WHERE id = ${order} AND metadata ? 'stubPaid'`); });
  const r = await withStore(store, (tx) => tx.execute(sql`SELECT coalesce(metadata ? 'stubFail', false) AS fail FROM "order" WHERE id = ${order}`));
  if ((r.rows[0] as any).fail) throw new Error('stripe is down');
}
export const sha = (s: string) => createHash('sha256').update(s).digest('hex');
export const q = (v: unknown): string => v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v)
  : `'${(typeof v === 'object' ? JSON.stringify(v) : String(v)).replaceAll("'", "''")}'`;
const LISTS = ['tags', 'topics', 'countries', 'coupon_codes', 'active_verifications'];
export const insert = (table: string, row: Record<string, unknown>) => `INSERT INTO "${table}" (${Object.keys(row).join(', ')}) VALUES (${Object.entries(row).map(([k, v]) => Array.isArray(v) && LISTS.includes(k)
  ? `ARRAY[${v.map(q).join(', ')}]::text[]` : q(v)).join(', ')})`;
/** Seeded rows are older than anything a request writes, so a clock value in a row shows that a request wrote it. */
export const OLD = '2026-01-01T00:00:00Z';

/** What a scripted policy does. Hooks record what they were given in audit_log, so their input is compared as a row. */
export interface Script { id: string; ext?: boolean; eligibility?: any; order?: any; replay?: any; legacy?: any; attempt?: any }
const note = (tx: any, store: string, order: string | null, action: string, data: object) => tx.execute(sql`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data)
  VALUES (${store}, 'script', 'order', ${order}, ${action}, ${JSON.stringify(data)}::jsonb)`);
async function act(tx: any, store: string, order: string | null, hook: string, how: unknown, data: object) {
  await note(tx, store, order, hook, data);
  if (how === 'throw') throw new Error('hook failed');
  if (how === 'sql') await tx.execute(sql`SELECT 1/0`);
}
const orderOf = (o: any) => ({ code: o.code, state: o.state, currency: o.currency, grandTotal: o.grandTotal, customer: o.customerId, metadata: o.metadata });
const policy = (p: Script): any => ({
  id: p.id,
  ...(p.ext ? { checkoutExtensions: { safeParse: (v: any) => v === undefined ? { success: true, data: undefined } : v && typeof v === 'object' && typeof v.source === 'string' ? { success: true, data: { source: v.source } } : { success: false } } } : {}),
  async beforePaymentAttempt(tx: any, i: any) {
    await act(tx, i.order.storeId, i.order.id, 'attempt:' + p.id, p.attempt, { ...orderOf(i.order), provider: i.provider, purpose: i.purpose, holds: i.reservations.map((r: any) => `${r.kind}:${r.ownerKey}:${r.state}`).sort() });
    return p.attempt?.veto ? { allow: false, veto: p.attempt.veto } : { allow: true, ...(p.attempt?.reserve ? { reserve: p.attempt.reserve } : {}) };
  },
  ...(p.eligibility !== undefined ? { async checkoutEligibility(tx: any, i: any) {
    await act(tx, i.storeId, null, 'eligibility:' + p.id, p.eligibility, { currency: i.currency, lines: i.lines, extension: i.extensions ?? null, customer: i.customer, coupon: i.intent.couponCode ?? '', card: i.intent.giftCardCode ?? '', points: i.intent.redeemPoints ?? 0 });
    return p.eligibility?.refusal ? { ok: false, refusal: p.eligibility.refusal } : { ok: true };
  } } : {}),
  ...(p.order !== undefined ? { async onCheckoutOrder(tx: any, i: any) {
    await act(tx, i.order.storeId, i.order.id, 'order:' + p.id, p.order, { ...orderOf(i.order), lines: i.lines, extension: i.extensions ?? null, customer: i.customer, coupon: i.intent.couponCode ?? '', card: i.intent.giftCardCode ?? '', points: i.intent.redeemPoints ?? 0 });
    return typeof p.order === 'object' ? p.order : {};
  } } : {}),
  ...(p.replay !== undefined ? { async checkoutReplayAllowed(tx: any, i: any) {
    await act(tx, i.existingOrder.storeId, i.existingOrder.id, 'replay:' + p.id, p.replay, { ...orderOf(i.existingOrder), extension: i.extensions ?? null, customer: i.customer, origin: i.origin });
    return typeof p.replay === 'object' ? { allow: false, ...p.replay } : p.replay;
  } } : {}),
  ...(p.legacy !== undefined ? { async legacyCheckoutFingerprint(tx: any, i: any) {
    await act(tx, i.existingOrder.storeId, i.existingOrder.id, 'legacy:' + p.id, p.legacy, { extension: i.extensions ?? null, customer: i.customer, origin: i.origin, request: JSON.stringify(i.request) });
    return p.legacy === 'match' ? i.existingOrder.metadata.checkoutFingerprint : p.legacy;
  } } : {}),
});

export interface Sent { status: number; body: any }
export class Shop {
  seed: string[] = []; ops: any[] = []; at = 0; made: Array<{ code: string; rt: string }> = []; readonly hex: string; readonly store: string; readonly slug: string;
  constructor(readonly name: string, n: number) { this.hex = n.toString(16).padStart(12, '0'); this.store = this.id('a'); this.slug = 'shop-' + this.hex; }
  id(kind: string, i = 0) { return `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${this.hex}`; }
  add(table: string, row: Record<string, unknown>) { this.seed.push(insert(table, { store_id: this.store, ...row })); return this; }
}

const HEADERS = ['content-type', 'cache-control', 'retry-after', 'x-request-id'];
export async function recorder() {
  const app = createApp(), owner = new pg.Client({ connectionString: process.env.OWNER_DATABASE_URL }), fd = openSync(process.env.FUZZ_OUT!, 'w'), counts: Record<string, number> = {};
  await owner.connect();
  const tables: string[] = (await owner.query(`SELECT c.table_name::text AS t FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
    WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)).rows.map((r) => r.t);
  let shop!: Shop;
  return {
    hex: () => shop.hex,
    async open(s: Shop, config: unknown = {}, extra: Record<string, unknown> = {}) {
      shop = s; registry._resetPaymentPoliciesForTests(); installDefaultPaymentPolicy();
      s.seed.unshift(insert('store', { id: s.store, slug: s.slug, name: 'Shop & <Co>', currency: 'USD', config, ...extra }));
      s.at = Date.now(); for (const x of s.seed) await owner.query(x).catch((e) => { throw new Error(e.message + '\n' + x); });
    },
    async sql(text: string) { shop.ops.push({ op: 'sql', sql: text }); await owner.query(text); },
    async value(text: string) { return Object.values((await owner.query(text)).rows[0] ?? {})[0] as any; },
    policies(list: Script[]) { shop.ops.push({ op: 'policies', policies: list }); registry._resetPaymentPoliciesForTests(); installDefaultPaymentPolicy(); for (const p of list) registry.registerPaymentPolicy(policy(p)); },
    async send(method: string, path: string, body?: unknown, headers: Record<string, string> = {}, peer = '127.0.0.1'): Promise<Sent> {
      const raw = body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body);
      const h: Record<string, string> = { 'x-store-slug': shop.slug, 'x-request-id': `r-${shop.ops.length}`, ...(raw === undefined ? {} : { 'content-type': 'application/json' }), ...headers };
      if (h['content-type'] === '') delete h['content-type'];
      const filled = path.replace(/\{(code|rt):(\d+)\}/g, (_, k, i) => shop.made[Number(i)]?.[k as 'code'] ?? 'none');
      seen.published.length = 0; seen.reconciled.length = 0;
      const r = await app.request(filled, { method, headers: h, ...(raw === undefined ? {} : { body: new TextEncoder().encode(raw) }) }, { incoming: { socket: { remoteAddress: peer } } } as any);
      const text = await r.text(); let json: any = null; try { json = JSON.parse(text); } catch { /* not JSON */ }
      if (r.status === 200 && method === 'POST' && path === '/v1/shop/checkout' && !shop.made.some((m) => m.code === json.code)) shop.made.push({ code: json.code, rt: json.receiptToken });
      const out: Record<string, string> = {}; for (const k of HEADERS) { const v = r.headers.get(k); if (v !== null) out[k] = v; }
      const tag = `${method} ${path.replace(/\?.*/, '').replace(/^\/v1\/shop\//, '').replace(/(orders|cart)\/[^/]+/, '$1/*')} ${r.status} ${json?.error?.code ?? (json?.success === false ? 'ZodError' : '')}`.trim();
      const reason = json?.reason ?? ''; counts[tag + (reason && ` ${reason}`)] = (counts[tag + (reason && ` ${reason}`)] ?? 0) + 1;
      shop.ops.push({ op: 'http', tag, method, path, body: raw ?? null, headers: h, peer, status: r.status, out, text, published: [...seen.published], reconciled: [...seen.reconciled] });
      return { status: r.status, body: json };
    },
    /** Records the result of a function that no route shows whole. */
    facts(out: unknown) { shop.ops.push({ op: 'facts', out }); },
    async close() {
      const rows: Record<string, unknown[]> = {};
      for (const t of tables) { const r = (await owner.query(`SELECT to_jsonb(x) AS r FROM "${t}" x WHERE store_id = $1`, [shop.store])).rows.map((x) => x.r); if (r.length) rows[t] = r; }
      writeSync(fd, JSON.stringify({ name: shop.name, store: shop.store, at: shop.at, seed: shop.seed, ops: shop.ops, rows }) + '\n');
    },
    async end() { closeSync(fd); await owner.end(); await closePools(); console.log(Object.entries(counts).sort().map(([k, v]) => `${v}\t${k}`).join('\n')); },
  };
}
