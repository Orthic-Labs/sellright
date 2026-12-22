/**
 * #520: a Sezzle release is a stored, final decision like a capture; the balance of a prepared order edit is captured; an
 * attempt that was resolved while the recovery waited is left alone. The Sezzle order is a stub, everything else is real.
 * Runs against a *_test DB only (TRUNCATEs store CASCADE).
 */
import { requireDisposablePostgresUrl } from '../db/test-database-url.js';
import { randomUUID } from 'node:crypto';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';
import { and, asc, eq, sql } from 'drizzle-orm';
import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import * as s from '../db/schema.js';
import type { SezzleOrder } from '../payments/sezzle.js';
import type { SezzleOps } from './gateway-recovery.js';

requireDisposablePostgresUrl(process.env.DATABASE_URL ?? env.DATABASE_URL, 'gateway-recovery.decision.db.test.ts');

vi.mock('../payments/gateway-account.js', async (original) => ({
  ...await original<typeof import('../payments/gateway-account.js')>(),
  resolveGatewayAccount: async (storeId: string, method: string) => ({ storeId, accountId: 'sezzle-acct', method, mode: 'test', publicKey: 'pub', privateKey: 'priv' }),
}));
vi.mock('../payments/gateway-payment.js', async (original) => ({
  ...await original<typeof import('../payments/gateway-payment.js')>(),
  verifyGatewayAttempt: async () => ({ status: 'pending' }),
}));
vi.mock('../manifest/stock-hook.js', () => ({ onStockChanged: vi.fn() }));

const { recoverGatewayAttempts } = await import('./gateway-recovery.js');
const { _resetPaymentPoliciesForTests, registerPaymentPolicy } = await import('../payments/policy/host.js');
const { installDefaultPaymentPolicy } = await import('../payments/policy/default-policy.js');
const { checkout } = await import('../routes/checkout.js');
const { issue } = await import('../account-credit/service.js');
const { recordSettlementOperation } = await import('../payments/settlement/record.js');
const { bindPreparedEditTender, commitOrderEdit, previewOrderEdit } = await import('../orders/order-edit-service.js');
const { clearLoginAttempts } = await import('../auth/rate-limit.js');
const { rateLimitBackend } = await import('../auth/rate-limit-backend.js');

const STORE = 'cccccccc-0520-4000-8000-000000000001', SLUG = 'recovery-decision', AMOUNT = 2500;
let calls: string[] = [];

beforeEach(async () => {
  calls = [];
  _resetPaymentPoliciesForTests();
  installDefaultPaymentPolicy();
  await rateLimitBackend().clear('checkout-ip', `unknown|${STORE}`);
  await clearLoginAttempts('unknown', `checkout:${STORE}:guest`);
  await pool.query('TRUNCATE store CASCADE');
  await withStore(STORE, (tx) => tx.insert(s.store).values({ id: STORE, slug: SLUG, name: 'Decision', currency: 'USD', config: { payments: { sezzle: true } } }));
});
afterAll(async () => { _resetPaymentPoliciesForTests(); await pool.query('TRUNCATE store CASCADE'); await pool.end(); });

/** An old, approved Sezzle session, and Sezzle's side of it. */
async function session(orderId: string, amount: number, idempotencyKey = 'k') {
  const id = randomUUID(), ref = randomUUID();
  await withStore(STORE, (tx) => tx.insert(s.paymentAttempt).values({ id, storeId: STORE, orderId, operation: 'session', method: 'sezzle', accountId: 'sezzle-acct', mode: 'test',
    amount, currency: 'USD', idempotencyKey, fingerprint: `fp-${id}`, status: 'pending', providerRef: ref, context: { orderReference: id }, createdAt: new Date(Date.now() - 2 * 3_600_000) }));
  const order: SezzleOrder = { uuid: ref, reference_id: id, order_amount: { amount_in_cents: amount, currency: 'USD' },
    authorization: { approved: true, expiration: new Date(Date.now() + 3_600_000).toISOString() } };
  return { id, orderId, order };
}
async function unpaid() {
  const orderId = await withStore(STORE, async (tx) => (await tx.insert(s.order).values({ storeId: STORE, code: 'DECISION', state: 'PendingPayment', currency: 'USD',
    receiptToken: 'rt_decision_receipt_token_xxxxxxxx', subtotal: AMOUNT, discountTotal: 0, shippingTotal: 0, taxTotal: 0, grandTotal: AMOUNT }).returning({ id: s.order.id }))[0]!.id);
  return session(orderId, AMOUNT);
}
type Session = Awaited<ReturnType<typeof session>>;

