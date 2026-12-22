import { assertImportedFinancialReconciliationAllowed } from '../orders/imported-financial-reconciliation.js';
import { billedLines } from '../orders/line-quantity.js';
import { createHash, randomUUID, timingSafeEqual } from 'node:crypto';
import { and, eq, inArray, ne, sql } from 'drizzle-orm';
import { withAdvisoryLock, withStore, type Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import { customerOwnsOrder } from '../auth/order-access.js';
import { resolveCustomer } from '../auth/session.js';
import { amountDueForOrder, applyPaymentResult, retryPreparedEditSettlement } from './settle.js';
import { getProvider, isPaymentMethodEnabled, type PaymentResult, type RefundResult } from './provider.js';
import { resolveConfiguredGatewayAccount, resolveGatewayAccount, gatewayIdentity, assertGatewayEnvironment, recordedNmiEnvironment, type GatewayMethod } from './gateway-account.js';
import { sezzleProvider } from './sezzle.js';
import { prepareSezzleSession } from './session-input.js';
import { nmiOrderReference } from './nmi.js';
import { queryNmiPayment, queryNmiPaymentObserved } from './nmi-query.js';
import { nmiTestModeMark } from './nmi-test-mode.js';
import { recordProviderObservationDetached } from './provider-observation.js';
import { listStripeRefunds, STRIPE_REFUND_ATTEMPT_KEY } from './stripe.js';
import { finalizeRefund } from './refunds.js';
import { orderIdByCode, withLockedSet, type HeldLocks } from '../db/locks.js';
import { checkPaymentAttempt, PAYMENT_POLICY_VETO_CODE, PaymentPolicyUnavailableError, PaymentPolicyVetoError } from './policy/host.js';
import type { PaymentProvider, PaymentPurpose, PolicyOrder } from './policy/types.js';
import { refundStateFromStripe } from './webhook-reconcile.js';
import { onStockChanged } from '../manifest/stock-hook.js';
import { assertNoPendingOrderEdit } from '../orders/edit-stage.js';

/** Order editing (G13): states where a positive amount due is a balance for an
 *  edited order rather than an unpaid order (same rule as routes/pay.ts). */
export const isBalanceState = (state: string) => state === 'Paid' || state === 'PartiallyRefunded';

export class GatewayPaymentError extends Error {
  /** Stable wire code when the call site has one (policy vetoes); otherwise derived from the message. */
  constructor(public status: 400 | 404 | 409 | 503, message: string,
    public code?: string, public extra?: { readonly state?: string }) { super(message); }
}

/** Maps a payment-policy failure to the gateway HTTP error. Anything else passes through. */
export function gatewayErrorFromPolicy(e: unknown): unknown {
  if (e instanceof PaymentPolicyVetoError) {
    return new GatewayPaymentError(409, e.veto.message, e.veto.code || PAYMENT_POLICY_VETO_CODE, e.veto.extra);
  }
  if (e instanceof PaymentPolicyUnavailableError) {
    return new GatewayPaymentError(503, 'Payment is temporarily unavailable; retry shortly', 'PAYMENT_POLICY_UNAVAILABLE');
  }
  return e;
}

/** Runs the beforePaymentAttempt hook for a payment path (policy host, inside the caller's tx). */
export async function policyBeforeAttempt(
  tx: Tx, held: HeldLocks,
  provider: PaymentProvider, purpose: PaymentPurpose, order: PolicyOrder,
): Promise<void> {
  try {
    await checkPaymentAttempt(tx, held, { provider, purpose, order });
  } catch (e) {
    throw gatewayErrorFromPolicy(e);
  }
}

export function receiptMatches(given: string | undefined, expected: string | null): boolean {
  if (!given || !expected) return false;
  const a = Buffer.from(given), b = Buffer.from(expected);
  return a.length === b.length && timingSafeEqual(a, b);
}
export async function ownedOrder(tx: Tx, code: string, receipt?: string, customerSession?: string | null) {
  // Explicit tenant predicate as well as RLS: a BYPASSRLS/superuser pool must
  // still never resolve another store's order by code + receipt token.
  const [order] = await tx.select().from(s.order)
    .where(and(eq(s.order.code, code), sql`${s.order.storeId} = nullif(current_setting('app.current_store', true), '')::uuid`))
    .limit(1).for('update');
  if (!order || order.deletedAt) throw new GatewayPaymentError(404, 'Order not found');
  let granted = receiptMatches(receipt, order.receiptToken);
  if (!granted && customerSession && order.customerId) {
    const customer = await resolveCustomer(tx, customerSession);
    granted = customerOwnsOrder(customer, order);
  }
  if (!granted) throw new GatewayPaymentError(404, 'Order not found');
  return order;
}
function view(attempt: typeof s.paymentAttempt.$inferSelect) {
  return { attemptId: attempt.id, status: attempt.status,
    ...(attempt.result as { checkoutUrl?: string; state?: string; message?: string } | null ?? {}) };
}

export async function startGatewayPayment(input: {
  storeId: string; code: string; method: GatewayMethod; config: unknown;
  idempotencyKey: string; receiptToken?: string; customerSession?: string | null; token?: string;
  /** #393: card brand + last 4 the storefront read from the tokenization callback (validated by the route). */
  card?: { brand: string; last4: string };
}) {
  const operation = input.method === 'sezzle' ? 'session' : 'charge';
  return withAdvisoryLock('pay:' + input.storeId + ':' + input.code, async () => {
    // Plan → lock → verify (PAYMENT-TIMING §3.5): the order id is read unlocked for planning, then
    // the order set is taken before ownership, the policy hook and the attempt insert.
    const orderId = await orderIdByCode(input.storeId, input.code);
    if (!orderId) throw new GatewayPaymentError(404, 'Order not found');
    const prepared = await withLockedSet(input.storeId, { kind: 'order', orderId }, async (tx, held) => {
      const order = await ownedOrder(tx, input.code, input.receiptToken, input.customerSession);
      assertImportedFinancialReconciliationAllowed(order.metadata);
      // Order editing (G13): a Paid / PartiallyRefunded order with a positive
      // amount due is a BALANCE payment for an edit that raised the total. It is
      // a second payment on the order, so its idempotency key is namespaced by
      // the number of settled tenders (mirrors routes/pay.ts ':balance:<n>') —
      // a later balance after another edit gets a fresh key even if a client
      // reuses one. A raw-key hit still replays the earlier (pre-balance)
      // attempt, so a retried checkout request keeps its old answer.
      const balance = isBalanceState(order.state);
      // Policy veto point (PAYMENT-TIMING §3.6): before the replay lookup, so a replay is vetoed too.
      await policyBeforeAttempt(tx, held, input.method, balance ? 'balance' : 'checkout', order);
      const durable = await retryPreparedEditSettlement(tx, input.storeId, order.id, { method: input.method, idempotencyKey: input.idempotencyKey });
      if (durable) return { existing: durable.attempt };
      if (!isPaymentMethodEnabled(input.config, input.method)) throw new GatewayPaymentError(409, 'Payment method disabled');
      let account;
      try { account = await resolveConfiguredGatewayAccount(input.storeId, input.method, input.config); }
      catch { throw new GatewayPaymentError(503, 'Payment account is not configured'); }
      const { preparedEditTender, bindPreparedEditTender } = await import('../orders/order-edit-service.js');
      const editTender = await preparedEditTender(tx, { storeId: input.storeId, orderId: order.id });
      try { await assertNoPendingOrderEdit(tx, input.storeId, order.id, { allowEditId: editTender?.editId }); }
      catch (error) { throw new GatewayPaymentError(409, error instanceof Error ? error.message : 'Resolve the pending order edit first', 'ORDER_EDIT_PENDING'); }
      let attemptKey = editTender ? `${input.idempotencyKey}:edit:${editTender.editId}` : input.idempotencyKey;
      if (balance && !editTender) {
        const [n] = await tx.select({ n: sql<number>`count(*)::int` }).from(s.payment)
          .where(and(eq(s.payment.orderId, order.id), eq(s.payment.state, 'Settled')));
        attemptKey = `${input.idempotencyKey}:balance:${n?.n ?? 0}`;
      }
      const found = await tx.select().from(s.paymentAttempt)
        .where(inArray(s.paymentAttempt.idempotencyKey, editTender ? [attemptKey] : balance ? [input.idempotencyKey, attemptKey] : [input.idempotencyKey])).limit(2);
      const existing = found.find((a) => a.idempotencyKey === input.idempotencyKey) ?? found[0];
      if (existing) {
        if (existing.orderId !== order.id || existing.method !== input.method || existing.operation !== operation) {
          throw new GatewayPaymentError(409, 'Idempotency key belongs to a different payment');
        }
        if (existing.status === 'settled') {
          await retryPreparedEditSettlement(tx, input.storeId, order.id, { paymentAttemptId: existing.id });
          return { existing };
        }
        if (existing.accountId !== account.accountId || existing.mode !== account.mode) throw new GatewayPaymentError(409, 'Idempotency key belongs to a different payment');
        try { assertGatewayEnvironment(account, existing.context); }
        catch { throw new GatewayPaymentError(409, 'Payment gateway environment changed; restore the original account configuration'); }
        if (editTender) await bindPreparedEditTender(tx, { storeId: input.storeId, orderId: order.id, editId: editTender.editId, paymentAttemptId: existing.id });
        return { existing };
      }
      if (order.state !== 'PendingPayment' && !balance) throw new GatewayPaymentError(409, 'Order is not payable');
      const [active] = await tx.select({ id: s.paymentAttempt.id }).from(s.paymentAttempt)
        .where(and(eq(s.paymentAttempt.orderId, order.id), inArray(s.paymentAttempt.status, ['processing','unknown','pending']))).limit(1);
      if (active) throw new GatewayPaymentError(409, 'Resolve the existing payment before starting another');
      const amount = editTender?.amount ?? await amountDueForOrder(tx, input.storeId, order.id, order.grandTotal);
      if (editTender && editTender.currency !== order.currency) throw new GatewayPaymentError(409, 'Order edit tender currency differs');
      if (amount <= 0) throw new GatewayPaymentError(409, 'Order is already paid');
      if (input.method === 'nmi' && !input.token) throw new GatewayPaymentError(400, 'Payment token required');
      // Billed view: a unit an order edit removed is not part of the checkout session handed to the gateway.
      const lines = billedLines(await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, order.id)));
      const adjustments = input.method === 'sezzle'
        ? await tx.select({ label: s.orderAdjustment.label, amount: s.orderAdjustment.amount }).from(s.orderAdjustment)
          .where(and(eq(s.orderAdjustment.orderId, order.id), eq(s.orderAdjustment.storeId, input.storeId))) : [];
      const [customer] = order.customerId
        ? await tx.select().from(s.customer).where(eq(s.customer.id, order.customerId)).limit(1) : [];
      const attemptId = randomUUID();
      let session;
      if (input.method === 'sezzle') {
        try {
          // This is an additional tender, not the unpublished proposed cart.
          // Its server-derived single line reconciles exactly to the amount due.
          const sessionOrder = editTender ? { ...order, subtotal: amount, grandTotal: amount, discountTotal: 0, shippingTotal: 0, taxTotal: 0 } : order;
          const sessionLines = editTender ? [{ variantName: `Order ${order.code} balance`, variantSku: 'order-edit-balance', quantity: 1, unitPrice: amount }] : lines;
          session = prepareSezzleSession({ order: sessionOrder, lines: sessionLines, adjustments: editTender ? [] : adjustments, account, amount, attemptId, customer,
            storefrontUrl: (input.config as { storefrontUrl?: string } | null)?.storefrontUrl, balance });
        } catch (error) {
          throw new GatewayPaymentError(400, error instanceof Error ? error.message : 'Invalid checkout details');
        }
      }
      const context = gatewayIdentity(account);
      const fingerprint = createHash('sha256').update(JSON.stringify({
        orderId: order.id, operation, amount, currency: order.currency, ...context,
      })).digest('hex');
      const [attempt] = await tx.insert(s.paymentAttempt).values({
        id: attemptId, storeId: input.storeId, orderId: order.id, operation, method: input.method,
        accountId: account.accountId, mode: account.mode, amount, currency: order.currency,
        idempotencyKey: attemptKey, fingerprint,
        // NMI: the `orderid` sent on the sale (order code + attempt suffix) — the
        // recovery/verify query keys on it. Attempts without it used the attempt id.
        context: input.method === 'nmi' ? { ...context, orderReference: nmiOrderReference(order.code, attemptId) } : context,
      }).returning();
      if (editTender) await bindPreparedEditTender(tx, { storeId: input.storeId, orderId: order.id, editId: editTender.editId, paymentAttemptId: attempt!.id });
      return { attempt: attempt!, order, session, account };
    });
    if ('existing' in prepared) return view(prepared.existing!);
    const { attempt, order, session, account } = prepared;
    const common = { storeId: input.storeId, orderCode: input.code, amount: attempt.amount,
      currency: attempt.currency, attemptId: attempt.id, gateway: account };
    if (input.method === 'sezzle') {
      try {
        const result = await sezzleProvider.createSession(session!);
        return withStore(input.storeId, async tx => {
          const [updated] = await tx.update(s.paymentAttempt).set({
            status: 'pending', providerRef: result.providerRef,
            result: { checkoutUrl: result.checkoutUrl }, updatedAt: new Date(),
          }).where(eq(s.paymentAttempt.id, attempt.id)).returning();
          return view(updated!);
        });
      } catch {
        await markUnknown(input.storeId, attempt.id, 'Sezzle session requires reconciliation');
        throw new GatewayPaymentError(409, 'Sezzle session could not be confirmed; contact the store');
      }
    }
    const result = await getProvider('nmi')!.createPayment({
      ...common, token: input.token, billingAddress: (order.billingAddress ?? order.shippingAddress ?? {}) as Record<string, unknown>,
    });
    // #393: the receipt's card line (order-facts.ts cardFactsFromMetadata) — brand + last 4 only, on a settled charge.
    const card = input.card && result.state === 'Settled' ? { brand: input.card.brand, last4: input.card.last4 } : undefined;
    return finishAttempt(input.storeId, attempt.id, card ? { ...result, metadata: { ...(result.metadata ?? {}), card } } : result);
  });
}

