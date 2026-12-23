import { assertImportedFinancialReconciliationAllowed, importedFinancialReconciliationRequired } from '../orders/imported-financial-reconciliation.js';
import { createHash, randomUUID } from 'node:crypto';
import { importedSourceMetadata } from '../import/source-compatibility.js';
import { and, eq, inArray, sql } from 'drizzle-orm';
import { withAdvisoryLock, withStore, type Tx, type HeldAdvisoryLocks } from '../db/client.js';
import { lockStockRowsInOrder, withLockedSet } from '../db/locks.js';
import { assertNoPendingOrderEdit, isPendingEditStage } from '../orders/edit-stage.js';
import * as s from '../db/schema.js';
import { resolveGatewayAccount, assertGatewayEnvironment, recordedNmiEnvironment } from './gateway-account.js';
import { getProvider, type RefundResult } from './provider.js';
import { creditGiftCardRefund } from '../routes/admin-order-payment-helpers.js';
import { emitEvent } from '../webhooks/emit.js';
import { enqueueRefundConfirmation, pickEmailAppKey } from '../email/dispatch.js';
import { normalizeEmail } from '../auth/email.js';
import { onStockChanged } from '../manifest/stock-hook.js';
import { reconcileRefundLoyalty } from '../loyalty/ledger.js';
import { isEditRefund } from './edit-refund.js';
import { billedLines } from '../orders/line-quantity.js';
import { releaseOnFullRefundInSet } from './reservation.js';
import { recordSettlementOperation } from './settlement/record.js';
import { restoreRefundAfterSettlement, readCurrentCreditEvidence, anchorImportedCreditOrigin } from '../account-credit/service.js';
import { refundUnitBases, refundLineCashAmount, proveCreditMerchandiseReturn, refundCreditProjection, prepareCreditUnitReturns, availableCreditRefundUnits, type CreditUnitReturns } from './refund-credit.js';
import { readCreditRefundEvidence } from '../account-credit/edit-funding.js';
import { isImportedCreditOrigin, readCurrentOrderPricingSnapshot } from '../money/current-credit-pricing.js';
import { loadOrderEmailDetails } from '../email/order-details.js';

export class RefundError extends Error {
  constructor(public status: 400 | 403 | 404 | 409 | 503, message: string) { super(message); }
}
type Line = { orderLineId: string; quantity: number; restock: boolean };
export interface RefundRequest {
  storeId: string; orderId: string; actor: string; idempotencyKey: string;
  paymentId?: string; amount?: number; lines?: Line[]; restock?: boolean;
  // ADMIN-ESSENTIALS: a separate shipping-refund amount, added on top of the
  // per-line items total when no explicit `amount` override is given. Stored
  // on its own ledger column (refund.shippingAmount) instead of being folded
  // into the opaque `adjustmentAmount` bucket, so the admin UI/API can show
  // "items X + shipping Y = total Z" instead of one lump sum.
  shippingAmount?: number;
  reason?: string; returnId?: string;
  /** Explicit quantity-bearing return; never a provider cash transfer. */
  creditMerchandiseReturn?: boolean;
  /** Server-set for an agent caller (#534), never from a request body: refuse unless the order was paid in test mode alone. */
  testPaymentsOnly?: boolean;
  /** Server-set provenance. 'order_edit' = difference refund from an admin order
   *  edit (G13): never accepted from a request body, so a typed reason can never
   *  change amount-due accounting or order state. */
  source?: 'order_edit';
  /** Internal staged-edit authority; never accepted from public refund bodies. */
  editId?: string;
  /**
   * Order-edit refunds only (server-set, never from a request body): the unfulfilled units the edit removed, attributed
   * to their lines as refund_line rows (amount = the line money those units carried). They book as `itemsAmount`; the
   * rest of the refund (price, shipping, discount or tax differences) stays `adjustmentAmount`. They are a separate
   * domain from billed units: they never reserve refundable units, never touch stock or refunded_qty (the edit already
   * released the allocation and cancelled the units), and never enter credit unit evidence.
   */
  editLines?: Array<{ orderLineId: string; quantity: number; amount: number }>;
}
export function refundQuantity(line: { quantity: number; metadata?: unknown }): number {
  const placed = importedSourceMetadata(line.metadata)?.placedQuantity;
  return Math.max(line.quantity, Number.isSafeInteger(placed) ? placed! : 0);
}
/** `shippingAmount` joins the digest only when set, so a request without one keeps the digest it always had (#475).
 *  `legacy` drops it: the digest of an attempt stored before #475, which hashed no shipping amount. */
function requestFingerprint(input: RefundRequest, { legacy = false } = {}) {
  return createHash('sha256').update(JSON.stringify({
    orderId: input.orderId, paymentId: input.paymentId ?? null, amount: input.amount ?? null,
    lines: [...(input.lines ?? [])].sort((a,b) => a.orderLineId.localeCompare(b.orderLineId)),
    restock: !!input.restock, reason: input.reason ?? null, returnId: input.returnId ?? null,
    source: input.source ?? null, ...(input.editId ? { editId: input.editId } : {}), ...(input.creditMerchandiseReturn ? { creditMerchandiseReturn: true } : {}),
    ...(input.editLines?.length ? { editLines: [...input.editLines].sort((a, b) => a.orderLineId.localeCompare(b.orderLineId)) } : {}),
    ...(!legacy && input.shippingAmount ? { shippingAmount: input.shippingAmount } : {}),
  })).digest('hex');
}
/** A replay of an attempt stored before #475 carries a shipping amount its digest never saw. It is the same request
 *  only when the refund it made shipped exactly that amount (shipping counts only beside explicit or return lines). */
function legacyShippingReplay(input: RefundRequest, priorFingerprint: string, row: typeof s.refund.$inferSelect | undefined) {
  if (!input.shippingAmount || !row || priorFingerprint !== requestFingerprint(input, { legacy: true })) return false;
  const counted = (input.lines?.length || input.returnId) && Number.isSafeInteger(input.shippingAmount) && input.shippingAmount > 0 ? input.shippingAmount : 0;
  return row.shippingAmount === counted;
}
async function refundView(tx: Tx, row: typeof s.refund.$inferSelect) {
  const [order] = await tx.select({ state: s.order.state }).from(s.order).where(eq(s.order.id, row.orderId));
  return { refundId: row.id, refundState: row.state, state: order!.state,
    refunded: row.state === 'Settled' ? row.amount : 0, pending: row.state === 'Pending' ? row.amount : 0,
    creditRestoration: refundCreditProjection(row.metadata), stockEffects: refundStockEffectsProjection(row.metadata),
    merchandiseCompletion: refundMerchandiseCompletionProjection(row.metadata) };
}

type RefundStockEffects = { state: 'pending' | 'applied'; requestDigest: string; reason?: string };
export function refundStockEffectsProjection(metadata: unknown): RefundStockEffects | null {
  const value = (metadata as { stockEffects?: RefundStockEffects } | null)?.stockEffects;
  return value && (value.state === 'pending' || value.state === 'applied') && typeof value.requestDigest === 'string'
    ? { state: value.state, requestDigest: value.requestDigest,
      ...(typeof value.reason === 'string' && /^[a-z_]{1,80}$/.test(value.reason) ? { reason: value.reason } : {}) } : null;
}
export function refundMerchandiseCompletionProjection(metadata: unknown): { state: 'pending' | 'applied' | 'incomplete'; reason?: string } | null {
  const value = (metadata as { merchandiseCompletion?: { state?: unknown; reason?: unknown } } | null)?.merchandiseCompletion;
  if (!value || (value.state !== 'pending' && value.state !== 'applied' && value.state !== 'incomplete')) return null;
  return { state: value.state, ...(typeof value.reason === 'string' && /^[a-z_]{1,80}$/.test(value.reason) ? { reason: value.reason } : {}) };
}

