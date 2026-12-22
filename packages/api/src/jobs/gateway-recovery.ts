import { importedFinancialReconciliationRequired, IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED } from '../orders/imported-financial-reconciliation.js';
/**
 * Gateway attempt recovery (payments audit D7/D8, D22 for Sezzle).
 *
 * NMI and Sezzle attempts that stay 'processing' (crash between insert and
 * finish), 'unknown' (lost/ambiguous response) or 'pending' (Sezzle session
 * the shopper never finished) hold the order: hasUnresolvedPayment blocks the
 * stale sweeper and a new payment attempt. Previously only an operator could
 * clear them. This job re-verifies each one through the SAME authoritative
 * read paths the shopper/admin verify routes use (verifyGatewayAttempt →
 * queryNmiPayment / Sezzle GET order → finishAttempt), and for Sezzle:
 *
 *  - approved but uncaptured: capture the full amount if the order is still
 *    payable for exactly this amount (legacy-store parity, spec item 45), otherwise
 *    release the authorization (Z12/D22) and record the attempt Declined. Either
 *    is decided under the order lock and stored before Sezzle is asked (#520).
 *  - never approved and older than the session expiry window: record it
 *    Declined ('session_expired') so the shopper can retry and the stale
 *    sweeper can release the stock. A late shopper completion still lands:
 *    the webhook re-verifies and settle.ts either pays the order or raises the
 *    MONEY-4 payment_after_cancel alert.
 *
 * Retries use exponential backoff kept in payment_attempt.context.recovery
 * (context is identity-only JSON; the extra key is ignored by environment
 * checks). After maxAttempts the attempt is flagged manual (stays in
 * /v1/admin/payment-reconciliation, unresolved) with an audit row.
 */
import { and, asc, eq, gte, inArray, isNotNull, lt, sql } from 'drizzle-orm';
import { pool, withAdvisoryLock, withStore, type Tx } from '../db/client.js';
import { withLockedSet } from '../db/locks.js';
import * as s from '../db/schema.js';
import { finishAttempt, verifyGatewayAttempt } from '../payments/gateway-payment.js';
import { PaymentPolicyUnavailableError, runBeforeCapture } from '../payments/policy/host.js';
import type { BeforeCaptureResult } from '../payments/policy/types.js';
import { amountDueForOrder } from '../payments/settle.js';
import { resolveGatewayAccount, type GatewayAccount } from '../payments/gateway-account.js';
import { sezzleProvider, sezzleObservedStatus, type SezzleOrder, type Money } from '../payments/sezzle.js';
import { recordProviderObservationDetached } from '../payments/provider-observation.js';

type Attempt = typeof s.paymentAttempt.$inferSelect;
export interface RecoveryState { tries: number; nextAt?: string; lastError?: string; manual?: boolean }
export interface SezzleOps {
  getOrder(account: GatewayAccount, ref: string): Promise<SezzleOrder>;
  captureOrder(account: GatewayAccount, ref: string, money: Money, requestId: string): Promise<unknown>;
  releaseOrder(account: GatewayAccount, ref: string, money: Money, requestId: string): Promise<unknown>;
}
export interface RecoveryOptions {
  apply: boolean;
  /** Only attempts created at least this long ago are touched (minutes). */
  ageMin: number;
  /** Unapproved Sezzle checkout sessions older than this are expired (minutes). */
  sezzleSessionExpiryMin: number;
  maxAttempts: number;
  /** First backoff step (minutes); doubles per try, capped at 6h. */
  backoffBaseMin: number;
  now?: Date;
  log?: (m: string) => void;
  sezzle?: SezzleOps;
}

const MAX_BACKOFF_MS = 6 * 3_600_000;
/** Attempts examined per store per pass (after due filtering, D7). */
export const RECOVERY_BATCH_LIMIT = 50;
export function recoveryBackoffMs(tries: number, baseMin: number): number {
  return Math.min(baseMin * 60_000 * 2 ** Math.max(0, tries - 1), MAX_BACKOFF_MS);
}
export function recoveryStateOf(attempt: Pick<Attempt, 'context'>): RecoveryState {
  const r = (attempt.context as { recovery?: RecoveryState } | null)?.recovery;
  return r && typeof r.tries === 'number' ? r : { tries: 0 };
}
export function recoveryDue(attempt: Pick<Attempt, 'context'>, now: Date): boolean {
  const r = recoveryStateOf(attempt);
  if (r.manual) return false;
  return !r.nextAt || Date.parse(r.nextAt) <= now.getTime();
}