function run(a: Session, over: Partial<SezzleOps> = {}, apply = true) {
  return recoverGatewayAttempts({ apply, ageMin: 1, sezzleSessionExpiryMin: 180, maxAttempts: 5, backoffBaseMin: 1, now: new Date(), sezzle: {
    async getOrder() { return structuredClone(a.order); },
    async captureOrder(_a, _r, _m, requestId) { calls.push(`capture:${requestId}`); return {}; },
    async releaseOrder(_a, _r, _m, requestId) { calls.push(`release:${requestId}`); return {}; },
    ...over,
  } });
}
/** The release arrives at Sezzle, its answer does not arrive here. */
const answerLost: Partial<SezzleOps> = { async releaseOrder(_a, _r, _m, requestId) { calls.push(`release:${requestId}`); throw new Error('socket hang up'); } };
const showRelease = (a: Session) => { a.order.authorization!.releases = [{ uuid: 'rel-1', amount: a.order.order_amount }]; };
const attemptOf = (a: Session) => withStore(STORE, async (tx) => (await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, a.id)))[0]!);
const decisionOf = async (a: Session) => ((await attemptOf(a)).context as { capture_decision?: Record<string, string> }).capture_decision;
const setOrder = (a: Session, set: Partial<typeof s.order.$inferInsert>) => withStore(STORE, (tx) => tx.update(s.order).set(set).where(eq(s.order.id, a.orderId)));
const dueNow = (a: Session) => withStore(STORE, (tx) => tx.execute(sql`UPDATE payment_attempt SET context = context - 'recovery' WHERE id = ${a.id}`));
const audits = (a: Session) => withStore(STORE, async (tx) => (await tx.select().from(s.auditLog).where(and(eq(s.auditLog.entityId, a.id), eq(s.auditLog.entity, 'payment_attempt')))).map((r) => [r.action, (r.data as { reason?: string }).reason]));

