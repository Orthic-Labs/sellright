/** Shared parts of the promotions, credit, loyalty, events and cart generators: random scenarios run by the real
 *  TypeScript functions. Go replays the same seed SQL and calls and must return the same results, hold the same row locks
 *  and leave the same rows. Row ids come from a sequence on both sides, so even they compare,
 *  except those of cart lines: nothing may depend on their order. */
import { closeSync, openSync, writeSync } from 'node:fs';
import { Client } from 'pg';
import { sql } from 'drizzle-orm';
import { withStore } from '../src/db/client.js';
import { chance, int, pick } from './fuzz-lib.js';

export const q = (v: unknown) => v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v) : `'${String(typeof v === 'object' ? JSON.stringify(v) : v).replaceAll("'", "''")}'`;
const TABLES = ['cart', 'promotion', 'account_credit', 'account_credit_transaction', 'loyalty_ledger', 'webhook_delivery', 'audit_log'];
/** Run by the owner on both databases before the first scenario; RESET restores what the other tests expect. */
export const SETUP = ['CREATE SEQUENCE IF NOT EXISTS port_ids', 'GRANT ALL ON SEQUENCE port_ids TO sellright_app',
  `CREATE OR REPLACE FUNCTION port_id() RETURNS uuid LANGUAGE sql VOLATILE AS $$ SELECT ('99999999-0000-4000-8000-' || lpad(to_hex(nextval('port_ids')), 12, '0'))::uuid $$`,
  ...TABLES.map((t) => `ALTER TABLE ${t} ALTER id SET DEFAULT port_id()`)];
export const RESET = TABLES.map((t) => `ALTER TABLE ${t} ALTER id SET DEFAULT gen_random_uuid()`);

/** All packages' tests share one database, so every generator has an id range of its own. */
const RANGES = ['promotions', 'credit', 'loyalty', 'events', 'cart', 'cart-input'];

/** Orders and accounts are always probed; promotions too, because a quote must not lock them. */
export const LOCKS = (s: string) => `SELECT jsonb_build_object(
  'orders', (SELECT coalesce(jsonb_agg(id ORDER BY id), '[]') FROM "order" WHERE store_id = '${s}' AND id NOT IN (SELECT id FROM (SELECT id FROM "order" WHERE store_id = '${s}' FOR KEY SHARE SKIP LOCKED) f)),
  'accounts', (SELECT coalesce(jsonb_agg(id ORDER BY id), '[]') FROM account_credit WHERE store_id = '${s}' AND id NOT IN (SELECT id FROM (SELECT id FROM account_credit WHERE store_id = '${s}' FOR KEY SHARE SKIP LOCKED) f)),
  'promotions', (SELECT coalesce(jsonb_agg(id ORDER BY id), '[]') FROM promotion WHERE store_id = '${s}' AND id NOT IN (SELECT id FROM (SELECT id FROM promotion WHERE store_id = '${s}' FOR KEY SHARE SKIP LOCKED) f)))::text AS held`;

export const failure = (e: any) => {
  for (let c = e, d = 0; c && d < 5; c = c.cause, d++) if (/^[0-9A-Z]{5}$/.test(c.code ?? '') && c.severity) return { sqlstate: c.code };
  return { error: e.message, ...(typeof e.code === 'string' ? { code: e.code } : {}) };
};

export interface Scenario { n: number; hex: string; store: string; id(kind: string, i: number): string; seed: string[]; ops: any[] }

