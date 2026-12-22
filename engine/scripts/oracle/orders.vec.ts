/** Differential scenarios for internal/orders: random orders in every state, read by everybody who may try. */
import { it, vi } from 'vitest';
vi.mock('../src/payments/stripe-reconcile.js', async (real) => ({ ...(await real() as object), reconcileStripeOrder: async (store: string, ref: { orderId: string }) => (await import('./checkout-lib.js')).reconcile(store, ref.orderId) }));
import { eq, sql } from 'drizzle-orm';
import * as s from '../src/db/schema.js';
import { withStore } from '../src/db/client.js';
import { chance, int, pick } from './fuzz-lib.js';
import { OLD, Shop, recorder, sha } from './checkout-lib.js';
import { loadOrderFulfillmentsBatch, loadOrderLinesBatch, loadOrderStatusFactsBatch, summarizeOrderForList } from '../src/routes/order-facts.js';
import { fulfillmentStatusSql, balanceDueSql, paymentStatusSql, paymentStatusWithBalanceSql } from '../src/orders/status-sql.js';

const base = Number(process.env.FUZZ_SEED ?? 1) + 500, N = Number(process.env.FUZZ_N ?? 40);
const day = (n: number) => `2026-0${1 + Math.floor(n / 28)}-${String(1 + n % 28).padStart(2, '0')}T${pick(['00:00:00', '05:06:07.123456', '10:00:00.5'])}Z`;
const line = (o: object = {}) => ({ sku: pick(['A', 'B', 'C']), name: pick(['Tee', 'Tee <b>', undefined]), quantity: pick([0, 1, 2, 3]), lineTotal: 5, ...o });

