/** Differential scenarios for internal/settlement. Named cases first, then random walks over one order. Run in the sandbox
 *  with FUZZ_SEED, FUZZ_N, FUZZ_OUT, DATABASE_URL (runtime role) and OWNER_DATABASE_URL (seeds and dumps). */
import { it, vi } from 'vitest';
import { writeFileSync } from 'node:fs';
vi.mock('../src/orders/order-edit-service.js', async (original) => ({ ...(await original<object>()), activatePreparedOrderEdit: async (tx: any, i: any) => (await import('./settlement-lib.js')).activatePreparedOrderEdit(tx, i) }));
vi.mock('../src/account-credit/service.js', async (original) => ({ ...(await original<object>()), redeemAfterSettlement: async (tx: any, i: any) => (await import('./settlement-lib.js')).redeemAfterSettlement(tx, i) }));
import { calculatePromotionStack } from '../src/money/promotion-stack.js';
import { buildOrderPricingSnapshot } from '../src/money/pricing-snapshot.js';
import { closePools } from '../src/db/client.js';
import { chance, done, int, pick, play, q, registerPolicies, reseed, rnd, type Scenario } from './settlement-lib.js';

const base = Number(process.env.FUZZ_SEED ?? 1);
const QUARANTINE = { vendure: { financialReconciliationV1: null } };
const PAST = '2024-03-05T06:07:08.000Z';
let n = 0;

interface World extends Scenario { id: (kind: string, i?: number) => string; order: string; customer: string }
interface Opts { state?: string; total?: number; metadata?: any; config?: any; variant?: any; lines?: any[]; customer?: boolean; more?: (w: World) => string[]; currency?: string; storeName?: string; order?: Record<string, unknown> }
/** One store with a product, one order, a webhook endpoint for everything, a registered phone and an owner. */
function world(name: string, o: Opts = {}): World {
  const hex = (base * 1e6 + n++).toString(16).padStart(12, '0');
  const id = (kind: string, i = 0) => `${kind.repeat(8)}-${String(i).padStart(4, '0')}-4000-8000-${hex}`;
  const w: World = { name, store: id('a'), seed: [], ops: [], id, order: id('b'), customer: id('c') };
  const ins = (table: string, row: Record<string, unknown>) => `INSERT INTO "${table}" (${Object.keys(row).map((k) => `"${k}"`).join(', ')}) VALUES (${Object.values(row).map((v) => Array.isArray(v) ? `ARRAY[${v.map(q).join(',')}]::text[]` : q(v)).join(', ')})`;
  const total = o.total ?? 1000, product = id('d'), admin = id('e');
  w.seed.push(ins('store', { id: w.store, slug: 'stl-' + hex, name: o.storeName ?? 'Shop & <Co>', currency: 'USD', config: o.config ?? {} }),
    ins('product', { id: product, store_id: w.store, slug: 'p', name: 'Widget', status: 'active' }),
    ins('admin_user', { id: admin, email: `owner-${hex}@example.com` }), ins('admin_user_store', { admin_user_id: admin, store_id: w.store, role: 'owner' }),
    `INSERT INTO "session" (id, admin_user_id, token_hash, expires_at) VALUES (${q(id('f'))}, ${q(admin)}, ${q('t-' + hex)}, now() + interval '1 day')`,
    ins('admin_device_token', { store_id: w.store, admin_user_id: admin, token: 'apns-' + hex, session_id: id('f') }),
    ins('admin_device_token', { store_id: w.store, admin_user_id: admin, token: 'live-' + hex, kind: 'live_activity', session_id: id('f'), topics: ['*'] }),
    ins('admin_device_token', { store_id: w.store, admin_user_id: admin, token: 'dead-' + hex }),
    ins('webhook_endpoint', { store_id: w.store, url: 'https://hooks.example.com', topics: ['*'], secret: 's' }),
    ins('webhook_endpoint', { store_id: w.store, url: 'https://paid.example.com', topics: ['order.paid'], secret: 's' }));
  if (o.customer) w.seed.push(ins('customer', { id: w.customer, store_id: w.store, email: 'buyer@example.com', first_name: ' Ann ', last_name: 'Lee', email_verified: true }));
  const variants = o.lines ?? [{ ...o.variant }];
  w.seed.push(ins('order', { id: w.order, store_id: w.store, code: 'C-1', state: o.state ?? 'PendingPayment', currency: o.currency ?? 'USD', subtotal: total, grand_total: total, metadata: o.metadata ?? null,
    customer_id: o.customer ? w.customer : null, created_at: PAST, ...(o.state && o.state !== 'PendingPayment' ? { placed_at: PAST } : {}), ...o.order }));
  variants.forEach((v, i) => {
    w.seed.push(ins('product_variant', { id: id('1', i), store_id: w.store, product_id: product, sku: `SKU-${i}`, name: v.name ?? `Widget - Size ${i} - Red`, price: total, fulfillment_type: v.type ?? 'license', app_key: v.app === undefined ? 'myapp' : v.app,
      license_seats: v.seats ?? 1, license_duration_days: v.days === undefined ? 30 : v.days, updates_duration_days: v.updates === undefined ? 365 : v.updates, metafields: v.metafields ?? {} }),
      ins('order_line', { id: id('2', i), store_id: w.store, order_id: w.order, variant_id: id('1', i), quantity: v.qty ?? 1, unit_price: total, line_subtotal: total, line_total: total, variant_sku: `SKU-${i}`, variant_name: v.name ?? `Widget - Size ${i} - Red`,
        metadata: v.line ?? null, cancelled_qty: v.removed ?? 0, edit_removed_qty: v.removed ?? 0 }));
  });
  w.seed.push(...(o.more?.(w) ?? []));
  return w;
}
const insert = (table: string, row: Record<string, unknown>) => `INSERT INTO ${table} (${Object.keys(row).join(', ')}) VALUES (${Object.values(row).map(q).join(', ')})`;
const pay = (w: World, ref: string | null, amount: number, x: any = {}) => ({ op: 'apply', lock: w.order, orderId: w.order, method: 'stripe', amount, result: { state: 'Settled', providerRef: ref, metadata: {} }, ...x });
const row = (w: World, x: any = {}) => ({ orderId: w.order, amount: 1000, method: 'stripe', providerRef: 'pi_1', state: 'Settled', currency: 'USD', ...x });
const issue = (w: World, x: any = {}) => ({ kind: 'license_issue', payload: { orderId: w.order, customerId: null, paidAt: PAST, ...x } });
const reconcile = (w: World, x: any = {}) => ({ kind: 'edit_reconcile', payload: { orderId: w.order, customerId: null, paidAt: PAST, ...x } });
const earn = (w: World, variant: string) => ({ kind: 'loyalty_earn', payload: { variant, orderId: w.order, paidAt: PAST } });
const notify = (w: World, variant: string, guestEmail: string | null = null, itemCount = 2) => ({ kind: 'notification', payload: { variant, orderId: w.order, guestEmail, itemCount } });
const paid = (w: World, x: any = {}) => ({ op: 'record', lock: w.order, kind: 'order_paid_transition', id: w.order, orderId: w.order, mutations: [{ type: 'order_paid', orderId: w.order, placedAt: PAST }], effects: [issue(w), earn(w, 'settle'), notify(w, 'settle')], ...x });
const record = (w: World, kind: string, id: string, x: any = {}) => ({ op: 'record', lock: w.order, kind, id, mutations: [], effects: [], ...x });
const contact = { contact: { email: ' Guest@Example.com ' } };
const sub = (w: World, x: any = {}) => insert('subscription', { store_id: w.store, order_id: w.order, stripe_subscription_id: 'sub_' + w.store, status: 'active', ...x });
const invoiceRow = (w: World, inv: string, ref: string, x: any = {}) => ({ type: 'invoice_payment_record', row: { orderId: w.order, stripeAccountId: 'acct', mode: 'test', stripeSubscriptionId: 'sub_' + w.store, invoiceId: inv, providerRef: ref, amount: 700, currency: 'USD', origin: 'live', state: 'Settled', billingReason: 'manual', ...x } });
const licence = (w: World, x: any = {}) => insert('license', { id: w.id('3'), store_id: w.store, order_id: w.order, order_line_id: w.id('2'), app_key: 'myapp', license_key: 'KEY-' + w.store, ...x });
const edit = (w: World, i: number, x: any = {}) => insert('order_edit', { id: w.id('4', i), store_id: w.store, order_id: w.order, before: {}, after: {}, ...x });