describe('#520 a release is a stored, final decision', () => {
  it('is stored before Sezzle is asked, and no capture follows when the answer is lost and the order is payable again', async () => {
    const a = await unpaid();
    await setOrder(a, { grandTotal: AMOUNT + 100 });
    let seen: unknown;
    await run(a, { async releaseOrder(...args) { seen = await decisionOf(a); return answerLost.releaseOrder!(...args); } });
    expect(seen).toMatchObject({ action: 'cancel', reason: 'order_not_payable', at: expect.any(String) });
    expect((await attemptOf(a)).status).toBe('pending');

    await setOrder(a, { grandTotal: AMOUNT }); await dueNow(a);
    expect(await run(a)).toMatchObject({ resolved: 1 }); // Sezzle does not show the release yet
    expect(calls).toEqual([`release:${a.id}:release`, `release:${a.id}:release`]);
    expect((await attemptOf(a)).status).toBe('failed');
    expect(await audits(a)).toEqual([['sezzle_authorization_released', 'order_not_payable']]);
  });

  it('ends the attempt without asking again once Sezzle shows the release', async () => {
    const a = await unpaid();
    await setOrder(a, { grandTotal: AMOUNT + 100 });
    await run(a, answerLost);
    await setOrder(a, { grandTotal: AMOUNT }); await dueNow(a); showRelease(a);
    expect(await run(a)).toMatchObject({ resolved: 1, manual: 0 });
    expect(calls).toEqual([`release:${a.id}:release`]);
    expect(await attemptOf(a)).toMatchObject({ status: 'failed', result: { payment: 'Declined', message: 'Sezzle authorization released' } });
    expect(await audits(a)).toEqual([['sezzle_authorization_released', 'order_not_payable']]);
  });

  it('is stored for an expired authorization too, without asking the policy', async () => {
    const asked = vi.fn();
    registerPaymentPolicy({ id: 'd520-spy', async beforePaymentAttempt() { return { allow: true }; }, async beforeCapture() { asked(); return { action: 'capture' }; } });
    const a = await unpaid();
    a.order.authorization!.expiration = '2020-01-01T00:00:00Z';
    await run(a);
    expect(calls).toEqual([`release:${a.id}:release`]);
    expect(await decisionOf(a)).toMatchObject({ action: 'cancel', reason: 'authorization_expired' });
    expect(asked).not.toHaveBeenCalled();
  });

  it('never replaces a stored capture', async () => {
    const a = await unpaid();
    await run(a, { async captureOrder(_a, _r, _m, requestId) { calls.push(`capture:${requestId}`); throw new Error('socket hang up'); } });
    await setOrder(a, { grandTotal: AMOUNT + 100 }); await dueNow(a);
    await run(a);
    expect(calls).toEqual([`capture:${a.id}:capture`, `capture:${a.id}:capture`]);
    expect((await attemptOf(a)).status).toBe('settled');
  });

  it('replaces a stored capture whose authorization expired before the capture reached Sezzle', async () => {
    const a = await unpaid();
    const refused: Partial<SezzleOps> = { async captureOrder(_a, _r, _m, requestId) { calls.push(`capture:${requestId}`); throw new Error('refused'); } };
    await run(a, refused); // the process dies here, or Sezzle never gets it
    a.order.authorization!.expiration = '2020-01-01T00:00:00Z'; await dueNow(a);
    expect(await run(a, refused)).toMatchObject({ resolved: 1 });
    expect(calls).toEqual([`capture:${a.id}:capture`, `release:${a.id}:release`]);
    expect((await attemptOf(a)).status).toBe('failed');
    expect(await decisionOf(a)).toMatchObject({ action: 'cancel', reason: 'authorization_expired' });
  });

  it('but not when a second look shows the capture', async () => {
    const a = await unpaid();
    await run(a, { async captureOrder(_a, _r, _m, requestId) { calls.push(`capture:${requestId}`); throw new Error('socket hang up'); } });
    a.order.authorization!.expiration = '2020-01-01T00:00:00Z'; await dueNow(a);
    let looks = 0;
    await run(a, { async getOrder() {
      if (++looks === 2) a.order.authorization!.captures = [{ uuid: 'cap-1', amount: a.order.order_amount }];
      return structuredClone(a.order);
    } });
    expect(looks).toBe(2);
    expect(calls).toEqual([`capture:${a.id}:capture`]);
    expect(await decisionOf(a)).toMatchObject({ action: 'capture' });
    expect((await attemptOf(a)).status).toBe('pending'); // the next pass verifies it first, and settles
  });

  it('a dry run stores nothing', async () => {
    const a = await unpaid();
    await setOrder(a, { state: 'Cancelled' });
    await run(a, {}, false);
    expect(calls).toEqual([]);
    expect(await decisionOf(a)).toBeUndefined();
  });

  it('a release that nobody decided here still waits for staff', async () => {
    const a = await unpaid();
    showRelease(a);
    expect(await run(a)).toMatchObject({ resolved: 0 });
    expect(calls).toEqual([]);
    expect((await attemptOf(a)).context).toMatchObject({ recovery: { tries: 1, lastError: 'provider_ledger_requires_reconciliation' } });
  });

  it('a partial release is not the one that was decided', async () => {
    const a = await unpaid();
    await setOrder(a, { grandTotal: AMOUNT + 100 });
    await run(a, answerLost);
    await dueNow(a);
    a.order.authorization!.releases = [{ uuid: 'rel-1', amount: { amount_in_cents: 1000, currency: 'USD' } }];
    expect(await run(a)).toMatchObject({ resolved: 0 });
    expect((await attemptOf(a)).status).toBe('pending');
  });
});

describe('#520 an attempt that was resolved while the recovery waited', () => {
  it.each(['settled', 'failed'])('%s: nothing is sent and nothing is recorded', async (status) => {
    const a = await unpaid();
    // The webhook lands between Sezzle's answer and the payment lock.
    const totals = await run(a, { async getOrder() {
      await withStore(STORE, (tx) => tx.update(s.paymentAttempt).set({ status }).where(eq(s.paymentAttempt.id, a.id)));
      await setOrder(a, { state: 'Cancelled' }); // whatever makes the order owe nothing
      return structuredClone(a.order);
    } });
    expect(totals).toMatchObject({ resolved: 1 });
    expect(calls).toEqual([]);
    expect((await attemptOf(a)).status).toBe(status);
    expect(await audits(a)).toEqual([]);
  });
});

