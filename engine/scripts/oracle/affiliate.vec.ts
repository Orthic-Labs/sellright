/** Generator for internal/affiliate: coupons, orders in every state with refunds, payouts, and the affiliate's own page. */
import { test, vi } from 'vitest';
import { buildHttpApp } from '../src/app.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../src/auth/rate-limit-backend.js';
import { calls, chance, generate, insert, int, pick, stubFetch, type Send } from './admincatalog-lib.vec.js';

vi.mock('../src/manifest/stock-hook.js', async (real) => ({ ...(await real<object>()), onStockChanged: () => calls.push('stock'), onCatalogContentChanged: () => calls.push('content') }));

test('affiliate', async () => {
  stubFetch();
  const app = buildHttpApp();
  await generate('affiliate', 10, app, () => _setRateLimitBackendForTest(createMemoryRateLimitBackend()), async (w, seed, ask) => {
    const sql = [...w.sql], promos: string[] = [], affs: string[] = [];
    const config = pick([{}, { storefrontUrl: 'https://shop.example.com/' }, { storefrontUrl: 'https://shop.example.com', emailFrom: 'own@example.com', emailTheme: { colors: { button: '#ff0000' } } }]);
    sql.push(`UPDATE store SET config = '${JSON.stringify(config)}' WHERE id = '${w.a}'`);
    for (let i = 0; i < 6; i++) {
      const store = i === 5 ? w.b : w.a, p = w.id('5', i); promos.push(p);
      sql.push(insert('promotion', { id: p, store_id: store, code: i === 4 ? null : `CODE${i}`, type: pick(['percentage', 'percentage', 'fixed', 'account_credit']), value: pick([0, 10, 15, 505]), enabled: chance(0.7), affiliate_email: pick([null, `a${i}@example.com`]) }));
      if (i === 3) continue; // a promotion nobody is bound to
      const a = w.id('6', i); affs.push(a);
      sql.push(insert('affiliate', { id: a, store_id: store, promotion_id: p, email: `a${i}@example.com`, access_token: `synthetic-token-${w.id('6', i)}`, onboarded_at: w.time() }));
      for (let n = 0; n < int(0, 7); n++) {
        const o = w.id('7', i * 100 + n), subtotal = pick([0, 1, 5, 45, 99, 995, int(1, 99999)]), discount = pick([0, 0, 1, int(0, 2000)]), at = w.time();
        const state = pick(['Paid', 'Paid', 'Paid', 'PartiallyRefunded', 'PartiallyRefunded', 'Refunded', 'Cancelled', 'PendingPayment']);
        sql.push(insert('"order"', { id: o, store_id: store, code: `ORD-${i}${n}x${pick(['ab', 'É9', '7'])}`, state, subtotal, discount_total: discount, grand_total: Math.max(subtotal - discount, 0), promotion_id: p, placed_at: chance(0.8) ? at : null, created_at: at }));
        for (let l = 0; l < int(0, 3); l++) { const cents = int(0, 5000), quantity = int(1, 4); sql.push(insert('order_line', { id: w.id('8', i * 1000 + n * 10 + l), store_id: store, order_id: o, quantity, unit_price: cents, line_subtotal: cents * quantity, line_discount: int(0, 50), line_total: cents * quantity,
          ...(chance(0.2) ? { edit_removed_qty: 1, cancelled_qty: 1 } : {}), variant_sku: `SKU${int(1, 5)}`, variant_name: pick(['Medium - Midnight black', 'Shirt - Large', 'Shirt', ' M ']), product_name: pick([null, 'Shirt', 'Button-Up', '']) })); }
        if (state !== 'PendingPayment') {
          const pay = w.id('9', i * 100 + n); sql.push(insert('payment', { id: pay, store_id: store, order_id: o, amount: subtotal, method: 'card', state: 'Settled' }));
          for (let r = 0; r < pick([0, 0, 1, 2]); r++) sql.push(insert('refund', { id: w.id('a', i * 1000 + n * 10 + r), store_id: store, payment_id: pay, order_id: o, amount: 5, state: pick(['Settled', 'Settled', 'Pending', 'Failed']), items_amount: pick([null, 1, int(1, 3000)]), metadata: pick([null, {}, { source: 'order_edit' }, { source: 'admin' }]) }));
        }
      }
      for (let n = 0; n < pick([0, 0, 1, 2]); n++) sql.push(insert('affiliate_settle', { id: w.id('b', i * 10 + n), store_id: store, promotion_id: p, amount_cents: int(1, 40), period_start_at: n ? w.time() : null, period_end_at: w.time(), settled_at: w.time(), tx_ref: pick([null, 'wire']), notes: pick([null, 'ok']) }));
    }
    await seed(sql);
    const aff = () => pick([...affs, ...affs, w.id('6', 99), 'nonsense']), who = () => pick(['owner', 'owner', 'owner', 'owner', 'manager', 'staff', 'payer', 'both', 'agent', 'reader', 'other', 'nobody', 'forged']);
    const mail = () => pick(['new@example.com', 'NEW@Example.com', 'a0@example.com', 'A1@example.com', 'ünï@example.com', 'bad', '', 5, null]);
    const day = () => pick(['2024-01-01', '2024-01-03', '2024-01-05', '2024-02-30', '2024-1-1', '', 'x', '2023-02-29']);
    const some: (() => Send)[] = [
      () => ({ m: 'GET', p: '/v1/admin/affiliates' }), () => ({ m: 'GET', p: `/v1/admin/affiliates/${aff()}` }), () => ({ m: 'GET', p: `/v1/admin/affiliates/${aff()}` }),
      () => ({ m: 'GET', p: `/v1/admin/affiliates/${aff()}/stats` + pick(['', `?from=${day()}`, `?to=${day()}`, `?from=${day()}&to=${day()}`, '?from=2024-01-02&to=2024-01-09', '?from=2024-01-01&from=2024-01-02']) }),
      () => ({ m: 'POST', p: '/v1/admin/affiliates', body: pick([{ email: mail() }, { email: 'new@example.com', code: pick(['spring', 'code1', 'ß', 'x'.repeat(40), '', 'x'.repeat(65)]), discountPct: pick([undefined, 0, 25, 100, 101, 1.5]) }, {}]) }),
      () => ({ m: 'POST', p: '/v1/admin/affiliates/link', body: { promotionId: pick([...promos, w.id('5', 99), 'x']), email: mail() } }), () => ({ m: 'POST', p: '/v1/admin/affiliates/link', body: { promotionId: pick(promos), email: pick(['new@example.com', 'a0@example.com', null]) } }),
      () => ({ m: 'PATCH', p: `/v1/admin/affiliates/${aff()}`, body: { email: mail() } }), () => ({ m: 'PATCH', p: `/v1/admin/affiliates/${pick(affs)}`, body: { email: pick(['moved@example.com', ' A0@example.com']) } }),
      () => ({ m: 'POST', p: `/v1/admin/affiliates/${aff()}/settle`, body: pick([{}, {}, { amountCents: pick([1, 5, 0, -1, 1000000000, 1000000001, 1.5]), txRef: pick(['wire 1', '  ', undefined]), notes: pick(['  hi  ', undefined, 'x'.repeat(2001)]) }]) }),
      () => ({ m: 'GET', who: 'nobody', h: { 'x-store-slug': pick([w.slugA, w.slugA, w.slugA, w.slugB, 'none', 'Bad Slug']) }, p: '/v1/shop/affiliate' + pick(['', '?t=short', '?t=' + 'x'.repeat(20), ...affs.map((a) => `?t=synthetic-token-${a}`)]) }),
      () => ({ m: 'GET', who: 'nobody', h: { 'x-store-slug': w.slugA }, p: `/v1/shop/affiliate?t={{seen:accessToken}}` }), () => ({ m: 'GET', who: 'nobody', p: '/v1/shop/affiliate?t=synthetic-token-without-a-store' }),
    ];
    for (let i = 0; i < 55; i++) { const s = pick(some)(); await ask({ ...s, who: s.who ?? who() }); }
    if (w.n % 5 === 0) for (let i = 0; i < 32; i++) await ask({ m: 'GET', who: 'nobody', h: { 'x-store-slug': w.slugA }, p: '/v1/shop/affiliate?t=short' });
  });
});