/** Cash outcome is already durable in this transaction. A stock/proof failure
 * rolls back only stock & quantity effects; settled replay retries this receipt. */
async function applyRefundStockEffects(tx: Tx, storeId: string, order: typeof s.order.$inferSelect,
  refund: typeof s.refund.$inferSelect, lines: Array<typeof s.refundLine.$inferSelect>, fingerprint: string): Promise<RefundStockEffects> {
  const metadata = refund.metadata as Record<string, unknown> | null;
  const prior = refundStockEffectsProjection(metadata);
  if (prior?.state === 'applied') return prior;
  let requestDigest = prior?.requestDigest ?? fingerprint;
  await tx.execute(sql`SAVEPOINT refund_stock_effects`);
  try {
    const frozen = readCreditRefundEvidence({ ...refund, lines });
    if (frozen) {
      if (prior && prior.requestDigest !== frozen.requestDigest) throw new Error('Stock receipt digest differs');
      requestDigest = frozen.requestDigest;
    }
    const needsPresenceProof = lines.length > 0 && (!frozen || frozen.version !== 2 || frozen.lines.some(line => line.presentUnitIds === undefined));
    let imported = false;
    if (needsPresenceProof) {
      const raw = order.pricingSnapshot as { origin?: unknown } | null;
      imported = isImportedCreditOrigin(raw) || isImportedCreditOrigin(raw?.origin);
      if (!imported) {
        const redemptions = await tx.select({ sourceKey: s.accountCreditTransaction.sourceKey, sourceId: s.accountCreditTransaction.sourceId })
          .from(s.accountCreditTransaction).where(and(eq(s.accountCreditTransaction.storeId, storeId), eq(s.accountCreditTransaction.orderId, order.id),
            eq(s.accountCreditTransaction.kind, 'REDEEM'), eq(s.accountCreditTransaction.status, 'POSTED')));
        imported = redemptions.some(row => row.sourceKey !== null || row.sourceId !== null);
      }
    }
    // #517: every stock row first, in the shared order; the refund may name its lines in any other. A deadlock here was
    // swallowed below and left the stock effects pending.
    const sold = lines.length ? await tx.select({ variantId: s.orderLine.variantId }).from(s.orderLine)
      .where(and(eq(s.orderLine.storeId, storeId), inArray(s.orderLine.id, lines.map(line => line.orderLineId)))) : [];
    await lockStockRowsInOrder(tx, storeId, sold.flatMap(line => line.variantId ? [line.variantId] : []));
    for (const line of lines) {
      const selected = frozen?.version === 2 ? frozen.lines.find(unit => unit.orderLineId === line.orderLineId) : undefined;
      if (imported && selected?.presentUnitIds === undefined) throw new Error('Imported stock custody is unresolved');
      const currentQuantity = selected?.presentUnitIds?.length ?? line.quantity;
      const [row] = await tx.select().from(s.orderLine).where(eq(s.orderLine.id, line.orderLineId)).for('update');
      if (!row || row.orderId !== order.id) throw new Error('Refund line is missing');
      const unfulfilled = Math.min(currentQuantity, Math.max(0, row.quantity - row.fulfilledQty - row.cancelledQty));
      const returned = currentQuantity - unfulfilled;
      await tx.update(s.orderLine).set({ refundedQty: sql`${s.orderLine.refundedQty} + ${line.quantity}`,
        cancelledQty: sql`${s.orderLine.cancelledQty} + ${unfulfilled}` }).where(eq(s.orderLine.id, row.id));
      if (row.variantId) {
        if (unfulfilled) await tx.update(s.stock).set({ allocated: sql`greatest(0, ${s.stock.allocated} - ${unfulfilled})` }).where(eq(s.stock.variantId, row.variantId));
        if (line.restock && returned) {
          await tx.update(s.stock).set({ onHand: sql`${s.stock.onHand} + ${returned}` }).where(eq(s.stock.variantId, row.variantId));
          await tx.insert(s.stockMovement).values({ storeId, variantId: row.variantId, delta: returned, reason: 'refund_restock',
            refOrderId: order.id, actor: typeof metadata?.actor === 'string' ? metadata.actor : null });
        }
      }
    }
    const stockEffects: RefundStockEffects = { state: 'applied', requestDigest };
    await tx.update(s.refund).set({ metadata: { ...metadata, stockEffects } }).where(eq(s.refund.id, refund.id));
    await tx.execute(sql`RELEASE SAVEPOINT refund_stock_effects`);
    return stockEffects;
  } catch {
    await tx.execute(sql`ROLLBACK TO SAVEPOINT refund_stock_effects`);
    await tx.execute(sql`RELEASE SAVEPOINT refund_stock_effects`);
    const stockEffects: RefundStockEffects = { state: 'pending', requestDigest, reason: 'stock_effects_reconciliation_required' };
    await tx.update(s.refund).set({ metadata: { ...metadata, stockEffects } }).where(eq(s.refund.id, refund.id));
    return stockEffects;
  }
}

async function fullCreditMerchandiseProof(tx: Tx, storeId: string, order: typeof s.order.$inferSelect) {
  await tx.execute(sql`SAVEPOINT refund_merchandise_proof`);
  try {
    const lines = billedLines(await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, order.id)));
    const evidence = await readCurrentCreditEvidence(tx, { storeId, orderId: order.id });
    if (!evidence) throw new Error('Credit merchandise evidence missing');
    const current = readCurrentOrderPricingSnapshot(order.pricingSnapshot ?? evidence.importedOrigin, {
      currency: order.currency, orderLines: lines, mode: 'refund', creditEvidence: evidence, pricingSources: evidence.pricingSources });
    if (!current && evidence.importedSource) throw new Error('Imported merchandise domain is unresolved');
    // Native pre-snapshot orders retain their original unchanged quantity path.
    // Current pricing instead proves coverage by stable identity, so old counts
    // cannot conceal detached source units or units introduced by later edits.
    const domain = current ? Object.values(current.sourceRefundUnits).flat() : [];
    const consumed = new Set(current?.consumedSourceUnitIds ?? []);
    const full = current ? domain.length > 0 && domain.every(unit => consumed.has(unit.unitId)) :
      lines.length > 0 && lines.every(line => line.refundedQty >= refundQuantity(line));
    await tx.execute(sql`RELEASE SAVEPOINT refund_merchandise_proof`);
    return { full, pending: false };
  } catch {
    await tx.execute(sql`ROLLBACK TO SAVEPOINT refund_merchandise_proof`);
    await tx.execute(sql`RELEASE SAVEPOINT refund_merchandise_proof`);
    return { full: false, pending: true };
  }
}

async function revokeRefundLicenses(tx: Tx, storeId: string, orderId: string) {
  const now = new Date();
  const licenses = await tx.update(s.license).set({ status: 'revoked', updatedAt: now })
    .where(and(eq(s.license.storeId, storeId), eq(s.license.orderId, orderId))).returning({ id: s.license.id });
  if (licenses.length) await tx.update(s.licenseActivation).set({ state: 'revoked', revokedAt: now, updatedAt: now,
    generation: sql`${s.licenseActivation.generation} + 1` }).where(and(eq(s.licenseActivation.storeId, storeId),
    inArray(s.licenseActivation.licenseId, licenses.map(line => line.id)), eq(s.licenseActivation.state, 'active')));
}