export type SezzleDecision =
  | { kind: 'wait'; reason: string }
  | { kind: 'capture' }
  | { kind: 'release'; reason: string }
  /** Sezzle shows the release that a stored decision asked for: only our side is still to be recorded. */
  | { kind: 'released'; reason: string }
  | { kind: 'expire' };

/** Pure decision table for a still-unresolved Sezzle session (after verify). */
export function decideSezzleRecovery(input: {
  order: SezzleOrder; attemptReference: string; amount: number; currency: string;
  payable: boolean; ageMs: number; sessionExpiryMs: number;
  /** Reason of the stored decision to release, if there is one. */
  cancelled?: string | null;
}): SezzleDecision {
  const { order } = input;
  if (order.reference_id !== input.attemptReference ||
      order.order_amount?.amount_in_cents !== input.amount || order.order_amount?.currency !== input.currency) {
    return { kind: 'wait', reason: 'order_identity_or_amount_mismatch' };
  }
  if (input.cancelled && fullyReleased(order, input)) return { kind: 'released', reason: input.cancelled };
  if ((order.authorization?.captures ?? []).length || (order.authorization?.refunds ?? []).length ||
      (order.authorization?.releases ?? []).length || order.dispute?.id) {
    return { kind: 'wait', reason: 'provider_ledger_requires_reconciliation' };
  }
  if (order.authorization?.approved) {
    const expired = order.authorization.expiration && Date.parse(order.authorization.expiration) < Date.now();
    if (!expired && input.payable) return { kind: 'capture' };
    return { kind: 'release', reason: expired ? 'authorization_expired' : 'order_not_payable' };
  }
  if (input.ageMs >= input.sessionExpiryMs) return { kind: 'expire' };
  return { kind: 'wait', reason: 'session_open' };
}

/** The whole authorization was given back and no money moved. */
function fullyReleased(order: SezzleOrder, expect: { amount: number; currency: string }): boolean {
  const auth = order.authorization;
  if (auth?.captures?.length || auth?.refunds?.length || order.dispute?.id) return false;
  const releases = auth?.releases ?? [];
  return releases.length > 0 &&
    releases.every((r) => Number.isSafeInteger(r.amount?.amount_in_cents) && r.amount.amount_in_cents > 0 && r.amount.currency === expect.currency) &&
    releases.reduce((sum, r) => sum + r.amount.amount_in_cents, 0) === expect.amount;
}

type StoredDecision = { action: 'capture' } | { action: 'cancel'; reason: string } | null;
function storedDecision(attempt: Pick<Attempt, 'context'>): StoredDecision {
  const prior = (attempt.context as { capture_decision?: { action?: string; reason?: string } } | null)?.capture_decision;
  if (prior?.action === 'capture') return { action: 'capture' };
  if (prior?.action === 'cancel') return { action: 'cancel', reason: prior.reason || 'policy' };
  return null;
}

/**
 * The one definition of "this attempt still pays its order" (#520): the order takes a payment, and the attempt is for
 * exactly what is due. The balance of a prepared order edit is not in the order's total until the edit is live, so an
 * attempt that carries one is judged by that edit's tender. When the edit is gone, or another attempt pays it, nothing is
 * due for this one.
 */
async function attemptPayable(tx: Tx, storeId: string, order: typeof s.order.$inferSelect, attempt: Attempt): Promise<boolean> {
  if (order.state !== 'PendingPayment' && order.state !== 'Paid' && order.state !== 'PartiallyRefunded') return false;
  const edits = await tx.select({ id: s.orderEdit.id, settlement: s.orderEdit.settlement }).from(s.orderEdit)
    .where(and(eq(s.orderEdit.storeId, storeId), eq(s.orderEdit.orderId, order.id)));
  const boundTo = (edit: { settlement: unknown }) => (edit.settlement as { paymentAttemptId?: string } | null)?.paymentAttemptId === attempt.id;
  // The key is what remains of the link once another attempt took over the edit (startGatewayPayment names the edit in it).
  const edit = edits.find((e) => boundTo(e) || attempt.idempotencyKey.endsWith(`:edit:${e.id}`));
  if (!edit) return await amountDueForOrder(tx, storeId, order.id, order.grandTotal) === attempt.amount;
  const { preparedEditTender } = await import('../orders/order-edit-service.js');
  const tender = await preparedEditTender(tx, { storeId, orderId: order.id });
  return boundTo(edit) && tender?.editId === edit.id && tender.amount === attempt.amount && tender.currency === attempt.currency;
}

