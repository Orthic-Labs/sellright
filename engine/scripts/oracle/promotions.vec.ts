/** Differential scenarios for internal/promotions: one store's promotions, uses and credits, priced by the real resolver. */
import { it } from 'vitest';
import { closePools } from '../src/db/client.js';
import { resolvePromotionStack } from '../src/money/promotion-resolver.js';
import { couponItemsFromFacts, loadCouponMatchContext } from '../src/money/coupon-context.js';
import { around, chance, creditRows, generate, insert, int, NOW, pick, spelled } from './cart-lib.js';
import { price, RATES } from './fuzz-lib.js';

const CODES = ['SAVE10', 'Vip', 'été', 'ＷＩＤＥ', 'İstanbul', 'x y', ' pad ', 'ΣΑΣ'];
const conditions = (sc: any) => pick([null, null, null, [], [{ code: 'minimum_order_amount', args: [{ name: 'amount', value: String(int(0, 9000)) }, { name: 'taxInclusive', value: pick(['true', 'false']) }] }],
  [{ code: 'verified_customer', args: [{ name: 'categories', value: '["military"]' }] }], [{ code: 'at_least_n_products', args: [{ name: 'productIds', value: JSON.stringify([sc.id('6', 1)]) }] }],
  [{ code: 'at_least_n_with_tags', args: [{ name: 'tags', value: '["blue"]' }, { name: 'minimum', value: '2' }] }], [{ code: 'at_least_n_in_collections', args: [{ name: 'collectionIds', value: JSON.stringify([sc.id('7', 1)]) }] }], [{ code: 'unknown' }], { a: 1 }]);