/** A repaired receipt can finish zero-cash merchandise reversal on replay.
 * Existing settlement-operation identity & revoked activation guard dedupe it. */
async function retryCreditMerchandiseCompletion(tx: Tx, storeId: string, order: typeof s.order.$inferSelect,
  refund: typeof s.refund.$inferSelect) {
  const metadata = refund.metadata as { authority?: string; stockEffects?: RefundStockEffects; [key: string]: unknown } | null;
  if (metadata?.authority !== 'credit_merchandise' || refund.amount !== 0) return;
  if (refundMerchandiseCompletionProjection(metadata)?.state === 'applied') return;
  await tx.execute(sql`SAVEPOINT refund_merchandise_completion`);
  try {
    const proof = await fullCreditMerchandiseProof(tx, storeId, order);
    const basis = await orderRefundBasis(tx, storeId, order.id);
    if (proof.pending) throw new Error('Merchandise completion proof requires reconciliation');
    const fullReversal = proof.full && basis.refunded >= basis.captured;
    if (fullReversal) {
      await revokeRefundLicenses(tx, storeId, order.id);
      if (order.state !== 'Cancelled') {
        await tx.update(s.order).set({ state: 'Refunded', updatedAt: new Date() }).where(eq(s.order.id, order.id));
        await releaseOnFullRefundInSet(tx, { storeId, orderId: order.id, refundId: refund.id });
        await recordSettlementOperation(tx, { storeId, kind: 'order_refunded', operationId: order.id, orderId: order.id, mutations: [],
          effects: [{ kind: 'entitlement_reversal', payload: { orderId: order.id, reason: 'full_refund' } }], effectMode: 'deferred' });
      }
    }
    await tx.update(s.refund).set({ metadata: { ...metadata, merchandiseCompletion: { state: fullReversal ? 'applied' : 'incomplete' } } })
      .where(eq(s.refund.id, refund.id));
    await tx.execute(sql`RELEASE SAVEPOINT refund_merchandise_completion`);
  } catch {
    await tx.execute(sql`ROLLBACK TO SAVEPOINT refund_merchandise_completion`);
    await tx.execute(sql`RELEASE SAVEPOINT refund_merchandise_completion`);
    await tx.update(s.refund).set({ metadata: { ...metadata,
      merchandiseCompletion: { state: 'pending', reason: 'merchandise_completion_reconciliation_required' } } }).where(eq(s.refund.id, refund.id));
  }
}

/**
 * Read-only preview of what POST /v1/admin/returns/{id}/approve would reserve for each return request (integer cents):
 * the sum of refundLineCashAmount() over the request's lines, the same per-line function requestRefund uses with no
 * explicit amount and no shipping amount. Null when it cannot be computed here without the full refund engine: the
 * order carries a posted account-credit redemption (credit-unit allocation), the basis is unresolved, or the line
 * is missing. Takes no locks and writes nothing; the approve route remains the authority.
 */
export async function previewReturnRefundAmounts(tx: Tx, returns: ReadonlyArray<{ id: string; orderId: string }>): Promise<Map<string, number | null>> {
  const out = new Map<string, number | null>(returns.map(r => [r.id, null]));
  if (!returns.length) return out;
  const orderIds = [...new Set(returns.map(r => r.orderId))];
  const [orders, lineRows, returnLines, redemptions] = await Promise.all([
    tx.select({ id: s.order.id, currency: s.order.currency, pricingSnapshot: s.order.pricingSnapshot }).from(s.order).where(inArray(s.order.id, orderIds)),
    tx.select().from(s.orderLine).where(inArray(s.orderLine.orderId, orderIds)),
    tx.select().from(s.returnLine).where(inArray(s.returnLine.returnId, returns.map(r => r.id))),
    tx.select({ orderId: s.accountCreditTransaction.orderId }).from(s.accountCreditTransaction)
      .where(and(inArray(s.accountCreditTransaction.orderId, orderIds), eq(s.accountCreditTransaction.kind, 'REDEEM'), eq(s.accountCreditTransaction.status, 'POSTED'))),
  ]);
  const creditOrders = new Set(redemptions.map(r => r.orderId));
  for (const r of returns) {
    const order = orders.find(o => o.id === r.orderId);
    if (!order || creditOrders.has(order.id)) continue;
    try {
      const orderLines = billedLines(lineRows.filter(l => l.orderId === order.id));
      const picked = returnLines.filter(l => l.returnId === r.id);
      if (!picked.length) continue;
      const units = refundUnitBases(order, orderLines);
      let total = 0;
      for (const line of picked) {
        const row = orderLines.find(l => l.id === line.orderLineId);
        if (!row) throw new Error('missing line');
        total += refundLineCashAmount(row, line.quantity, units.get(row.id) ?? null, false);
      }
      if (Number.isSafeInteger(total)) out.set(r.id, total);
    } catch { /* not computable here: stays null */ }
  }
  return out;
}

/** #534: an agent moves no real money. Every settled payment of the order must be a provider's test-mode payment, and no
 *  store credit may have paid for it: a refund would make that credit spendable again. A payment without a mode counts as live. */
async function assertTestPaymentsOnly(tx: Tx, input: RefundRequest) {
  const payments = await tx.select({ method: s.payment.method, mode: s.payment.gatewayMode }).from(s.payment)
    .where(and(eq(s.payment.orderId, input.orderId), eq(s.payment.state, 'Settled')));
  const [redeemed] = await tx.select({ id: s.accountCreditTransaction.id }).from(s.accountCreditTransaction)
    .where(and(eq(s.accountCreditTransaction.orderId, input.orderId), eq(s.accountCreditTransaction.kind, 'REDEEM'))).limit(1);
  const test = payments.length > 0 && payments.every(p => ['stripe', 'nmi', 'sezzle'].includes(p.method) && p.mode === 'test');
  if (!test || redeemed || input.creditMerchandiseReturn) throw new RefundError(403, 'agents can refund only orders paid in test mode');
}