async function orderContext(storeId: string, attempt: Attempt) {
  return withStore(storeId, async (tx) => {
    const [order] = await tx.select().from(s.order).where(eq(s.order.id, attempt.orderId)).limit(1);
    if (!order) return null;
    const [current] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, attempt.id)).limit(1);
    const stored = current ? storedDecision(current) : null;
    return { code: order.code, status: current?.status, financialReconciliationRequired: importedFinancialReconciliationRequired(order.metadata),
      captureDecided: stored?.action === 'capture', cancelled: stored?.action === 'cancel' ? stored.reason : null, payable: await attemptPayable(tx, storeId, order, attempt) };
  });
}

/** Returns true when the attempt left the unresolved set. */
async function recoverOne(storeId: string, attempt: Attempt, opts: RecoveryOptions, now: Date): Promise<{ resolved: boolean; note: string }> {
  if (attempt.method === 'nmi' || attempt.providerRef) {
    const first = await verifyGatewayAttempt(storeId, attempt.id);
    if (['settled', 'failed'].includes(first.status)) return { resolved: true, note: 'verified:' + first.status };
    if (attempt.method === 'nmi') return { resolved: false, note: 'nmi_unresolved' };
  }
  // Sezzle from here.
  if (!attempt.providerRef) return { resolved: false, note: 'sezzle_reference_missing' };
  const ops = opts.sezzle ?? sezzleProvider;
  const account = await resolveGatewayAccount(storeId, 'sezzle', attempt.accountId, attempt.mode as 'test' | 'live');
  const ctx = await orderContext(storeId, attempt);
  if (!ctx) return { resolved: false, note: 'order_missing' };
  const order = await ops.getOrder(account, attempt.providerRef);
  if (order.uuid !== attempt.providerRef) return { resolved: false, note: 'order_identity_mismatch' };
  // De-fork 2.9: successful GET bound to this attempt (uuid == providerRef).
  await recordProviderObservationDetached(storeId, { attemptId: attempt.id }, { status: sezzleObservedStatus(order, { amount: attempt.amount, currency: attempt.currency }) });
  if (ctx.financialReconciliationRequired) return { resolved: false, note: IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED };
  const decide = (order: SezzleOrder) => decideSezzleRecovery({
    order, attemptReference: (attempt.context as { orderReference?: string } | null)?.orderReference ?? attempt.id,
    amount: attempt.amount, currency: attempt.currency, payable: ctx.payable, cancelled: ctx.cancelled,
    ageMs: now.getTime() - attempt.createdAt.getTime(), sessionExpiryMs: opts.sezzleSessionExpiryMin * 60_000,
  });
  const decision = decide(order);
  if (decision.kind === 'wait') return { resolved: false, note: decision.reason };
  if (!opts.apply) return { resolved: false, note: 'dry-run:' + decision.kind };
  const money: Money = { amount_in_cents: attempt.amount, currency: attempt.currency };
  const ref = attempt.providerRef;
  // The pay: advisory lock (D4) serialises this with /pay, the Stripe webhook and reconcileStripeOrder.
  // Inside it, a capture or release first runs its decision in its own lock-set transaction (decideSezzleCapture),
  // which COMMITS before the provider HTTP call: no row lock is held across HTTP. The record
  // (finishAttempt) takes its own lock set with mustCommit (X-45).
  return withAdvisoryLock('pay:' + storeId + ':' + ctx.code, async () => {
    const currentContext = await orderContext(storeId, attempt);
    // #520: a webhook or a verify can have resolved the attempt while this waited for the lock. Then nothing is sent.
    if (currentContext?.status && !['processing', 'unknown', 'pending'].includes(currentContext.status)) {
      return { resolved: true, note: 'resolved_meanwhile:' + currentContext.status };
    }
    if (currentContext?.financialReconciliationRequired) return { resolved: false, note: IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED };
    let cancelReason: string | null = decision.kind === 'released' ? decision.reason : null;
    if (decision.kind === 'capture' || decision.kind === 'release') {
      const expired = decision.kind === 'release' && decision.reason === 'authorization_expired';
      if (expired && currentContext?.captureDecided) {
        // The capture that was decided can no longer be made, but it may have been made before the authorization expired:
        // look again now that no other worker can be sending it. Whatever Sezzle shows by then is for the next pass.
        const again = decide(await ops.getOrder(account, ref));
        if (again.kind !== 'release' || again.reason !== 'authorization_expired') return { resolved: false, note: 'capture_deferred:provider_order_changed' };
      }
      const verdict = await decideSezzleCapture(storeId, attempt, ref, expired);
      if (verdict.action === 'unavailable') return { resolved: false, note: 'capture_deferred:' + verdict.reason };
      if (verdict.action === 'capture') {
        // Sezzle-Request-Id makes a retried capture idempotent at the provider.
        await ops.captureOrder(account, ref, money, attempt.id + ':capture');
        const done = await finishAttempt(storeId, attempt.id, {
          state: 'Settled', providerRef: ref, metadata: { recovery: 'captured' },
        });
        return { resolved: done.status === 'settled', note: 'captured:' + done.status };
      }
      cancelReason = verdict.reason;
      // The same request id each time: a release whose answer was lost is asked for again, not made twice.
      await ops.releaseOrder(account, ref, money, attempt.id + ':release');
    }
    // Declined → attempt 'failed' + any Pending/Authorized payment row
    // downgraded (applyPaymentResult never downgrades Settled), which lifts
    // the hasUnresolvedPayment hold. finishAttempt is a no-op if a concurrent
    // webhook already settled the attempt.
    const reason = cancelReason ?? 'session_expired';
    const done = await finishAttempt(storeId, attempt.id, {
      state: 'Declined', providerRef: ref,
      errorMessage: cancelReason ? 'Sezzle authorization released' : 'Sezzle checkout expired',
      metadata: { recovery: reason, released: !!cancelReason },
    });
    await withStore(storeId, (tx) => tx.insert(s.auditLog).values({
      storeId, actor: 'system:gateway-recovery', entity: 'payment_attempt', entityId: attempt.id,
      action: cancelReason ? 'sezzle_authorization_released' : 'sezzle_session_expired',
      data: { providerRef: ref, reason, status: done.status },
    }));
    return { resolved: done.status !== 'pending' && done.status !== 'unknown', note: (cancelReason ? 'release' : 'expire') + ':' + done.status };
  });
}

