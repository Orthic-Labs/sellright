/** Shared by settlement*.vec.ts and policy*.vec.ts: seeds a store, runs operations through the real TypeScript engine and
 *  writes what happened. Go (internal/settlement/settletest) replays the same file. Hooks and the edit activation are
 *  scripted by order metadata, identically on both sides. */
import { sql } from 'drizzle-orm';
import pg from 'pg';
import { withStore } from '../src/db/client.js';
import { withLockedSet, withLockedSetInTx } from '../src/db/locks.js';
import { recordSettlementOperation } from '../src/payments/settlement/record.js';
import { claimDueEffects, listEffectsNeedingAttention, processClaimedEffect, requeueTerminalEffect } from '../src/payments/settlement/effects.js';
import { classifyInvoice, defaultInvoiceHistoryPolicy, setInvoiceHistoryPolicy } from '../src/payments/settlement/invoice.js';
import { approveHeldEditIssuance } from '../src/payments/settlement/issuance-approval.js';
import { amountDueForOrder, applyPaymentResult, retryPreparedEditSettlement } from '../src/payments/settle.js';
import { hasConfirmableIntent, hasUnresolvedPayment } from '../src/payments/hold.js';
import { registerDevicePolicy } from '../src/licensing/device-policy.js';
import * as host from '../src/payments/policy/host.js';

let seed = 1;
export const reseed = (n: number) => { seed = n; };
export const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
export const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
export const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
export const chance = (p: number) => rnd() < p;
export const q = (v: unknown): string => v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v)
  : `'${(typeof v === 'object' ? JSON.stringify(v) : String(v)).replaceAll("'", "''")}'`;

const behaviour = (metadata: any, id: string, hook: string) => metadata?.hooks?.[id]?.[hook];
const note = (tx: any, store: string, order: string, action: string, data: object) => tx.execute(sql`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data)
  VALUES (${store}, 'test-policy', 'order', ${order}, ${action}, ${JSON.stringify(data)}::jsonb)`);