export async function requestRefund(input: RefundRequest, held?: HeldAdvisoryLocks) {
  if (!input.idempotencyKey || input.idempotencyKey.length > 200) throw new RefundError(400, 'A refund idempotency key is required');
  if (input.editId && input.source !== 'order_edit') throw new RefundError(400, 'Edit identity requires an order edit refund');
  if (input.editLines?.length && input.source !== 'order_edit') throw new RefundError(400, 'Edit refund lines require an order edit refund');
  if (input.editLines?.some(line => !line.orderLineId || !Number.isSafeInteger(line.quantity) || line.quantity < 1 || !Number.isSafeInteger(line.amount) || line.amount < 0) ||
      new Set(input.editLines?.map(line => line.orderLineId)).size !== (input.editLines?.length ?? 0)) throw new RefundError(400, 'Invalid order edit refund lines');
  if (input.source === 'order_edit' && (input.lines?.length || input.returnId || input.restock || input.shippingAmount || input.creditMerchandiseReturn)) {
    throw new RefundError(409, 'Order edit refunds transfer money only');
  }
  const key = 'refund:' + input.idempotencyKey, fingerprint = requestFingerprint(input);
  return withAdvisoryLock('refund:' + input.storeId + ':' + input.orderId, async () => {
    // STOREKIT §5.3: the order's lock set (licences L2, order L3, reservations L4) is taken
    // before any refund row is written; the request path never locks an order outside it.
    const prepared = await withLockedSet(input.storeId, { kind: 'order', orderId: input.orderId }, async tx => {
      let [order] = await tx.select().from(s.order).where(eq(s.order.id, input.orderId)).for('update');
      if (!order || order.deletedAt) throw new RefundError(404, 'Order not found');
      if (input.testPaymentsOnly) await assertTestPaymentsOnly(tx, input); // before the replay: that can finish a refund too
      assertImportedFinancialReconciliationAllowed(order.metadata);
      try { await assertNoPendingOrderEdit(tx, input.storeId, order.id, { allowEditId: input.source === 'order_edit' ? input.editId : undefined }); }
      catch (error) { throw new RefundError(409, error instanceof Error ? error.message : 'Resolve the pending order edit first'); }
      const [prior] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.idempotencyKey, key));
      if (prior) {
        if (prior.operation !== 'refund' || prior.orderId !== order.id) throw new RefundError(409, 'Idempotency key belongs to another refund');
        const [row] = await tx.select().from(s.refund).where(eq(s.refund.attemptId, prior.id));
        if (prior.fingerprint !== fingerprint && !legacyShippingReplay(input, prior.fingerprint, row)) throw new RefundError(409, 'Idempotency key belongs to another refund');
        if (!row) throw new RefundError(409, 'Refund reservation requires reconciliation');
        const resumeInternal = prior.method === 'credit_merchandise' && row.state === 'Pending' &&
          (row.metadata as { authority?: unknown } | null)?.authority === 'credit_merchandise';
        const resumeStock = row.state === 'Settled' && refundStockEffectsProjection(row.metadata)?.state === 'pending';
        if (resumeInternal) await finalizeRefund(tx, input.storeId, prior.id, { state: 'Settled', providerRef: null });
        else if (row.state === 'Settled') {
          if (isEditRefund(row.metadata) || resumeStock || prior.method === 'credit_merchandise') await finalizeRefund(tx, input.storeId, prior.id, { state: 'Settled', providerRef: row.providerRef });
          else await restoreSettledRefundCredit(tx, input.storeId, row);
        }
        const [current] = await tx.select().from(s.refund).where(eq(s.refund.id, row.id));
        const [store] = resumeInternal || resumeStock ? await tx.select({ slug: s.store.slug }).from(s.store).where(eq(s.store.id, input.storeId)) : [];
        return { existing: await refundView(tx, current!), storeSlug: store?.slug };
      }
      // A duplicate capture (D4) is refundable whatever the order's own state.
      const refundableState = ['Paid','PartiallyRefunded','Cancelled'].includes(order.state) ||
        (input.creditMerchandiseReturn === true && order.state === 'Refunded') ||
        (!!input.paymentId && order.state !== 'PendingPayment');
      if (!refundableState) throw new RefundError(409, 'Order is not refundable');
      const [rma] = input.returnId ? await tx.select().from(s.returnRequest)
        .where(and(eq(s.returnRequest.id, input.returnId), eq(s.returnRequest.orderId, order.id))).for('update') : [];
      if (input.returnId && (!rma || !['requested','approved','received'].includes(rma.status) || rma.refundId)) throw new RefundError(409, 'Return already resolved');
      const allPayments = await tx.select().from(s.payment).where(and(eq(s.payment.orderId, order.id), eq(s.payment.state, 'Settled'))).for('update');
      // D4: a duplicate capture (payment.metadata.duplicate) is money the order
      // never needed. It is refunded money-only (explicit paymentId): no lines,
      // no stock/qty effects, and it never counts toward the order's tenders.
      const payments = allPayments.filter(p => !isDuplicatePayment(p));
      const payment = input.paymentId ? allPayments.find(p => p.id === input.paymentId) : payments.length === 1 ? payments[0] : undefined;
      if (!payment) throw new RefundError(409, payments.length > 1 ? 'Select the payment to refund' : 'No settled payment to refund');
      const duplicate = isDuplicatePayment(payment);
      if (!duplicate && !['Paid','PartiallyRefunded','Cancelled'].includes(order.state) && !(input.creditMerchandiseReturn === true && order.state === 'Refunded')) throw new RefundError(409, 'Order is not refundable');
      if (duplicate && (input.lines?.length || input.returnId || input.restock || input.shippingAmount)) {
        throw new RefundError(409, 'A duplicate payment is refunded money-only (no lines, restock, return or shipping)');
      }
      const mode = payment.gatewayMode;
      const refunds = await tx.select().from(s.refund).where(eq(s.refund.orderId, order.id));
      const reserved = refunds.filter(r => r.paymentId === payment.id && r.state !== 'Failed').reduce((n,r) => n + r.amount, 0);
      const available = payment.amount - reserved;
      // `orderLineRows` are the stored rows; `orderLines` their BILLED view (quantity less edit-removed units), the only
      // quantity domain the refund engine reasons in: a unit an order edit removed is not refundable here, ever.
      const orderLineRows = await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, order.id)).for('update');
      const orderLines = billedLines(orderLineRows);
      // An order-edit refund's own refund_line rows attribute removed units; they reserve nothing in the billed domain.
      const reservations = (await tx.select({ lineId: s.refundLine.orderLineId, quantity: s.refundLine.quantity, refundId: s.refund.id, metadata: s.refund.metadata })
        .from(s.refundLine).innerJoin(s.refund, eq(s.refund.id, s.refundLine.refundId))
        .where(and(eq(s.refund.orderId, order.id), sql`${s.refund.state} <> 'Failed'`))).filter(line => !isEditRefund(line.metadata));
      const reservedQty = new Map<string, number>();
      for (const line of reservations) reservedQty.set(line.lineId, (reservedQty.get(line.lineId) ?? 0) + line.quantity);
      let lines = duplicate ? [] : input.lines ?? [];
      if (rma) lines = (await tx.select().from(s.returnLine).where(eq(s.returnLine.returnId, rma.id))).map(l => ({ orderLineId: l.orderLineId, quantity: l.quantity, restock: l.restock }));
      const explicitLines = lines.length > 0;
      const autoLines = !duplicate && input.source !== 'order_edit' && !lines.length && (input.restock || input.amount == null || input.amount === available);
      if (autoLines) {
        if (payments.length > 1 || (input.amount != null && input.amount !== available)) throw new RefundError(409, 'Choose lines when restocking a partial refund');
        lines = orderLines.map(l => ({ orderLineId: l.id, quantity: refundQuantity(l) - (reservedQty.get(l.id) ?? 0), restock: !!input.restock })).filter(l => l.quantity > 0);
      }
      const redemptions = await tx.select().from(s.accountCreditTransaction).where(and(
        eq(s.accountCreditTransaction.storeId, input.storeId), eq(s.accountCreditTransaction.orderId, order.id), eq(s.accountCreditTransaction.kind, 'REDEEM'), eq(s.accountCreditTransaction.status, 'POSTED')));
      let loadedCreditEvidence = redemptions.length ? await readCurrentCreditEvidence(tx, { storeId: input.storeId, orderId: order.id }) : null;
      const linkedPendingEdit = input.source === 'order_edit' && input.editId && loadedCreditEvidence?.pricingSources.some(row =>
        row.id === input.editId && isPendingEditStage(row.settlement));
      if (loadedCreditEvidence && !linkedPendingEdit) {
        // Freeze the first imported financial origin before any new refund,
        // including ordinary money-only refunds, can enter its baseline. A linked
        // pending edit keeps its validated durable before origin until activation.
        const anchored = await anchorImportedCreditOrigin(tx, { storeId: input.storeId, orderId: order.id });
        order = anchored.order;
        loadedCreditEvidence = anchored.evidence;
      }
      const creditEvidence = loadedCreditEvidence;
      let creditUnitReturns: CreditUnitReturns | null = null;
      let availableCreditUnits: Map<string, number[]> | null = null;
      let units: Map<string, number | readonly number[] | null>;
      try {
        if (creditEvidence && (lines.length || autoLines)) {
          const groups = new Map<string, { metadata: unknown; restored: boolean; lines: Array<{ orderLineId: string; quantity: number }> }>();
          for (const reservation of reservations) {
            const projection = refundCreditProjection(reservation.metadata);
            const group = groups.get(reservation.refundId) ?? { metadata: reservation.metadata,
              restored: projection?.state === 'posted' || projection?.state === 'not_applicable', lines: [] };
            group.lines.push({ orderLineId: reservation.lineId, quantity: reservation.quantity }); groups.set(reservation.refundId, group);
          }
          const reservedUnits = [...groups.entries()].map(([id, group]) => ({ ...group, restored: group.restored ||
            group.lines.every(line => creditEvidence.history.some(row => row.refundId === id && row.orderLineId === line.orderLineId)) }));
          availableCreditUnits = availableCreditRefundUnits(order, orderLines, creditEvidence, reservedUnits, creditEvidence.pricingSources);
          if (autoLines) lines = orderLines.map(line => ({ orderLineId: line.id, quantity: availableCreditUnits!.get(line.id)?.length ?? 0, restock: !!input.restock })).filter(line => line.quantity > 0);
          if (lines.length) creditUnitReturns = prepareCreditUnitReturns(order, orderLines, creditEvidence, lines, reservedUnits, creditEvidence.pricingSources);
        }
        units = lines.length ? refundUnitBases(order, orderLines, creditEvidence ?? undefined, creditEvidence?.pricingSources) : new Map();
      } catch { throw new RefundError(409, 'Refund unit basis, allocation or quantity requires reconciliation'); }
      const ids = new Set<string>();
      const snapshots = lines.map(line => {
        const row = orderLines.find(l => l.id === line.orderLineId);
        if (!row || ids.has(line.orderLineId) || !Number.isSafeInteger(line.quantity) || line.quantity < 1 ||
            line.quantity > (availableCreditUnits?.get(row.id)?.length ?? refundQuantity(row) - (reservedQty.get(row.id) ?? 0))) throw new RefundError(409, 'Invalid or already reserved refund quantity');
        ids.add(line.orderLineId);
        try {
          const basis = units.get(row.id) ?? null;
          const selected = creditUnitReturns?.lines.find(l => l.orderLineId === row.id);
          const cash = Array.isArray(basis) && selected ? selected.positions.map(position => basis[position]!) : basis;
          return { ...line, amount: refundLineCashAmount(row, line.quantity, cash, redemptions.length > 0) };
        }
        catch { throw new RefundError(409, 'Refund unit basis requires reconciliation'); }
      });
      // Order-edit unit attribution: the removed units, valid against what the edit really removed.
      const editSnapshots: Array<{ orderLineId: string; quantity: number; amount: number; restock: boolean }> = [];
      if (input.editLines?.length) {
        const staged = input.editId ? await (await import('../orders/order-edit-service.js')).stagedEditRemovedUnits(tx, { storeId: input.storeId, orderId: order.id, editId: input.editId }) : null;
        for (const line of input.editLines) {
          const row = orderLineRows.find(l => l.id === line.orderLineId);
          const removable = staged ? staged.get(line.orderLineId) ?? 0 : row?.editRemovedQty ?? 0;
          if (!row || line.quantity > removable) throw new RefundError(409, 'Order edit refund line exceeds the units the edit removed');
          // restock is false: removing unfulfilled units released their allocation in the edit; nothing came back on hand.
          editSnapshots.push({ ...line, restock: false });
        }
      }
      const itemsAmount = snapshots.reduce((n,l) => n+l.amount,0) + editSnapshots.reduce((n,l) => n+l.amount,0);
      if (input.source === 'order_edit' && input.amount != null && itemsAmount > input.amount) throw new RefundError(409, 'Order edit refund lines exceed the refund amount');
      // A separate shipping-refund amount only makes sense alongside explicit
      // lines (a full/no-lines refund's `available` already IS the whole
      // remaining balance, shipping included — adding it again there would
      // double-count). Ignored (never silently added) outside that branch.
      const shippingAmount = explicitLines && Number.isSafeInteger(input.shippingAmount) && input.shippingAmount! > 0 ? input.shippingAmount! : 0;
      const amount = input.amount ?? (explicitLines ? itemsAmount + shippingAmount : available);
      let creditAuthority: { redemptionId: string; accountId: string } | null = null;
      if (input.creditMerchandiseReturn === true) {
        if (duplicate || input.source || !explicitLines || amount !== 0 || itemsAmount !== 0 || shippingAmount !== 0 ||
            (input.shippingAmount != null && input.shippingAmount !== 0) || redemptions.length !== 1) {
          throw new RefundError(409, 'Credit merchandise return requires explicit zero-cash allocated quantities');
        }
        const restored = await tx.select().from(s.accountCreditTransaction).where(and(
          eq(s.accountCreditTransaction.storeId, input.storeId), eq(s.accountCreditTransaction.orderId, order.id), eq(s.accountCreditTransaction.kind, 'RESTORE')));
        try { creditAuthority = proveCreditMerchandiseReturn(redemptions[0], restored, snapshots.map(line => ({ ...line,
          originalIndexes: creditUnitReturns?.lines.find(l => l.orderLineId === line.orderLineId)?.originalIndexes }))); }
        catch { throw new RefundError(409, 'Credit merchandise allocation requires reconciliation'); }
        const [account] = await tx.select().from(s.accountCredit).where(and(eq(s.accountCredit.storeId, input.storeId), eq(s.accountCredit.id, creditAuthority.accountId)));
        if (!account || account.currency !== order.currency || (payment.currency && payment.currency !== order.currency)) throw new RefundError(409, 'Credit merchandise currency differs');
      } else {
        if (!Number.isSafeInteger(amount) || amount < 1 || amount > available) throw new RefundError(409, 'Refund exceeds the payment balance');
        if (!getProvider(payment.method)) throw new RefundError(409, 'Payment method does not support refunds');
        if (['nmi','sezzle','stripe'].includes(payment.method) && (mode !== 'test' && mode !== 'live')) throw new RefundError(409, 'Original payment mode is missing; reconcile it before refunding');
        if (payment.method === 'nmi' || payment.method === 'sezzle') {
          if (!payment.gatewayAccount) throw new RefundError(409, 'Original merchant account is missing');
          try {
            const account = await resolveGatewayAccount(input.storeId, payment.method, payment.gatewayAccount, mode as 'test'|'live');
            assertGatewayEnvironment(account, (payment.metadata as { gateway?: unknown } | null)?.gateway);
          }
          catch { throw new RefundError(503, 'Original merchant account is unavailable'); }
        }

      }
      const attemptId = randomUUID(), refundId = randomUUID();
      await tx.insert(s.paymentAttempt).values({ id: attemptId, storeId: input.storeId, orderId: order.id, paymentId: payment.id,
        operation: 'refund', method: creditAuthority ? 'credit_merchandise' : payment.method, accountId: creditAuthority?.accountId ?? payment.gatewayAccount ?? 'internal',
        mode: creditAuthority ? 'internal' : mode === 'test' ? 'test' : 'live', amount, currency: payment.currency ?? order.currency,
        idempotencyKey: key, fingerprint, context: { originalProviderRef: payment.providerRef, refundId, actor: input.actor, returnId: input.returnId ?? null,
          ...(creditAuthority ? { authority: 'credit_merchandise', redemptionId: creditAuthority.redemptionId } : {}),
          ...(!creditAuthority && payment.method === 'nmi' ? { nmiEnvironment: recordedNmiEnvironment((payment.metadata as { gateway?: unknown } | null)?.gateway, mode as 'test'|'live') } : {}) } });
      await tx.insert(s.refund).values({ id: refundId, storeId: input.storeId, orderId: order.id, paymentId: payment.id,
        attemptId, amount, itemsAmount, shippingAmount,
        adjustmentAmount: amount - itemsAmount - shippingAmount, state: 'Pending', reason: input.reason ?? rma?.reason ?? null,
        metadata: { actor: input.actor, returnId: input.returnId ?? null, effectsApplied: false,
          ...(snapshots.length ? { stockEffects: { state: 'pending', requestDigest: creditUnitReturns?.requestDigest ?? fingerprint } } : {}),
          ...(creditUnitReturns ? { creditUnitReturns } : {}), ...(creditAuthority ? { authority: 'credit_merchandise', redemptionId: creditAuthority.redemptionId } : {}), ...(input.source ? { source: input.source } : {}) } });
      if (input.editId) {
        const { bindPreparedEditRefund } = await import('../orders/order-edit-service.js');
        await bindPreparedEditRefund(tx, { storeId: input.storeId, orderId: order.id, editId: input.editId, refundId });
      }
      for (const line of [...snapshots, ...editSnapshots]) await tx.insert(s.refundLine).values({ storeId: input.storeId, refundId, ...line });
      if (rma) await tx.update(s.returnRequest).set({ status: 'approved', refundId, updatedAt: new Date() }).where(eq(s.returnRequest.id, rma.id));
      return { attemptId, payment, amount, currency: payment.currency ?? order.currency, orderId: order.id, creditMerchandise: creditAuthority !== null };
    });
    if ('existing' in prepared) {
      if (prepared.storeSlug) onStockChanged(prepared.storeSlug);
      return prepared.existing!;
    }
    const p = prepared.payment;
    let result: RefundResult;
    try {
      if (prepared.creditMerchandise) result = { state: 'Settled', providerRef: null };
      else {
        const gateway = p.method === 'nmi' || p.method === 'sezzle'
          ? await resolveGatewayAccount(input.storeId, p.method, p.gatewayAccount!, p.gatewayMode as 'test'|'live') : undefined;
        if (gateway) assertGatewayEnvironment(gateway, (p.metadata as { gateway?: unknown } | null)?.gateway);
        const provider = getProvider(p.method)!;
        result = provider.refundPayment ? await provider.refundPayment({
          providerRef: p.providerRef, amount: prepared.amount, currency: prepared.currency,
          stripeMode: p.gatewayMode as 'test'|'live', storeId: input.storeId, gateway, idempotencyKey: prepared.attemptId,
        }) : { state: 'Settled', providerRef: null };
      }
    } catch { result = { state: 'Pending', providerRef: null, errorMessage: 'Refund requires reconciliation' }; }
    // Finalize under the same order lock set (licence cascade rows included via the order plan).
    const finalized = await withLockedSet(input.storeId, { kind: 'order', orderId: prepared.orderId }, async tx => {
      const view = await finalizeRefund(tx, input.storeId, prepared.attemptId, result);
      const [store] = await tx.select({ slug: s.store.slug }).from(s.store).where(eq(s.store.id, input.storeId)).limit(1);
      return { view, storeSlug: store?.slug };
    }, { mustCommit: true }); // #512 (X-45): the provider may have moved the money; this record must commit.
    // finalizeRefund only ever touches stock.allocated/stock.onHand (unfulfilled
    // release + restock) once it reaches 'Settled' — call the zero-cache hook
    // AFTER this transaction has committed. A harmless superset: an idempotent
    // replay of an already-settled refund also lands here and re-triggers a
    // regeneration, which is safe (never wrong, just occasionally redundant).
    if (finalized.view.refundState === 'Settled' && finalized.storeSlug) onStockChanged(finalized.storeSlug);
    return finalized.view;
  }, held);
}

