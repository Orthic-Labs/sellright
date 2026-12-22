/** Differential scenarios for internal/credit: accounts, holds, redemptions and releases by the real TypeScript service. */
import { it } from 'vitest';
import { sql } from 'drizzle-orm';
import { closePools } from '../src/db/client.js';
import * as c from '../src/account-credit/service.js';
import { orderEditStoredFingerprint } from '../src/orders/order-edit-stack.js';
import { around, chance, creditRows, generate, insert, int, NOW, pick, q, spelled, when } from './cart-lib.js';

const entry = (e: any) => e && { ...e, createdAt: null, updatedAt: null, idempotencyKey: String(e.idempotencyKey).replace(/^hold:[0-9a-f-]{36}$/, 'hold:*') };
const account = (a: any) => a && { ...a, createdAt: null, updatedAt: null };

it('writes the scenarios', async () => {
  await generate('credit', 150, (s) => `SELECT jsonb_build_object(
    'promotions', (SELECT jsonb_agg(to_jsonb(p) || jsonb_build_object('code', CASE WHEN code ~ '^ACC-[0-9A-F]{24}$' THEN 'ACC-*' ELSE code END) ORDER BY id) FROM promotion p WHERE store_id = '${s}'),
    'accounts', (SELECT jsonb_agg(to_jsonb(p) || jsonb_build_object('created_at', ${when('created_at')}, 'updated_at', ${when('updated_at')}) ORDER BY id) FROM account_credit p WHERE store_id = '${s}'),
    'entries', (SELECT jsonb_agg(to_jsonb(p) || jsonb_build_object('created_at', ${when('created_at')}, 'updated_at', ${when('updated_at')}, 'idempotency_key', regexp_replace(idempotency_key, '^hold:[0-9a-f-]{36}$', 'hold:*')) ORDER BY id) FROM account_credit_transaction p WHERE store_id = '${s}'),
    'orders', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM (SELECT id, state, grand_total, promotion_id, metadata FROM "order" WHERE store_id = '${s}') p))::text AS dump`, async (sc, call, start) => {
    const S = sc.store, T = { created_at: '2026-01-01', updated_at: '2026-01-01' }, orders = [0, 1, 2].map((i) => sc.id('2', i)), lines: Array<Array<{ id: string; quantity: number }>> = [[], [], []];
    const accounts = [0, 1].map((i) => sc.id('e', i)), healthy = chance(0.65), codes = ['Credit', chance(0.1) ? 'CREDIT' : 'Second'];
    for (const i of [0, 1]) sc.seed.push(...creditRows(sc, i, codes[i]!, healthy && !i ? {} : { ...(chance(0.08) ? { enabled: false } : {}), ends_at: chance(0.1) ? around() : null }, { balance: healthy && !i ? pick([500, 800, 2000]) : pick([0, 300, 500, 2000]), ...(healthy && !i ? { source_promotion_record: null, disabled: false } : {}), currency: chance(0.05) ? 'EUR' : 'USD', ...T }).rows);
    if (chance(0.15)) sc.seed.push(insert('promotion', { id: sc.id('d', 7), store_id: S, code: 'credit', type: 'fixed', value: 1 }));
    orders.forEach((id, i) => {
      sc.seed.push(insert('order', { id, store_id: S, code: 'O' + i, ...(healthy && i < 2 ? { state: 'PendingPayment', currency: 'USD', promotion_id: sc.id('d', 0), grand_total: 1000 } : { state: pick(['PendingPayment', 'PendingPayment', 'PendingPayment', 'Paid']), currency: chance(0.05) ? 'EUR' : 'USD', promotion_id: pick([sc.id('d', 0), sc.id('d', 0), sc.id('d', 1), null]), grand_total: pick([1000, 1000, 1000, 0]) }),
        metadata: healthy && i < 2 ? null : pick([null, null, null, null, {}, { vendure: { financialReconciliationV1: null } }, { vendure: [1] }]) }));
      for (let k = 0, n = int(1, 3); k < n; k++) { const quantity = int(1, 3), removed = chance(quantity > 1 ? 0.2 : 0.02) ? 1 : 0, line = sc.id('f', i * 10 + k); if (quantity - removed > 0) lines[i]!.push({ id: line, quantity: quantity - removed });
        sc.seed.push(insert('order_line', { id: line, store_id: S, order_id: id, variant_sku: 'S' + k, variant_name: 'N', quantity, edit_removed_qty: removed, cancelled_qty: removed, unit_price: 100, line_subtotal: 100, line_total: 100 })); }
    });
    await start();
    const spread = (o: number, total: number) => { const out: Record<string, number[]> = {}; let left = total; const units = lines[o]!.flatMap((l) => Array.from({ length: l.quantity }, () => l.id)); units.forEach((id, i) => { const cents = i === units.length - 1 ? left : int(0, left); left -= cents; (out[id] ??= []).push(cents); }); return chance(0.3) ? Object.fromEntries(Object.entries(out).reverse()) : out; };
    let last: any = null, done: any = null; const applied = [0, 0, 0];
    // Most random walks never complete a lifecycle, so the healthy scenarios start with one on order 0.
    const plan = healthy ? pick([['reserve', 'settle', 'redeem', 'redeem'], ['reserve', 'reserve', 'settle', 'redeemAfter', 'redeemAfter'], ['reserve', 'cancel', 'releaseCancelled', 'releaseCancelled'], ['reserve', 'releaseCoupon', 'reserve', 'settle', 'redeemAfter'], ['reserve', 'disable', 'reserve', 'preview', 'current'], ['reserve', 'adjust', 'expire', 'settle', 'redeem']]) : [];
    for (let k = 0, n = plan.length + int(6, 12); k < n; k++) {
      const i = plan[k] || chance(0.65) ? 0 : int(0, 2), a = plan[k] || chance(0.75) ? 0 : 1, orderId = !plan[k] && chance(0.02) ? sc.id('9', 9) : orders[i]!, accountId = !plan[k] && chance(0.02) ? sc.id('9', 9) : accounts[a]!, kind = plan[k] ?? (done && chance(0.5) ? pick(['manual', 'manual', 'manual', 'postEdit', 'prepareEdit', 'evidence', 'refunded']) : pick(['reserve', 'reserve', 'reserve', 'reserve', 'settle', 'redeem', 'redeem', 'redeemAfter', 'redeemAfter', 'releaseCancelled', 'releaseCoupon', 'releaseCoupon', 'cancel', 'adjust', 'adjust', 'disable', 'issue', 'issue', 'preview', 'preview', 'current', 'current', 'find', 'state', 'expire']));
      const op3 = { operationKey: pick(['k1', 'k2', 'k3', 'k' + k, ...(chance(0.05) ? ['', 'x'.repeat(154)] : [])]), actor: pick(['ops', 'ops', 'other']), reason: pick(['because', 'because', 'because', 'because', 'other', ' ']) };
      const raw = (s: string) => call({ op: 'sql', sql: s }, async (tx) => { await tx.execute(sql.raw(s)); return null; });
      switch (kind) {
        case 'reserve': { const amount = pick([100, 200, 300, 500, ...(plan[k] ? [] : [501, 0]), ...(applied[i] ? [applied[i]!] : [])]), now = pick([NOW, NOW, null]); const r = await call({ op: 'reserve', orderId, accountId, amount, now }, async (tx) => entry(await c.reserve(tx, { storeId: S, orderId, accountId, appliedAmount: amount, phase: 'ArrangingPayment', ...(now ? { now: new Date(now) } : {}) }))); if (r) applied[i] = amount; break; }
        case 'settle': await raw(insert('payment', { store_id: S, order_id: orders[i]!, amount: 1000, method: 'stripe', state: pick(['Settled', 'Settled', 'Settled', 'Failed']) })); break;
        case 'redeem': case 'redeemAfter': {
          if (last && chance(0.35)) { const { orderId, amount, allocation } = last; await call({ op: kind, orderId, amount, allocation }, async (tx) => kind === 'redeem' ? entry(await c.redeem(tx, { storeId: S, orderId, appliedAmount: amount, allocation })) : (async (r: any) => r.ok ? { ok: true, value: entry(r.value) } : r)(await c.redeemAfterSettlement(tx, { storeId: S, orderId, appliedAmount: amount, allocation }))); break; }
          const amount = pick([applied[i]!, applied[i]!, applied[i]!, Math.floor(applied[i]! / 2), 0, applied[i]! + 1]), good = spread(i, amount);
          const allocation: any = chance(0.12) ? pick([{}, { ...good, [sc.id('9', 1)]: [1] }, Object.fromEntries(Object.entries(good).slice(1)), Object.fromEntries(Object.entries(good).map(([k, v]) => [k, [...v, 0]])), Object.fromEntries(Object.entries(good).map(([k, v]) => [k, v.map((x) => x + 1)])), Object.fromEntries(Object.entries(good).map(([k, v]) => [k, v.map(() => -1)]))]) : good;
          last = { orderId, amount, allocation };
          const spent = await call({ op: kind, orderId, amount, allocation }, async (tx) => { const input = { storeId: S, orderId, appliedAmount: amount, allocation }; if (kind === 'redeem') return entry(await c.redeem(tx, input)); const r = await c.redeemAfterSettlement(tx, input); return r.ok ? { ok: true, value: entry(r.value) } : r; }) as any; if (spent && spent.ok !== false && (spent.ok ? spent.value : true)) done = last; break; }
        case 'manual': { const o = done.orderId, at = Math.max(0, orders.indexOf(o)), line = chance(0.05) ? { id: sc.id('9', 3), quantity: 1 } : pick(lines[at]!.length ? lines[at]! : [{ id: sc.id('9', 3), quantity: 1 }]), unit = done.allocation[line.id]?.[0] ?? 0, quantity = pick([1, 1, 1, 2, ...(chance(0.05) ? [0] : [])]);
          const input = { accountId: chance(0.95) ? accounts[0]! : accounts[1]!, orderId: o, orderLineId: line.id, quantity, expectedCents: pick([unit * quantity, unit * quantity, unit * quantity, unit * quantity, unit + 1, 0]), ...op3 };
          await call({ op: kind, ...input }, async (tx) => entry(await c.restoreManual(tx, { storeId: S, ...input }))); break; }
        case 'prepareEdit': case 'postEdit': { const o = done.orderId, at = Math.max(0, orders.indexOf(o)), editId = sc.id('b', pick([1, 1, 2, 3, 4, 5, 6]));
          const target = lines[at]!.filter(() => chance(0.9)).map((l) => ({ orderLineId: l.id, units: (done.allocation[l.id] ?? []).map((cents: number, i: number) => ({ originalIndex: i as number | null, maximumCredit: Math.max(0, cents - pick([0, 0, 0, 1, 40])), ...(chance(0.05) ? { consumed: chance(0.5) } : {}) })).filter(() => chance(0.85)).concat(chance(0.2) ? [{ originalIndex: null, maximumCredit: 50 }] : []) }));
          await call({ op: kind, orderId: o, editId, lines: target }, async (tx) => { const r = await (kind === 'postEdit' ? c.postEditCreditFunding : c.prepareEditCreditFunding)(tx, { storeId: S, orderId: o, editId, lines: target });
            return r && { digest: r.plan.ok && r.plan.requestDigest, state: r.plan.ok && r.plan.state, allocation: r.plan.ok && !r.plan.replay && r.plan.allocation, keys: r.plan.ok && r.plan.postings.map((x) => [x.idempotencyKey, x.quantity, x.amount, x.allocation]) }; }); break; }
        case 'evidence': { const o = chance(0.9) ? done.orderId : orders[2]!; await call({ op: kind, orderId: o }, async (tx) => { const e = await c.readCurrentCreditEvidence(tx, { storeId: S, orderId: o });
          return e && { refunds: orderEditStoredFingerprint([...e.refunds].sort((a, b) => a.id.localeCompare(b.id))), sources: e.pricingSources.length, account: e.redemption.accountCreditId, history: e.history.length }; }); break; }
        case 'refunded': { const o = done.orderId, at = Math.max(0, orders.indexOf(o)), id = sc.id('c', k), l = pick(lines[at]!.length ? lines[at]! : [{ id: '', quantity: 1 }]); if (!l.id) break;
          await raw(insert('payment', { id, store_id: S, order_id: o, amount: 5, method: 'x', state: 'Failed' })); await raw(insert('refund', { id, store_id: S, payment_id: id, order_id: o, amount: 5, state: pick(['Settled', 'Pending', 'Failed', 'Failed']), metadata: pick([null, {}, { source: 'order_edit' }]) })); await raw(insert('refund_line', { id, store_id: S, refund_id: id, order_line_id: l.id, quantity: 1, amount: 5 })); break; }
        case 'releaseCancelled': await call({ op: kind, orderId }, (tx) => c.release(tx, { storeId: S, orderId, cause: 'cancelled' })); break;
        case 'releaseCoupon': { const code = spelled(pick(codes)); await call({ op: kind, orderId, code }, (tx) => c.release(tx, { storeId: S, orderId, cause: 'coupon_removed', couponCode: code })); break; }
        case 'cancel': await raw(`UPDATE "order" SET state = 'Cancelled' WHERE id = ${q(orders[i]!)}`); break;
        case 'state': await raw(`UPDATE "order" SET state = ${q(pick(['PendingPayment', 'Paid']))}, grand_total = 1000 WHERE id = ${q(orders[i]!)}`); break;
        case 'expire': await raw(`UPDATE promotion SET ends_at = ${q(pick([NOW, '2026-06-15T11:59:59.999Z', null, '2090-01-01']))}, enabled = ${chance(0.8)} WHERE id = ${q(sc.id('d', a))}`); break;
        case 'adjust': { const delta = pick([1, 100, -100, -500, 0, -5000, 2147483647]); await call({ op: kind, accountId, delta, ...op3 }, async (tx) => account(await c.adjust(tx, { storeId: S, accountId, delta, ...op3 }))); break; }
        case 'disable': { const disabled = chance(0.5); await call({ op: kind, accountId, disabled, ...op3 }, async (tx) => account(await c.disable(tx, { storeId: S, accountId, disabled, ...op3 }))); break; }
        case 'issue': { const input: any = { email: pick([' New@Example.com', 'new@example.com', 'a@example.com', 'bad', 'a@b', 'x y@z.co', 'é@ü.de']), amount: pick([100, 100, 2500, 0, -1]), issuanceKey: pick(['i1', 'i1', 'i2', 'k0', '']), ...(chance(0.5) ? { code: pick([' Gift ', 'GIFT', 'gift2', 'credit', '  ']) } : {}), ...(chance(0.2) ? { currency: pick(['USD', 'usd', 'EUR', 'EURO']) } : {}) };
          await call({ op: kind, input }, async (tx) => { const r = await c.issue(tx, { storeId: S, ...input }); return { account: account(r.account), code: r.code.replace(/^ACC-[0-9A-F]{24}$/, 'ACC-*'), created: r.created }; }); break; }
        case 'preview': { const code = chance(0.1) ? 'nope' : spelled(pick(codes)), currency = chance(0.1) ? 'EUR' : 'USD', order = chance(0.6) ? orderId : undefined; await call({ op: kind, code, currency, orderId: order, now: NOW }, (tx) => c.previewAvailable(tx, { storeId: S, code, currency, orderId: order, now: new Date(NOW) })); break; }
        case 'current': { const phase = pick(['AddingItems', 'ArrangingPayment', 'PaymentSettled'] as const), order = chance(0.7) ? orderId : undefined, promotionId = sc.id('d', a); await call({ op: kind, promotionId, currency: 'USD', phase, orderId: order, now: NOW }, (tx) => c.currentDiscount(tx, { storeId: S, promotionId, currency: 'USD', phase, orderId: order, now: new Date(NOW) })); break; }
        default: { const code = spelled(pick(codes)), includeInactive = chance(0.5); await call({ op: 'find', code, includeInactive, now: NOW }, async (tx) => account((await c.findByCode(tx, { storeId: S, code, includeInactive, now: new Date(NOW) }))?.account) ?? null); }
      }
    }
  });
  await closePools();
});