export async function generate(name: string, fallback: number, dump: (store: string) => string, build: (sc: Scenario, call: (op: any, fn: (tx: any) => Promise<unknown>) => Promise<any>, start: (config?: unknown, extra?: Record<string, unknown>) => Promise<void>) => Promise<void>) {
  const owner = new Client({ connectionString: process.env.DATABASE_URL!.replace('//sellright_app@', '//phase0@') }); await owner.connect();
  for (const s of SETUP) await owner.query(s);
  const N = Number(process.env.FUZZ_N ?? fallback), base = Number(process.env.FUZZ_SEED ?? 1), fd = openSync(process.env.FUZZ_OUT!, 'w'), counts: Record<string, number> = {};
  writeSync(fd, JSON.stringify({ setup: SETUP, reset: RESET }) + '\n');
  const range = (RANGES.indexOf(name) + 1) * 1e13; if (!range) throw new Error('no id range for ' + name);
  for (let n = 0; n < N; n++) {
    const hex = (range + base * 1e6 + n).toString(16).padStart(12, '0');
    const id = (kind: string, i: number) => `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${hex}`;
    const store = id('a', 0), sc: Scenario = { n, hex, store, id, seed: [`SELECT setval('port_ids', ${range + (n + 1) * 5000})`], ops: [] };
    const start = async (config: unknown = {}, extra: Record<string, unknown> = {}) => {
      const cols = { id: store, slug: `port-${hex}`, name: `Shop ${n}`, currency: 'USD', config, ...extra };
      sc.seed.splice(1, 0, `INSERT INTO store (${Object.keys(cols).join(', ')}) VALUES (${Object.values(cols).map(q).join(', ')})`);
      await withStore(store, async (tx) => { for (const s of sc.seed) await tx.execute(sql.raw(s)); });
    };
    const call = async (op: any, fn: (tx: any) => Promise<unknown>) => {
      let result: any;
      try { await withStore(store, async (tx) => { result = await fn(tx); op.locks = (await owner.query(LOCKS(store))).rows[0].held; }); op.out = result ?? null; }
      catch (e) { Object.assign(op, failure(e)); delete op.locks; }
      const tag = op.op + (op.error || op.sqlstate ? '!' : ''); counts[tag] = (counts[tag] ?? 0) + 1;
      sc.ops.push(op); return result;
    };
    await build(sc, call, start);
    const d = dump(store), final = (await owner.query(d)).rows[0].dump;
    writeSync(fd, JSON.stringify({ store, seed: sc.seed, ops: sc.ops, lockSQL: LOCKS(store), dump: d, final }) + '\n');
  }
  closeSync(fd); await owner.end(); console.log(`rows ${N} ${name} ${JSON.stringify(counts)}`);
}

export const insert = (table: string, row: Record<string, unknown>) => `INSERT INTO ${table === 'order' ? '"order"' : table} (${Object.keys(row).join(', ')}) VALUES (${Object.entries(row).map(([k, v]) => Array.isArray(v) && ['tags', 'topics', 'countries', 'coupon_codes', 'active_verifications'].includes(k) ? `ARRAY[${v.map(q).join(', ')}]::text[]` : q(v)).join(', ')})`;
/** A time column as text, or 'now' when the engine's own clock wrote it. */
export const when = (c: string) => `CASE WHEN ${c} > now() - interval '10 minutes' AND ${c} < now() + interval '10 minutes' THEN 'now' ELSE (${c} AT TIME ZONE 'UTC')::text END`;
/** How long after b a time is, in seconds; the engine's clock cancels out. */
export const after = (a: string, b: string) => `round(extract(epoch FROM ${a} - ${b})::numeric, 1)`;

export const NOW = '2026-06-15T12:00:00.000Z';
export const around = () => pick([null, null, null, '2026-06-15T12:00:00Z', '2026-06-15T12:00:00.0004Z', '2026-06-15T12:00:00.001Z', '2026-06-15T11:59:59.999Z', '2026-01-01T00:00:00Z', '2027-01-01T00:00:00Z']);

/** A credit promotion with its account, and sometimes holds of other orders. */
export function creditRows(sc: Scenario, i: number, code: string | null, over: Record<string, unknown> = {}, account: Record<string, unknown> | null = {}) {
  const balance = pick([0, 1, 500, 2500, 100000]), out = [insert('promotion', { id: sc.id('d', i), store_id: sc.store, code, type: 'account_credit', value: 0, discount_scope: 'order', stack_order: 100 + i, ...over })];
  if (account) out.push(insert('account_credit', { id: sc.id('e', i), store_id: sc.store, promotion_id: sc.id('d', i), currency: chance(0.06) ? 'EUR' : 'USD', email_normalized: 'a@example.com', issuance_key: 'k' + i,
    initial_amount: 100000, balance, disabled: chance(0.1), source_promotion_record: pick([null, null, null, null, '{"deletedAt":null}', '{"deletedAt":"x"}', '{}', 'no json', '[]', 'null']), ...account }));
  return { rows: out, balance };
}
export const spelled = (c: string) => pick([() => c, () => c, () => c.toLowerCase(), () => c.toUpperCase(), () => ` ${c} `, () => ` ${c}\n`])();
export { chance, int, pick };