const metaOf = async (tx: any, store: string, order: string) => (await tx.execute(sql`SELECT metadata FROM "order" WHERE id = ${order} AND store_id = ${store}`)).rows[0]?.metadata;
async function act(tx: any, store: string, order: string, id: string, hook: string, how: string | undefined) {
  if (how === 'throw') { await note(tx, store, order, 'lost', { id, hook }); throw new Error('hook failed'); }
  if (how === 'sql') await tx.execute(sql`SELECT 1/0`);
}
const policyFor = (id: string): any => ({
  id,
  checkoutExtensions: id === 'alpha' ? { safeParse: (v: any) => v === undefined ? { success: true, data: undefined } : v && typeof v === 'object' && typeof v.source === 'string' ? { success: true, data: { source: v.source } } : { success: false } } : undefined,
  async beforePaymentAttempt(tx: any, i: any) {
    const how = behaviour(i.order.metadata, id, 'attempt'); await act(tx, i.order.storeId, i.order.id, id, 'attempt', how);
    if (how === 'veto') return { allow: false, veto: { code: 'VETO_' + id, message: 'vetoed by ' + id, extra: { state: 'Held' } } };
    await note(tx, i.order.storeId, i.order.id, 'attempt_seen', { id, provider: i.provider, purpose: i.purpose, holds: i.reservations.map((r: any) => `${r.kind}:${r.ownerKey}:${r.state}`).sort() });
    if (how === 'reserve') return { allow: true, reserve: [{ kind: 'credit', ownerKey: id, holder: { by: id }, releaseOnFullRefund: true }] };
    if (how === 'reserve_same') return { allow: true, reserve: [{ kind: 'credit', ownerKey: 'same' }] };
    return { allow: true };
  },
  async beforeCapture(tx: any, i: any) {
    const how = behaviour(i.order.metadata, id, 'capture'); await act(tx, i.order.storeId, i.order.id, id, 'capture', how);
    return how === 'cancel' ? { action: 'cancel', reason: 'because_' + id } : { action: 'capture' };
  },
  async authorizeInvoiceEffect(tx: any, i: any) {
    const how = behaviour(i.order?.metadata, id, 'invoice'); if (i.order) await act(tx, i.storeId, i.order.id, id, 'invoice', how);
    if (i.order) await note(tx, i.storeId, i.order.id, 'invoice_seen', { id, effectKind: i.effectKind, cycle: i.cycle, invoice: i.invoice.id, sub: i.subscription.status, licence: i.license?.status ?? null, linked: i.subscription.licenseId !== null });
    return how === 'terminal' ? { decision: 'terminal', code: 'TERM_' + id, adminTask: { title: 'Look', detail: 'by ' + id } } : { decision: 'apply' };
  },
  async revalidateForIssuance(tx: any, i: any) {
    const how = behaviour(i.order.metadata, id, 'issue'); await act(tx, i.order.storeId, i.order.id, id, 'issue', how);
    if (how === 'refuse') return { ok: false, code: 'REFUSED_' + id, audit: { action: 'issue_blocked', data: { by: id } } };
    if (how === 'patch') return { ok: true, metadataPatch: { [id]: 1 } };
    if (how === 'patch_same') return { ok: true, metadataPatch: { shared: id } };
    return { ok: true };
  },
  async onReservationTransition(tx: any, t: any) {
    const { storeId, orderId } = t.reservation, how = behaviour(await metaOf(tx, storeId, orderId), id, 'transition');
    if (t.to === 'consumed') await act(tx, storeId, orderId, id, 'transition', how);
    await note(tx, storeId, orderId, 'transition_seen', { id, from: t.from, to: t.to, cause: t.cause });
  },
  async shapeSettlementResponse(tx: any, i: any) {
    const how = behaviour(i.order.metadata, id, 'shape'); await act(tx, i.order.storeId, i.order.id, id, 'shape', how);
    return how === 'override' ? { status: 409, code: 'SHAPED_' + id, extra: { state: 'Odd' } } : null;
  },
  async onEntitlementReversal(tx: any, i: any) {
    await act(tx, i.storeId, i.orderId, id, 'reversal', behaviour(await metaOf(tx, i.storeId, i.orderId), id, 'reversal'));
    await note(tx, i.storeId, i.orderId, 'reversal_seen', { id, reason: i.reason, operationId: i.operationId });
  },
  async checkoutEligibility(tx: any, i: any) {
    if (i.intent.couponCode === 'refuse-' + id) return { ok: false, refusal: { status: 422, code: 'NO_' + id, message: 'not eligible', extra: { source: i.extensions?.source ?? null } } };
    if (i.intent.couponCode === 'badrefuse-' + id) return { ok: false, refusal: { status: 400, code: 'NO_' + id, message: 'not eligible' } };
    if (i.intent.couponCode === 'throw-' + id) throw new Error('eligibility failed');
    return { ok: true };
  },
  async onCheckoutOrder(tx: any, i: any) {
    const how = behaviour(i.order.metadata, id, 'checkout'); await act(tx, i.order.storeId, i.order.id, id, 'checkout', how);
    switch (how) {
      case 'veto': return { veto: { code: 'V', message: 'checkout vetoed' } };
      case 'refusal': return { refusal: { status: 409, code: 'R', message: 'checkout refused' } };
      case 'both': return { veto: { code: 'V', message: 'v' }, refusal: { status: 409, code: 'R', message: 'r' } };
      case 'metadata': return { metadata: { [id + '_key']: i.extensions?.source ?? 'none' }, reserve: [{ kind: 'credit', ownerKey: id }], replacePromotion: id === 'alpha' ? { fixedDiscount: 0 } : undefined, priceAdjustment: { code: 'adj', label: 'Fee ' + id, amount: -50 } };
      case 'engine_key': return { metadata: { loyalty: 1 } };
      case 'same_key': return { metadata: { shared: 1 } };
      case 'replace': return { replacePromotion: { fixedDiscount: 100 } };
      case 'negative': return { replacePromotion: { fixedDiscount: -1 } };
      case 'zero_adjustment': return { priceAdjustment: { code: 'adj', label: 'x', amount: 0 } };
      case 'blank_label': return { priceAdjustment: { code: 'adj', label: ' ', amount: 5 } };
    }
    return {};
  },
  async checkoutReplayAllowed(_tx: any, i: any) {
    const how = behaviour(i.existingOrder.metadata, id, 'replay');
    if (how === 'false') return false;
    if (how === 'refuse') return { allow: false, message: `no replay from ${i.origin}` };
    if (how === 'full') return { allow: false, message: 'm', code: 'C', status: 409 };
    return true;
  },
  async legacyCheckoutFingerprint(_tx: any, i: any) { return behaviour(i.existingOrder.metadata, id, 'fingerprint') ?? null; },
});
export const registerPolicies = () => { host._resetPaymentPoliciesForTests(); registerDevicePolicy('pooled', { marker: 'pools-v1', pooledSeats: true }); for (const id of ['alpha', 'beta']) host.registerPaymentPolicy(policyFor(id)); };