/**
 * SR-04/PAR-03: enqueue the customer refund-confirmation email at DEFINITIVE
 * settlement. Shared by the request-path finalizer (finalizeRefund) and the
 * webhook reconcile path for provider-initiated refunds — both run inside the
 * settlement transaction so a rollback drops the email, and the per-refund
 * dedupeKey makes replayed/double settlement a no-op (migration 0057). Missing
 * recipient (guest order, no contact email) skips the send silently — the
 * ledger row + audit trail still commit.
 */
export async function enqueueRefundSettledEmail(
  tx: Tx, storeId: string, refundRow: { id: string; orderId: string; amount: number },
): Promise<void> {
  const [order] = await tx.select().from(s.order).where(eq(s.order.id, refundRow.orderId)).limit(1);
  const [store] = await tx.select({ name: s.store.name, currency: s.store.currency, config: s.store.config })
    .from(s.store).where(eq(s.store.id, storeId)).limit(1);
  if (!order || !store || importedFinancialReconciliationRequired(order.metadata)) return;
  const [customer] = order.customerId
    ? await tx.select({ email: s.customer.email }).from(s.customer).where(eq(s.customer.id, order.customerId)).limit(1) : [];
  const contact = (order.metadata as { contact?: { email?: string } } | null)?.contact;
  const recipient = normalizeEmail(contact?.email || customer?.email || '');
  if (!recipient) return;
  const lines = await tx.select({ appKey: s.productVariant.appKey })
    .from(s.orderLine).leftJoin(s.productVariant, eq(s.productVariant.id, s.orderLine.variantId))
    .where(eq(s.orderLine.orderId, order.id));
  const [agg] = await tx.select({ total: sql<number>`coalesce(sum(${s.refund.amount}), 0)::int` })
    .from(s.refund).where(and(eq(s.refund.orderId, order.id), eq(s.refund.state, 'Settled')));
  await enqueueRefundConfirmation(tx, storeId,
    { name: store.name, currency: order.currency, appKey: pickEmailAppKey(lines.map((l) => l.appKey)), config: store.config },
    recipient,
    { code: order.code, amount: refundRow.amount, currency: order.currency,
      refundedTotal: agg?.total ?? refundRow.amount, grandTotal: order.grandTotal,
      details: await loadOrderEmailDetails(tx, order.id),
      dedupeKey: `refund_confirmation:${refundRow.id}` });
}

