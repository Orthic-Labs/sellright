/** Differential scenarios for internal/subscriptions: the three routes, and Stripe's billing events in every order. Money
 *  and licences are the settlement engine's; here the whole of both is compared. */
import { it } from 'vitest';
import { chance, int, pick } from './fuzz-lib.js';
import { ADMIN, LIMITED, OLD, READER, recorder, Shop, soon, type Step } from './licensing-lib.vec.js';

const base = Number(process.env.FUZZ_SEED ?? 1) * 1e6 + 9e11, N = Number(process.env.FUZZ_N ?? 30), END = 3786912000;

it('writes the scenarios', async () => {
  const r = await recorder(); let n = base;
  const world = (name: string) => {
    const w = new Shop(name, n++).staff({}); [0, 1].forEach((i) => w.customer(i, `c${i}@example.com`)); w.add('product', { id: w.id('b', 0), slug: 'plan', name: 'Plan', status: 'active' }).add('product', { id: w.id('b', 1), slug: 'draft', name: 'Draft', status: 'draft' });
    const v = (i: number, o: object) => w.add('product_variant', { id: w.id('c', i), product_id: w.id('b', 0), sku: 'S' + i, name: 'Variant ' + i, price: 1500, fulfillment_type: 'license', app_key: 'acme', license_seats: 2, license_duration_days: 30, updates_duration_days: 30, stripe_price_id: 'price_' + i, metafields: { tier: 'pro' }, ...o });
    v(0, {}); v(1, { sale_price: 900, license_duration_days: null }); v(2, { stripe_price_id: null }); v(3, { enabled: false }); v(4, { product_id: w.id('b', 1) }); v(5, { deleted_at: OLD }); v(6, { stripe_price_id: '' }); v(7, { fulfillment_type: 'physical', app_key: null });
    let e = 0; const event = (type: string, object: object, o: any = {}): Step => ({ method: 'POST', path: '/v1/webhooks/stripe', stripe: true, headers: { 'x-store-slug': '-' }, body: { id: o.id ?? `evt_${w.hex}_${e++}`, object: 'event', type, livemode: false, api_version: '2020-01-01', created: 1, data: { object } } });
    return { w, event };
  };
  const CONFIG = { payments: { stripe: true } };

  // Stories: a plan is bought and paid, or an order is there already; then events come in any order and more than once.
  for (let k = 0; k < N; k++) {
    const { w, event } = world('story ' + k), sent: Step[] = [], subs = ['sub_a_' + w.hex, 'sub_b_' + w.hex];
    [0, 1, 2].forEach((i) => { const total = pick([1500, 1500, 900, 0]), state = pick(['PendingPayment', 'PendingPayment', 'PendingPayment', 'Paid', 'PartiallyRefunded', 'Refunded', 'Cancelled']);
      w.add('order', { id: w.id('d', i), code: 'SUB' + i, customer_id: pick([null, w.id('1', 0)]), state, currency: 'USD', subtotal: total, grand_total: total, metadata: pick([{ subscription: true }, { subscription: true }, null, { contact: { email: 'g@example.com' }, subscription: true }, ...(chance(0.3) ? [{ vendure: { financialReconciliationV1: {} } }] : [])]), created_at: OLD, updated_at: OLD });
      w.add('order_line', { id: w.id('e', i), order_id: w.id('d', i), variant_id: w.id('c', pick([0, 0, 1, 7])), variant_sku: 'S', variant_name: 'V', quantity: 1, unit_price: total, line_subtotal: total, line_total: total });
      if (state !== 'PendingPayment' && chance(0.6)) w.add('payment', { id: w.id('f', i), order_id: w.id('d', i), amount: pick([total, 500]), method: 'manual', state: 'Settled', created_at: OLD }); });
    if (chance(0.3)) { w.add('license', { id: w.id('3'), app_key: 'acme', license_key: 'K-' + w.hex, seats: 1, expires_at: pick([null, soon('10 days'), soon('-10 days')]), updates_until: pick([null, soon('5 days')]), order_id: w.id('d', 0), order_line_id: w.id('e', 0), status: pick(['active', 'active', 'revoked']) }); if (chance(0.7)) w.add('subscription', { id: w.id('4'), stripe_subscription_id: subs[0], order_id: pick([null, w.id('d', 0)]), license_id: w.id('3'), customer_id: w.id('1', 0), status: 'active', stripe_customer_id: 'cus_1' }); }
    await r.open(w, { ...CONFIG, ...(chance(0.5) ? { notifications: { contactEmail: 'ops@example.com' } } : {}) });
    const meta = (i: number) => ({ storeId: w.store, orderCode: pick(['SUB' + i, 'SUB' + i, 'SUB' + i, 'GONE', '']), customerId: w.id('1', 0) }), expand = (id: string | null) => chance(0.2) ? { id, object: 'x' } : id;
    const invoice = (i: number): any => { const x = int(1, 5), amount = pick([1500, 1500, 1500, 900, 0, 2000, null]); return { id: `in_${chance(0.2) ? `h-${pick(['applied', 'paid_no_effect', 'handled_no_effect', 'unresolved', 'ignored_non_subscription', 'voided', 'pending_at_frontier', 'new'])}-${pick(['normal', 'none', 'record_order_payment', 'record_orderless', 'hold_money', 'defer'])}-${pick(['none', 'normal', 'hold', 'defer'])}-${pick(['', 'because'])}-` : chance(0.1) ? 'unknown_' : ''}${x}_${w.hex}`, object: 'invoice', subscription: expand(subs[i]!), customer: expand('cus_1'), payment_intent: pick([`pi_${x}_${w.hex}`, `pi_${x}_${w.hex}`, { id: `pi_1_${w.hex}` }, null]), billing_reason: pick(['subscription_create', 'subscription_create', 'subscription_cycle', 'subscription_cycle', 'subscription_update', 'manual', 'subscription_threshold', 'upcoming', 'quote_accept', 'subscription', null, undefined]), amount_paid: amount, currency: pick(['usd', 'usd', 'eur', undefined]),
      status_transitions: pick([{ paid_at: 1760000000 }, null]), subscription_details: { metadata: meta(i) }, lines: pick([{ data: [{ price: { id: 'price_0' }, period: { end: END } }] }, { data: [{ price: { id: 'price_0' }, period: { end: END } }, { price: { id: 'price_1' }, period: { end: 5 } }] }, { data: [] }, null]) }; };
    for (let i = 0, m = int(5, 14); i < m; i++) { const s = int(0, 1); const step = pick([
      () => event('checkout.session.completed', { id: 'cs_1', object: 'checkout.session', subscription: expand(subs[s]!), customer: expand(pick(['cus_1', 'cus_2'])), metadata: meta(s) }),
      () => event('invoice.paid', invoice(s)), () => event('invoice.paid', invoice(s)), () => event('invoice.paid', invoice(0)), () => event('invoice.paid', invoice(0)),
      () => event('invoice.payment_failed', invoice(s)), () => event('invoice.upcoming', { ...invoice(s), metadata: { storeId: w.store } }),
      () => event('customer.subscription.updated', { id: subs[s], status: pick(['active', 'trialing', 'past_due', 'unpaid', 'canceled', 'incomplete', 'incomplete_expired', 'paused', null]), cancel_at_period_end: pick([true, false, null]), current_period_end: pick([END, 0, null]), items: pick([{ data: [{ price: { id: 'price_1' } }] }, null]), metadata: { storeId: w.store } }),
      () => event('customer.subscription.deleted', { id: subs[s], status: 'canceled', metadata: { storeId: w.store } }),
      () => sent.length ? pick(sent) : event('invoice.paid', invoice(0)), () => { const p = sent.length ? pick(sent) : event('invoice.paid', invoice(0)); return { ...p, body: { ...(p.body as object), id: `evt_again_${i}_${w.hex}` } }; },
    ])(); sent.push(step); await r.send(step); }
    await r.close();
  }

  // One subscription from the button to its end, as it should go and with the events turned round.
  for (const turned of [false, true]) for (const total of [1500, 0]) {
    const { w, event } = world(`life ${turned} ${total}`), sub = 'sub_' + w.hex; await r.open(w, CONFIG); await r.send({ method: 'POST', path: '/v1/shop/subscribe', body: { variantId: w.id('c', 0) }, headers: { ...w.signedIn(0), 'idempotency-key': 'k1' }, keep: { url: 'url' } });
    const m = { storeId: w.store, orderCode: '1001', customerId: w.id('1', 0) }, inv = (i: number, reason: string, o = {}) => event('invoice.paid', { id: `in_${i}_${w.hex}`, subscription: sub, customer: 'cus_1', payment_intent: `pi_${i}_${w.hex}`, billing_reason: reason, amount_paid: total, currency: 'usd', subscription_details: { metadata: m }, lines: { data: [{ price: { id: 'price_0' }, period: { end: END } }] }, ...o });
    const steps = [event('checkout.session.completed', { id: 'cs', subscription: sub, customer: 'cus_1', metadata: m }), inv(1, 'subscription_create'), inv(2, 'subscription_cycle'), inv(3, 'subscription_update', { amount_paid: 250 }), event('invoice.payment_failed', { id: 'in_4', subscription: sub }), event('customer.subscription.updated', { id: sub, status: 'past_due' }), inv(4, 'subscription_cycle'), event('customer.subscription.updated', { id: sub, status: 'active', cancel_at_period_end: true, current_period_end: END }), event('customer.subscription.deleted', { id: sub })];
    for (const s of turned ? steps.reverse() : steps) { await r.send(s); await r.send(s); }
    await r.send({ method: 'POST', path: '/v1/shop/account/billing-portal', headers: w.signedIn(0) }); await r.send({ method: 'GET', path: '/v1/admin/subscriptions', headers: w.as(ADMIN) }); await r.close();
  }

  // The routes, right and wrong.
  const { w } = world('routes'); [0, 1, 2].forEach((i) => w.add('subscription', { id: w.id('4', i), stripe_subscription_id: `sub_${i}_${w.hex}`, customer_id: pick([w.id('1', 1), null]), status: ['active', 'canceled', 'active'][i], stripe_customer_id: ['cus_1', null, 'cus_gone'][i], current_period_end: [null, '2026-05-05T05:05:05.123456Z', null][i], created_at: `2026-0${i + 1}-01T00:00:00Z` })); await r.open(w, CONFIG);
  const S = '/v1/shop/subscribe'; let ip = 1; const sub = (body: unknown, headers: Record<string, string> = {}): Step => ({ method: 'POST', path: S, body, headers: { ...w.signedIn(0), ...headers }, peer: '10.0.0.' + ip++ });
  for (const b of [undefined, '{', 'null', '[]', {}, { variantId: 5 }, { variantId: 'x' }, { variantId: w.id('c', 0).toUpperCase() }, { variantId: 'ffffffff-ffff-0fff-0fff-ffffffffffff' }]) await r.send(sub(b)); for (let i = 0; i < 8; i++) await r.send(sub({ variantId: w.id('c', i) }));
  await r.send(sub({ variantId: w.id('c', 0) }, { authorization: 'Bearer no' })); await r.send(sub({ variantId: w.id('c', 0) }, { authorization: '-' })); await r.send(sub({ variantId: w.id('c', 0) }, { 'content-type': 'text/plain' })); await r.send(sub({ variantId: 'x' }, { 'idempotency-key': '' })); await r.send(sub({ variantId: 'x' }, { 'idempotency-key': 'k'.repeat(201) }));
  await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a' })); await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a' })); await r.send(sub({ variantId: w.id('c', 1) }, { 'idempotency-key': 'a' })); await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a', ...w.signedIn(1) }));
  await r.sql(`UPDATE "order" SET metadata = '{"subscription": true}' WHERE idempotency_key = 'a' AND store_id = '${w.store}'`); await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a' })); await r.sql(`UPDATE "order" SET metadata = '{"subscription": true}' WHERE idempotency_key = 'a' AND store_id = '${w.store}'`); await r.sql(`UPDATE product_variant SET stripe_price_id = NULL WHERE id = '${w.id('c', 0)}'`); await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a' })); await r.sql(`UPDATE "order" SET metadata = NULL WHERE idempotency_key = 'a' AND store_id = '${w.store}'`); await r.send(sub({ variantId: w.id('c', 0) }, { 'idempotency-key': 'a' }));
  for (let i = 0; i < 12; i++) await r.send({ ...sub({ variantId: w.id('c', 2) }), peer: '10.1.0.1' });
  await r.together(Array.from({ length: 4 }, () => ({ method: 'POST', path: S, body: { variantId: w.id('c', 2) }, headers: { ...w.signedIn(0) } })));
  const P = '/v1/shop/account/billing-portal'; for (const h of [w.signedIn(0), w.signedIn(1), {}, { authorization: 'Bearer no' }] as Array<Record<string, string>>) await r.send({ method: 'POST', path: P, headers: h }); await r.sql(`UPDATE subscription SET customer_id = '${w.id('1', 0)}' WHERE id = '${w.id('4', 0)}'`); await r.send({ method: 'POST', path: P, headers: w.signedIn(0) }); await r.sql(`UPDATE subscription SET customer_id = '${w.id('1', 0)}' WHERE id = '${w.id('4', 2)}'`); await r.send({ method: 'POST', path: P, headers: w.signedIn(0) });
  for (const q of ['', '?status=active', '?status=', '?status=nope', '?status=a&status=b', `?customerId=${w.id('1', 0)}`, '?customerId=x', '?customerId=', '?page=2&pageSize=1', '?page=0', '?page=x', '?page=1.5', '?pageSize=101', '?pageSize=0', '?page=&pageSize=5', '?page=9007199254740991&pageSize=100', '?page=1&page=2', '?pageSize=x&page=y&customerId=z']) await r.send({ method: 'GET', path: '/v1/admin/subscriptions' + q, headers: w.as(pick([ADMIN, READER, LIMITED])) });
  await r.close();
  for (const [name, config] of [['off', { payments: { stripe: false } }], ['live without keys', { payments: { stripe: true }, stripe: { mode: 'live' } }]] as const) { const o = world(name); await r.open(o.w, config); await r.send({ method: 'POST', path: S, body: { variantId: o.w.id('c', 0) }, headers: o.w.signedIn(0) }); await r.send({ method: 'POST', path: P, headers: o.w.signedIn(0) }); await r.send(o.event('invoice.paid', { id: 'in_1', subscription: 'sub_x', subscription_details: { metadata: { storeId: o.w.store } } })); await r.close(); }

  // At once: one key many times makes one order, and one invoice delivered many times settles once.
  for (let k = 0; k < Math.ceil(N / 4); k++) {
    const o = world('at once ' + k), s = 'sub_' + o.w.hex; await r.open(o.w, CONFIG); await r.send({ method: 'POST', path: S, body: { variantId: o.w.id('c', 0) }, headers: { ...o.w.signedIn(0), 'idempotency-key': 'first' } });
    const inv = (e: string, i = 1, reason = 'subscription_create') => o.event('invoice.paid', { id: `in_${i}_${o.w.hex}`, subscription: s, customer: 'cus_1', payment_intent: `pi_${i}_${o.w.hex}`, billing_reason: reason, amount_paid: 1500, currency: 'usd', subscription_details: { metadata: { storeId: o.w.store, orderCode: '1001', customerId: o.w.id('1', 0) } }, lines: { data: [{ price: { id: 'price_0' }, period: { end: END } }] } }, { id: e + o.w.hex });
    await r.send(o.event('checkout.session.completed', { id: 'cs', subscription: s, customer: 'cus_1', metadata: { storeId: o.w.store, orderCode: '1001', customerId: o.w.id('1', 0) } }));
    await r.together(Array.from({ length: 4 }, () => inv('evt_same_'))); await r.together([0, 1, 2].map((i) => inv(`evt_${i}_`, 2, 'subscription_cycle'))); await r.close();
  }
  await r.end();
});