type CaptureVerdict =
  | { action: 'capture' }
  | { action: 'cancel'; reason: string }
  | { action: 'unavailable'; reason: string };

/**
 * Decision transaction for an engine-issued Sezzle capture or release (PAYMENT-TIMING §4.4, placement step 1; #520).
 * Runs under withLockedSet({order}): re-reads the attempt (FOR UPDATE), the order's payability and its
 * reservations, calls the payment policy's beforeCapture and persists context.capture_decision in the
 * same transaction. A persisted decision is final either way: a crash after the provider capture resumes as
 * capture (no re-asking the policy, no release of a captured order), and a release whose answer was lost is
 * never followed by a capture. The one exception is a decided capture whose authorization expired with nothing captured
 * (`expired`): Sezzle would refuse it for ever, so it becomes a release. Had the capture landed after all, Sezzle refuses
 * the release, and the next pass reads the capture and records it. An authorization that expired, or that the order no
 * longer needs, is released without asking the policy. A policy hook failure defers the capture to a later tick.
 */
async function decideSezzleCapture(storeId: string, attempt: Attempt, ref: string, expired: boolean): Promise<CaptureVerdict> {
  return withLockedSet(storeId, { kind: 'order', orderId: attempt.orderId }, async (tx, held): Promise<CaptureVerdict> => {
    const [row] = await tx.select().from(s.paymentAttempt).where(eq(s.paymentAttempt.id, attempt.id)).limit(1).for('update');
    if (!row) return { action: 'unavailable', reason: 'attempt_missing' };
    const [quarantineOrder] = await tx.select({ metadata: s.order.metadata }).from(s.order).where(eq(s.order.id, attempt.orderId)).limit(1);
    if (importedFinancialReconciliationRequired(quarantineOrder?.metadata)) return { action: 'unavailable', reason: IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED };
    const prior = storedDecision(row);
    if (prior && !(expired && prior.action === 'capture')) return prior;
    const store = async (verdict: Exclude<StoredDecision, null>) => {
      await tx.update(s.paymentAttempt).set({
        context: sql`coalesce(${s.paymentAttempt.context}, '{}'::jsonb) || jsonb_build_object('capture_decision', ${JSON.stringify({ ...verdict, at: new Date().toISOString() })}::jsonb)`,
      }).where(eq(s.paymentAttempt.id, attempt.id));
      return verdict;
    };

    const [order] = await tx.select().from(s.order).where(eq(s.order.id, attempt.orderId)).limit(1);
    if (!order) return { action: 'unavailable', reason: 'order_missing' };
    if (expired) return store({ action: 'cancel', reason: 'authorization_expired' });
    if (!await attemptPayable(tx, storeId, order, row)) return store({ action: 'cancel', reason: 'order_not_payable' });

    const reservations = await tx.select().from(s.orderReservation).where(and(
      eq(s.orderReservation.storeId, storeId), eq(s.orderReservation.orderId, order.id)));
    let verdict: BeforeCaptureResult;
    try {
      verdict = await runBeforeCapture(tx, {
        provider: 'sezzle',
        order: { id: order.id, storeId, code: order.code, state: order.state, currency: order.currency,
          grandTotal: order.grandTotal, customerId: order.customerId, metadata: order.metadata },
        attempt: { id: attempt.id, amount: attempt.amount, currency: attempt.currency, providerRef: ref },
        reservations, held,
      });
    } catch (e) {
      if (e instanceof PaymentPolicyUnavailableError) return { action: 'unavailable', reason: 'policy_unavailable' };
      throw e;
    }
    return store(verdict.action === 'capture' ? { action: 'capture' } : { action: 'cancel', reason: `policy:${verdict.reason}` });
  });
}