it('writes the scenarios', async () => {
  const r = await recorder();
  for (let k = 0; k < N; k++) {
    const w = new Shop('orders ' + k, base * 1e6 + k), c = [0, 1].map((i) => w.id('1', i));
    c.forEach((id, i) => w.add('customer', { id, email: ['ann@example.com', 'Bob@Example.com'][i], email_verified: chance(0.7), created_at: OLD }).add('session', { id: w.id('9', i), customer_id: id, token_hash: sha(`sess-${w.hex}-${i}`), expires_at: i && chance(0.1) ? OLD : '2090-01-01' }));
    w.add('product', { id: w.id('6'), slug: 'tee', name: 'Tee', status: 'active', created_at: OLD });
    [0, 1, 2].forEach((i) => w.add('product_variant', { id: w.id('7', i), product_id: w.id('6'), sku: 'S' + i, name: 'V' + i, price: 1, is_pre_order: chance(0.5), ship_date: pick([null, '2027-03-04T00:00:00Z', '2027-05-06T00:00:00Z']), created_at: OLD, metafields: pick([null, { shipDateLabel: 'Spring' }, { shipDateLabel: '' }, { shipDateLabel: 5 }, { shipDateLabel: 'May; June' }]) }));
    [0, 1, 2].forEach((i) => w.add('asset', { id: w.id('8', i), path: `img/${i}.webp`, created_at: OLD }));
    if (chance(0.6)) w.add('product_asset', { product_id: w.id('6'), asset_id: w.id('8', 0), position: 2 }).add('product_asset', { product_id: w.id('6'), asset_id: w.id('8', 1), position: 1 });
    if (chance(0.5)) w.add('variant_asset', { variant_id: w.id('7', 0), asset_id: w.id('8', 2), position: 0 });
    [['SAVE', 'percentage'], ['Cred', 'account_credit'], [null, 'fixed'], ['', 'fixed']].forEach(([code, type], i) => w.add('promotion', { id: w.id('d', i), code, type, value: 1, stack_order: i }));
    const codes: string[] = [];
    for (let i = 0, m = int(3, 6); i < m; i++) {
      const id = w.id('b', i), code = i ? `O-${i}` : pick(['O 0/é', '1001']), state = pick(['PendingPayment', 'PendingPayment', 'Paid', 'Paid', 'Paid', 'PartiallyRefunded', 'Refunded', 'Cancelled']); codes.push(code);
      const metadata = pick([null, {}, [], '5', { contact: { email: pick([' Guest@Example.com ', '', 'ann@example.com']) }, linked_via: pick(['session', 'email_match', null]) }, { linked_via: 'email_match', contact: { email: 'ann@example.com' } }, { contact: { email: 'g@example.com' }, loyalty: pick([{ earnPoints: 5, redeemPoints: 6, pointsDiscount: 7 }, { earnPoints: -1, redeemPoints: '5' }, [], null, 'x']) }, { stubPaid: 1, contact: { email: 'g@example.com' } }, { stubFail: 1 }, { vendure: { financialReconciliationV1: null } }, { vendure: { x: 1 } }]);
      w.add('order', { id, code, state, currency: 'USD', customer_id: pick([null, c[0], c[0], c[1]]), receipt_token: pick([null, '', `rt-${i}`, `rt-${i}`, `rt-${i}`, 'é' + i]), subtotal: 1000, discount_total: int(0, 9), shipping_total: 5, tax_total: 6, grand_total: pick([0, 1000, 1000, 1500]), promotion_id: pick([null, ...[0, 1, 2, 3].map((x) => w.id('d', x))]), coupon_codes: ['none'],
        shipping_method_name: pick([null, 'Std "x"']), shipping_address: pick([null, { city: 'Reno  <&>\t', n: 1.0, big: 1e21, 10: 1, z: [1, { a: null }] }, []]), billing_address: pick([null, '"text"', { a: '\\u2028' }]), metadata, placed_at: pick([null, day(i)]), deleted_at: chance(0.1) ? OLD : null, created_at: day(i), updated_at: OLD });
      const list = pick([[], [], ['SAVE'], ['save', 'CRED', 'gone'], ['cred']]); w.seed[w.seed.length - 1] = w.seed.at(-1)!.replace("ARRAY['none']::text[]", list.length ? `ARRAY[${list.map((x) => `'${x}'`).join()}]::text[]` : "'{}'");
      for (let j = 0, l = int(0, 3); j < l; j++) { const quantity = int(1, 4), cancelled = pick([0, 0, 1, quantity]); w.add('order_line', { id: w.id('f', i * 10 + j), order_id: id, variant_id: pick([null, w.id('7', j)]), variant_sku: 'S' + j, variant_name: 'V' + j, quantity, fulfilled_qty: pick([0, 0, quantity, quantity - cancelled, 1]), cancelled_qty: cancelled, edit_removed_qty: Math.min(cancelled, int(0, 1)), unit_price: 500, line_subtotal: 500, line_total: 490, product_name: pick([null, 'Tee']),
        metadata: pick([null, { backorder: true, shipLabel: pick(['Soon', ' ', null, 5]) }, { backorder: 'true', shipLabel: 'x' }, []]) }); }
      const pays: string[] = [];
      for (let j = 0, l = int(0, 3); j < l; j++) { pays.push(w.id('2', i * 10 + j)); w.add('payment', { id: pays[j], order_id: id, amount: pick([500, 1000]), method: pick(['stripe', 'nmi', 'gift_card']), provider_ref: pick([null, `p-${i}-${j}`]), state: pick(['Pending', 'Authorized', 'Settled', 'Settled', 'Settled', 'Declined', 'Failed']), error_message: pick([null, 'no & "way"']), created_at: day(j * 3 + i),
        metadata: pick([null, { duplicate: true }, { card: { brand: ' Visa ', last4: '1234' } }, { card: { brand: 'Visa', last4: '12345' } }, { card: { brand: null }, public: { cardType: 'Amex', last4: '0005' } }, { card: { last4: '1111' }, public: { cardType: 'MC-x', last4: '2' } }, { card: { brand: '4Visa', last4: 1234 } }, { card: 'x', public: 5 }]) }); }
      for (let j = 0, l = pick([0, 0, 1, 2]); j < l; j++) w.add('fulfillment', { id: w.id('3', i * 10 + j), order_id: id, state: pick(['Pending', 'Shipped', 'Delivered', 'Delivered', 'Cancelled']), tracking_code: pick([null, '', 'TRK' + j]), carrier: pick([null, 'UPS']), created_at: day(j), updated_at: day(j + 1) });
      const refund = w.id('5', i); if (pays.length && chance(0.4)) w.add('refund', { id: refund, payment_id: pays[0], order_id: id, amount: pick([100, 300]), state: pick(['Settled', 'Pending', 'Failed']), created_at: OLD, metadata: pick([null, { source: 'order_edit' }, { source: 'order_edit' }]) });
      for (let j = 0, l = pick([0, 0, 1, 2]); j < l; j++) w.add('order_edit', { id: w.id('4', i * 10 + j), order_id: id, before: pick([{ totals: { grandTotal: 900 }, lines: [line(), line(), line({ sku: undefined })] }, {}, { lines: [] }]), after: { lines: [line(), line()] }, balance: pick([0, 500, 500]), created_at: day(j), settlement: pick([null, { refundId: refund, phase: 'awaiting_refund' }, { refundId: refund, phase: 'activated' }, { refundId: refund }]) });
      for (let j = 0, l = pick([0, 1, 2]); j < l; j++) w.add('payment_attempt', { id: w.id('0', i * 10 + j), order_id: id, operation: 'charge', method: 'stripe', account_id: 'a', mode: pick(['test', 'test', 'live']), amount: 1, currency: 'USD', idempotency_key: `k${i}${j}`, fingerprint: 'f', status: pick(['settled', 'settled', 'failed']), created_at: OLD, updated_at: OLD });
    }
    await r.open(w);
    r.facts(await withStore(w.store, async (tx) => {
      const os = await tx.select({ id: s.order.id, state: s.order.state, status: s.order.status }).from(s.order).where(eq(s.order.storeId, w.store)).orderBy(s.order.id), ids = os.map((o) => o.id);
      const facts = await loadOrderStatusFactsBatch(tx, os), lines = await loadOrderLinesBatch(tx, ids), ships = await loadOrderFulfillmentsBatch(tx, ids);
      const raw = await tx.select({ id: s.order.id, payment: paymentStatusSql(), balance: paymentStatusWithBalanceSql(), due: sql<string>`${balanceDueSql()}::text`, fulfillment: fulfillmentStatusSql() }).from(s.order).where(eq(s.order.storeId, w.store)).orderBy(s.order.id);
      const bySku = (xs: any[]) => [...xs].sort((a, b) => a.sku < b.sku ? -1 : 1);
      return os.map((o, i) => ({ id: o.id, ...facts.get(o.id), lines: bySku(lines.get(o.id) ?? []), fulfillments: ships.get(o.id) ?? [], summary: summarizeOrderForList(bySku(lines.get(o.id) ?? []), ships.get(o.id) ?? []), sql: { payment: raw[i]!.payment, balance: raw[i]!.balance, due: raw[i]!.due, fulfillment: raw[i]!.fulfillment } }));
    }));
    for (const [i, code] of codes.entries()) for (let j = 0, m = int(2, 5); j < m; j++) {
      const at = `/v1/shop/orders/${encodeURIComponent(chance(0.05) ? 'gone' : code)}`, rt = pick([`?rt=rt-${i}`, `?rt=rt-${i}`, `?rt=rt-${i}`, '?rt=', '', '?rt=no', `?x=1&rt=%C3%A9${i}`, `?rt=rt-${i}&rt=b`, '?%72t=a+b']);
      const h: Record<string, string> = pick([{}, {}, { authorization: `Bearer sess-${w.hex}-0` }, { authorization: `Bearer sess-${w.hex}-0` }, { authorization: `Bearer sess-${w.hex}-1` }, { cookie: `sr_cust=sess-${w.hex}-0` }, { authorization: 'Bearer no' }]);
      await r.send('GET', at + pick(['', '', '/state']) + rt, undefined, h);
    }
    await r.close();
  }
  await r.end();
});