/** CALLER CONTRACT (STOREKIT §5.3): `tx` must be the transaction of a withLockedSet over this
 *  refund's order (requestRefund, the Sezzle reconcile loop, the gateway refund reconcile). The
 *  Stripe webhook's runMoney plans its refund payment's order before invoking reconciliation too.
 *  L2 licences, L3 order & L4 reservations are already held before the L5 attempt lock below;
 *  later order/licence writes re-take held rows, including shared revokeRefundLicenses calls. */
/** Transactional and monotonic: observed money remains settled while failed
 * stock or credit effects retain durable reconciliation state.
 *  THE shared finalizer (SR-04): the synchronous request path and the inbound
 *  webhook reconcile path both converge here, so stock/RMA/gift-card/order-state/
 *  audit/event/email effects run exactly once per refund attempt — whichever
 *  caller settles it first wins; later calls retry only deferred effects. */
export async function finalizeRefund(tx: Tx, storeId: string, attemptId: string, result: RefundResult) {
  const [ref] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, attemptId));
  if (!ref || ref.operation !== 'refund') throw new RefundError(404, 'Refund attempt not found');
  const [order] = await tx.select().from(s.order).where(eq(s.order.id, ref.orderId)).for('update');
  const [attempt] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, attemptId)).for('update');
  const [refund] = await tx.select().from(s.refund).where(eq(s.refund.attemptId, attemptId)).for('update');
  if (!order || !attempt || !refund) throw new RefundError(409, 'Refund reservation is incomplete');
  if (importedFinancialReconciliationRequired(order.metadata)) {
    // Keep provider observations monotonic without inventing stock, credit, or order effects.
    if (refund.providerRef && result.providerRef && refund.providerRef !== result.providerRef) throw new RefundError(409, 'Refund reference mismatch');
    const state = refund.state === 'Settled' ? 'Settled' : refund.state === 'Failed' && result.state !== 'Settled' ? 'Failed' : result.state;
    const providerRef = result.providerRef ?? refund.providerRef;
    const metadata = { ...(refund.metadata as Record<string, unknown> | null), financialReconciliation: { state: 'required', errorCode: 'IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED' } };
    await tx.update(s.refund).set({ state, providerRef, metadata }).where(eq(s.refund.id, refund.id));
    await tx.update(s.paymentAttempt).set({ status: state === 'Settled' ? 'settled' : state === 'Failed' ? 'failed' : providerRef ? 'pending' : 'unknown',
      providerRef, result: { state }, updatedAt: new Date() }).where(eq(s.paymentAttempt.id, attempt.id));
    return refundView(tx, { ...refund, state, providerRef, metadata });
  }
  // Already settled: never downgrade on a delayed/out-of-order status. A late
  // providerRef (e.g. internal tender reconciled by webhook) is still adopted.
  if (refund.state === 'Settled') {
    if (!refund.providerRef && result.providerRef) {
      await tx.update(s.refund).set({ providerRef: result.providerRef }).where(eq(s.refund.id, refund.id));
      await tx.update(s.paymentAttempt).set({ providerRef: result.providerRef, updatedAt: new Date() })
        .where(eq(s.paymentAttempt.id, attempt.id));
    }
    let replayRefund = refund;
    if ((refund.metadata as { stockEffects?: { state?: string } } | null)?.stockEffects?.state === 'pending') {
      const lines = await tx.select().from(s.refundLine).where(eq(s.refundLine.refundId, refund.id));
      const stockEffects = await applyRefundStockEffects(tx, storeId, order, refund, lines, attempt.fingerprint);
      replayRefund = { ...refund, metadata: { ...(refund.metadata as Record<string, unknown> | null), stockEffects } };
    }
    await restoreSettledRefundCredit(tx, storeId, replayRefund);
    if (attempt.method === 'credit_merchandise') {
      const [restoredRefund] = await tx.select().from(s.refund).where(eq(s.refund.id, refund.id));
      await retryCreditMerchandiseCompletion(tx, storeId, order, restoredRefund!);
    }
    if (isEditRefund(refund.metadata)) {
      const { activatePreparedOrderEdit } = await import('../orders/order-edit-service.js');
      await activatePreparedOrderEdit(tx, { storeId, orderId: order.id, refundId: refund.id });
    }
    const [current] = await tx.select().from(s.refund).where(eq(s.refund.id, refund.id));
    return refundView(tx, current!);
  }
  if (refund.providerRef && result.providerRef && refund.providerRef !== result.providerRef) throw new RefundError(409, 'Refund reference mismatch');
  if (refund.state === 'Failed' && result.state !== 'Settled') return refundView(tx, refund);
  const providerRef = result.providerRef ?? refund.providerRef;
  await tx.update(s.refund).set({ state: result.state, providerRef }).where(eq(s.refund.id, refund.id));
  // 'pending' vs 'unknown' tells operators whether a provider reference exists
  // at all: 'pending' = provider acknowledged a ref (awaiting settlement),
  // 'unknown' = the response was lost before any ref was persisted.
  await tx.update(s.paymentAttempt).set({ status: result.state === 'Settled' ? 'settled' : result.state === 'Failed' ? 'failed' : providerRef ? 'pending' : 'unknown',
    providerRef, result: { state: result.state }, updatedAt: new Date() }).where(eq(s.paymentAttempt.id, attempt.id));
  if (result.state !== 'Settled') return refundView(tx, { ...refund, state: result.state, providerRef });
  let details = refund.metadata as { actor?: string; returnId?: string | null; authority?: string; stockEffects?: RefundStockEffects; merchandiseCompletion?: unknown } | null;
  const creditMerchandise = attempt.method === 'credit_merchandise' && details?.authority === 'credit_merchandise' && refund.amount === 0;
  const lines = await tx.select().from(s.refundLine).where(eq(s.refundLine.refundId, refund.id));
  if (isEditRefund(refund.metadata)) {
    // An edit refund moves money only (no stock, refunded_qty or state effects); its refund_line rows merely attribute the
    // removed units and must account for exactly its items amount.
    if (refund.shippingAmount !== 0 || details?.returnId || lines.reduce((n, l) => n + l.amount, 0) !== refund.itemsAmount) throw new RefundError(409, 'Order edit refund must be money-only');
    if (attempt.method === 'gift_card') await creditGiftCardRefund(tx, storeId, order.id, refund.amount);
    await tx.update(s.refund).set({ metadata: { ...details, effectsApplied: true } }).where(eq(s.refund.id, refund.id));
    const { activatePreparedOrderEdit } = await import('../orders/order-edit-service.js');
    await activatePreparedOrderEdit(tx, { storeId, orderId: order.id, refundId: refund.id });
    await tx.insert(s.auditLog).values({ storeId, actor: details?.actor ?? 'gateway:reconciliation', entity: 'order', entityId: order.id,
      action: 'refund', fromState: order.state, toState: order.state, data: { refundId: refund.id, amount: refund.amount } });
    await emitEvent(tx, storeId, 'order.refunded', { code: order.code, amount: refund.amount, state: order.state, refundId: refund.id });
    await enqueueRefundSettledEmail(tx, storeId, refund);
    const [current] = await tx.select().from(s.refund).where(eq(s.refund.id, refund.id));
    return refundView(tx, current!);
  }
  const stockEffects = await applyRefundStockEffects(tx, storeId, order, refund, lines, attempt.fingerprint);
  details = { ...details, stockEffects };
  if (attempt.method === 'gift_card') await creditGiftCardRefund(tx, storeId, order.id, refund.amount);
  const [refundedPayment] = await tx.select().from(s.payment).where(eq(s.payment.id, refund.paymentId));
  if (refundedPayment && isDuplicatePayment(refundedPayment)) {
    // D4 money-only: returning a duplicate capture leaves the order, its
    // lines, stock, loyalty and licenses exactly as they were.
    await tx.update(s.refund).set({ metadata: { ...details, effectsApplied: true, duplicate: true } }).where(eq(s.refund.id, refund.id));
    await tx.insert(s.auditLog).values({ storeId, actor: details?.actor ?? 'gateway:reconciliation', entity: 'order', entityId: order.id,
      action: 'duplicate_payment_refunded', fromState: order.state, toState: order.state,
      data: { refundId: refund.id, paymentId: refundedPayment.id, amount: refund.amount, providerRef: refundedPayment.providerRef } });
    await enqueueRefundSettledEmail(tx, storeId, refund);
    return { refundId: refund.id, refundState: 'Settled' as const, state: order.state, refunded: refund.amount, pending: 0 };
  }
  const { captured, refunded } = await orderRefundBasis(tx, storeId, order.id);
  // LOYALTY-1: restore redeemed points and reverse earned points in
  // proportion to the money refunded so far (cumulative + idempotent per
  // refund; a reversal the balance can't cover is recorded as shortfall).
  // Skipped for an edit difference refund: the edit already posted its own earn
  // adjustment (order_edit_earn) and redeemed points stay as stored.
  if (!isEditRefund(refund.metadata)) await reconcileRefundLoyalty(tx, { storeId, orderId: order.id, refundId: refund.id, refunded, captured,
    actor: details?.actor ?? 'gateway:reconciliation' });
  const merchandiseProof = creditMerchandise ? await fullCreditMerchandiseProof(tx, storeId, order) : null;
  const fullReversal = creditMerchandise ? merchandiseProof!.full && refunded >= captured : captured > 0 && refunded >= captured;
  if (creditMerchandise) details = { ...details, merchandiseCompletion: merchandiseProof!.pending
    ? { state: 'pending', reason: 'merchandise_completion_reconciliation_required' }
    : { state: fullReversal ? 'applied' : 'incomplete' } };
  if (fullReversal) await revokeRefundLicenses(tx, storeId, order.id);
  // Order editing (G13): a refund that only hands back the difference of a
  // LOWERED edit total is not an item/return refund — the order keeps its state.
  // `null` = keep the current state (never writes a state value that could be 'Paid').
  const state: 'Cancelled' | 'Refunded' | 'PartiallyRefunded' | null = order.state === 'Cancelled' ? 'Cancelled'
    : creditMerchandise ? order.state === 'Refunded' ? 'Refunded' : fullReversal ? 'Refunded' : 'PartiallyRefunded'
    : isEditRefund(refund.metadata) && refunded < captured ? null
    : refunded >= captured ? 'Refunded' : 'PartiallyRefunded';
  await tx.update(s.order).set({ updatedAt: new Date(), ...(state ? { state } : {}) }).where(eq(s.order.id, order.id));
  // PAYMENT-TIMING §3.3 R5: a full refund releases the consumed holds that asked for it (deferred, not aborted, on a projection failure).
  if (state === 'Refunded' && (!creditMerchandise || fullReversal)) await releaseOnFullRefundInSet(tx, { storeId, orderId: order.id, refundId: refund.id });
  // Entitlement reversal for a full refund (worker effect; never runs in this transaction, X-45). One per order.
  if (state === 'Refunded' && (!creditMerchandise || fullReversal)) await recordSettlementOperation(tx, {
    storeId, kind: 'order_refunded', operationId: order.id, orderId: order.id, mutations: [],
    effects: [{ kind: 'entitlement_reversal', payload: { orderId: order.id, reason: 'full_refund' } }], effectMode: 'deferred',
  });
  if (details?.returnId) await tx.update(s.returnRequest).set({ status: 'refunded', refundId: refund.id, updatedAt: new Date() })
    .where(and(eq(s.returnRequest.id, details.returnId), eq(s.returnRequest.orderId, order.id)));
  await tx.update(s.refund).set({ metadata: { ...details, effectsApplied: true } }).where(eq(s.refund.id, refund.id));
  await tx.insert(s.auditLog).values({ storeId, actor: details?.actor ?? 'gateway:reconciliation', entity: 'order', entityId: order.id,
    action: 'refund', fromState: order.state, toState: state, data: { refundId: refund.id, amount: refund.amount } });
  await emitEvent(tx, storeId, 'order.refunded', { code: order.code, amount: refund.amount, state, refundId: refund.id });
  // PAR-03: definitive settlement — customer refund-confirmation email in the
  // same transaction, deduped by refund id (a replayed finalize can never
  // send twice; the early-return above already covered already-settled rows).
  await enqueueRefundSettledEmail(tx, storeId, refund);
  await restoreSettledRefundCredit(tx, storeId, { ...refund, state: 'Settled', metadata: { ...details, effectsApplied: true } });
  const [current] = await tx.select().from(s.refund).where(eq(s.refund.id, refund.id));
  return refundView(tx, current!);
}