async function markUnknown(storeId: string, id: string, reason: string) {
  await withStore(storeId, async tx => {
    await tx.update(s.paymentAttempt).set({
      status: 'unknown', result: { error: reason }, updatedAt: new Date(),
    }).where(eq(s.paymentAttempt.id, id));
  });
}

export async function finishAttempt(storeId: string, id: string, result: PaymentResult) {
  // STOREKIT §5.8 #2: the order (L3) is locked before the attempt (L5). The attempt's
  // order id is read unlocked for planning; the attempt itself is re-read FOR UPDATE under the set.
  const [pre] = await withStore(storeId, tx =>
    tx.select({ orderId: s.paymentAttempt.orderId }).from(s.paymentAttempt).where(eq(s.paymentAttempt.id, id)).limit(1));
  if (!pre) throw new GatewayPaymentError(404, 'Payment not found');
  return withLockedSet(storeId, { kind: 'order', orderId: pre.orderId }, async tx => {
    const [attempt] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, id)).limit(1).for('update');
    if (!attempt) throw new GatewayPaymentError(404, 'Payment not found');
    if (attempt.status === 'settled') {
      await retryPreparedEditSettlement(tx, storeId, attempt.orderId, { paymentAttemptId: attempt.id });
      return view(attempt);
    }
    const [order] = await tx.select().from(s.order).where(eq(s.order.id, attempt.orderId)).limit(1).for('update');
    if (!order) throw new GatewayPaymentError(404, 'Order not found');
    // #378: NMI test mode is an NMI-side switch. A settled NMI result proven to be a test-mode transaction is recorded as
    // test (attempt + payment), whatever mode SellRight is configured for; the configured mode stays in metadata.
    const testMark = attempt.method === 'nmi' && attempt.mode === 'live' && result.state === 'Settled' ? nmiTestModeMark(result.metadata) : null;
    const mode = testMark ? 'test' : attempt.mode;
    const metadata = {
      ...(result.metadata as Record<string, unknown> | null ?? {}),
      ...(testMark ? { testMode: { ...testMark, configuredMode: attempt.mode } } : {}),
      gateway: { accountId: attempt.accountId, storeId, method: attempt.method, mode,
        ...(attempt.method === 'nmi' ? { nmiEnvironment: recordedNmiEnvironment(attempt.context, attempt.mode) } : {}) },
    };
    const applied = result.providerRef ? await applyPaymentResult(tx, {
      storeId, order, method: attempt.method, result: { ...result, metadata }, amount: attempt.amount, paymentAttemptId: attempt.id,
    }) : { orderState: order.state, paymentState: result.state };
    const status = result.state === 'Settled' ? 'settled'
      : result.state === 'Failed' || result.state === 'Declined' ? 'failed'
      : (result.metadata as Record<string, unknown> | null)?.needsReconciliation ? 'unknown' : 'pending';
    const [payment] = result.providerRef ? await tx.select({ id: s.payment.id }).from(s.payment).where(and(
      eq(s.payment.storeId, storeId), eq(s.payment.orderId, order.id), eq(s.payment.method, attempt.method), eq(s.payment.providerRef, result.providerRef),
      sql`coalesce(${s.payment.gatewayAccount}, '') = ${attempt.accountId}`, sql`coalesce(${s.payment.gatewayMode}, '') = ${mode}`,
    )).limit(1) : [];
    const [updated] = await tx.update(s.paymentAttempt).set({
      status, providerRef: result.providerRef, ...(testMark ? { mode } : {}), ...(payment ? { paymentId: payment.id } : {}),
      result: { state: applied.orderState, payment: result.state,
        ...(status === 'unknown' ? { error: 'Payment requires reconciliation' } : {}),
        // Customer-safe copy only (providers never put raw gateway text in
        // errorMessage) — lets the storefront explain a decline/duplicate.
        ...((status === 'failed' || status === 'unknown') && result.errorMessage ? { message: result.errorMessage } : {}) },
      updatedAt: new Date(),
    }).where(eq(s.paymentAttempt.id, id)).returning();
    return view(updated!);
  }, { mustCommit: true }); // X-45: every caller runs after the provider has moved money.
}