/** Stands in for orders/order-edit-service.ts, whose activation is not part of this port. */
export async function activatePreparedOrderEdit(tx: any, i: any) {
  const mode = (await metaOf(tx, i.storeId, i.orderId))?.activate;
  if (!mode) return false;
  if (mode === 'fail') throw new Error('activation failed');
  await note(tx, i.storeId, i.orderId, 'activated', { paymentId: i.paymentId, attempt: i.paymentAttemptId ?? null });
  await tx.execute(sql`UPDATE order_edit SET settlement = settlement || '{"phase":"activated"}'::jsonb WHERE order_id = ${i.orderId} AND settlement ? 'phase'`);
  await tx.execute(sql`UPDATE "order" SET metadata = metadata - 'activate' WHERE id = ${i.orderId}`);
  return true;
}

/** Stands in for account-credit/service.ts, ported separately: records what the settlement asks it to redeem. */
export async function redeemAfterSettlement(tx: any, i: any) {
  await note(tx, i.storeId, i.orderId, 'redeemed', { appliedAmount: i.appliedAmount, allocation: i.allocation });
  const code = (await metaOf(tx, i.storeId, i.orderId))?.credit;
  return code ? { ok: false, event: 'account_credit.reconciliation_required', operation: 'redeem', storeId: i.storeId, orderId: i.orderId, errorCode: code } : { ok: true, value: null };
}

const failure = (e: any) => {
  for (let c = e, d = 0; c && d < 6; c = c.cause, d++) if (/^[0-9A-Z]{5}$/.test(c.code ?? '') && c.severity) return { sqlstate: c.code };
  return { error: e.message, ...(e.veto ? { veto: { code: e.veto.code, state: e.veto.extra?.state ?? null } } : {}), ...(e.refusal ? { refusal: { status: e.refusal.status, code: e.refusal.code, extra: e.refusal.extra ?? null } } : {}) };
};
const mutation = (m: any, store: string): any => {
  switch (m.type) {
    case 'payment_insert': case 'order_insert': return { type: m.type, rows: m.rows.map((r: any) => ({ ...r, storeId: store, ...(r.placedAt ? { placedAt: new Date(r.placedAt) } : {}) })) };
    case 'invoice_payment_record': return { type: m.type, row: { ...m.row, storeId: store } };
    case 'order_paid': return { ...m, placedAt: new Date(m.placedAt) };
    default: return m;
  }
};
const policyOrder = async (tx: any, store: string, orderId: string): Promise<any> => {
  const o = (await tx.execute(sql`SELECT * FROM "order" WHERE id = ${orderId} AND store_id = ${store} FOR UPDATE`)).rows[0];
  return { id: o.id, storeId: store, code: o.code, state: o.state, currency: o.currency, grandTotal: o.grand_total, customerId: o.customer_id, metadata: o.metadata };
};
const holds = async (tx: any, orderId: string) => (await tx.execute(sql`SELECT kind, owner_key AS "ownerKey", state FROM order_reservation WHERE order_id = ${orderId}`)).rows;