/** Core's savepoint rolls back only credit posting on failure. Provider settlement
 * & merchandise effects remain durable; replay retries this exact refund identity. */
async function restoreSettledRefundCredit(tx: Tx, storeId: string, refund: typeof s.refund.$inferSelect) {
  const [payment] = await tx.select().from(s.payment).where(eq(s.payment.id, refund.paymentId));
  if (refund.state !== 'Settled' || !payment || isDuplicatePayment(payment) || isEditRefund(refund.metadata)) return;
  const result = await restoreRefundAfterSettlement(tx, { storeId, orderId: refund.orderId, refundId: refund.id });
  const creditRestoration = result.ok
    ? { state: result.value.length ? 'posted' : 'not_applicable', amount: result.value.reduce((sum, entry) => sum + entry.amount, 0) }
    : { state: 'reconciliation_required', amount: 0, errorCode: result.errorCode };
  await tx.update(s.refund).set({ metadata: { ...(refund.metadata as Record<string, unknown> | null), creditRestoration } }).where(eq(s.refund.id, refund.id));
}

/** D4: a Stripe capture recorded as a duplicate of an already-covered order. */
export function isDuplicatePayment(p: { metadata: unknown }): boolean {
  return (p.metadata as { duplicate?: unknown } | null)?.duplicate === true;
}