export async function verifySezzleAttempt(storeId: string, id: string) {
  const [attempt] = await withStore(storeId, tx =>
    tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, id)).limit(1));
  if (!attempt || attempt.method !== 'sezzle') throw new GatewayPaymentError(404, 'Sezzle payment not found');
  if (attempt.status === 'settled') return finishAttempt(storeId, id, { state: 'Settled', providerRef: attempt.providerRef });
  if (!attempt.providerRef) throw new GatewayPaymentError(404, 'Sezzle payment not found');
  const [order] = await withStore(storeId, tx =>
    tx.select({ code: s.order.code }).from(s.order).where(eq(s.order.id, attempt.orderId)).limit(1));
  if (!order) throw new GatewayPaymentError(404, 'Order not found');
  return withAdvisoryLock('pay:' + storeId + ':' + order.code, async () => {
    const account = await resolveGatewayAccount(storeId, 'sezzle', attempt.accountId, attempt.mode as 'test' | 'live');
    const result = await sezzleProvider.createPayment({
      storeId, orderCode: order.code,
      attemptId: (attempt.context as { orderReference?: string } | null)?.orderReference ?? id, amount: attempt.amount,
      currency: attempt.currency, gateway: account, token: attempt.providerRef,
    });
    // De-fork 2.9: observedStatus is present only after a successful GET whose
    // identity matched this attempt; it never reaches the ledger.
    const { observedStatus, ...settlement } = result;
    if (observedStatus) await recordProviderObservationDetached(storeId, { attemptId: id }, { status: observedStatus });
    return finishAttempt(storeId, id, settlement);
  });
}