async function run(store: string, o: any): Promise<unknown> {
  const under = <T>(orderId: string, fn: (tx: any, held: any) => Promise<T>) => withLockedSet(store, { kind: 'order', orderId }, fn);
  const inLocks = <T>(fn: (tx: any) => Promise<T>) => o.lock ? under(o.lock, fn) : withStore(store, fn);
  switch (o.op) {
    case 'record': return inLocks(async (tx) => {
      const r = await recordSettlementOperation(tx, { storeId: store, kind: o.kind, operationId: o.id, provider: o.provider, classification: o.class, disposition: o.disposition, orderId: o.orderId,
        resolution: o.decision, mutations: o.mutations.map((m: any) => mutation(m, store)), effects: o.effects, effectMode: o.deferred ? 'deferred' : 'inline' });
      return { created: r.created, replayed: r.replayed, op: r.operationRowId, payment: r.paymentId ?? null, invoicePayment: r.invoicePaymentId ?? null, effects: r.effectIds, class: r.storedClassification ?? null, credit: r.creditReconciliation?.errorCode ?? null };
    });
    case 'apply': return inLocks(async (tx) => {
      const r = await applyPaymentResult(tx, { storeId: store, order: { id: o.orderId } as any, method: o.method, result: o.result, amount: o.amount, editId: o.editId, paymentAttemptId: o.attemptId });
      return { order: r.orderState, payment: r.paymentState };
    });
    case 'work': { // effects worker, this store only
      const seen: string[] = [];
      for (let round = 0; round < 8; round++) {
        const claimed = await claimDueEffects(store);
        if (!claimed.length) break;
        for (const e of claimed) seen.push(`${e.effectKind}:${await processClaimedEffect(e)}`);
      }
      return seen;
    }
    case 'due': o.sql = `UPDATE order_pending_effect SET next_attempt_at = now() - interval '1 second' WHERE status = 'pending'`; // falls through: Go runs the same text
    case 'sql': return withStore(store, async (tx) => { await tx.execute(sql.raw(o.sql)); return null; });
    case 'attention': return withStore(store, async (tx) => (await listEffectsNeedingAttention(tx)).map((e) => `${e.effectKind}:${e.status}`).sort());
    case 'requeue': return withStore(store, async (tx) => { const r = (await tx.execute(sql`SELECT id FROM order_pending_effect WHERE effect_kind = ${o.kind} AND status = 'terminal' LIMIT 1`)).rows[0] as any; return r ? requeueTerminalEffect(tx, r.id) : null; });
    case 'approve': {
      const id = await withStore(store, async (tx) => ((await tx.execute(sql`SELECT id FROM order_pending_effect WHERE effect_kind = ${o.kind} LIMIT 1`)).rows[0] as any)?.id);
      const r = await approveHeldEditIssuance(store, id ?? o.missing, { adminUserId: o.admin, email: 'boss@example.com' });
      return { effect: r.effectId, order: r.orderId, now: r.approvedNow, status: r.status };
    }
    case 'due_amount': return withStore(store, async (tx) => [await amountDueForOrder(tx, store, o.orderId, o.grandTotal), await hasUnresolvedPayment(tx, o.orderId), await hasConfirmableIntent(tx, store, o.orderId)]);
    case 'classify': return withStore(store, async (tx) => {
      setInvoiceHistoryPolicy(o.answer ? { ...defaultInvoiceHistoryPolicy, async initialInvoice() { return o.answer; } } : null);
      const r = await classifyInvoice(tx, { storeId: store, accountId: 'acct', mode: 'test', invoiceId: 'in_1', stripeSubscriptionId: 'sub_1', local: { licenceLinked: o.linked, priorFirstCycleForOrder: o.prior } }, o.reason);
      return [r.classification, r.hold ?? null];
    });
    case 'retry_edit': return under(o.orderId, async (tx) => { const r = await retryPreparedEditSettlement(tx, store, o.orderId, o.match); return r && { attempt: r.attempt.id, payment: r.paymentId, order: r.orderState }; });
    // policy host
    case 'attempt': return under(o.orderId, async (tx, held) => { await host.checkPaymentAttempt(tx, held, { provider: o.provider, purpose: o.purpose, order: await policyOrder(tx, store, o.orderId) }); return (await holds(tx, o.orderId)).map((r: any) => `${r.kind}:${r.ownerKey}:${r.state}`).sort(); });
    case 'placement': return withStore(store, async (tx) => { await host.checkPlacement(tx, store, await policyOrder(tx, store, o.orderId), o.provider); return null; });
    case 'capture': return under(o.orderId, async (tx, held) => { const d = await host.runBeforeCapture(tx, { provider: 'sezzle', order: await policyOrder(tx, store, o.orderId), attempt: { id: 'a', amount: 1, currency: 'USD', providerRef: 'r' }, reservations: [], held }); return [d.action, (d as any).reason ?? null]; });
    case 'shape': return under(o.orderId, async (tx, held) => { const d = await host.runShapeSettlementResponse(tx, { route: 'pay', order: await policyOrder(tx, store, o.orderId), recordedPaymentId: null, held }); return d && [d.code, d.message ?? d.code, d.extra?.state ?? null]; });
    case 'extensions': { const r = host.parseCheckoutExtensions(o.raw ?? undefined); return r.ok ? r.value : { refused: r.reason }; }
    case 'eligibility': return under(o.orderId, async (tx, held) => { const e = host.parseCheckoutExtensions(o.raw ?? undefined) as any; await host.runCheckoutEligibility(tx, { storeId: store, currency: 'USD', lines: [], extensions: e.value, customer: null, intent: { couponCode: o.coupon }, held }); return null; });
    case 'checkout': return under(o.orderId, async (tx, held) => { const e = host.parseCheckoutExtensions(o.raw ?? undefined) as any; const r = await host.runOnCheckoutOrder(tx, { order: await policyOrder(tx, store, o.orderId), lines: [], extensions: e.value, customer: null, intent: {}, held });
      return { metadata: r.metadata, adjustments: r.adjustments.map((a) => `${a.policyId}|${a.code}|${a.label}|${a.amount}`), replace: r.promotionReplacement?.fixedDiscount ?? null }; });
    case 'replay': return under(o.orderId, async (tx, held) => { const order = await policyOrder(tx, store, o.orderId), a = { existingOrder: order, extensions: {}, customer: null, origin: o.origin, held };
      const r = await host.runCheckoutReplayAllowed(tx, a); return r === true ? { fingerprints: await host.runLegacyCheckoutFingerprints(tx, { ...a, origin: 'idempotency_key', request: {} as any }) } : { status: r.status, code: r.code, message: r.message }; });
  }
  throw new Error('unknown op ' + o.op);
}