describe('#520 the balance of a prepared order edit', () => {
  /** An order paid partly with store credit, and an accepted edit that adds a unit and waits for its money. */
  async function awaitingTender() {
    await withStore(STORE, async (tx) => {
      const [product] = await tx.insert(s.product).values({ storeId: STORE, slug: 'p', name: 'Product', status: 'active' }).returning();
      for (const [i, sku] of ['ONE', 'TWO'].entries()) {
        const id = randomUUID();
        await tx.insert(s.productVariant).values({ id, storeId: STORE, productId: product!.id, sku, name: sku, price: 1000 * (i + 1), fulfillmentType: 'physical' });
        await tx.insert(s.stock).values({ variantId: id, storeId: STORE, onHand: 20 });
      }
      await tx.insert(s.shippingMethod).values({ storeId: STORE, code: 'standard', name: 'Standard', calculator: { flat: 100 } });
      await issue(tx, { storeId: STORE, email: 'buyer@example.invalid', issuanceKey: 'fixture', code: 'CREDIT', amount: 300 });
    });
    const app = new OpenAPIHono(); app.route('/', checkout);
    const body = { items: [{ sku: 'ONE', quantity: 2 }], couponCodes: ['CREDIT'], email: 'buyer@example.invalid', shippingMethodCode: 'standard',
      shippingAddress: { fullName: 'Ann Buyer', line1: '1 Road', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' } };
    const send = (more: object) => app.request('/v1/shop/checkout', { method: 'POST', headers: { 'content-type': 'application/json', 'x-store-slug': SLUG }, body: JSON.stringify({ ...body, ...more }) });
    let response = await send({});
    if (response.status === 409) response = await send({ acceptedQuoteHash: (await response.json() as { quoteHash: string }).quoteHash });
    expect(response.status).toBe(200);
    const { code, grandTotal } = await response.json() as { code: string; grandTotal: number };
    const orderId = await withStore(STORE, async (tx) => {
      const [order] = await tx.select().from(s.order).where(eq(s.order.code, code)), id = randomUUID();
      await recordSettlementOperation(tx, { storeId: STORE, kind: 'payment_settled', operationId: id, orderId: order!.id, effects: [],
        mutations: [{ type: 'payment_insert', rows: [{ id, storeId: STORE, orderId: order!.id, amount: grandTotal, currency: 'USD', method: 'stripe', state: 'Settled', providerRef: 'pi_1', gatewayMode: 'test' }] }] });
      await recordSettlementOperation(tx, { storeId: STORE, kind: 'order_paid_transition', operationId: order!.id, orderId: order!.id, effects: [],
        mutations: [{ type: 'order_paid', orderId: order!.id, placedAt: new Date() }] });
      return order!.id;
    });
    const ops = [{ op: 'add_item' as const, sku: 'TWO', quantity: 1 }];
    const preview = await previewOrderEdit(STORE, code, ops);
    const edit = await commitOrderEdit({ storeId: STORE, storeSlug: SLUG, code, actor: 'owner@example.test', principalKind: 'human', ops, expectedGrandTotal: preview.after.grandTotal,
      previewAcceptanceHash: preview.previewAcceptanceHash, idempotencyKey: 'edit', notifyCustomer: false, settlement: { type: 'leave_due' } });
    expect(edit.settlement).toMatchObject({ phase: 'awaiting_tender' });
    const a = await session(orderId, edit.balance, `k:edit:${edit.editId}`);
    await withStore(STORE, (tx) => bindPreparedEditTender(tx, { storeId: STORE, orderId, editId: edit.editId, paymentAttemptId: a.id }));
    return { a, editId: edit.editId };
  }
  const phaseOf = (id: string) => withStore(STORE, async (tx) => ((await tx.select().from(s.orderEdit).where(eq(s.orderEdit.id, id)))[0]!.settlement as { phase: string }).phase);
  const billed = (a: Session) => withStore(STORE, async (tx) => (await tx.select({ sku: s.orderLine.variantSku, n: s.orderLine.quantity }).from(s.orderLine).where(eq(s.orderLine.orderId, a.orderId)).orderBy(asc(s.orderLine.variantSku))).map((l) => [l.sku, l.n]));

  it('is captured, and the edit takes effect', async () => {
    const { a, editId } = await awaitingTender();
    expect(await run(a)).toMatchObject({ resolved: 1 });
    expect(calls).toEqual([`capture:${a.id}:capture`]);
    expect((await attemptOf(a)).status).toBe('settled');
    expect(await phaseOf(editId)).toBe('activated');
    expect(await billed(a)).toEqual([['ONE', 2], ['TWO', 1]]);
  });

  it.each([
    ['the edit was cancelled', sql`settlement || '{"phase":"cancelled"}'`],
    ['another attempt pays the edit', sql`settlement || '{"paymentAttemptId":"00000000-0000-4000-8000-000000000001"}'`],
  ])('is released when %s', async (_name, settlement) => {
    const { a, editId } = await awaitingTender();
    await withStore(STORE, (tx) => tx.execute(sql`UPDATE order_edit SET settlement = ${settlement} WHERE id = ${editId}`));
    await run(a);
    expect(calls).toEqual([`release:${a.id}:release`]);
    expect(await decisionOf(a)).toMatchObject({ action: 'cancel', reason: 'order_not_payable' });
    expect(await billed(a)).toEqual([['ONE', 2]]);
  });
});
