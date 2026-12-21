/** Differential corpus for internal/stock and the planner of internal/locks: availability maths, stock reservation,
 *  shipment consumption and lock plans, all computed by the real TypeScript functions. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { sql } from 'drizzle-orm';
import { withStore, closePools } from '../src/db/client.js';
import { acquirePurchaseLocks, lockStockRowsInOrder, purchaseLockKey, withLockedSet } from '../src/db/locks.js';
import * as a from '../src/orders/availability.js';
import { isStockReservable, reserveStock, validateReservableItems } from '../src/orders/stock-reservation.js';
import { consumeStockForShipment } from '../src/orders/stock-fulfilment.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const q = (v: unknown) => v === null ? 'NULL' : `'${String(v).replaceAll("'", "''")}'`;
const failure = (e: any) => { for (let c = e, d = 0; c && d < 5; c = c.cause, d++) if (/^[0-9A-Z]{5}$/.test(c.code ?? '') && c.severity) return { sqlstate: c.code }; return { error: e.message, ...(e.extra ? { extra: { ...e.extra, status: e.status, code: e.code } } : {}) }; };

it('writes the corpus', async () => {
  const n = Number(process.env.FUZZ_N ?? 200), out: string[] = [], counts: Record<string, number> = {};
  const push = (r: any) => { counts[r.kind] = (counts[r.kind] ?? 0) + 1; out.push(JSON.stringify(r)); };
  for (let i = 0; i < n * 20; i++) {
    const s = { onHand: int(-5, 12), incoming: int(-1, 9), allocated: int(-2, 15) }, quantity = int(-1, 12);
    push({ kind: 'availability', in: { ...s, quantity }, out: [a.sellableRaw(s), a.sellableQuantity(s), a.shipsNowQuantity(s), a.isBackorder(s), a.lineNeedsBackorder(s, quantity), a.minIncoming(s), a.oversoldBackorderWarning(s) ?? ''] });
    if (i % 10 === 0) { const label = pick(['', '  ', ' Ships soon ', ' ﻿x　', '​', '\u0085 y', 'a\tb\n']); push({ kind: 'label', in: label, out: a.normalizeBackorderLabel(label) ?? '' }); }
    const v = { id: 'x', sku: 's', enabled: chance(0.8), isPreOrder: chance(0.2), ...(chance(0.6) ? { fulfillmentType: pick(['physical', 'license', 'digital_download', '']) } : {}) };
    if (i % 4 === 0) push({ kind: 'reservable', in: v, out: isStockReservable(v), unknown: validateReservableItems([{ sku: 's', quantity: 1 }, { sku: 'nope', quantity: 1 }], new Map([['s', v]])) });
  }
  push({ kind: 'sql', in: 'stk', out: [a.sellableSql(), a.shipsNowSql()] });
  for (let c = 0; c < n; c++) {
    const hex = (Number(process.env.FUZZ_SEED ?? 1) * 1e6 + c).toString(16).padStart(12, '0');
    const id = (kind: string, i: number) => `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${hex}`;
    const store = id('a', 1), product = id('b', 0);
    const variants = [3, 1, 2, 0].map((i) => ({ id: id('c', i), sku: 'V' + i, enabled: chance(0.93), isPreOrder: chance(0.12), fulfillmentType: chance(0.85) ? 'physical' : 'license' }));
    const seedSql = [`INSERT INTO store (id, slug, name, currency, config) VALUES (${q(store)}, 'stock-${hex}', 'S', 'USD', '{}')`, `INSERT INTO product (id, store_id, slug, name, status) VALUES (${q(product)}, ${q(store)}, 'p', 'P', 'active')`];
    for (const v of variants) {
      seedSql.push(`INSERT INTO product_variant (id, store_id, product_id, sku, name, price, enabled, is_pre_order, fulfillment_type) VALUES (${q(v.id)}, ${q(store)}, ${q(product)}, ${q(v.sku)}, 'n', 1000, ${v.enabled}, ${v.isPreOrder}, ${q(v.fulfillmentType)})`);
      if (chance(0.93)) seedSql.push(`INSERT INTO stock (variant_id, store_id, on_hand, allocated, incoming) VALUES (${q(v.id)}, ${q(store)}, ${chance(0.08) ? -2 : int(0, 9)}, ${int(0, 6)}, ${chance(0.5) ? 0 : int(1, 8)})`);
    }
    await withStore(store, async (tx) => { for (const s of seedSql) await tx.execute(sql.raw(s)); });
    const bySku = new Map(variants.map((v) => [v.sku, v])), ops: any[] = [];
    for (let k = 0, len = int(2, 8); k < len; k++) {
      const op: any = { op: pick(['reserve', 'reserve', 'ship', 'ship', 'lock']) };
      try {
        if (op.op === 'reserve') { op.items = Array.from({ length: int(0, 4) }, () => ({ sku: chance(0.04) ? 'NONE' : pick(variants).sku, quantity: chance(0.02) ? 3e9 : int(chance(0.05) ? 0 : 1, 5) }));
          const x = await withStore(store, (tx) => reserveStock(tx, store, op.items, bySku)); op.out = [x.changed, ...x.backorder]; }
        else if (op.op === 'ship') { const v = pick(variants); op.line = { variantId: v.id, sku: v.sku, quantity: int(-1, 7) }; op.carrier = chance(0.5); await withStore(store, (tx) => consumeStockForShipment(tx, store, op.line, { carrierShipped: op.carrier })); op.out = []; }
        else { op.ids = Array.from({ length: int(0, 5) }, () => { const v = pick(variants).id; return chance(0.3) ? v.toUpperCase() : v; }); op.out = (await withStore(store, (tx) => lockStockRowsInOrder(tx, store, op.ids))).map((r) => [r.variantId, r.onHand, r.allocated, r.incoming].join('|')); }
      } catch (e) { Object.assign(op, failure(e)); }
      const tag = op.op + (op.error ? '!' : ''); counts[tag] = (counts[tag] ?? 0) + 1;
      ops.push(op);
    }
    const dump = `SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY variant_id), '[]')::text AS dump FROM (SELECT variant_id, on_hand, allocated, incoming FROM stock WHERE store_id = '${store}') x`;
    const res = await withStore(store, (tx) => tx.execute(sql.raw(dump)));
    push({ kind: 'stock', store, seed: seedSql, variants, ops, dump, final: (res.rows[0] as any).dump });
  }
  for (let c = 0; c < Math.ceil(n / 2); c++) {
    const hex = (Number(process.env.FUZZ_SEED ?? 1) * 1e6 + c).toString(16).padStart(12, '0');
    const id = (kind: string, i: number) => `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${hex}`;
    const store = id('a', 2), customers = [id('d', 0), id('d', 1)], orders = [0, 1, 2, 3].map((i) => id('e', i)), lics = [0, 1, 2, 3].map((i) => id('f', i));
    const purchases = [0, 1, 2].map((i) => ({ storeId: store, environment: pick(['Sandbox', 'Production']), originalTransactionId: `t${c}-${i}` }));
    const seedSql = [`INSERT INTO store (id, slug, name, currency, config) VALUES (${q(store)}, 'locks-${hex}', 'L', 'USD', '{}')`, ...customers.map((x, i) => `INSERT INTO customer (id, store_id, email) VALUES (${q(x)}, ${q(store)}, 'c${i}@example.com')`),
      ...orders.map((o, i) => `INSERT INTO "order" (id, store_id, code, customer_id, metadata) VALUES (${q(o)}, ${q(store)}, 'L${i}', ${q(pick([...customers, null]))}, ${q(pick([null, '{"loyalty":{"deferredEarn":{"x":1}}}', '{"loyalty":{"deferredEarn":null}}', '{"loyalty":{}}']))})`),
      ...lics.map((l, i) => `INSERT INTO license (id, store_id, app_key, license_key, order_id, customer_id) VALUES (${q(l)}, ${q(store)}, 'app', 'k${hex}${i}', ${q(pick([...orders, null]))}, ${q(pick([...customers, null]))})`),
      ...orders.filter(() => chance(0.5)).map((o, i) => `INSERT INTO order_reservation (id, store_id, order_id, kind, owner_key) VALUES (${q(id('9', i))}, ${q(store)}, ${q(o)}, 'k', 'o${i}')`),
      ...purchases.slice(0, 2).map((p) => `INSERT INTO storekit_purchase (store_id, app_key, environment, bundle_id, product_id, original_transaction_id, license_id) VALUES (${q(store)}, 'app', ${q(p.environment)}, 'b', 'p', ${q(p.originalTransactionId)}, ${q(pick([...lics, null]))})`)];
    await withStore(store, async (tx) => { for (const s of seedSql) await tx.execute(sql.raw(s)); });
    for (let k = 0; k < 4; k++) {
      const subjects: any[] = Array.from({ length: int(1, 3) }, () => pick<() => any>([() => ({ kind: 'order', orderId: pick(orders) }), () => ({ kind: 'customer', customerId: pick(customers), ...(chance(0.5) ? { scope: 'orders' } : {}) }), () => ({ kind: 'loyalty', customerId: pick(customers) }),
        () => ({ kind: 'checkout', ...(chance(0.7) ? { sourceLicenseId: pick(lics) } : {}) }), () => ({ kind: 'notification', purchase: pick(purchases) }), () => ({ kind: 'link', purchases: purchases.filter(() => chance(0.6)) })])());
      const plan = await withLockedSet(store, subjects, async (_tx, _h, p) => p);
      const hashes = await withStore(store, (tx) => acquirePurchaseLocks(tx, plan.purchases));
      push({ kind: 'plan', store, ...(k === 0 ? { seed: seedSql } : {}), subjects, out: { licenses: [...plan.licenseIds].sort(), orders: [...plan.orderIds].sort(), reservations: [...(plan.reservationIds ?? [])].sort(), purchases: [...new Set(plan.purchases.map(purchaseLockKey))].sort(), hashes: hashes.map(String) } });
    }
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n'); console.log(`rows ${out.length} ${JSON.stringify(counts)}`);
  await closePools();
}, 600000);