export async function readGatewayAttempt(input: {
  storeId: string; code: string; id: string; receiptToken?: string; customerSession?: string | null;
}) {
  return withStore(input.storeId, async tx => {
    const order = await ownedOrder(tx, input.code, input.receiptToken, input.customerSession);
    const [attempt] = await tx.select().from(s.paymentAttempt)
      .where(and(eq(s.paymentAttempt.id, input.id), eq(s.paymentAttempt.orderId, order.id))).limit(1);
    if (!attempt) throw new GatewayPaymentError(404, 'Payment not found');
    return { ...view(attempt), method: attempt.method };
  });
}

/**
 * SR-04: provider-verified reconciliation for a REFUND attempt — the operator
 * recovery path behind POST /v1/admin/payment-reconciliation/:id/verify.
 * Generic verification must not silently reject refund attempts: the provider
 * is queried read-only for the refund's real outcome, then the SAME
 * finalizeRefund the request path and webhook path share applies it — so
 * stock/RMA/gift-card/order/email effects still run exactly once.
 *
 * Correlation mirrors the webhook path: a stamped attempt id (Stripe refund
 * metadata), an operator-bound providerRef, or a unique unclaimed provider
 * refund matching the reserved amount. Anything ambiguous stays unresolved
 * (the attempt remains operator-visible in the reconciliation list) rather
 * than guessing — a wrong bind would apply another refund's stock effects.
 */
