/** Differential scenarios for internal/reservation: random lifecycles run by the real TypeScript service. Go replays the
 *  same seed SQL and operations and must return the same results and leave the same rows. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { sql } from 'drizzle-orm';
import { withStore, closePools } from '../src/db/client.js';
import { lockSetCovers, withLockedSet } from '../src/db/locks.js';
import * as r from '../src/payments/reservation.js';
import { registerPaymentPolicy } from '../src/payments/policy/registry.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const q = (v: unknown) => v === null ? 'NULL' : `'${String(v).replaceAll("'", "''")}'`;

const record = (action: string) => async (tx: any, t: any) => {
  await tx.execute(sql`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES (${t.reservation.storeId}, 'test', 'order', ${t.reservation.orderId}, ${action},
    ${JSON.stringify({ from: t.from, to: t.to, cause: t.cause, owner: t.reservation.ownerKey, state: t.reservation.state })}::jsonb)`);
};
registerPaymentPolicy({ id: 'first', onReservationTransition: record('first') } as any);
registerPaymentPolicy({ id: 'second', onReservationTransition: async (tx: any, t: any) => {
  await record('second')(tx, t);
  if (t.reservation.ownerKey.startsWith('bad') && t.to !== 'held') throw new Error('projection failed');
  if (t.reservation.ownerKey.startsWith('sql') && t.to === 'consumed') await tx.execute(sql`SELECT 1/0`);
} } as any);

const row = (x: any) => [x.orderId, x.kind, x.ownerKey, x.state, JSON.stringify(x.holder), x.releaseOnFullRefund, x.releasedUnverified, x.releaseReason ?? '', x.consumedPaymentId ?? '', x.consumedOperationId ?? '',
  ...[x.expiresAt, x.releaseRequestedAt, x.releasedAt, x.consumedAt, x.providerTerminalAt].map((d) => d ? 1 : 0)].join('|');
const list = (xs: any[]) => xs.map(row).sort();
const failure = (e: any) => { for (let c = e, d = 0; c && d < 5; c = c.cause, d++) if (/^[0-9A-Z]{5}$/.test(c.code ?? '') && c.severity) return { sqlstate: c.code }; return { error: e.message, ...(e.reason && typeof e.reason === 'string' ? { reason: e.reason } : {}) }; };

const DUMP = (s: string) => `SELECT jsonb_build_object(
 'reservations', (SELECT jsonb_agg(to_jsonb(x) ORDER BY order_id, kind, owner_key) FROM (SELECT order_id, kind, owner_key, state, holder, release_on_full_refund, expires_at, release_requested_at IS NOT NULL AS requested, release_reason,
   released_at IS NOT NULL AS released, released_unverified, consumed_at IS NOT NULL AS consumed, consumed_payment_id, consumed_operation_id, provider_terminal_at IS NOT NULL AS terminal FROM order_reservation WHERE store_id = '${s}') x),
 'audit', (SELECT jsonb_agg(to_jsonb(x) ORDER BY action, entity_id, data::text) FROM (SELECT actor, entity, entity_id, action, (data - 'reservationIds') || jsonb_build_object('n', jsonb_array_length(coalesce(data->'reservationIds', '[]'))) AS data FROM audit_log WHERE store_id = '${s}') x),
 'credit', (SELECT jsonb_agg(to_jsonb(x) ORDER BY order_id, kind) FROM (SELECT order_id, order_code, kind, status, amount, delta, balance_after, reason, idempotency_key, related_transaction_id FROM account_credit_transaction WHERE store_id = '${s}') x))::text AS dump`;

const STATES = ['PendingPayment', 'PendingPayment', 'Paid', 'Cancelled', 'Refunded', 'PartiallyRefunded'];
it('writes the scenarios', async () => {
  const n = Number(process.env.FUZZ_N ?? 200), out: string[] = [], counts: Record<string, number> = {};
  for (let c = 0; c < n; c++) {
    const hex = (Number(process.env.FUZZ_SEED ?? 1) * 1e6 + c).toString(16).padStart(12, '0');
    const id = (kind: string, i: number) => `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${hex}`;
    const store = id('a', 0), orders = [0, 1, 2].map((i) => id('b', i)), pays = orders.map((_, i) => id('c', i));
    const seedSql = [`INSERT INTO store (id, slug, name, currency, config) VALUES (${q(store)}, 'resv-${hex}', 'R', 'USD', '{}')`];
    orders.forEach((o, i) => {
      const meta = pick([null, null, null, '{}', '[]', '{"vendure":null}', '{"vendure":[1]}', '{"stripeDiscovery":{"hold":true}}', '{"stripeDiscovery":{"checkedAt":"x"}}', ...(chance(0.3) ? ['{"vendure":{"financialReconciliationV1":null}}'] : [])]);
      seedSql.push(`INSERT INTO "order" (id, store_id, code, state, metadata) VALUES (${q(o)}, ${q(store)}, 'C${i}', ${q(pick(STATES))}, ${q(meta)})`);
      seedSql.push(`INSERT INTO payment (id, store_id, order_id, amount, method, state) VALUES (${q(pays[i])}, ${q(store)}, ${q(o)}, 1000, 'stripe', ${q(pick(['Settled', 'Settled', 'Settled', 'Pending', 'Authorized']))})`);
    });
    if (chance(0.4)) {
      const promo = id('d', 0), acct = id('d', 1), hold = id('d', 2);
      seedSql.push(`INSERT INTO promotion (id, store_id, code, type, value) VALUES (${q(promo)}, ${q(store)}, 'ACC', 'account_credit', 0)`,
        `INSERT INTO account_credit (id, store_id, promotion_id, currency, email_normalized, issuance_key, initial_amount, balance) VALUES (${q(acct)}, ${q(store)}, ${q(promo)}, 'USD', 'a@example.com', 'k', 5000, 5000)`,
        `INSERT INTO account_credit_transaction (id, store_id, account_credit_id, kind, status, amount, delta, idempotency_key, order_id, order_code) VALUES (${q(hold)}, ${q(store)}, ${q(acct)}, 'RESERVE', 'PENDING', 700, 0, 'hold:1', ${q(orders[0])}, 'C0')`);
    }
    await withStore(store, async (tx) => { for (const s of seedSql) await tx.execute(sql.raw(s)); });
    const ops: any[] = [];
    // A failing projection stops the ones after it, and UPDATE ... RETURNING gives no row order: with two reservations on
    // the order, the TypeScript engine itself differs between runs. Failing scenarios keep one reservation per order.
    const failing = chance(0.4) ? pick(['bad', 'sql']) : null;
    const under = <T>(orderId: string, fn: (tx: any, held: any) => Promise<T>) => withLockedSet(store, { kind: 'order', orderId }, fn);
    let attempts = 0;
    // Most random walks never complete a lifecycle, so half the scenarios start with a whole one on order 1.
    const plan: Array<[string, string?]> = chance(0.5) ? [] : pick<Array<[string, string?]>>([
      [['state', 'PendingPayment'], ['reserve'], ['reserve'], ['state', 'Paid'], [pick(['settle', 'consume'])], ['settle'], ['state', 'Refunded'], [pick(['refund', 'refund', 'fullRefund', 'purge'])], ['refund']],
      [['state', 'PendingPayment'], ['reserve'], ['reserve'], ['state', 'Cancelled'], [pick(['release', 'requestRelease', 'override', 'purge'])], [pick(['providerTerminal', 'settleRelease'])]],
      [['state', 'PendingPayment'], ['reserve'], [pick(['release', 'requestRelease'])], ['attempt'], ['state', pick(['Cancelled', 'Refunded'])], ['pendingRelease'], ['providerTerminal'], ['attemptStatus'], ['providerTerminal']],
    ]);
    for (let k = 0, len = plan.length + int(4, 10); k < len; k++) {
      const step = plan[k], i = step ? 1 : int(0, 2), orderId = !step && chance(0.02) ? id('e', 9) : orders[i]!, disc = chance(0.5);
      const op: any = { op: step?.[0] ?? pick(['reserve', 'reserve', 'reserve', 'reserve', 'state', 'state', 'state', 'attempt', 'attemptStatus', 'payment', 'consume', 'settle', 'settle', 'requestRelease', 'settleRelease', 'release', 'release', 'providerTerminal', 'refund', 'refund', 'override', 'purge', 'purgeBlocked', 'quiescent', 'open', 'pendingRelease', 'adopt', 'fullRefund']), orderId, disc };
      let run: () => Promise<unknown>;
      const raw = (s: string) => { op.sql = s; return async () => { await withStore(store, (tx) => tx.execute(sql.raw(s))); return null; }; };
      const operationId = 'op-' + k;
      switch (op.op) {
        case 'reserve': case 'adopt': {
          op.in = { kind: failing ? 'credit' : pick(['credit', 'slot']), ownerKey: failing ? failing + i : pick(['o1', 'o2', 'o3']), holder: pick([null, { a: 1 }, { b: ['x', '<é>'] }]), rofr: chance(0.6), expiresAt: chance(0.15) ? '2027-01-02T03:04:05.678Z' : null };
          const input = { storeId: store, orderId, kind: op.in.kind, ownerKey: op.in.ownerKey, ...(op.in.holder ? { holder: op.in.holder } : {}), releaseOnFullRefund: op.in.rofr, expiresAt: op.in.expiresAt ? new Date(op.in.expiresAt) : null };
          run = op.op === 'reserve' ? () => under(orderId, async (tx, h) => list([await r.reserve(tx, h, input)]))
            : () => under(orderId, async (tx, h) => { const got = await r.reserve(tx, h, input); return [...list([got]), String(await lockSetCovers(tx, store, { kind: 'order', orderId }))]; });
          break; }
        case 'state': run = raw(`UPDATE "order" SET state = ${q(step?.[1] ?? pick(STATES))} WHERE id = ${q(orderId)}`); break;
        case 'attempt': { const m = pick(['stripe', 'nmi', 'sezzle', 'manual']);
          run = raw(`INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status, context) VALUES (${q(store)}, ${q(orders[i])}, ${q(pick(['intent', 'charge', 'session', 'refund']))}, ${q(m)}, 'a', 'test', 1000, 'USD', 'k${attempts++}', 'f', ${q(pick(['open', 'failed', 'failed', 'settled', 'cancelled', 'unknown', 'processing']))}, ${q(pick([null, '{"recovery":{"authorization_released":true}}', '{"recovery":{"authorization_released":false}}', '{"recovery":{}}']))})`); break; }
        case 'attemptStatus': run = raw(`UPDATE payment_attempt SET status = ${q(pick(['cancelled', 'settled', 'failed']))} WHERE order_id = ${q(orderId)}`); break;
        case 'payment': run = raw(`UPDATE payment SET state = ${q(pick(['Settled', 'Settled', 'Pending']))} WHERE order_id = ${q(orderId)}`); break;
        case 'consume': case 'settle': { op.paymentId = chance(0.2) && op.op === 'settle' ? null : pays[i]; op.operationId = operationId;
          const input = { storeId: store, orderId, paymentId: op.paymentId, operationId };
          run = op.op === 'consume' ? () => under(orderId, async (tx, h) => list(await r.consume(tx, h, input))) : () => withStore(store, async (tx) => list(await r.consumeForSettlement(tx, input))); break; }
        case 'requestRelease': op.reason = 'why ' + k; run = () => under(orderId, async (tx, h) => list(await r.requestRelease(tx, h, { storeId: store, orderId, reason: op.reason }))); break;
        case 'settleRelease': run = () => under(orderId, async (tx, h) => list(await r.settleRelease(tx, h, { storeId: store, orderId, stripeDiscoverable: disc }))); break;
        case 'release': op.reason = 'cancel ' + k; run = () => under(orderId, async (tx, h) => { const x = await r.release(tx, h, { storeId: store, orderId, reason: op.reason, stripeDiscoverable: disc }); return [...list(x.released), 'pending', ...list(x.pending)]; }); break;
        case 'providerTerminal': run = async () => list(await r.settleOrderReleases(store, orderId)); break;
        case 'refund': op.refundId = pick([null, 'rf-1']); run = () => withStore(store, async (tx) => { const x = await r.releaseOnFullRefundInSet(tx, { storeId: store, orderId, refundId: op.refundId }); return [...list(x.released), String(x.deferred)]; }); break;
        case 'fullRefund': run = () => under(orderId, async (tx, h) => list(await r.releaseOnFullRefund(tx, h, { storeId: store, orderId }))); break;
        case 'override': op.reason = pick(['short', '  123456789  ', 'operator says so', ' long enough reason﻿', '💥💥💥💥💥']); run = () => under(orderId, async (tx, h) => list(await r.overrideRelease(tx, h, { storeId: store, orderId, reason: op.reason }))); break;
        case 'purge': run = () => under(orderId, async (tx, h) => list(await r.purgeReservations(tx, h, { storeId: store, orderId }))); break;
        case 'purgeBlocked': run = () => withStore(store, async (tx) => [String(await r.purgeBlockedByReservations(tx, store, orderId, { stripeDiscoverable: disc }))]); break;
        case 'quiescent': run = () => withStore(store, async (tx) => [String(await r.providerQuiescent(tx, store, orderId, { stripeDiscoverable: disc }))]); break;
        case 'open': op.filter = pick([{}, { orderId }, { kind: 'credit' }, { ownerKey: 'o1' }, { orderId, kind: 'slot', ownerKey: 'o2' }]); run = () => withStore(store, async (tx) => list(await r.findOpen(tx, { storeId: store, ...op.filter }))); break;
        default: run = async () => [String(await r.hasPendingRelease(store, orderId))];
      }
      try { op.out = await run(); } catch (e) { Object.assign(op, failure(e)); }
      const tag = op.op + (op.error || op.sqlstate ? '!' : Array.isArray(op.out) && op.out.some((x: string) => x.includes('|')) ? '+' : ''); counts[tag] = (counts[tag] ?? 0) + 1;
      ops.push(op);
    }
    const dump = DUMP(store), res = await withStore(store, (tx) => tx.execute(sql.raw(dump)));
    out.push(JSON.stringify({ store, seed: seedSql, ops, dump, final: (res.rows[0] as any).dump }));
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n'); console.log(`rows ${out.length} ${JSON.stringify(counts)}`);
  await closePools();
}, 600000);