/**
 * Returned-but-uncaptured Sezzle sessions (DD30367). The shopper finished Sezzle and came back — the verify bound a
 * payment row — but Sezzle had not posted its capture yet, so the attempt stayed 'pending' and the order waited for the
 * 15-minute recovery window. Re-verify those every minute through the same read path the shopper's verify uses: it
 * only reads Sezzle and settles (or fails) what Sezzle reports. It never captures, releases or expires — that stays
 * with recoverGatewayAttempts once the attempt is older than its age window.
 */
export async function verifyReturnedSezzleAttempts(opts: { maxAgeMin: number; now?: Date; log?: (m: string) => void }): Promise<{ checked: number; resolved: number }> {
  const now = opts.now ?? new Date();
  const since = new Date(now.getTime() - opts.maxAgeMin * 60_000);
  const stores = await pool.query<{ id: string }>('SELECT id FROM store');
  const totals = { checked: 0, resolved: 0 };
  for (const store of stores.rows) {
    const rows = await withStore(store.id, (tx) => tx.select().from(s.paymentAttempt).where(and(
      eq(s.paymentAttempt.method, 'sezzle'),
      eq(s.paymentAttempt.operation, 'session'),
      eq(s.paymentAttempt.status, 'pending'),
      isNotNull(s.paymentAttempt.paymentId),
      isNotNull(s.paymentAttempt.providerRef),
      gte(s.paymentAttempt.createdAt, since),
    )).orderBy(asc(s.paymentAttempt.createdAt), asc(s.paymentAttempt.id)).limit(RECOVERY_BATCH_LIMIT));
    for (const attempt of rows) {
      totals.checked++;
      try {
        const result = await verifyGatewayAttempt(store.id, attempt.id);
        if (['settled', 'failed'].includes(result.status)) {
          totals.resolved++;
          opts.log?.(`[jobs:gateway-return-verify] sezzle attempt ${attempt.id} resolved (verified:${result.status})`);
        }
      } catch (e) {
        opts.log?.(`[jobs:gateway-return-verify] sezzle attempt ${attempt.id}: ${(e instanceof Error ? e.message : 'unknown').slice(0, 120)}`);
      }
    }
  }
  return totals;
}