async function reconcileRefundAttempt(storeId: string, id: string) {
  const first = await withStore(storeId, async tx => {
    const [attempt] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, id)).limit(1);
    const [refund] = await tx.select().from(s.refund).where(eq(s.refund.attemptId, id)).limit(1);
    const [payment] = refund ? await tx.select().from(s.payment).where(eq(s.payment.id, refund.paymentId)).limit(1) : [];
    return { attempt, refund, payment };
  });
  if (!first.attempt) throw new GatewayPaymentError(404, 'Refund attempt not found');
  return withAdvisoryLock('refund:' + storeId + ':' + first.attempt.orderId, async () => {
    // Re-read inside the lock — a concurrent finalize (request retry or
    // webhook) may have settled the reservation while we waited.
    // Unlocked re-read: the row lock is taken by the order set below (an attempt lock here
    // would precede the order lock, STOREKIT §5.1).
    const fresh = await withStore(storeId, async tx => {
      const [attempt] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, id)).limit(1);
      const [refund] = await tx.select().from(s.refund).where(eq(s.refund.attemptId, id)).limit(1);
      const [payment] = refund ? await tx.select().from(s.payment).where(eq(s.payment.id, refund.paymentId)).limit(1) : [];
      // Provider refs already claimed by OTHER refund rows on this payment —
      // they can never be ours (exactly-once guard against double-binding).
      const claimed = refund ? (await tx.select({ providerRef: s.refund.providerRef }).from(s.refund)
        .where(and(eq(s.refund.paymentId, refund.paymentId), ne(s.refund.id, refund.id), sql`${s.refund.providerRef} IS NOT NULL`)))
        .map((row) => row.providerRef!) : [];
      return { attempt, refund, payment, claimed: new Set(claimed) };
    });
    const { attempt, refund, payment, claimed } = fresh;
    if (!attempt || !refund) throw new GatewayPaymentError(409, 'Refund reservation is incomplete');
    let result: RefundResult;
    if (refund.state === 'Settled') result = { state: 'Settled', providerRef: refund.providerRef };
    else try {
      result = await discoverRefundOutcome(storeId, attempt, refund, payment, claimed);
    } catch (error) {
      if (error instanceof GatewayPaymentError) throw error;
      result = { state: 'Pending', providerRef: refund.providerRef ?? attempt.providerRef,
        errorMessage: 'Provider verification unavailable' };
    }
    const { finalized, storeSlug } = await withLockedSet(storeId, { kind: 'order', orderId: attempt.orderId }, async tx => {
      const view = await finalizeRefund(tx, storeId, id, result);
      const [store] = await tx.select({ slug: s.store.slug }).from(s.store).where(eq(s.store.id, storeId)).limit(1);
      return { finalized: view, storeSlug: store?.slug };
    }, { mustCommit: true }); // #512 (X-45)
    // Zero-cache stock rule: finalizeRefund only ever touches stock once it
    // reaches 'Settled' (release of unfulfilled qty + optional restock) — fire
    // AFTER this commit, mirroring payments/refunds.ts's own requestRefund path.
    if (finalized.refundState === 'Settled' && storeSlug) onStockChanged(storeSlug);
    return { attemptId: id,
      status: result.state === 'Settled' ? 'settled' : result.state === 'Failed' ? 'failed' : (result.providerRef ? 'pending' : 'unknown'),
      ...finalized };
  });
}