it('writes the scenarios', async () => {
  await generate('promotions', 150, (s) => `SELECT jsonb_build_object('usage', (SELECT count(*) FROM promotion_usage WHERE store_id = '${s}'),
    'promotions', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM promotion p WHERE store_id = '${s}'), 'credit', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM account_credit p WHERE store_id = '${s}'),
    'entries', (SELECT jsonb_agg(to_jsonb(p) ORDER BY id) FROM account_credit_transaction p WHERE store_id = '${s}'))::text AS dump`, async (sc, call, start) => {
    const S = sc.store, rows = sc.seed, customers = [sc.id('1', 0), sc.id('1', 1)], emails = ['buyer@example.com', 'Other@Example.com'], orders = [0, 1, 2, 3, 4, 5].map((i) => sc.id('2', i)), T = { created_at: '2026-01-01', updated_at: '2026-01-01' };
    customers.forEach((id, i) => rows.push(insert('customer', { id, store_id: S, email: emails[i]!, email_verified: chance(0.7) })));
    for (const i of [0, 1, 2]) {
      rows.push(insert('product', { id: sc.id('6', i), store_id: S, slug: 'p' + i, name: 'P' + i, status: 'active', ...(i === 2 ? {} : { tags: pick([['blue'], ['red', 'blue'], ['red']]) }) }));
      rows.push(insert('collection', { id: sc.id('7', i), store_id: S, slug: 'c' + i, name: 'C' + i }));
      if (i) rows.push(insert('collection_product', { store_id: S, collection_id: sc.id('7', i), product_id: sc.id('6', i) }));
    }
    const held = chance(0.4);
    orders.forEach((id, i) => rows.push(insert('order', { id, store_id: S, code: 'O' + i, currency: i === 5 && chance(0.5) ? 'EUR' : 'USD', customer_id: pick([null, ...customers]), state: i === 0 ? 'PendingPayment' : pick(['Paid', 'Cancelled', 'Cancelled', 'Refunded', 'PendingPayment']),
      metadata: pick([null, { contact: { email: 'Guest@Example.com' } }, { contact: { email: 'buyer@example.com' } }, { contact: null }]) })));
    const tied = chance(0.15), names: string[] = [];
    const count = int(0, 7);
    for (let i = 0; i < count; i++) {
      const code = chance(0.35) ? null : chance(0.2) ? pick(CODES) : CODES[i]!, type = pick(['percentage', 'percentage', 'fixed', 'fixed', 'free_shipping']);
      if (code) names.push(code);
      rows.push(insert('promotion', { id: sc.id('c', i), store_id: S, code, type, value: type === 'percentage' ? int(0, 60) : int(0, 4000), enabled: chance(0.92), starts_at: chance(0.3) ? around() : null, ends_at: chance(0.3) ? around() : null,
        usage_limit: pick([null, null, 0, 1, 2, 3]), per_customer_usage_limit: pick([null, null, null, 0, 1, 2]), used_count: pick([0, 0, 1, 2, 3, ...(chance(0.05) ? [-1] : [])]), priority: tied ? 1 : pick([i, i, 0, -i]),
        free_shipping: chance(0.15), discount_scope: pick(['line', 'order', 'order']), stack_order: tied ? pick([null, i, 1]) : pick([i, i, i, null]), conditions: conditions(sc) }));
      for (const o of orders) if (chance(0.3)) rows.push(insert('promotion_usage', { store_id: S, promotion_id: sc.id('c', i), order_id: o, customer_id: pick([null, ...customers]) }));
    }
    for (let i = 0, n = pick([0, 1, 1, 2]); i < n; i++) {
      const code = pick(['CREDIT', 'ACC-1', ...CODES.slice(0, 2)]); names.push(code, code);
      rows.push(...creditRows(sc, i, code, { ...(chance(0.1) ? { enabled: false } : {}), ends_at: chance(0.15) ? around() : null, priority: 50 + i }, chance(0.92) ? T : null).rows);
      if (rows.at(-1)!.includes('INTO account_credit ')) for (const [k, o] of orders.entries()) if (k === 0 ? held && i === 0 : chance(0.1))
        rows.push(insert('account_credit_transaction', { id: sc.id('8', i * 10 + k), store_id: S, account_credit_id: sc.id('e', i), kind: 'RESERVE', status: 'PENDING', amount: pick([1, 100, 500]), delta: 0, idempotency_key: `hold:${i}:${k}`, order_id: o, ...T }));
    }
    // One order holds at most one credit: a second pending row of an order is dropped by the unique index.
    rows.splice(0, rows.length, ...rows.map((r) => r.startsWith('INSERT INTO account_credit_transaction') ? r + ' ON CONFLICT DO NOTHING' : r));
    await start();
    for (let k = 0, n = int(4, 8); k < n; k++) {
      const free = chance(0.12), inclusive = chance(0.4), rate = pick(RATES), lines = Array.from({ length: chance(0.12) ? 0 : int(0, 4) }, (_, i) => { const quantity = int(1, 4); return { key: 'l' + i, quantity, placedQuantity: quantity, unitListPrice: free ? 0 : price(), priceIncludesTax: inclusive, taxRateBps: rate }; });
      const codes = names.length ? Array.from({ length: int(0, 4) }, () => chance(0.12) ? pick(['nope', 'ñope', '']) : spelled(pick(names))) : pick([[], ['nope']]);
      const products = [0, 1, 2].filter(() => chance(0.6)).map((i) => sc.id('6', i));
      const input: any = { ...(chance(0.5) ? { orderId: chance(0.04) ? sc.id('9', 9) : pick(orders.slice(0, chance(0.7) ? 1 : 6)) } : {}), ...(chance(0.4) ? { customerId: chance(0.05) ? sc.id('9', 8) : pick(customers) } : {}),
        ...(chance(0.5) ? { customerEmail: pick([' GUEST@example.com ', 'buyer@example.com', 'other@example.com', '']) } : {}), ...(chance(0.25) ? { selectedCreditOnly: true } : {}), ...(chance(0.35) ? { mode: 'payment' } : {}),
        couponCodes: codes, phase: pick(['AddingItems', 'AddingItems', 'ArrangingPayment', 'PaymentSettled']), currency: chance(0.03) ? 'EUR' : 'USD', pricesIncludeTax: inclusive, lines, shipping: pick([0, 500, 1299]), shippingTaxRateBps: pick([0, rate]), shippingIncludesTax: inclusive,
        ...(chance(0.2) ? { pointsDiscount: int(0, 900) } : {}) };
      const verified = chance(0.3) ? ['military'] : [];
      await call({ op: 'resolve', input, now: NOW, products, verified }, async (tx) => {
        const facts = await loadCouponMatchContext(tx, products);
        const items = couponItemsFromFacts([...products.map((productId, i) => ({ quantity: i + 1, productId })), { quantity: 9, productId: null }], facts);
        return resolvePromotionStack(tx, { ...input, storeId: S, now: new Date(NOW), couponContext: { activeVerifications: verified, items } });
      });
    }
  });
  await closePools();
});
