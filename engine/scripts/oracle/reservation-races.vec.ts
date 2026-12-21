/** The concurrent scenarios of the Go race tests, run through the TypeScript functions. Interleaving is free, so only
 *  the outcome every correct run must reach is written: winners per scenario and the final rows. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { sql } from 'drizzle-orm';
import { withStore, closePools } from '../src/db/client.js';
import { withLockedSet, withLockedSetInTx } from '../src/db/locks.js';
import { reserveStock } from '../src/orders/stock-reservation.js';
import { withOrderNumber } from '../src/orders/order-number.js';
import * as r from '../src/payments/reservation.js';

const id = (kind: string, i: number) => `${kind.repeat(8)}-0000-4000-8000-${String(i).padStart(12, '0')}`;
const run = (store: string, s: string) => withStore(store, (tx) => tx.execute(sql.raw(s)));
const rows = async (store: string, s: string) => (await run(store, s)).rows;
const all = async (n: number, f: (i: number) => Promise<unknown>) => (await Promise.allSettled(Array.from({ length: n }, (_, i) => f(i))));
const won = (xs: PromiseSettledResult<unknown>[]) => xs.filter((x) => x.status === 'fulfilled').length;
const deadlocks = (xs: PromiseSettledResult<unknown>[]) => xs.filter((x) => x.status === 'rejected' && /deadlock/.test(String((x as any).reason?.cause ?? (x as any).reason))).length;
const RESV = `SELECT order_id, owner_key, state, consumed_operation_id IS NOT NULL AS op FROM order_reservation ORDER BY order_id, owner_key`;

it('writes the outcomes', async () => {
  const out: Record<string, unknown> = {};
  const store = async (i: number) => { await run(id('a', i), `INSERT INTO store (id, slug, name, currency, config) VALUES ('${id('a', i)}', 'race-${i}', 'R', 'USD', '{}')`); return id('a', i); };
  { // 24 checkouts, two SKUs in opposite orders, 7 sellable of each (4 on hand, 3 incoming)
    const s = await store(1), skus = ['A', 'B'], variants = skus.map((sku, i) => ({ id: id('c', i), sku, enabled: true, isPreOrder: false }));
    await run(s, `INSERT INTO product (id, store_id, slug, name, status) VALUES ('${id('b', 1)}', '${s}', 'p', 'P', 'active')`);
    for (const v of variants) { await run(s, `INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES ('${v.id}', '${s}', '${id('b', 1)}', '${v.sku}', 'n', 1)`); await run(s, `INSERT INTO stock (variant_id, store_id, on_hand, incoming) VALUES ('${v.id}', '${s}', 4, 3)`); }
    const by = new Map(variants.map((v) => [v.sku, v]));
    const xs = await all(24, (i) => withStore(s, (tx) => reserveStock(tx, s, (i % 2 ? skus : [...skus].reverse()).map((sku) => ({ sku, quantity: 1 })), by)));
    const back = xs.filter((x) => x.status === 'fulfilled' && (x.value as any).backorder.some(Boolean)).length;
    out.oversell = { won: won(xs), deadlocks: deadlocks(xs), backorder: back, rows: await rows(s, 'SELECT on_hand, allocated, incoming FROM stock ORDER BY variant_id') };
  }
  { // 20 orders take a number while a competing import owns 1005
    const s = await store(2); await run(s, `INSERT INTO "order" (store_id, code, currency) VALUES ('${s}', '1005', 'USD')`);
    const xs = await all(20, () => withStore(s, (tx) => withOrderNumber(tx, s, (code) => tx.execute(sql`INSERT INTO "order" (store_id, code, currency) VALUES (${s}, ${code}, 'USD')`))));
    out.numbers = { won: won(xs), rows: await rows(s, 'SELECT code FROM "order" ORDER BY code'), next: (await rows(s, 'SELECT next_number::text FROM order_number_sequence'))[0] };
  }
  { // 12 orders want one owner key
    const s = await store(3), orders = Array.from({ length: 12 }, (_, i) => id('d', i));
    for (const [i, o] of orders.entries()) await run(s, `INSERT INTO "order" (id, store_id, code) VALUES ('${o}', '${s}', 'O${i}')`);
    const xs = await all(12, (i) => withLockedSet(s, { kind: 'order', orderId: orders[i]! }, (tx, h) => r.reserve(tx, h, { storeId: s, orderId: orders[i]!, kind: 'k', ownerKey: 'one' })));
    out.owner = { won: won(xs), conflicts: xs.filter((x) => x.status === 'rejected' && x.reason instanceof r.ReservationConflict && x.reason.reason === 'live_owner').length, rows: await rows(s, 'SELECT owner_key, state FROM order_reservation') };
  }
  { // settlements race a cancel path on one paid order: each hold is consumed once, by one of them
    const s = await store(4), o = id('e', 1);
    await run(s, `INSERT INTO "order" (id, store_id, code, state) VALUES ('${o}', '${s}', 'O', 'Paid')`);
    for (const k of ['x', 'y']) await run(s, `INSERT INTO order_reservation (store_id, order_id, kind, owner_key) VALUES ('${s}', '${o}', 'k', '${k}')`);
    let consumed = 0;
    const xs = await all(12, (i) => i % 3 ? withStore(s, async (tx) => { const got = await r.consumeForSettlement(tx, { storeId: s, orderId: o, paymentId: null, operationId: 'op' + i }); consumed += got.length; })
      : withLockedSet(s, { kind: 'order', orderId: o }, (tx, h) => r.release(tx, h, { storeId: s, orderId: o, reason: 'cancel', stripeDiscoverable: false })));
    out.settle = { won: won(xs), consumed, rows: await rows(s, RESV) };
  }
  { // two orders locked in opposite order by separate workflows
    const s = await store(5), orders = [id('f', 1), id('f', 2)];
    for (const [i, o] of orders.entries()) await run(s, `INSERT INTO "order" (id, store_id, code) VALUES ('${o}', '${s}', 'O${i}')`);
    const xs = await all(16, (i) => withLockedSet(s, (i % 2 ? orders : [...orders].reverse()).map((orderId) => ({ kind: 'order' as const, orderId })), async (tx) => { for (const o of i % 2 ? orders : [...orders].reverse()) await tx.execute(sql`UPDATE "order" SET grand_total = grand_total + 1 WHERE id = ${o}`); }));
    out.opposite = { won: won(xs), deadlocks: deadlocks(xs), rows: await rows(s, 'SELECT grand_total FROM "order" ORDER BY id') };
  }
  { // 10 refunds of one order, each on its own transaction
    const s = await store(6), o = id('e', 2);
    await run(s, `INSERT INTO "order" (id, store_id, code, state) VALUES ('${o}', '${s}', 'O', 'Refunded')`);
    await run(s, `INSERT INTO order_reservation (store_id, order_id, kind, owner_key, state, consumed_at, provider_terminal_at, release_on_full_refund) VALUES ('${s}', '${o}', 'k', 'x', 'consumed', now(), now(), true)`);
    let released = 0;
    const xs = await all(10, () => withStore(s, (tx) => withLockedSetInTx(tx, s, { kind: 'order', orderId: o }, async (t, h) => { released += (await r.releaseOnFullRefundOrDefer(t, h, { storeId: s, orderId: o })).released.length; })));
    out.refund = { won: won(xs), released, rows: await rows(s, 'SELECT owner_key, state FROM order_reservation') };
  }
  writeFileSync(process.env.FUZZ_OUT!, JSON.stringify(out, null, 1) + '\n'); console.log(JSON.stringify(out));
  await closePools();
}, 120000);
