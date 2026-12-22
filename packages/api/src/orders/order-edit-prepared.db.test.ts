/**
 * #513: a prepared edit (of an order that was paid with store credit) must take effect once its money has moved, and a repeat
 * of a commit must get the edit it repeats. Runs against a *_test DB only (TRUNCATEs store CASCADE).
 */
import { requireDisposablePostgresUrl } from '../db/test-database-url.js';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';
import { randomUUID } from 'node:crypto';
import { asc, eq, sql } from 'drizzle-orm';
import { pool, withStore, type Tx } from '../db/client.js';
import { env } from '../env.js';
import * as s from '../db/schema.js';
import { issue } from '../account-credit/service.js';
import { clearLoginAttempts } from '../auth/rate-limit.js';
import { rateLimitBackend } from '../auth/rate-limit-backend.js';

const provider = vi.hoisted(() => ({ refunds: [] as string[], answers: [] as string[] }));
vi.mock('../payments/provider.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../payments/provider.js')>();
  const stripe = {
    method: 'stripe', requiresRedirect: false,
    async refundPayment(input: { idempotencyKey?: string }) {
      provider.refunds.push(input.idempotencyKey ?? '');
      const state = provider.answers.shift() ?? 'Settled';
      return { state, providerRef: state === 'Failed' ? null : `re_${provider.refunds.length}` };
    },
  };
  return { ...actual, getProvider: (m: string) => (m === 'stripe' ? stripe : actual.getProvider(m)) };
});
vi.mock('../manifest/stock-hook.js', () => ({ onStockChanged: () => {} }));
/** Runs after an unlocked plan has read the order and before it reads the lines. */
const between = vi.hoisted(() => ({ run: undefined as (() => Promise<void>) | undefined }));
vi.mock('../payments/hold.js', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../payments/hold.js')>();
  return { ...actual, hasUnresolvedPayment: async (...args: Parameters<typeof actual.hasUnresolvedPayment>) => {
    const run = between.run; between.run = undefined; await run?.();
    return actual.hasUnresolvedPayment(...args);
  } };
});

import { checkout } from '../routes/checkout.js';
import { recordSettlementOperation } from '../payments/settlement/record.js';
import { activatePreparedOrderEdit, bindPreparedEditTender, commitOrderEdit, loadEditContext, previewOrderEdit, retryOrderEditRefund, OrderEditError, type CommitInput } from './order-edit-service.js';
import { orderEditStoredFingerprint } from './order-edit-stack.js';
import type { EditOpT, SettlementT } from './order-edit.js';

requireDisposablePostgresUrl(process.env.DATABASE_URL ?? env.DATABASE_URL, 'order-edit-prepared.db.test.ts');
const STORE = 'cccccccc-0513-4000-8000-000000000001', SLUG = 'prepared-edits';
const app = new OpenAPIHono(); app.route('/', checkout);
// The ids run against the order in which the rows are written, so nothing is in id order by accident.
const variant = (i: number) => `cccccccc-0513-4000-8000-0000000001${9 - i}0`;
const SKUS = ['ONE', 'TWO', 'THREE'];
let key = 0;

beforeEach(async () => {
  await rateLimitBackend().clear('checkout-ip', `unknown|${STORE}`);
  await clearLoginAttempts('unknown', `checkout:${STORE}:guest`);
  provider.refunds.length = 0; provider.answers.length = 0; between.run = undefined;
  await pool.query('TRUNCATE store CASCADE');
  await withStore(STORE, async (tx) => {
    await tx.insert(s.store).values({ id: STORE, slug: SLUG, name: 'Prepared', currency: 'USD' });
    const [product] = await tx.insert(s.product).values({ storeId: STORE, slug: 'p', name: 'Product', status: 'active' }).returning();
    for (const [i, sku] of SKUS.entries()) {
      await tx.insert(s.productVariant).values({ id: variant(i), storeId: STORE, productId: product!.id, sku, name: sku, price: 1000 * (i + 1), fulfillmentType: 'physical' });
      await tx.insert(s.stock).values({ variantId: variant(i), storeId: STORE, onHand: 20 });
    }
    await tx.insert(s.shippingMethod).values({ storeId: STORE, code: 'standard', name: 'Standard', calculator: { flat: 100 } });
    await issue(tx, { storeId: STORE, email: 'buyer@example.invalid', issuanceKey: 'fixture', code: 'CREDIT', amount: 300 });
  });
});