/** Read-only provider outcome for a pending/unknown refund attempt. */
async function discoverRefundOutcome(
  storeId: string,
  attempt: typeof s.paymentAttempt.$inferSelect,
  refund: typeof s.refund.$inferSelect,
  payment: typeof s.payment.$inferSelect | undefined,
  claimed: Set<string>,
): Promise<RefundResult> {
  const bound = refund.providerRef ?? attempt.providerRef;
  if (attempt.method === 'stripe') {
    const mode = attempt.mode === 'live' ? 'live' as const : 'test' as const;
    if (!payment?.providerRef) {
      return { state: 'Pending', providerRef: bound, errorMessage: 'Original payment has no provider reference' };
    }
    const refunds = await listStripeRefunds(storeId, mode, payment.providerRef);
    if (bound) {
      const found = refunds.find((r) => r.id === bound);
      if (!found) return { state: 'Pending', providerRef: bound, errorMessage: 'Bound provider refund not found' };
      if (found.amount !== attempt.amount) throw new GatewayPaymentError(409, 'Bound provider refund amount does not match the reservation');
      return { state: refundStateFromStripe(found.status), providerRef: found.id };
    }
    // The provider refund we created carries our attempt id in metadata.
    const stamped = refunds.filter((r) => r.metadata?.[STRIPE_REFUND_ATTEMPT_KEY] === attempt.id);
    if (stamped.length > 1) throw new GatewayPaymentError(409, 'Multiple provider refunds claim this attempt');
    if (stamped.length === 1) {
      const r = stamped[0]!;
      if (claimed.has(r.id)) throw new GatewayPaymentError(409, 'Provider refund already bound to another refund row');
      if (r.amount !== attempt.amount) throw new GatewayPaymentError(409, 'Provider refund amount does not match the reservation');
      return { state: refundStateFromStripe(r.status), providerRef: r.id };
    }
    // Pre-metadata refund whose response was lost: a unique unclaimed,
    // unstamped provider refund matching the reserved amount is the bind.
    const free = refunds.filter((r) => !claimed.has(r.id) && !r.metadata?.[STRIPE_REFUND_ATTEMPT_KEY] && r.amount === attempt.amount);
    if (free.length > 1) throw new GatewayPaymentError(409, 'Ambiguous provider refunds — bind the provider reference explicitly');
    if (free.length === 1) return { state: refundStateFromStripe(free[0]!.status), providerRef: free[0]!.id };
    return { state: 'Pending', providerRef: null, errorMessage: 'No matching provider refund found' };
  }
  if (attempt.method === 'sezzle') {
    if (!payment?.providerRef) {
      return { state: 'Pending', providerRef: bound, errorMessage: 'Original payment has no provider reference' };
    }
    const account = await resolveGatewayAccount(storeId, 'sezzle', attempt.accountId, attempt.mode as 'test' | 'live');
    const order = await sezzleProvider.getOrder(account, payment.providerRef);
    const refunds = (order.authorization?.refunds ?? []).filter((r) => r?.uuid);
    if (bound) {
      const found = refunds.find((r) => r.uuid === bound);
      if (!found) return { state: 'Pending', providerRef: bound, errorMessage: 'Bound provider refund not found' };
      if (found.amount?.amount_in_cents !== attempt.amount || found.amount?.currency !== attempt.currency) {
        throw new GatewayPaymentError(409, 'Bound provider refund amount does not match the reservation');
      }
      return { state: 'Settled', providerRef: found.uuid };
    }
    const free = refunds.filter((r) => !claimed.has(r.uuid) &&
      r.amount?.amount_in_cents === attempt.amount && r.amount?.currency === attempt.currency);
    if (free.length > 1) throw new GatewayPaymentError(409, 'Ambiguous provider refunds — bind the provider reference explicitly');
    if (free.length === 1) return { state: 'Settled', providerRef: free[0]!.uuid };
    return { state: 'Pending', providerRef: null, errorMessage: 'No matching provider refund found' };
  }
  if (attempt.method === 'nmi') {
    const account = await resolveGatewayAccount(storeId, 'nmi', attempt.accountId, attempt.mode as 'test' | 'live');
    assertGatewayEnvironment(account, attempt.context);
    const res = await queryNmiPayment({ account, amount: attempt.amount, currency: attempt.currency, operation: 'refund',
      // The refund transact call keyed orderid by the refund attempt id —
      // query.php therefore answers on the attempt's own reference.
      orderReference: attempt.id, providerRef: bound });
    // A known reference alone is not proof of refund settlement.
    if (res.state === 'Settled' && res.providerRef) {
      return { state: 'Settled', providerRef: res.providerRef };
    }
    return { state: 'Pending', providerRef: bound, errorMessage: res.errorMessage ?? 'NMI refund requires reconciliation' };
  }
  // Internal tenders (manual/cod/gift_card) have no gateway call — a stuck
  // Pending row means the process died between the synchronous provider
  // result and finalize; settle it now.
  return { state: 'Settled', providerRef: bound };
}