/**
 * ONE refund-state calculation, shared by the refund finalizer and the
 * Stripe/Sezzle dashboard reconcilers. Duplicate captures (and their refunds)
 * are money-only and excluded; order-edit difference refunds are netted out of
 * `captured` (the edit already lowered grandTotal) and never count as `refunded`.
 * Order state is Refunded only when merchandise refunds cover the NET captured.
 */
export async function orderRefundBasis(tx: Tx, storeId: string, orderId: string): Promise<{ captured: number; refunded: number; editRefunded: number }> {
  const allRefunds = await tx.select().from(s.refund)
    .where(and(eq(s.refund.storeId, storeId), eq(s.refund.orderId, orderId), eq(s.refund.state, 'Settled')));
  const payments = (await tx.select().from(s.payment)
    .where(and(eq(s.payment.storeId, storeId), eq(s.payment.orderId, orderId), eq(s.payment.state, 'Settled'))))
    .filter(p => !isDuplicatePayment(p));
  const counted = new Set(payments.map(p => p.id));
  const refunds = allRefunds.filter(r => counted.has(r.paymentId));
  const editRefunded = refunds.filter(r => isEditRefund(r.metadata)).reduce((n, r) => n + r.amount, 0);
  const refunded = refunds.filter(r => !isEditRefund(r.metadata)).reduce((n, r) => n + r.amount, 0);
  return { captured: payments.reduce((n, p) => n + p.amount, 0) - editRefunded, refunded, editRefunded };
}

/** Order state implied by net-captured vs merchandise-refunded; null = nothing refunded. */
export function refundStateFromBasis(b: { captured: number; refunded: number }): 'Refunded' | 'PartiallyRefunded' | null {
  if (b.refunded <= 0) return null;
  return b.captured > 0 && b.refunded >= b.captured ? 'Refunded' : 'PartiallyRefunded';
}
