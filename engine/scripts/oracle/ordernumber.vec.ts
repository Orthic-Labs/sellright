/** Differential corpus for internal/ordernumber: the pure rules, and counter scenarios against a database, by the real
 *  TypeScript functions. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { sql } from 'drizzle-orm';
import { withStore, closePools } from '../src/db/client.js';
import * as o from '../src/orders/order-number.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const q = (v: unknown) => v === null ? 'NULL' : `'${String(v).replaceAll("'", "''")}'`;
const chars = [...'ABZaz019#_./- $^+(\\\n', 'é', 'ß', 'ŉ', 'ﬁ', 'İ', 'ı', 'ς', 'Σ', 'ǆ', 'ა', ' ', '﻿', '１'];
const text = (max: number) => Array.from({ length: int(0, max) }, () => pick(chars)).join('');
const affix = () => pick([() => '', () => pick(['DD', 'RH', '#', 'SO-', '-US', 'A.', '_x', 'A1', '1A', '12']), () => text(5), () => 'X'.repeat(int(14, 18))])();
const failure = (e: any) => { for (let c = e, d = 0; c && d < 5; c = c.cause, d++) if (/^[0-9A-Z]{5}$/.test(c.code ?? '') && c.severity) return { sqlstate: c.code }; return { error: e.message }; };

it('writes the corpus', async () => {
  const n = Number(process.env.FUZZ_N ?? 200), out: string[] = [], counts: Record<string, number> = {};
  const push = (r: any) => { counts[r.kind] = (counts[r.kind] ?? 0) + 1; out.push(JSON.stringify(r)); };
  for (let i = 0; i < n * 20; i++) {
    const f = { prefix: affix(), suffix: affix(), minDigits: int(0, 12) }, num = pick([() => int(0, 9), () => int(1, 99999), () => o.MAX_ORDER_NUMBER, () => 1001])();
    const code = o.formatOrderCode(f, num);
    push({ kind: 'format', in: { ...f, n: num }, out: [code, o.orderCodePattern(f)] });
    for (const c of [code, pick([() => f.prefix + f.suffix, () => f.prefix + '9007199254740991' + f.suffix, () => f.prefix + '9007199254740993' + f.suffix, () => f.prefix + '9'.repeat(400) + f.suffix, () => code + '\n', () => text(8), () => f.prefix.slice(1) + '7' + f.suffix, () => f.prefix + '0012' + f.suffix, () => f.prefix + '１' + f.suffix])()])
      push({ kind: 'parse', in: { ...f, code: c }, out: o.parseOrderNumber(f, c) });
    const v = { prefix: affix(), suffix: affix(), minDigits: pick([0, 6, 12, 13, -1, 1.5]), nextNumber: pick([1, 1001, 0, -4, 1.5, o.MAX_ORDER_NUMBER, o.MAX_ORDER_NUMBER + 1, 1e20]) };
    push({ kind: 'validate', in: v, out: o.orderNumberingError(v) ?? '' });
    const typed = pick([() => text(8), () => '#'.repeat(int(0, 3)) + text(4), () => ` dd${int(1, 999)} `])();
    push({ kind: 'candidates', in: typed, out: o.orderCodeCandidates(typed) });
  }
  for (let c = 0; c < n; c++) {
    const store = `aaaaaaaa-0003-4000-8000-${(Number(process.env.FUZZ_SEED ?? 1) * 1e6 + c).toString(16).padStart(12, '0')}`;
    const prefix = pick(['', '', 'DD', '#', 'A.']), suffix = pick(['', '', '-US']), min = pick([0, 0, 6]);
    const seedSql = [`INSERT INTO store (id, slug, name, currency, config) VALUES (${q(store)}, 'num-${store.slice(-12)}', 'N', 'USD', '{}')`];
    if (prefix || suffix || min || chance(0.3)) seedSql.push(`INSERT INTO order_number_sequence (store_id, prefix, suffix, min_digits, next_number) VALUES (${q(store)}, ${q(prefix)}, ${q(suffix)}, ${min}, ${pick([1, 7, 1001, 1001, o.MAX_ORDER_NUMBER - 1, o.MAX_ORDER_NUMBER + 1])})`);
    const near = () => prefix + pick(['', '0', '00']) + pick([1, 7, 8, 999, 1001, 1002, 1003, 1500, ...(chance(0.1) ? [o.MAX_ORDER_NUMBER, '9'.repeat(30)] : [])]) + suffix;
    const insert = (code: string) => `INSERT INTO "order" (store_id, code, currency) VALUES (${q(store)}, ${q(code)}, 'USD') ON CONFLICT DO NOTHING`;
    for (let k = int(0, 3); k > 0; k--) seedSql.push(insert(pick([near, near, () => 'XX99999', () => 'AX12'])()));
    await withStore(store, async (tx) => { for (const s of seedSql) await tx.execute(sql.raw(s)); });
    const ops: any[] = [];
    for (let k = 0, len = int(2, 7); k < len; k++) {
      const op: any = { op: pick(['next', 'next', 'with', 'with', 'conflict', 'conflictAlways', 'otherError', 'bump', 'read', 'highest', 'sql']) };
      const place = (tx: any, code: string) => tx.execute(sql`INSERT INTO "order" (store_id, code, currency) VALUES (${store}, ${code}, 'USD')`);
      try {
        op.out = await withStore(store, async (tx) => {
          const read = (x: any) => [x.prefix, x.suffix, String(x.minDigits), String(x.nextNumber)];
          switch (op.op) {
            case 'next': { const code = await o.nextOrderCode(tx, store); await place(tx, code); return [code]; }
            case 'with': return [(await o.withOrderNumber(tx, store, (code) => place(tx, code))).code];
            case 'conflict': case 'conflictAlways': { let calls = 0; const r = await o.withOrderNumber(tx, store, async (code) => { calls++; if (op.op === 'conflictAlways' || calls === 1) await place(tx, code); await place(tx, code); }); return [r.code, String(calls)]; }
            case 'otherError': await o.withOrderNumber(tx, store, async () => { throw new Error('insert failed'); }); return [];
            case 'bump': return read(await o.bumpOrderNumberPastExisting(tx, store));
            case 'read': return read(await o.readOrderNumbering(tx, store, { forUpdate: chance(0.5) }));
            case 'highest': { const h = await o.highestMatchingCode(tx, store, { prefix, suffix }); return h ? [h.code, h.number > 1e15 ? 'huge' : String(h.number)] : []; }
            default: op.sql = insert(near()); await tx.execute(sql.raw(op.sql)); return [];
          }
        });
      } catch (e) { Object.assign(op, failure(e)); }
      const tag = op.op + (op.error || op.sqlstate ? '!' : ''); counts[tag] = (counts[tag] ?? 0) + 1;
      ops.push(op);
    }
    const dump = `SELECT jsonb_build_object('sequence', (SELECT to_jsonb(s) - 'updated_at' FROM order_number_sequence s WHERE store_id = '${store}'), 'codes', (SELECT jsonb_agg(code ORDER BY code) FROM "order" WHERE store_id = '${store}'))::text AS dump`;
    const res = await withStore(store, (tx) => tx.execute(sql.raw(dump)));
    push({ kind: 'scenario', store, prefix, suffix, seed: seedSql, ops, dump, final: (res.rows[0] as any).dump });
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n'); console.log(`rows ${out.length} ${JSON.stringify(counts)}`);
  await closePools();
}, 600000);