function named(): World[] {
  const out: World[] = [];
  const add = (name: string, o: Opts, ops: (w: World) => any[]) => { const w = world(name, o); w.ops = ops(w); out.push(w); };
  const twice = (x: any) => [x, { ...x }];
  const work = { op: 'work' };

  // ── one fact, many observations ──
  add('paid once, then replayed by both paths', { metadata: contact, variant: { metafields: { softwareAccount: true } } }, (w) => [...twice(pay(w, 'pi_1', 1000)), pay(w, 'pi_1', 1000, { result: { state: 'Pending', providerRef: 'pi_1' } }), work]);
  add('failed after settled', {}, (w) => [pay(w, 'pi_1', 1000), pay(w, 'pi_1', 1000, { result: { state: 'Failed', providerRef: 'pi_1', errorMessage: 'late' } })]);
  add('pending, failed, then settled', {}, (w) => ['Pending', 'Failed', 'Failed', 'Pending', 'Settled', 'Declined'].map((state) => pay(w, 'pi_1', 1000, { result: { state, providerRef: 'pi_1', metadata: { state }, errorMessage: state } })));
  add('authorized is not lost to pending', {}, (w) => ['Authorized', 'Pending', 'Authorized', 'Settled'].map((state) => pay(w, 'z1', 1000, { method: 'sezzle', result: { state, providerRef: 'z1', metadata: { gateway: { accountId: 'A', mode: 'test' } } } })));
  add('reference used for another amount', {}, (w) => [pay(w, 'pi_1', 400), pay(w, 'pi_1', 500)]);
  add('identity filled in later, conflict refused', {}, (w) => [pay(w, 'pi_1', 400), pay(w, 'pi_1', 400, { result: { state: 'Settled', providerRef: 'pi_1', metadata: { gateway: { accountId: 'A', mode: 'live' } } } }),
    pay(w, 'pi_1', 400, { result: { state: 'Settled', providerRef: 'pi_1', metadata: { gateway: { accountId: 'A', mode: 'test' } } } })]);
  add('one nmi id in two accounts is two payments', {}, (w) => ['A', 'B', 'A'].map((accountId) => pay(w, 'n1', 300, { method: 'nmi', result: { state: 'Settled', providerRef: 'n1', metadata: { gateway: { accountId, mode: 'test' } } } })));
  add('no reference: every answer is a payment', {}, (w) => twice(pay(w, null, 500, { method: 'manual' })));
  add('no amount means the total', {}, (w) => [pay(w, 'pi_1', undefined as any)]);
  add('missing order', {}, (w) => [{ ...pay(w, 'pi_1', 1), lock: undefined, orderId: w.id('b', 9) }]);
  add('paid transition without a lock set', {}, (w) => [paid(w, { lock: undefined })]);
  add('no lock set held', {}, (w) => [{ ...pay(w, 'pi_1', 1000), lock: undefined }]);
  // ── part payments, balances, late money ──
  add('two part payments, then too much', {}, (w) => [pay(w, 'pi_1', 400), pay(w, 'pi_2', 600), pay(w, 'pi_3', 1)]);
  add('duplicate capture does not count', { more: (w) => [insert('payment', { store_id: w.store, order_id: w.order, amount: 1000, method: 'stripe', state: 'Settled', provider_ref: 'dup', metadata: { duplicate: true } })] }, (w) => [{ op: 'due_amount', orderId: w.order, grandTotal: 1000 }, pay(w, 'pi_1', 400), pay(w, 'pi_2', 600)]);
  for (const state of ['Cancelled', 'Refunded'] as const) add(`money on a ${state} order`, { state, config: state === 'Refunded' ? { notifications: { operatorEmail: [' ops@example.com', 'ops@example.com', 'x', 'two@example.com'] }, storefrontUrl: 'https://shop.example.org' } : {} }, (w) => [...twice(pay(w, 'pi_1', 1000)), pay(w, null, 5, { method: 'manual' })]);
  add('edit balance: paid by link, then by edits', { state: 'Paid', total: 1500, metadata: { loyalty: {} }, more: (w) => [insert('payment', { store_id: w.store, order_id: w.order, amount: 1000, method: 'stripe', state: 'Settled', provider_ref: 'pi_0' })] }, (w) => [
    pay(w, 'pi_1', 200), pay(w, 'pi_2', 300), { op: 'sql', sql: `UPDATE "order" SET grand_total = 2000 WHERE id = ${q(w.order)}` }, pay(w, 'pi_3', 500, { editId: w.id('4') }), ...twice(pay(w, 'pi_3', 500, { editId: w.id('4') })),
    { op: 'sql', sql: `UPDATE "order" SET grand_total = 2500, state = 'PartiallyRefunded' WHERE id = ${q(w.order)}` }, pay(w, 'pi_4', 600)]);
  add('amount due with edit refunds and stages (#485)', { state: 'Paid', more: (w) => [
    insert('payment', { id: w.id('5'), store_id: w.store, order_id: w.order, amount: 1000, method: 'stripe', state: 'Settled', provider_ref: 'pi_0' }),
    ...[['Settled', { source: 'order_edit' }], ['Pending', { source: 'order_edit' }], ['Failed', { source: 'order_edit' }], ['Settled', { source: 'return' }], ['Settled', null], ['Settled', { source: 'order_edit' }], ['Settled', { source: 'order_edit' }]]
      .map(([state, metadata], i) => insert('refund', { id: w.id('6', i), store_id: w.store, order_id: w.order, payment_id: w.id('5'), amount: 10 ** 0 * (i + 1) * 10, state, metadata })),
    edit(w, 0, { settlement: { phase: 'awaiting_refund', refundId: w.id('6', 5) } }), edit(w, 1, { settlement: { phase: 'activated', refundId: w.id('6', 6) } }), edit(w, 2, { settlement: { refundId: w.id('6', 0) } })] },
    (w) => [{ op: 'due_amount', orderId: w.order, grandTotal: 1000 }, { op: 'sql', sql: `UPDATE order_edit SET settlement = settlement || '{"phase":"activated"}' WHERE id = ${q(w.id('4'))}` }, { op: 'due_amount', orderId: w.order, grandTotal: 1000 }]);
  add('unresolved attempts', { more: (w) => ['unknown', 'open'].map((status, i) => insert('payment_attempt', { store_id: w.store, order_id: w.order, operation: 'intent', method: 'stripe', account_id: 'a', mode: 'test', amount: 1, currency: 'USD', idempotency_key: 'k' + i, fingerprint: 'f', status })) }, (w) => [{ op: 'due_amount', orderId: w.order, grandTotal: 5 }]);
  // ── staged edits ──
  const attempt = (w: World, x: any = {}) => insert('payment_attempt', { id: w.id('7'), store_id: w.store, order_id: w.order, operation: 'intent', method: 'stripe', account_id: 'A', mode: 'test', amount: 300, currency: 'USD', idempotency_key: 'key', fingerprint: 'f', status: 'settled', provider_ref: 'pi_e', ...x });
  const staged = (activate: any): Opts => ({ state: 'Paid', metadata: { activate }, more: (w) => [edit(w, 0, { settlement: { phase: 'awaiting_tender', type: 'charge', status: 'x', paymentAttemptId: w.id('7') } }), attempt(w)] });
  add('staged edit goes live with its payment', staged('ok'), (w) => [pay(w, 'pi_e', 300, { attemptId: w.id('7') }), pay(w, 'pi_e', 300)]);
  add('staged edit not ready keeps the money', staged(null), (w) => [pay(w, 'pi_e', 300, { attemptId: w.id('7') }), { op: 'sql', sql: `UPDATE "order" SET metadata = '{"activate":"ok"}' WHERE id = ${q(w.order)}` }, pay(w, 'pi_e', 300)]);
  add('failing activation undoes all', staged('fail'), (w) => [pay(w, 'pi_e', 300)]);
  for (const [name, a, p, match] of [['recovered', {}, {}, {}], ['by key', {}, {}, { idempotencyKey: 'key', providerRef: 'pi_e', method: 'stripe' }], ['other key', {}, {}, { idempotencyKey: 'nope' }], ['other amount', { amount: 299 }, {}, {}], ['nmi account differs', { method: 'nmi', provider_ref: 'n' }, { method: 'nmi', provider_ref: 'n', gateway_account: 'B', gateway_mode: 'test' }, {}],
    ['nmi account agrees', { method: 'nmi', provider_ref: 'n' }, { method: 'nmi', provider_ref: 'n', gateway_account: 'A', gateway_mode: 'test' }, {}], ['a refund attempt', { operation: 'refund' }, {}, {}], ['unsettled', {}, { state: 'Pending' }, {}]] as const)
    add('staged edit recovery: ' + name, { state: 'Paid', metadata: { activate: 'ok' }, more: (w) => [edit(w, 0, { settlement: { phase: 'awaiting_tender', paymentAttemptId: w.id('7') } }), attempt(w, a), insert('payment', { id: w.id('5'), store_id: w.store, order_id: w.order, amount: 300, currency: 'USD', method: 'stripe', state: 'Settled', provider_ref: 'pi_e', ...p })] }, (w) => [{ op: 'retry_edit', orderId: w.order, match }]);
  // ── quarantined imports ──
  add('unreconciled import: money recorded, nothing follows', { metadata: { ...QUARANTINE, ...contact } }, (w) => [...twice(pay(w, 'pi_1', 1000)), pay(w, 'pi_2', 10, { result: { state: 'Pending', providerRef: 'pi_2' } }), paid(w, { mutations: [{ type: 'payment_insert', rows: [row(w, { providerRef: 'pi_3' })] }, { type: 'order_paid', orderId: w.order, placedAt: PAST }] }), work,
    record(w, 'order_purge', w.order, { mutations: [{ type: 'order_purge', orderId: w.order }] })]);
  add('queued effects stop when the import marker appears', { state: 'Paid', more: (w) => [licence(w), sub(w, { license_id: w.id('3') })] }, (w) => [
    paid(w, { mutations: [], deferred: true }), record(w, 'stripe_invoice_paid', 'in_1', { class: 'renewal', effects: [{ kind: 'license_extend', payload: { stripeSubscriptionId: 'sub_' + w.store, invoiceId: 'in_1' } }], deferred: true }),
    record(w, 'order_refunded', w.order, { orderId: w.order, effects: [{ kind: 'entitlement_reversal', payload: { orderId: w.order, reason: 'full_refund' } }], deferred: true }), { op: 'sql', sql: `UPDATE "order" SET metadata = ${q(QUARANTINE)} WHERE id = ${q(w.order)}` }, work, { op: 'attention' }]);
  // ── the operation table ──
  add('refused pairs', {}, (w) => [record(w, 'duplicate_capture_recorded', 'x', { effects: [issue(w)] }), record(w, 'payment_mode_corrected', 'x', { mutations: [{ type: 'order_paid', orderId: w.order, placedAt: PAST }] }), record(w, 'stripe_invoice_paid', 'x'), record(w, 'stripe_invoice_paid', 'x', { class: 'renewal', effects: [issue(w)] }),
    record(w, 'historical_import', 'x', { effects: [notify(w, 'settle')] }), record(w, 'synthetic_seed', 'x', { effects: [issue(w)] }), record(w, 'operator_resolution', 'x', { class: 'renewal' }), record(w, 'payment_settled', 'x', { decision: { targetKind: 'payment_settled', targetId: 'x', action: 'apply', actor: 'a', reason: 'r' } })]);
  add('paid transition twice; not from a final state', {}, (w) => [...twice(paid(w)), record(w, 'operator_resolution', 'x:y:z', { class: 'first_cycle', decision: { targetKind: 'order_paid_transition', targetId: w.order, action: 'apply', actor: 'a', reason: 'r' }, mutations: [{ type: 'order_paid', orderId: w.order, placedAt: PAST }] })]);
  add('a replay that would hide an unpaid order', { more: (w) => [insert('settlement_operation', { store_id: w.store, operation_kind: 'order_paid_transition', operation_id: w.order })] }, (w) => [paid(w), record(w, 'admin_draft_create', 'd'), record(w, 'admin_draft_create', 'd', { mutations: [{ type: 'order_insert', rows: [{ id: w.id('b', 5), code: 'D', state: 'PendingPayment' }] }] })]);
  add('orders created: draft, import, seed', {}, (w) => [record(w, 'admin_draft_create', w.id('b', 1), { mutations: [{ type: 'order_insert', rows: [{ id: w.id('b', 1), code: 'D-1', state: 'PendingPayment', currency: 'USD', grandTotal: 5, metadata: { a: 1 } }] }] }),
    record(w, 'order_paid_transition', w.id('b', 2), { mutations: [{ type: 'order_insert', rows: [{ id: w.id('b', 2), code: 'D-2', state: 'Paid', currency: 'USD', placedAt: PAST }] }, { type: 'payment_insert', rows: [row(w, { orderId: w.id('b', 2), method: 'manual', providerRef: null })] }] }),
    record(w, 'historical_import', 'h', { mutations: [{ type: 'payment_insert', rows: [row(w), row(w), row(w, { providerRef: 'pi_2', state: 'Declined' })] }] }), record(w, 'synthetic_seed', w.id('b', 3), { mutations: [{ type: 'order_insert', rows: [{ id: w.id('b', 3), code: 'D-3', state: 'Refunded', currency: 'EUR' }] }] })]);
  add('duplicate capture recorded once; a taken reference is no fact', {}, (w) => [...twice(record(w, 'duplicate_capture_recorded', w.id('5'), { mutations: [{ type: 'payment_insert', rows: [row(w, { id: w.id('5'), metadata: { duplicate: true } })] }] })), record(w, 'duplicate_capture_recorded', w.id('5', 1), { mutations: [{ type: 'payment_insert', rows: [row(w, { id: w.id('5', 1) })] }] })]);
  add('payment progress, kept fields and settled guard', { more: (w) => [insert('payment', { id: w.id('5'), store_id: w.store, order_id: w.order, amount: 5, method: 'nmi', state: 'Pending', metadata: { old: 1 }, error_message: 'old' })] }, (w) => ['Authorized', 'Settled', 'Failed'].flatMap((state, i) => [
    record(w, i ? 'payment_settled' : 'payment_state_progress', w.id('5'), { mutations: [{ type: 'payment_state', paymentId: w.id('5'), next: i ? { state, metadata: { i }, errorMessage: null } : { state } }] })]).concat([
    record(w, 'payment_mode_corrected', w.id('5'), { mutations: [{ type: 'payment_gateway_identity', paymentId: w.id('5'), gatewayMode: 'test' }] }), record(w, 'payment_mode_corrected', w.id('5'), { mutations: [{ type: 'payment_gateway_identity', paymentId: w.id('5'), gatewayMode: 'live', gatewayAccount: 'A' }] }),
    record(w, 'payment_state_progress', w.id('5'), { mutations: [{ type: 'payment_state', paymentId: w.id('5'), next: { state: 'Failed', metadata: { late: 1 } } }] })]));
  add('progress by reference', {}, (w) => ['Pending', 'Settled'].map((state) => record(w, 'payment_state_progress', 'ignored', { mutations: [{ type: 'payment_insert', rows: [row(w, { state })] }] })));
  add('purge keeps the evidence and cancels effects', { more: (w) => [insert('payment', { store_id: w.store, order_id: w.order, amount: 100, method: 'stripe', state: 'Settled', provider_ref: 'pi_p' })] }, (w) => [paid(w, { deferred: true }), record(w, 'dispute_opened', 'stripe_dispute:dp', { orderId: w.order, effects: [{ kind: 'entitlement_reversal', payload: { orderId: w.order, reason: 'chargeback' } }], deferred: true }),
    { op: 'sql', sql: `DELETE FROM order_line WHERE order_id = ${q(w.order)}` }, ...twice(record(w, 'order_purge', w.order, { mutations: [{ type: 'order_purge', orderId: w.order }] })), work, { op: 'attention' }]);
  add('purge with lines still there fails whole', {}, (w) => [record(w, 'order_purge', w.order, { mutations: [{ type: 'order_purge', orderId: w.order }] })]);
  // ── subscription invoices ──
  for (const reason of ['subscription_create', 'subscription_cycle', 'subscription_update', 'subscription_threshold', 'manual', 'upcoming', 'automatic_pending_invoice_item_invoice', 'subscription', 'quote_accept', null])
    add(`classify ${reason}`, {}, () => [[false, false, undefined], [true, false, undefined], [false, true, undefined], [false, false, 'unresolved'], [true, true, 'initial'], [false, false, 'not_initial']].map(([linked, prior, answer]) => ({ op: 'classify', reason, linked, prior, answer })));
  const link = (w: World, inv: string) => ({ link: { operationKind: 'stripe_invoice_paid', operationId: inv, stripeSubscriptionId: 'sub_' + w.store } });
  const provider = { account: 'acct', mode: 'test', ref: 'pi_i' };
  const first = (w: World, x: any = {}) => record(w, 'stripe_invoice_paid', 'in_1', { class: 'first_cycle', provider, orderId: w.order, mutations: [{ type: 'payment_insert', rows: [row(w, { providerRef: 'pi_i' })] }, { type: 'order_paid', orderId: w.order, placedAt: PAST }], effects: [issue(w, link(w, 'in_1')), earn(w, 'settle'), notify(w, 'settle')], ...x });
  const renew = (w: World, inv: string, x: any = {}) => record(w, 'stripe_invoice_paid', inv, { class: 'renewal', mutations: [{ type: 'payment_insert', rows: [row(w, { providerRef: 'pi_' + inv })] }], effects: [{ kind: 'license_extend', payload: { stripeSubscriptionId: 'sub_' + w.store, invoiceId: inv } }], ...x });
  add('first invoice, renewals, contradiction', { more: (w) => [sub(w)] }, (w) => [first(w), { ...first(w), class: 'renewal', mutations: [], effects: [] }, renew(w, 'in_2', { deferred: true }), ...twice(renew(w, 'in_3', { deferred: true })), work]);
  add('first invoice settles a waiting payment', { more: (w) => [sub(w), insert('payment', { id: w.id('5'), store_id: w.store, order_id: w.order, amount: 1000, method: 'stripe', state: 'Pending', provider_ref: 'pi_i', error_message: 'wait' })] }, (w) => [first(w)]);
  add('first invoice on a paid order links only', { state: 'Paid', more: (w) => [sub(w), licence(w)] }, (w) => [first(w, { mutations: [], effects: [issue(w, { ...link(w, 'in_1'), issue: false }), reconcile(w)] })]);
  add('link only, no licence', { state: 'Paid', more: (w) => [sub(w)] }, (w) => [first(w, { mutations: [], effects: [issue(w, { ...link(w, 'in_1'), issue: false })] })]);
  add('renewal before the licence waits, then gives up', { more: (w) => [sub(w)] }, (w) => [renew(w, 'in_2', { deferred: true }), work, { op: 'due' }, work, { op: 'sql', sql: `UPDATE order_pending_effect SET first_failed_at = now() - interval '73 hours', next_attempt_at = now() - interval '1 second' WHERE store_id = ${q(w.store)}` }, work, { op: 'attention' }]);
  add('renewal of a revoked, long-lived licence without an order', { more: (w) => [insert('license', { id: w.id('3'), store_id: w.store, app_key: 'myapp', license_key: 'K' + w.store, status: 'revoked', expires_at: '2020-01-01T00:00:00Z' }), sub(w, { order_id: null, license_id: w.id('3') })] },
    (w) => [record(w, 'stripe_invoice_paid', 'in_2', { class: 'renewal', mutations: [invoiceRow(w, 'in_2', 'pi_o', { orderId: null })], effects: [{ kind: 'license_extend', payload: { stripeSubscriptionId: 'sub_' + w.store, invoiceId: 'in_2', noOrder: true } }], deferred: true }), work]);
  add('invoice money: held, repeated, reference already a payment', {}, (w) => [record(w, 'stripe_invoice_paid', 'in_a', { class: 'adjustment', mutations: [invoiceRow(w, 'in_a', 'pi_a')], effects: [{ kind: 'admin_review', payload: { reason: 'look' } }] }), record(w, 'stripe_invoice_paid', 'in_b', { class: 'unresolved', disposition: 'unresolved', mutations: [invoiceRow(w, 'in_a', 'pi_b')], effects: [{ kind: 'admin_review', payload: {} }] }),
    pay(w, 'pi_c', 10), record(w, 'stripe_invoice_paid', 'in_c', { class: 'adjustment', mutations: [invoiceRow(w, 'in_c', 'pi_c')] }), { op: 'attention' }, { op: 'requeue', kind: 'admin_review' }]);
  const decide = (w: World, id: string, action: string, x: any = {}) => record(w, 'operator_resolution', 'stripe_invoice_paid:in_h:' + id, { class: 'renewal', decision: { targetKind: 'stripe_invoice_paid', targetId: 'in_h', action, actor: 'boss@example.com', reason: 'checked' }, ...x });
  add('operator decisions', { more: (w) => [licence(w), sub(w, { license_id: w.id('3') })] }, (w) => { const fx = { deferred: true, effects: [{ kind: 'license_extend', payload: { stripeSubscriptionId: 'sub_' + w.store, invoiceId: 'in_h' } }] };
    return [decide(w, 'r', 'apply', fx), record(w, 'stripe_invoice_paid', 'in_h', { class: 'unresolved', effects: [{ kind: 'admin_review', payload: { reason: 'held' } }] }), decide(w, 'r0', 'skip'), decide(w, 'r0', 'skip', fx), { op: 'attention' }, ...twice(decide(w, 'r1', 'apply', fx)), decide(w, 'r2', 'apply', fx), { op: 'attention' }, work]; });
  // ── licences ──
  add('licences per line: seats, terms, kinds, metafields', { customer: true, lines: [{ qty: 2, seats: 3, days: null, metafields: { tier: 'pro', big: 1.5 } }, { type: 'physical' }, { type: 'digital_download', updates: null }, { app: null }, { type: 'update_pass', qty: 3, removed: 1 }, { qty: 1, removed: 1 }, { app: 'pooled', seats: 5 }] }, (w) => [paid(w, { effects: [issue(w, { customerId: w.customer })] }), record(w, 'payment_settled', 'again', { effects: [reconcile(w)] })]);
  add('reservations and the accepted credit that no longer proves', { metadata: { hooks: { beta: { transition: 'throw' } } }, more: (w) => [
    insert('order_reservation', { id: w.id('8'), store_id: w.store, order_id: w.order, kind: 'credit', owner_key: 'o' }), insert('promotion', { id: w.id('9'), store_id: w.store, code: 'ACC', type: 'account_credit', value: 0 }),
    insert('account_credit', { id: w.id('9', 1), store_id: w.store, promotion_id: w.id('9'), currency: 'USD', email_normalized: 'a@example.com', issuance_key: 'k', initial_amount: 5000, balance: 5000 }),
    insert('account_credit_transaction', { id: w.id('9', 2), store_id: w.store, account_credit_id: w.id('9', 1), kind: 'RESERVE', status: 'PENDING', amount: 700, delta: 0, idempotency_key: 'hold:1', order_id: w.order, order_code: 'C-1' })] }, (w) => [pay(w, 'pi_0', 100), pay(w, 'pi_1', 900)]);
  add('credit held with a broken snapshot', { order: { pricing_snapshot: { version: 1, junk: true } }, more: (w) => [insert('order_reservation', { id: w.id('8'), store_id: w.store, order_id: w.order, kind: 'credit', owner_key: 'o' }), insert('promotion', { id: w.id('9'), store_id: w.store, code: 'ACC', type: 'account_credit', value: 0 }),
    insert('account_credit', { id: w.id('9', 1), store_id: w.store, promotion_id: w.id('9'), currency: 'USD', email_normalized: 'a@example.com', issuance_key: 'k', initial_amount: 5000, balance: 5000 }),
    insert('account_credit_transaction', { id: w.id('9', 2), store_id: w.store, account_credit_id: w.id('9', 1), kind: 'RESERVE', status: 'PENDING', amount: 700, delta: 0, idempotency_key: 'hold:1', order_id: w.order, order_code: 'C-1' })] }, (w) => [paid(w), pay(w, 'pi_x', 5)]);
  for (const [name, metadata, sold] of [['posts', {}, 0], ['cannot post', { credit: 'unavailable' }, 0], ['points count toward the proof', { loyalty: { pointsDiscount: 5 } }, 0], ['a line changed since', {}, 1]] as const) add('accepted credit ' + name, { total: 500, lines: [{ qty: 2 }, { qty: 1 }], metadata, order: {}, more: (w) => {
    const input: any = { lines: [0, 1].map((i) => ({ key: 'l' + i, quantity: 2 - i, placedQuantity: 2 - i, unitListPrice: 500, priceIncludesTax: false, taxRateBps: 0 })), couponCodes: ['ACC'], phase: 'PaymentSettled', currency: 'USD', pricesIncludeTax: false, shipping: 0, shippingTaxRateBps: 0, shippingIncludesTax: false, couponContext: { activeVerifications: [] },
      promotions: [{ id: w.id('9'), code: 'ACC', kind: 'account_credit', scope: 'order', value: 0, priority: 0, sequence: 0, freeShipping: false, conditions: null, credit: { accountId: w.id('9', 1), availableCents: 700 } }] };
    const result = calculatePromotionStack(input), snap = buildOrderPricingSnapshot(input, result, new Map([['l0', w.id('2')], ['l1', w.id('2', 1)]])), t = snap.totals;
    return [`UPDATE "order" SET subtotal = ${t.subtotal}, discount_total = ${t.discountTotal}, shipping_total = ${t.shippingTotal}, tax_total = ${t.taxTotal}, grand_total = ${t.grandTotal}, pricing_snapshot = ${q(snap)} WHERE id = ${q(w.order)}`,
      ...(sold ? [`UPDATE order_line SET quantity = 1 WHERE id = ${q(w.id('2'))}`] : []), insert('promotion', { id: w.id('9'), store_id: w.store, code: 'ACC', type: 'account_credit', value: 0 }),
      insert('account_credit', { id: w.id('9', 1), store_id: w.store, promotion_id: w.id('9'), currency: 'USD', email_normalized: 'a@example.com', issuance_key: 'k', initial_amount: 5000, balance: 5000 }),
      insert('account_credit_transaction', { id: w.id('9', 2), store_id: w.store, account_credit_id: w.id('9', 1), kind: 'RESERVE', status: 'PENDING', amount: 700, delta: 0, idempotency_key: 'hold:1', order_id: w.order, order_code: 'C-1' })];
  } }, (w) => [paid(w)]);
  add('refunded or cancelled before the effects ran', {}, (w) => [paid(w, { deferred: true }), { op: 'sql', sql: `UPDATE "order" SET state = 'Refunded' WHERE id = ${q(w.order)}` }, work, { op: 'attention' }, { op: 'requeue', kind: 'license_issue' }, { op: 'sql', sql: `UPDATE "order" SET state = 'Paid' WHERE id = ${q(w.order)}` }, work]);
  for (const [name, hooks] of Object.entries({ refuse: { alpha: { issue: 'refuse' } }, 'second refuses': { alpha: { issue: 'patch' }, beta: { issue: 'refuse' } }, throws: { alpha: { issue: 'throw' } }, 'sql error': { beta: { issue: 'sql' } }, patches: { alpha: { issue: 'patch' }, beta: { issue: 'patch' } }, 'patches collide': { alpha: { issue: 'patch_same' }, beta: { issue: 'patch_same' } }, 'invoice terminal': { beta: { invoice: 'terminal' } }, 'invoice throws': { alpha: { invoice: 'throw' } } }))
    add('issuance: ' + name, { metadata: { hooks }, more: (w) => [sub(w)] }, (w) => [first(w, { deferred: true }), work, { op: 'due' }, work, { op: 'attention' }, renew(w, 'in_9', { deferred: true }), work]);
  add('a policy that never answers ends with a person', { state: 'Paid', metadata: { hooks: { alpha: { issue: 'throw' } } } }, (w) => [paid(w, { mutations: [], effects: [issue(w)], deferred: true }), ...Array.from({ length: 8 }, () => [work, { op: 'due' }]).flat(), { op: 'attention' }]);
  for (const reversal of [undefined, 'throw'] as const) add('reversal ' + reversal, { state: 'Refunded', metadata: { hooks: { beta: { reversal } } } }, (w) => [...twice(record(w, 'order_refunded', w.order, { orderId: w.order, effects: [{ kind: 'entitlement_reversal', payload: { orderId: w.order, reason: 'full_refund' } }], deferred: true })), work, { op: 'attention' }]);
  // ── edits and who made them ──
  const people = (w: World) => [insert('admin_user', { email: 'agent-' + w.store + '@example.com', kind: 'agent' }), insert('admin_user', { id: w.id('e', 1), email: 'human-' + w.store + '@example.com' })];
  for (const [name, actor, x, editRow] of [['agent', '', { actorKind: 'agent' }, true], ['human', '', { actorKind: 'human' }, true], ['old, by an agent', 'agent', {}, true], ['old, by a person', 'human', {}, true], ['old, by nobody', null, {}, true], ['old, by a stranger', 'stranger', {}, true], ['old, edit gone', '', {}, false]] as const)
    add('edit by ' + name, { state: 'Paid', total: 0, lines: [{}, { qty: 1, removed: 1 }], more: (w) => [...people(w), licence(w, { order_line_id: w.id('2', 1), id: w.id('3', 1) }), insert('license_activation', { store_id: w.store, license_id: w.id('3', 1), app_key: 'myapp', device_id_hash: 'd' }), ...(editRow ? [edit(w, 0, { actor: actor ? ` ${actor}-${w.store}@Example.com ` : actor === '' ? 'x' : null })] : [])] },
      (w) => [record(w, 'order_edit_balance_settled', w.id('4'), { orderId: w.order, effects: [reconcile(w, x)] }), { op: 'attention' }, { op: 'requeue', kind: 'edit_reconcile' }, work, ...twice({ op: 'approve', kind: 'edit_reconcile', admin: w.id('e', 1) }), { op: 'attention' }]);
  add('edit operation that is not an edit id', { state: 'Paid', total: 0 }, (w) => [record(w, 'order_edit_balance_settled', 'not-an-id', { orderId: w.order, effects: [reconcile(w)] })]);
  add('approval waits for the balance', { state: 'Paid', total: 500, more: (w) => [insert('admin_user', { id: w.id('e', 1), email: 'h' + w.store + '@example.com' }), edit(w, 0, { actor: 'x' })] }, (w) => [record(w, 'order_edit_balance_settled', w.id('4'), { orderId: w.order, effects: [reconcile(w, { actorKind: 'agent' })] }), { op: 'approve', kind: 'edit_reconcile', admin: w.id('e', 1) }, { op: 'approve', kind: 'edit_reconcile', admin: w.id('e', 1) }, pay(w, 'pi_1', 500), { op: 'due' }, work, { op: 'attention' }]);
  add('approval of what is not held', { state: 'Paid', total: 0 }, (w) => [{ op: 'approve', kind: 'edit_reconcile', admin: w.id('e', 1), missing: w.id('6', 7) }, paid(w, { mutations: [], effects: [issue(w)] }), { op: 'approve', kind: 'license_issue', admin: w.id('e', 1) }, record(w, 'payment_settled', 'x', { effects: [reconcile(w)] }), { op: 'approve', kind: 'edit_reconcile', admin: w.id('e', 1) }]);
  // ── accounts and messages ──
  const address = { fullName: ' Zoë "Z" O’Neil ', company: 'A&B', line1: '1 <Main> St', line2: '', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US', phone: '+1 555' };
  const soft = { metafields: { softwareAccount: true } };
  const themed = { storefrontUrl: ' https://www.shop.example.org/ ', emailFrom: 'Shop <hi@shop.example.org>', emailTheme: { fontFamily: 'Georgia, serif', logoUrl: 'https://cdn.example.org/l.png?a=1&b=2', footerText: 'Foot & Co', colors: { button: '#abc', text: 'red', surface: ' #112233 ' } } };
  add('guest gets an account, licences follow', { metadata: contact, variant: soft, config: themed }, (w) => [pay(w, 'pi_1', 1000)]);
  add('known address: order joins that account', { metadata: { contact: { email: 'BUYER@example.com' } }, variant: soft, storeName: 'One\nTwo', more: (w) => [insert('customer', { id: w.customer, store_id: w.store, email: 'buyer@example.com', first_name: 'Ann' })] }, (w) => [pay(w, 'pi_1', 1000)]);
  add('an owned licence keeps its owner', { metadata: contact, variant: { ...soft, qty: 2 }, more: (w) => [insert('customer', { id: w.customer, store_id: w.store, email: 'friend@example.com' }), licence(w, { customer_id: w.customer })] }, (w) => [pay(w, 'pi_1', 1000)]);
  add('full order e-mail', { customer: true, config: themed, metadata: { contact: { email: 'other@example.com' } }, order: { subtotal: 123456, discount_total: 1000, shipping_total: 500, tax_total: 99, grand_total: 123000, shipping_method_name: 'Air & <Sea>', shipping_address: address, billing_address: { fullName: 'Bill', city: 'Rome' }, placed_at: null },
    lines: [{ type: 'physical', app: 'one', name: 'Red - Large', line: { backorder: true, shipLabel: ' Ships <May> ' } }, { type: 'physical', app: 'One ', name: 'WIDGET - Blue', qty: 3 }, { type: 'physical', app: 'one', name: 'Widget', qty: 2, removed: 2, line: { backorder: true } }] }, (w) => [
    { op: 'sql', sql: `UPDATE "order" SET coupon_codes = '{SAVE&,"TWO"}' WHERE id = ${q(w.order)}` }, pay(w, 'ch_1', 23000, { method: 'nmi', result: { state: 'Settled', providerRef: 'ch_1', metadata: { card: { brand: 'visa', last4: '4242' } } } }), pay(w, 'z', 100000, { method: 'sezzle' })]);
  add('checkout notification for a customer', { customer: true, config: themed, order: { shipping_address: address, grand_total: 0, subtotal: 1000, discount_total: 1000 }, lines: [{ app: 'one', ...soft }] }, (w) => [paid(w, { effects: [issue(w), earn(w, 'checkout'), notify(w, 'checkout', 'ignored@example.com', 3)] })]);
  for (const [name, email] of [['guest', 'Guest@Example.com'], ['nobody', null]] as const) add('checkout notification for ' + name, { metadata: contact, variant: soft, order: { shipping_address: { city: 'Rome' } } }, (w) => [paid(w, { effects: [notify(w, 'checkout', email)] })]);
  for (const [currency, total] of [['EUR', 1234567], ['JPY', 1050], ['KWD', 12345], ['CHF', 100], ['XAF', 99950], ['cad', 5]] as const) add('money in ' + currency, { currency, total, metadata: contact, lines: [{ type: 'physical' }] }, (w) => [pay(w, 'pi_1', total)]);
  add('no such currency: the payment stays, the message fails until a person looks (#493)', { currency: 'EURO', metadata: contact }, (w) => [pay(w, 'pi_1', 1000), ...Array.from({ length: 8 }, () => [{ op: 'due' }, work]).flat(), { op: 'attention' }]);
  add('policies that collide: the payment stays, the licence waits (#493)', { metadata: { hooks: { alpha: { issue: 'patch_same' }, beta: { issue: 'patch_same' } } } }, (w) => [...twice(pay(w, 'pi_1', 1000)), { op: 'due' }, work, { op: 'sql', sql: `UPDATE "order" SET metadata = '{}' WHERE id = ${q(w.order)}` }, { op: 'due' }, work]);
  // Two behaviours reported as defects and kept as they are.
  add('a removed line still says ships later', { metadata: contact, lines: [{ type: 'physical' }, { type: 'physical', removed: 1, line: { backorder: true } }] }, (w) => [pay(w, 'pi_1', 1000)]);
  add('checkout e-mail ignores the store identity', { metadata: contact, config: themed, lines: [{ type: 'physical', app: null }] }, (w) => [paid(w, { effects: [notify(w, 'checkout', 'g@example.com')] })]);
  add('address without a mailbox', { metadata: { contact: { email: 'nobody' } } }, (w) => [pay(w, 'pi_1', 1000)]);
  return out;
}

/** Random provider answers, records and effect runs on one order, in any order and any number of times. */
function walk(i: number): World {
  const hooks = chance(0.4) ? { alpha: { issue: pick(['patch', 'refuse', 'throw', undefined]), invoice: pick(['terminal', undefined]), transition: pick(['throw', undefined]) }, beta: { issue: pick(['patch', 'patch_same', undefined]), transition: pick(['throw', undefined]) } } : undefined;
  const total = pick([1000, 1000, 1500, 0]);
  const w = world('walk ' + i, { state: pick(['PendingPayment', 'PendingPayment', 'PendingPayment', 'Paid', 'PartiallyRefunded', 'Cancelled', 'Refunded']), total, customer: chance(0.4), metadata: { ...contact, ...(hooks ? { hooks } : {}), ...(chance(0.1) ? QUARANTINE : {}), ...(chance(0.3) ? { activate: pick(['ok', 'fail']) } : {}) },
    lines: Array.from({ length: int(1, 3) }, () => ({ type: pick(['license', 'license', 'physical']), qty: int(1, 2), ...(chance(0.3) ? { metafields: { softwareAccount: true } } : {}) })),
    more: (x) => [...(chance(0.5) ? [insert('order_reservation', { id: x.id('8'), store_id: x.store, order_id: x.order, kind: 'credit', owner_key: 'o' })] : []), ...(chance(0.4) ? [sub(x)] : []), ...(chance(0.15) ? [edit(x, 0, { settlement: { phase: pick(['prepared', 'awaiting_tender', 'activated']) } })] : [])] });
  const refs = ['pi_1', 'pi_2', 'pi_3'], amounts = new Map(refs.map((r) => [r, pick([400, 500, 600, 1000, 1500])]));
  for (let k = int(3, 9); k > 0; k--) {
    const ref = pick(refs), r = rnd(), deferred = chance(0.5);
    if (r < 0.5) w.ops.push(pay(w, ref, amounts.get(ref)!, { method: 'stripe', result: { state: pick(['Settled', 'Settled', 'Settled', 'Pending', 'Failed', 'Authorized', 'Declined']), providerRef: ref, metadata: pick([{}, null, { gateway: { accountId: 'A', mode: 'test' } }]) }, ...(chance(0.2) ? { editId: w.id('4') } : {}) }));
    else if (r < 0.6) w.ops.push(paid(w, { deferred }));
    else if (r < 0.68) w.ops.push(record(w, 'stripe_invoice_paid', pick(['in_1', 'in_2']), { class: pick(['renewal', 'adjustment', 'first_cycle']), deferred: true, mutations: [{ type: 'payment_insert', rows: [row(w, { providerRef: 'inv_' + pick(['1', '2']) })] }], effects: [{ kind: 'admin_review', payload: { reason: 'walk' } }] }));
    else if (r < 0.75) w.ops.push(record(w, 'order_refunded', w.order, { orderId: w.order, deferred, effects: [{ kind: 'entitlement_reversal', payload: { orderId: w.order, reason: 'full_refund' } }] }));
    else if (r < 0.83) w.ops.push({ op: 'sql', sql: `UPDATE "order" SET ${pick([`state = 'Paid'`, `state = 'Refunded'`, `grand_total = grand_total + 500`, `state = 'Cancelled'`])} WHERE id = ${q(w.order)}` });
    else if (r < 0.88) w.ops.push({ op: 'due' });
    else w.ops.push({ op: 'work' });
  }
  w.ops.push({ op: 'due' }, { op: 'work' }, { op: 'attention' });
  return w;
}

/** A paid order whose every text is awkward: the confirmation e-mail must come out byte for byte the same. */
function mail(i: number): World {
  const text = () => pick(['Widget', 'widget - Red', 'Widget-Pro - Large -  Blue', 'WIDGET: Deluxe', 'Ünï – code', 'a & b <i>x</i> "q"', '&amp; &lt;b&gt; &copy; &#39;', ' \u00a0 padded\u2003', 'line\nbreak\ttab', '', '-', ' - ', 'İstanbul - ß', '😀 - x', 'Widget·One', "O'Neil", 'x'.repeat(40), 'http://a.b/?q=1&r=2']);
  const maybe = () => pick([null, undefined, text(), text(), text()]), address = () => pick([null, {}, { fullName: maybe(), company: maybe(), line1: maybe(), city: maybe(), province: maybe(), postalCode: maybe(), country: maybe(), phone: maybe() }]);
  const cents = () => pick([0, 5, 99, 100, 123456, 100000000]), who = () => pick(['Guest@Example.com', 'a&b@x.io', '<odd>@x.io', ' x ']);
  const config = pick([{}, { storefrontUrl: pick(['https://WWW.Shop.example.org:443//', 'http://shop.example.org:8080', 'ftp://no', 'nonsense', '  ']), emailFrom: pick(['', ' A <a@b.c> ']), fromEmail: 'f@b.c', emailTheme: { fontFamily: pick(['Arial', 'x;y']), headingFont: pick(['Georgia', 5]), footerText: pick(['Foot', 'a\nb', '']), logoUrl: pick(['https://l.example.org/a b.png', 'https://l.example.org/a.png', 'x']), colors: { accent: pick(['#fff', '#ffff']), rule: '#010203' } } }]);
  const w = world('mail ' + i, { customer: chance(0.4), currency: pick(['USD', 'EUR', 'JPY', 'SEK', 'BHD', 'XPF']), storeName: text() || 'Shop', config, metadata: { contact: { email: who() } },
    order: { subtotal: cents(), discount_total: pick([0, 500, -500]), shipping_total: pick([0, 799]), tax_total: pick([0, 33]), grand_total: 1000, shipping_method_name: maybe() ?? null, shipping_address: address(), billing_address: address() },
    lines: Array.from({ length: int(1, 4) }, () => ({ type: 'physical', app: pick(['one', 'two', null]), name: text(), qty: int(1, 3), line: pick([null, { backorder: true, shipLabel: maybe() ?? 5 }, { backorder: 'true', shipLabel: 'x' }]), ...(chance(0.2) ? { metafields: { softwareAccount: true } } : {}) })),
    more: (x) => x.seed.filter((v) => v.includes('"order_line"')).length > 1 ? [] : [`UPDATE order_line SET product_name = ${q(maybe() ?? null)} WHERE store_id = ${q(x.store)}`] }); // more lines: an update would move them, and neither engine orders them
  w.ops = chance(0.7) ? [pay(w, 'ch_1', 1000, { method: pick(['nmi', 'stripe', 'paypal', 'klarna', 'bank']), result: { state: 'Settled', providerRef: 'ch_1', metadata: pick([null, {}, { card: { brand: pick(['visa', '', 'éclair']), last4: '4242' } }, { card: { last4: '1' } }]) } })] : [paid(w, { effects: [notify(w, 'checkout', who())] })];
  return w;
}

it('writes the scenarios', async () => {
  registerPolicies(); reseed(base);
  const worlds = process.env.FUZZ_NAMED === '0' ? [] : named();
  for (let i = 0; i < Number(process.env.FUZZ_N ?? 40); i++) worlds.push(chance(0.7) ? walk(i) : mail(i));
  const out: string[] = [], seen: Record<string, number> = {};
  for (const { id: _id, order: _o, customer: _c, ...s } of worlds) { out.push(await play(s)); for (const o of s.ops) { const k = o.op + (o.fail ? '!' : ''); seen[k] = (seen[k] ?? 0) + 1; } }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n'); console.log(`rows ${out.length} ${JSON.stringify(seen)}`);
  await done(); await closePools();
}, 900000);