export async function verifyGatewayAttempt(storeId: string, id: string) {
  const [attempt] = await withStore(storeId, tx => tx.select().from(s.paymentAttempt)
    .where(eq(s.paymentAttempt.id, id)).limit(1));
  if (!attempt) throw new GatewayPaymentError(404, 'Payment not found');
  if (attempt.operation === 'refund') return reconcileRefundAttempt(storeId, id);
  if (attempt.status === 'settled' && ((attempt.method === 'nmi' && attempt.operation === 'charge') || (attempt.method === 'sezzle' && attempt.operation === 'session'))) {
    return finishAttempt(storeId, id, { state: 'Settled', providerRef: attempt.providerRef });
  }
  if (attempt.method === 'sezzle') return verifySezzleAttempt(storeId, id);
  if (attempt.method !== 'nmi' || attempt.operation !== 'charge') {
    throw new GatewayPaymentError(409, 'This operation requires separate reconciliation');
  }
  const [order] = await withStore(storeId, tx => tx.select().from(s.order)
    .where(eq(s.order.id, attempt.orderId)).limit(1));
  if (!order) throw new GatewayPaymentError(404, 'Order not found');
  return withAdvisoryLock('pay:' + storeId + ':' + order.code, async () => {
    const account = await resolveGatewayAccount(storeId, 'nmi', attempt.accountId, attempt.mode as 'test' | 'live');
    try { assertGatewayEnvironment(account, attempt.context); }
    catch { throw new GatewayPaymentError(409, 'Payment gateway environment changed; restore the original account configuration'); }
    const { result, observedStatus } = await queryNmiPaymentObserved({ account, amount: attempt.amount, currency: attempt.currency,
      orderReference: (attempt.context as { orderReference?: string } | null)?.orderReference ?? attempt.id,
      providerRef: attempt.providerRef });
    // De-fork 2.9: only a successful, attempt-bound retrieval advances the
    // observation; an unavailable query leaves the previous one in place.
    if (observedStatus) await recordProviderObservationDetached(storeId, { attemptId: id }, { status: observedStatus });
    return finishAttempt(storeId, id, result);
  });
}
