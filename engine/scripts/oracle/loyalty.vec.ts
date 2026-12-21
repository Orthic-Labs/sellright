/** Differential scenarios for internal/loyalty: ledger histories posted by the real TypeScript functions. The points
 *  e-mail is replaced by an audit row on both sides, because the e-mail outbox is another package. */
import { it, vi } from 'vitest';
import { sql } from 'drizzle-orm';
vi.mock('../src/email/dispatch.js', async (real) => ({ ...(await real() as object), enqueuePointsEarned: async (tx: any, storeId: string, store: any, to: string, data: any) => {
  await tx.execute(sql`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES (${storeId}, 'mail', 'mail', ${to}, 'points', ${JSON.stringify({ name: store.name, currency: store.currency, ...data })}::jsonb)`); return true; } }));
import { closePools } from '../src/db/client.js';
import * as b from '../src/loyalty/bonus.js';
import * as l from '../src/loyalty/ledger.js';
import { after, chance, generate, insert, int, NOW, pick, q, when } from './cart-lib.js';

const at = (days: number, ms = 0) => new Date(Date.parse(NOW) + days * 86400000 + ms).toISOString();
it('writes the scenarios', async () => {
  await generate('loyalty', 150, (s) => `SELECT jsonb_build_object(
    'ledger', (SELECT jsonb_agg(to_jsonb(p) || jsonb_build_object('created_at', ${when('created_at')}, 'expires_at', CASE WHEN ${when('created_at')} <> 'now' THEN ${when('expires_at')} END, 'life', ${after('expires_at', 'created_at')},
      'source_ref', CASE WHEN kind = 'expire' AND ${when('created_at')} = 'now' THEN 'expire:*' ELSE source_ref END) ORDER BY id) FROM loyalty_ledger p WHERE store_id = '${s}'),
    'orders', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM (SELECT id, state, metadata FROM "order" WHERE store_id = '${s}') p),
    'reviews', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM (SELECT id, bonus_points, updated_at > '2026-02-01' AS touched FROM product_review WHERE store_id = '${s}') p),
    'mail', (SELECT jsonb_agg(jsonb_build_object('to', entity_id, 'data', data) ORDER BY id) FROM audit_log p WHERE store_id = '${s}'))::text AS dump`, async (sc, call, start) => {
    const S = sc.store, people = [0, 1, 2].map((i) => sc.id('1', i)), orders = [0, 1, 2, 3].map((i) => sc.id('2', i)), products = [0, 1].map((i) => sc.id('6', i)), reviews = [0, 1].map((i) => sc.id('7', i)), emails = ['ann@example.com', 'Bob@Example.com', 'cy@example.com'];
    // An order's rows belong to one customer, as checkout writes them: the functions take that customer from any of the rows.
    const buyers = orders.map(() => pick([people[0]!, people[0]!, people[0]!, people[1]!])), rate = pick([1, 5, 100]), multipliers = pick([undefined, [], [{ productId: products[0], multiplier: 2 }], [{ productId: products[0], multiplier: 1.5 }, { productId: products[1], multiplier: '3' }, { productId: 4 }, null]]);
    const config = pick([{}, { loyalty: null }, ...Array(6).fill(null).map(() => ({ loyalty: { enabled: chance(0.9), earnRatePerDollar: rate, expiryDays: pick([null, 30, 365]), reviewBonusPoints: pick([0, 25]), reviewBonusVerifiedOnly: chance(0.5), signupBonusPoints: pick([0, 50]), signupBonusSince: pick([null, '2026-01-01T00:00:00.000Z', '2026-03-01T00:00:00Z']), firstOrderBonusPoints: pick([0, 75]), birthdayBonusPoints: pick([0, 40]) } }))]);
    people.forEach((id, i) => sc.seed.push(insert('customer', { id, store_id: S, email: emails[i], email_verified: chance(0.75), created_at: pick(['2025-01-01', '2026-01-01', '2026-05-01']), deleted_at: chance(0.06) ? '2026-01-01' : null, birth_month: pick([2, 2, 6]), birth_day: pick([28, 29, 15]) })));
    products.forEach((id, i) => sc.seed.push(insert('product', { id, store_id: S, slug: 'p' + i, name: 'P', status: 'active' })));
    orders.forEach((id, i) => {
      const redeem = pick([0, 0, 100, 250]), earn = pick([0, 10, 120, 500]);
      const snapshot: any = pick([null, 7, [], ...Array(8).fill({ redeemPoints: redeem, pointsDiscount: redeem, earnPoints: chance(0.05) ? 1.5 : earn, expiryDays: pick([null, 30, 0]), ...(chance(0.8) ? { earnRatePerDollar: rate } : {}), ...(multipliers ? { productMultipliers: multipliers } : {}),
        ...(chance(0.25) ? { deferredEarn: pick([{ editId: 'ed-' + i, targetEarn: int(0, 700) }, { editId: 'ed-' + i, targetEarn: int(0, 700) }, { targetEarn: 4 }, { editId: 'x', targetEarn: '4' }, null, 0]) } : {}) })]);
      const metadata = pick([null, ...Array(9).fill({ ...(chance(0.95) ? { loyalty: snapshot } : {}), ...(chance(0.25) ? { linked_via: 'email_match' } : {}), contact: { email: pick([...emails, ' ANN@example.com ', '']) } })]);
      sc.seed.push(insert('order', { id, store_id: S, code: 'O' + i, customer_id: chance(0.85) ? buyers[i] : null, state: pick(['PendingPayment', 'Paid', 'Paid', 'Paid', 'PartiallyRefunded', 'Refunded', 'Cancelled']), grand_total: 1000, metadata }));
      if (chance(0.7)) sc.seed.push(insert('payment', { id: sc.id('3', i), store_id: S, order_id: id, amount: pick([1000, 1000, 1000, 600]), method: 'stripe', state: pick(['Settled', 'Settled', 'Settled', 'Pending']), metadata: pick([null, null, { duplicate: false }, { duplicate: true }]) }));
      if (sc.seed.at(-1)!.includes('INTO payment') && chance(0.25)) sc.seed.push(insert('refund', { store_id: S, order_id: id, payment_id: sc.id('3', i), amount: 100, state: pick(['Settled', 'Failed']), metadata: { source: pick(['order_edit', 'x']) } }));
    });
    reviews.forEach((id, i) => sc.seed.push(insert('product_review', { id, store_id: S, product_id: products[i], customer_id: pick([people[0], people[0], people[1], null]), order_id: pick([orders[0], orders[1], null]), author_name: 'A', author_email: i + '@example.com', rating: 5, body: 'ok', status: pick(['approved', 'approved', 'approved', 'pending']), verified_buyer: chance(0.7), created_at: '2026-01-01', updated_at: '2026-01-01' })));
    for (let i = 0, n = int(0, 7); i < n; i++) {
      const kind = pick(['earn', 'import', 'bonus', 'adjust', 'redeem', 'expire', 'reverse']), size = int(1, 400), points = ['earn', 'import', 'bonus'].includes(kind) || kind !== 'redeem' && kind !== 'expire' && chance(0.6) ? size : -Math.ceil(size / 4), day = -int(1, 60);
      const o = chance(0.3) ? int(0, 3) : null;
      sc.seed.push(insert('loyalty_ledger', { id: sc.id('4', i), store_id: S, customer_id: o === null ? pick([people[0], people[0], people[1]]) : buyers[o], kind, points, created_at: at(chance(0.3) ? -30 : day), expires_at: points > 0 ? pick([null, NOW, at(0, 1), at(day + 30), at(-1), at(40)]) : null, source_ref: 'seed:' + i, reason: 'seed', ...(o === null ? {} : { order_id: orders[o] }) }));
    }
    await start(config);
    const N = new Date(NOW), actor = 'tester';
    for (let k = 0, n = int(6, 14); k < n; k++) {
      const customerId = chance(0.03) ? sc.id('9', 9) : pick([people[0]!, people[0]!, people[1]!]), orderId = chance(0.03) ? sc.id('9', 8) : chance(0.5) ? orders[0]! : pick(orders), days = pick([0, 0, 0, 31, 366]), now = at(days);
      const run = (op: string, args: any, fn: (tx: any) => Promise<unknown>) => call({ op, ...args }, fn), kind = pick(['balance', 'balance', 'expiry', 'locked', 'locked', 'spend', 'spend', 'earn', 'earn', 'refund', 'refund', 'cancel', 'cancel', 'editEarn', 'sync', 'sync', 'deferred', 'deferredAll', 'adjust', 'adjust', 'adjust', 'page', 'review', 'signup', 'firstOrder', 'rewards', 'birthday', 'reverseBonus', 'snapshot', 'state']);
      switch (kind) {
        case 'balance': await run(kind, { customerId, now }, (tx) => l.loyaltyBalance(tx, customerId, new Date(now))); break;
        case 'expiry': await run(kind, { customerId, now }, async (tx) => { await l.lockCustomerLoyalty(tx, S, customerId); return l.postExpiry(tx, S, customerId, new Date(now)); }); break;
        case 'locked': await run(kind, { customerId, now }, (tx) => l.lockedAvailable(tx, S, customerId, new Date(now))); break;
        case 'spend': { const points = pick([0, 10, 50, 100]), o = int(0, 3), customerId = buyers[o]!; await run(kind, { customerId, orderId: orders[o], points }, async (tx) => { const free = await l.lockedAvailable(tx, S, customerId, N); if (free < points) return free; await l.reserveRedemption(tx, { storeId: S, customerId, orderId: orders[o]!, points, discountCents: points * 10 }); return -points; }); break; }
        case 'earn': await run(kind, { orderId, now }, (tx) => l.postEarnForPaidOrder(tx, S, orderId, new Date(now))); break;
        case 'refund': { const refundId = sc.id('5', int(0, 2)), captured = pick([1000, 1000, 1000, 0]), refunded = pick([100, 333, 500, 1000, 1200]); await run(kind, { orderId, refundId, refunded, captured }, (tx) => l.reconcileRefundLoyalty(tx, { storeId: S, orderId, refundId, refunded, captured, actor })); break; }
        case 'cancel': { const expiryDays = pick([undefined, undefined, 10]); await run(kind, { orderId, expiryDays }, (tx) => l.releaseOrderLoyalty(tx, S, orderId, actor, expiryDays ? { expiryDays } as any : undefined)); break; }
        case 'editEarn': case 'sync': { const editId = 'e' + int(0, 3), target = pick([0, 50, 120, 600, -5]), settled = chance(0.5); await run(kind, { orderId, editId, target, settled }, (tx) => kind === 'sync' ? l.syncEditEarn(tx, { storeId: S, orderId, editId, targetEarn: target, actor, settled }) : l.postEditEarnAdjustment(tx, { storeId: S, orderId, editId, targetEarn: target, actor })); break; }
        case 'deferred': await run(kind, { orderId }, (tx) => l.settleDeferredEditEarnForOrder(tx, S, orderId)); break;
        case 'deferredAll': await run(kind, { customerId }, async (tx) => { await l.settleDeferredEditEarns(tx, S, customerId); return null; }); break;
        case 'adjust': { const points = pick([0, 100, 100, 40, -30, -30, -5000, 1.5].filter((p) => Number.isInteger(p))), key = pick([null, null, 'a', 'b']), expiryDays = pick([null, 20]); await run(kind, { customerId: customerId === sc.id('9', 9) ? people[0] : customerId, points, key, expiryDays }, (tx) => l.adjustPoints(tx, { storeId: S, customerId: customerId === sc.id('9', 9) ? people[0]! : customerId, points, reason: 'why', actor, idempotencyKey: key, expiryDays })); break; }
        case 'page': { const own = chance(0.5) ? { email: emails[0]!, emailVerified: chance(0.5) } : undefined, limit = pick([3, 100]); await run(kind, { customerId: people[0], limit, viewer: own ?? null }, async (tx) => (await l.ledgerPage(tx, people[0]!, limit, own)).map((r: any) => ({ ...r, createdAt: null, expiresAt: r.expiresAt ? 1 : null }))); break; }
        case 'review': { const reviewId = pick(reviews); await run(kind, { reviewId }, (tx) => b.grantReviewBonus(tx, S, reviewId)); break; }
        case 'signup': await run(kind, { customerId }, (tx) => b.grantSignupBonus(tx, S, customerId)); break;
        case 'firstOrder': await run(kind, { orderId }, (tx) => b.grantFirstOrderBonus(tx, S, orderId)); break;
        case 'rewards': await run(kind, { orderId, now }, (tx) => b.postPaidOrderRewards(tx, { storeId: S, orderId, paidAt: new Date(now), store: { name: 'Shop', currency: 'USD', config } })); break;
        case 'birthday': { const day = pick(['2026-02-28T10:00:00Z', '2028-02-28T10:00:00Z', '2028-02-29T10:00:00Z', '2026-06-15T23:59:59Z', '2026-06-29T00:00:00Z']), limit = pick([1, 2, 100]), cursor = pick([null, null, people[0]!]); await run(kind, { now: day, limit, after: cursor }, (tx) => b.grantBirthdayBonusBatch(tx, S, new Date(day), cursor, limit)); break; }
        case 'reverseBonus': { const row = await call({ op: 'sql', sql: 'SELECT 1' }, async (tx) => (await tx.execute(sql.raw(`SELECT id FROM loyalty_ledger WHERE store_id = '${S}' ORDER BY kind = 'bonus' DESC, id LIMIT 1 OFFSET ${int(0, 1)}`))).rows[0] ?? null); const last = sc.ops.at(-1); last.out = null; const ledgerId = row?.id ?? sc.id('9', 7); await run(kind, { ledgerId }, (tx) => b.reverseBonus(tx, { storeId: S, ledgerId, actor, reason: 'note' })); break; }
        case 'snapshot': { const o = { subtotal: 5000, discountTotal: pick([0, 700]), taxRate: 1000, taxInclusive: chance(0.5), lines: [{ productId: products[0]!, cents: 3000 }, { productId: products[1]!, cents: 2000 }] };
          await run(kind, { orderId, merchandise: o }, async (tx) => { const m = (await tx.execute(sql.raw(`SELECT metadata FROM "order" WHERE id = '${orderId}'`))).rows[0]?.metadata; const s: any = l.orderLoyaltySnapshot(m); return [s && { ...s, ...(s.productMultipliers ? { productMultipliers: s.productMultipliers.map((x: any) => ({ productId: x.productId, multiplier: Number(x.multiplier) })) } : {}) }, s && l.editedEarnTarget(s, o)]; }); break; }
        default: { const s = `UPDATE "order" SET state = ${q(pick(['Paid', 'Paid', 'PendingPayment', 'Cancelled']))} WHERE id = ${q(pick(orders))}`; await call({ op: 'sql', sql: s }, async (tx) => { await tx.execute(sql.raw(s)); return null; }); }
      }
    }
  });
  await closePools();
});