export async function recoverGatewayAttempts(opts: RecoveryOptions): Promise<{ checked: number; resolved: number; manual: number }> {
  const now = opts.now ?? new Date();
  const cutoff = new Date(now.getTime() - opts.ageMin * 60_000);
  const stores = await pool.query<{ id: string }>('SELECT id FROM store');
  const totals = { checked: 0, resolved: 0, manual: 0 };
  for (const store of stores.rows) {
    const rows = await withStore(store.id, (tx) => tx.select().from(s.paymentAttempt).where(and(
      inArray(s.paymentAttempt.method, ['nmi', 'sezzle']),
      inArray(s.paymentAttempt.operation, ['charge', 'session']),
      inArray(s.paymentAttempt.status, ['processing', 'unknown', 'pending']),
      lt(s.paymentAttempt.createdAt, cutoff),
      sql`coalesce((${s.paymentAttempt.context}->'recovery'->>'manual')::boolean, false) = false`,
      // D7: due filtering BEFORE the limit. nextAt is always written by
      // toISOString() (fixed-width UTC), so a text comparison orders it exactly
      // and a malformed value can never abort the query with a cast error.
      // Backing-off rows no longer occupy the 50-row window.
      sql`coalesce(${s.paymentAttempt.context}->'recovery'->>'nextAt', '') <= ${now.toISOString()}`,
    )).orderBy(
      // Stable, fair order: never-tried and longest-due first, then age, then id.
      sql`coalesce(${s.paymentAttempt.context}->'recovery'->>'nextAt', '')`,
      asc(s.paymentAttempt.createdAt), asc(s.paymentAttempt.id),
    ).limit(RECOVERY_BATCH_LIMIT));
    for (const attempt of rows) {
      if (!recoveryDue(attempt, now)) continue;
      totals.checked++;
      let outcome: { resolved: boolean; note: string };
      try { outcome = await recoverOne(store.id, attempt, opts, now); }
      catch (e) { outcome = { resolved: false, note: 'error:' + (e instanceof Error ? e.message : 'unknown').slice(0, 120) }; }
      if (outcome.resolved) {
        totals.resolved++;
        opts.log?.(`[jobs:gateway-recovery] ${attempt.method} attempt ${attempt.id} resolved (${outcome.note})`);
        continue;
      }
      if (!opts.apply) {
        opts.log?.(`[jobs:gateway-recovery] dry-run ${attempt.method} attempt ${attempt.id}: ${outcome.note}`);
        continue;
      }
      const prev = recoveryStateOf(attempt);
      const tries = prev.tries + 1;
      const manual = tries >= opts.maxAttempts;
      const next: RecoveryState = {
        tries, lastError: outcome.note,
        ...(manual ? { manual: true } : { nextAt: new Date(now.getTime() + recoveryBackoffMs(tries, opts.backoffBaseMin)).toISOString() }),
      };
      await withStore(store.id, async (tx) => {
        // Only annotate while still unresolved — never touch a row a
        // concurrent verify/webhook just settled.
        const updated = await tx.update(s.paymentAttempt).set({
          context: sql`coalesce(${s.paymentAttempt.context}, '{}'::jsonb) || jsonb_build_object('recovery', ${JSON.stringify(next)}::jsonb)`,
        }).where(and(eq(s.paymentAttempt.id, attempt.id),
          inArray(s.paymentAttempt.status, ['processing', 'unknown', 'pending']))).returning({ id: s.paymentAttempt.id });
        if (manual && updated.length) {
          totals.manual++;
          await tx.insert(s.auditLog).values({
            storeId: store.id, actor: 'system:gateway-recovery', entity: 'payment_attempt', entityId: attempt.id,
            action: 'reconciliation_required',
            data: { method: attempt.method, orderId: attempt.orderId, tries, lastError: outcome.note },
          });
        }
      });
    }
  }
  return totals;
}