/** A paid order of two of each of the first two products, 300 of it paid with credit unless `plain`. */
async function placed(options: { plain?: boolean } = {}) {
  const body = { items: SKUS.slice(0, 2).map((sku) => ({ sku, quantity: 2 })), couponCodes: options.plain ? [] : ['CREDIT'], email: 'buyer@example.invalid', shippingMethodCode: 'standard',
    shippingAddress: { fullName: 'Ann Buyer', line1: '1 Road', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' } };
  const send = (more: object) => app.request('/v1/shop/checkout', { method: 'POST', headers: { 'content-type': 'application/json', 'x-store-slug': SLUG }, body: JSON.stringify({ ...body, ...more }) });
  let response = await send({});
  if (response.status === 409) response = await send({ acceptedQuoteHash: (await response.json() as { quoteHash: string }).quoteHash });
  expect(response.status).toBe(200);
  const { code, grandTotal } = await response.json() as { code: string; grandTotal: number };
  await withStore(STORE, async (tx) => {
    const [order] = await tx.select().from(s.order).where(eq(s.order.code, code));
    const id = randomUUID();
    await recordSettlementOperation(tx, { storeId: STORE, kind: 'payment_settled', operationId: id, orderId: order!.id, effects: [],
      mutations: [{ type: 'payment_insert', rows: [{ id, storeId: STORE, orderId: order!.id, amount: grandTotal, currency: 'USD', method: 'stripe', state: 'Settled', providerRef: 'pi_1', gatewayMode: 'test' }] }] });
    await recordSettlementOperation(tx, { storeId: STORE, kind: 'order_paid_transition', operationId: order!.id, orderId: order!.id, effects: [],
      mutations: [{ type: 'order_paid', orderId: order!.id, placedAt: new Date() }] });
  });
  return code;
}
const linesOf = (code: string) => withStore(STORE, async (tx) => tx.select({ id: s.orderLine.id, sku: s.orderLine.variantSku, billed: sql<number>`${s.orderLine.quantity} - ${s.orderLine.editRemovedQty}` })
  .from(s.orderLine).innerJoin(s.order, eq(s.order.id, s.orderLine.orderId)).where(eq(s.order.code, code)).orderBy(asc(s.orderLine.variantSku)));
const editRow = (id: string) => withStore(STORE, async (tx) => (await tx.select().from(s.orderEdit).where(eq(s.orderEdit.id, id)))[0]!);
async function accepted(code: string, ops: EditOpT[], settlement?: SettlementT, over: Partial<CommitInput> = {}): Promise<CommitInput> {
  const preview = await previewOrderEdit(STORE, code, ops);
  return { storeId: STORE, storeSlug: SLUG, code, actor: 'owner@example.test', principalKind: 'human', ops, expectedGrandTotal: preview.after.grandTotal,
    previewAcceptanceHash: preview.previewAcceptanceHash, idempotencyKey: `k-${++key}`, notifyCustomer: false, settlement, ...over };
}
const oneLess = async (code: string): Promise<EditOpT[]> => [{ op: 'set_quantity', lineId: (await linesOf(code))[1]!.id, quantity: 1 }];
const retry = (code: string, editId: string, action: 'retry' | 'credit') => retryOrderEditRefund({ storeId: STORE, code, editId, actor: 'owner@example.test', action });
/** The money a prepared edit waits for, recorded without activating it. */
async function tender(tx: Tx, editId: string, amount: number) {
  const orderId = (await tx.select().from(s.orderEdit).where(eq(s.orderEdit.id, editId)))[0]!.orderId, paymentId = randomUUID();
  const paid = { storeId: STORE, orderId, amount, currency: 'USD', method: 'manual', providerRef: 'cash-1' };
  const [attempt] = await tx.insert(s.paymentAttempt).values({ ...paid, operation: 'charge', accountId: 'manual', mode: 'test', idempotencyKey: 'cash', fingerprint: 'f', status: 'processing' }).returning();
  await bindPreparedEditTender(tx, { storeId: STORE, orderId, editId, paymentAttemptId: attempt!.id });
  await recordSettlementOperation(tx, { storeId: STORE, kind: 'payment_settled', operationId: paymentId, orderId, effects: [],
    mutations: [{ type: 'payment_insert', rows: [{ ...paid, id: paymentId, state: 'Settled', gatewayAccount: 'manual', gatewayMode: 'test' }] }] });
  return { paymentId, paymentAttemptId: attempt!.id };
}
async function refusal(p: Promise<unknown>) {
  const error = await p.then(() => undefined, (e: unknown) => e);
  expect(error).toBeInstanceOf(OrderEditError);
  return error as OrderEditError;
}

describe('#513 a prepared edit takes effect once its money has moved', () => {
  it('activates when the stored variants are not in id order', async () => {
    const code = await placed();
    const r = await commitOrderEdit(await accepted(code, [{ op: 'add_item', sku: 'THREE', quantity: 1 }], { type: 'record_payment', method: 'cash' }));
    expect(r.settlement).toMatchObject({ phase: 'activated', status: 'recorded' });
    expect(r.amountDue).toBe(0);
    expect((await linesOf(code)).map((l) => [l.sku, l.billed])).toEqual([['ONE', 2], ['THREE', 1], ['TWO', 2]]);
  });

  it('finishes an edit that was paid for and got stuck, and clears the note', async () => {
    const code = await placed();
    const r = await commitOrderEdit(await accepted(code, [{ op: 'add_item', sku: 'THREE', quantity: 1 }], { type: 'leave_due' }));
    await withStore(STORE, async (tx) => { await tender(tx, r.editId, r.balance);
      await tx.execute(sql`UPDATE order_edit SET settlement = settlement || '{"status": "reconciliation_required", "message": "m"}' WHERE id = ${r.editId}`); });
    const done = await retry(code, r.editId, 'retry');
    expect(done).toMatchObject({ amountDue: 0, settlement: { phase: 'activated', status: 'recorded' } });
    expect(done.settlement.message).toBeUndefined();
    expect(provider.refunds).toEqual([]);
  });

  it('activates after a refused refund was retried', async () => {
    const code = await placed();
    provider.answers.push('Failed', 'Failed', 'Settled');
    const r = await commitOrderEdit(await accepted(code, await oneLess(code), { type: 'refund_now' }));
    expect(r.settlement).toMatchObject({ phase: 'awaiting_refund', status: 'failed' });
    expect((await retry(code, r.editId, 'retry')).settlement).toMatchObject({ phase: 'awaiting_refund', status: 'failed' });
    const done = await retry(code, r.editId, 'retry');
    expect(done.settlement).toMatchObject({ phase: 'activated', status: 'settled' });
    expect(done.settlement.message).toBeUndefined();
    expect(done.amountDue).toBe(0);
    expect((await linesOf(code))[1]!.billed).toBe(1);
    expect(provider.refunds).toHaveLength(3);
  });

  it('leaves the credit after several refused refunds', async () => {
    const code = await placed();
    provider.answers.push('Failed', 'Failed');
    const r = await commitOrderEdit(await accepted(code, await oneLess(code), { type: 'refund_now' }));
    await retry(code, r.editId, 'retry');
    expect((await retry(code, r.editId, 'credit')).settlement).toMatchObject({ phase: 'activated', type: 'leave_credit', status: 'credit' });
    expect((await linesOf(code))[1]!.billed).toBe(1);
  });

  it('does not take the refunds of an edit whose key only starts the same for its own', async () => {
    const code = await placed();
    const first = await commitOrderEdit(await accepted(code, await oneLess(code), { type: 'refund_now' }, { idempotencyKey: 'edit-10' }));
    expect(first.settlement.status).toBe('settled');
    provider.answers.push('Failed');
    const line = (await linesOf(code))[0]!;
    const second = await commitOrderEdit(await accepted(code, [{ op: 'set_quantity', lineId: line.id, quantity: 1 }], { type: 'refund_now' }, { idempotencyKey: 'edit-1' }));
    expect(second.settlement.status).toBe('failed');
    expect((await retry(code, second.editId, 'credit')).settlement).toMatchObject({ phase: 'activated', status: 'credit' });
  });

  it('refuses to leave a credit for an edit that asked for no refund, and undoes one left before', async () => {
    const code = await placed();
    const r = await commitOrderEdit(await accepted(code, [{ op: 'add_item', sku: 'THREE', quantity: 1 }], { type: 'leave_due' }));
    expect(r.settlement).toMatchObject({ phase: 'awaiting_tender', status: 'due' });
    expect(await refusal(retry(code, r.editId, 'credit'))).toMatchObject({ status: 409, code: 'ORDER_EDIT_HAS_NO_REFUND' });
    expect((await editRow(r.editId)).settlement).toEqual(r.settlement);
    // What the old code left behind.
    await withStore(STORE, (tx) => tx.execute(sql`UPDATE order_edit SET after = after || '{"settlementAmendment": {"kind": "leave_credit"}}', settlement = '{"type": "leave_credit", "phase": "ready", "status": "reconciliation_required", "amendmentDigest": "x", "message": "m"}' WHERE id = ${r.editId}`));
    expect((await retry(code, r.editId, 'retry')).settlement).toEqual({ type: 'leave_due', phase: 'awaiting_tender', status: 'due' });
    expect((await editRow(r.editId)).after).not.toHaveProperty('settlementAmendment');
    expect((await loadEditContext(STORE, code)).pendingEdit?.settlement).toMatchObject({ type: 'leave_due', status: 'due' });
  });

  it('still activates an edit whose simultaneous adjustments were hashed in another order', async () => {
    const code = await placed();
    await commitOrderEdit(await accepted(code, [{ op: 'add_adjustment', label: 'b', amount: 50 }, { op: 'add_adjustment', label: 'a', amount: -50 }]));
    const r = await commitOrderEdit(await accepted(code, await oneLess(code), { type: 'refund_now' }, { idempotencyKey: 'x' }));
    expect(r.settlement).toMatchObject({ phase: 'activated', status: 'settled' });
  });
});

describe('#513 a repeated commit gets the edit it repeats', () => {
  it('when the first one commits while the second is planning', async () => {
    const code = await placed({ plain: true });
    const input = await accepted(code, await oneLess(code), { type: 'leave_credit' });
    let first: Awaited<ReturnType<typeof commitOrderEdit>> | undefined;
    between.run = async () => { first = await commitOrderEdit(input); };
    const second = await commitOrderEdit(input);
    expect(first).toMatchObject({ replay: false });
    expect(second).toMatchObject({ replay: true, editId: first!.editId });
  });

  it('and another edit that lost the race is told so, never a 500', async () => {
    const code = await placed();
    const input = await accepted(code, await oneLess(code), { type: 'leave_credit' });
    between.run = async () => { await commitOrderEdit({ ...input, idempotencyKey: 'winner' }); };
    expect((await refusal(commitOrderEdit(input))).status).toBe(409);
  });
});

describe('#513 the lines of an order have one order', () => {
  it('wherever its rows lie on disk', async () => {
    const code = await placed();
    const read = async () => { const preview = await previewOrderEdit(STORE, code, [{ op: 'add_adjustment', label: 'x', amount: 5 }]);
      return { skus: preview.lines.map((l) => l.sku), context: (await loadEditContext(STORE, code)).lines.map((l) => l.sku), hash: preview.previewAcceptanceHash }; };
    const before = await read();
    expect(before.skus).toEqual(['ONE', 'TWO']);
    await pool.query(`WITH gone AS (DELETE FROM order_line WHERE variant_sku = 'ONE' RETURNING *) INSERT INTO order_line SELECT * FROM gone`); // now last on disk
    expect(await read()).toEqual(before);
  });

  it('and an order from before saved prices still reproduces its money', async () => {
    const code = await placed({ plain: true });
    await pool.query('UPDATE "order" SET pricing_snapshot = NULL');
    const preview = await previewOrderEdit(STORE, code, []);
    expect(preview.after.grandTotal).toBe(preview.before.grandTotal);
  });
});

describe('#513 a proposal stored before the change', () => {
  it('activates with its variants in the order it was given', async () => {
    const code = await placed();
    const r = await commitOrderEdit(await accepted(code, [{ op: 'add_item', sku: 'THREE', quantity: 1 }], { type: 'leave_due' }));
    // The old code stored the variants as the rows lay on disk.
    const row = await editRow(r.editId), after = row.after as { proposal: { proposalDigest?: string; activation: { variants: Array<{ id: string }> } } };
    after.proposal.activation.variants.sort((a, b) => b.id.localeCompare(a.id));
    const { proposalDigest: _digest, ...payload } = after.proposal;
    after.proposal.proposalDigest = orderEditStoredFingerprint(payload);
    const activated = await withStore(STORE, async (tx) => {
      await tx.update(s.orderEdit).set({ after }).where(eq(s.orderEdit.id, r.editId));
      return activatePreparedOrderEdit(tx, { storeId: STORE, orderId: row.orderId, ...await tender(tx, r.editId, r.balance) });
    });
    expect(activated).toBe(true);
    expect((await editRow(r.editId)).settlement).toMatchObject({ phase: 'activated', status: 'recorded' });
  });
});