const owner = new pg.Client({ connectionString: process.env.OWNER_DATABASE_URL });
let connected = false;
/** Every row the store owns, in every table. */
async function dump(store: string) {
  const tables = (await owner.query(`SELECT c.table_name FROM information_schema.columns c JOIN information_schema.tables t USING (table_schema, table_name)
    WHERE c.table_schema = 'public' AND c.column_name = 'store_id' AND t.table_type = 'BASE TABLE' ORDER BY 1`)).rows.map((r) => r.table_name);
  const out: Record<string, unknown[]> = {};
  for (const t of tables) { const rows = (await owner.query(`SELECT to_jsonb(x) AS r FROM "${t}" x WHERE store_id = $1`, [store])).rows.map((r) => r.r); if (rows.length) out[t] = rows; }
  return out;
}

export interface Scenario { name: string; store: string; seed: string[]; ops: any[] }
/** Runs one scenario and returns its corpus line. A failed operation is an answer; the ones after it still run. */
export async function play(s: Scenario) {
  if (!connected) { await owner.connect(); connected = true; }
  const at = Date.now();
  s.ops = s.ops.map((o) => ({ ...o })); // a case may list one operation object twice
  for (const statement of s.seed) await owner.query(statement);
  for (const o of s.ops) { try { o.out = await run(s.store, o); } catch (e) { o.fail = failure(e); } }
  return JSON.stringify({ ...s, at, final: await dump(s.store) });
}
export const done = async () => { if (connected) await owner.end(); };
