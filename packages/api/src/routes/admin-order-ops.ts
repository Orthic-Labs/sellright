import { consumeStockForShipment, lockStockOfLines } from '../orders/stock-fulfilment.js';
import { importedFinancialReconciliationRequired, ImportedFinancialReconciliationError } from '../orders/imported-financial-reconciliation.js';
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { PassThrough, Readable } from 'node:stream';
import ExcelJS from 'exceljs';
import { hasUnresolvedPayment } from '../payments/hold.js';
import { assertNoPendingOrderEdit } from '../orders/edit-stage.js';
import { OrderEditError } from '../orders/order-edit.js';
import { and, desc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { randomUUID } from 'node:crypto';
import { withAdvisoryLock, withStore } from '../db/client.js';
import { withSavepoint } from '../db/savepoint.js';
import { withLockedSet, orderIdByCode } from '../db/locks.js';
import * as s from '../db/schema.js';
import { cancelOrderStripeIntents } from '../payments/stripe-reconcile.js';
import { releaseOrderLoyalty } from '../loyalty/ledger.js';
import { apiErrorSchema, errJson, errorEnvelope } from '../lib/api-error.js';
import { HttpError, J, errBody, money, Page, requireAdmin, requireStore, requireWrite, requireManage, requireHuman, requirePermission, guard } from './admin-helpers.js';
import { calculateOrderTotals } from '../money/totals.js';
import { canTransition, type OrderState } from '../money/fsm.js';
import { normalizeBackorderLabel } from '../orders/availability.js';
import { reserveStock, StockReservationError, validateReservableItems } from '../orders/stock-reservation.js';
import { checkPlacement } from '../payments/policy/host.js';
import { PaymentPolicyVetoError } from '../payments/policy/registry.js';
import { release } from '../payments/reservation.js';
import { purgeOrderInSet, purgeRefusal } from '../orders/purge.js';
import { stripeDiscoverable } from '../payments/stripe-reconcile.js';
import { normalizeEmail } from '../auth/email.js';
import { resolveTaxRate } from '../money/tax.js';
import { emitEvent } from '../webhooks/emit.js';
import { enqueueShippingNotification } from '../email/dispatch.js';
import { resolveOrderRecipient } from '../orders/recipient.js';
import { csvCell, unitPrice } from './admin-order-utils.js';
import { withOrderNumber } from '../orders/order-number.js';
import { env } from '../env.js';
import { autoDeliverStore } from '../jobs/auto-deliver.js';
import { fulfillmentStatusSql } from '../orders/status-sql.js';
import {
  DEFAULT_EXPORT_COLUMNS, DEFAULT_LINE_COLUMNS, EXPORT_ROW_CAP, exportCellValues, exportColumnCatalog, fetchExportRows, iterateExportRows,
  parseExportColumnList, parseExportFilters, parseExportMode, resolveExportColumns,
} from '../orders/export.js';
import {
  IMPORTABLE, classifyTrackingRow, normalizeOrderCode, normalizeTracking, parseTrackingFile, precheckRow, remainingItems, type TrackingParseInfo,
  resolveCarrier, suggestOrderCode, type TrackingRowInput, type TrackingStatus,
} from '../orders/tracking-import.js';
import { shippingRate } from '../shipping/calculator.js';
import { variantPriceRuleFromConfig } from '../money/pricing.js';
import { paidOrderEffects, recordSettlementOperation, type SettlementOperation } from '../payments/settlement/record.js';
import { executeEffectsNow } from '../payments/settlement/effects.js';
import { err as logErr } from '../lib/logger.js';
import { onStockChanged } from '../manifest/stock-hook.js';
import { orderLineLabel } from '../orders/line-label.js';
import { orderContactSql, orderSearchSql } from '../orders/contact.js';
import { loadOrderEmailDetails } from '../email/order-details.js';

export const adminOrderOps = new OpenAPIHono();

type BulkErrorCode = 'ACCOUNT_CREDIT_HOLD_UNRESOLVED' | 'IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED';

const BulkResult = z.object({
  results: z.array(z.object({ code: z.string(), ok: z.boolean(), error: z.string().optional(), errorCode: z.enum(['ACCOUNT_CREDIT_HOLD_UNRESOLVED', 'IMPORTED_FINANCIAL_RECONCILIATION_REQUIRED']).optional() })),
  succeeded: z.number().int(),
  skipped: z.number().int(),
});

// ── draft / manual orders ────────────────────────────────────────────────────
adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/draft-orders', summary: 'Create a manual order (e.g. phone order)',
    request: { body: { content: J(z.object({
      items: z.array(z.object({ sku: z.string(), quantity: z.number().int().min(1) })).min(1),
      email: z.string().email().optional(),
      shipping: money.optional(), // custom amount; defaults to the chosen method's rate, else 0
      shippingMethodCode: z.string().min(1).optional(), // persisted on the order (code + name snapshot)
      shippingAddress: z.record(z.string(), z.unknown()).optional(),
      markPaid: z.boolean().default(false), // record a manual payment immediately
    })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ code: z.string(), state: z.string(), grandTotal: money })) }, 409: { description: 'Unavailable', content: J(apiErrorSchema().extend({ skus: z.array(z.string()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const body = c.req.valid('json');
    if (body.markPaid) requireHuman(admin); // D10: an agent prepares the draft, a human marks it paid
    const items = body.items as Array<{ sku: string; quantity: number }>;
    const skus = [...new Set(items.map((i) => i.sku))];
    // Zero-cache stock rule: true only if a reservation from a transaction that
    // actually commits happened — reset in .catch below, since every path
    // there means the attempt's transaction rolled back.
    let stockChanged = false;
    // PAYMENT-TIMING §3.5: the new order is named before the transaction, so its set is held before any row is written
    // and the inline licence issue (executeEffectsNow below) passes through this set instead of taking L2 after L3.
    const newOrderId = randomUUID();
    const res = await withLockedSet(st.storeId, { kind: 'order', orderId: newOrderId }, async (tx) => {
      const variants = await tx.select().from(s.productVariant).where(and(inArray(s.productVariant.sku, skus), isNull(s.productVariant.deletedAt)));
      const bySku = new Map(variants.map((v) => [v.sku, v]));
      const blocked = validateReservableItems(items, bySku);
      if (blocked.length) return { kind: 'blocked' as const, skus: blocked };
      const reservation = await reserveStock(tx, st.storeId, items, bySku);
      stockChanged = reservation.changed;
      // Mirror the edit-lines path: resolve the destination tax zone and honour the
      // store's tax-inclusive flag. Omitting taxInclusive here mispriced every
      // tax-inclusive store's manual/phone orders.
      const [storeRow] = await tx.select({ taxRate: s.store.taxRate, taxInclusive: s.store.taxInclusive, shippingTaxable: s.store.shippingTaxable, config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1);
      if (!storeRow) throw new HttpError(404, 'store not found');
      const priced = items.map((i, idx) => { const v = bySku.get(i.sku)!; return { v, qty: i.quantity, unitPrice: unitPrice(v, variantPriceRuleFromConfig(storeRow.config)), backorder: reservation.backorder[idx] === true }; });
      const shipCountry = (body.shippingAddress as { country?: string } | null | undefined)?.country ?? null;
      const zones = await tx.select({ countries: s.taxZone.countries, rate: s.taxZone.rate, priority: s.taxZone.priority }).from(s.taxZone).where(eq(s.taxZone.enabled, true));
      const taxRate = resolveTaxRate(zones, shipCountry, storeRow.taxRate);
      let draftMethod: { code: string; name: string; calculator: unknown } | null = null;
      if (body.shippingMethodCode) {
        const [m] = await tx.select().from(s.shippingMethod).where(and(eq(s.shippingMethod.code, body.shippingMethodCode), eq(s.shippingMethod.enabled, true))).limit(1);
        if (!m) throw new HttpError(400, 'unknown shipping method');
        draftMethod = { code: m.code, name: m.name, calculator: m.calculator };
      }
      const draftShipping = body.shipping ?? (draftMethod ? shippingRate(draftMethod.calculator as Parameters<typeof shippingRate>[0]) : 0);
      const totals = calculateOrderTotals({ lines: priced.map((p) => ({ unitPrice: p.unitPrice, quantity: p.qty })), shipping: draftShipping, taxRate, taxInclusive: storeRow.taxInclusive, shippingTaxable: storeRow.shippingTaxable });
      const customerId = body.email ? (await tx.select({ id: s.customer.id }).from(s.customer).where(eq(s.customer.email, normalizeEmail(body.email))).limit(1))[0]?.id ?? null : null;
      const orderId = newOrderId;
      const paid = body.markPaid;
      const paidAt = paid ? new Date() : null;
      // Chokepoint operation `order_paid_transition` (order.id): an order created directly in
      // state Paid (markPaid) and its manual payment row are written through
      // recordSettlementOperation; licence issuance follows the same effect as every other Paid
      // transition (idempotent per orderLineId, so a later real settlement will not double-issue).
      // Effects are recorded deferred and executed after the order lines exist.
      // An unpaid draft is its own operation (admin_draft_create): the order.id key of order_paid_transition is
      // reserved for the order's real Paid transition, which a later settlement of this draft must still get.
      // PAYMENT-TIMING §4.6: the placement hook for an admin manual tender (provider 'manual'). A veto refuses the
      // whole request before any row is written. Admin orders hold no reservations (the route takes no upgrade input).
      // #309: the store's next sequential code, taken in this transaction; everything that carries the code (placement
      // hook, order + manual payment rows) runs inside withOrderNumber so a code conflict retries with the next number.
      const { code, result: settled } = await withOrderNumber(tx, st.storeId, async (code) => {
        if (paid) {
          await checkPlacement(tx, st.storeId, { id: orderId, storeId: st.storeId, code, state: 'Paid', currency: st.currency, grandTotal: totals.grandTotal, customerId, metadata: {} }, 'manual')
            .catch((e: unknown) => { if (e instanceof PaymentPolicyVetoError) throw new HttpError(409, e.veto.message); throw e; });
        }
        const draft: Omit<SettlementOperation, 'kind'> = {
          storeId: st.storeId, operationId: orderId, orderId, effectMode: 'deferred' as const,
          mutations: [
            { type: 'order_insert', rows: [{ id: orderId, storeId: st.storeId, code, customerId, state: paid ? 'Paid' : 'PendingPayment', currency: st.currency, subtotal: totals.subtotal, discountTotal: totals.discountTotal, shippingTotal: totals.shippingTotal, taxTotal: totals.taxTotal, grandTotal: totals.grandTotal, placedAt: paidAt, shippingAddress: body.shippingAddress ?? null, shippingMethodCode: draftMethod?.code ?? null, shippingMethodName: draftMethod?.name ?? null }] },
            ...(paid ? [{ type: 'payment_insert' as const, rows: [{ storeId: st.storeId, orderId, amount: totals.grandTotal, method: 'manual', providerRef: `admin-${code}`, state: 'Settled' as const, metadata: { manual: true, by: admin.email } }] }] : []),
          ],
          effects: paid ? paidOrderEffects({ orderId, customerId, paidAt: paidAt ?? new Date(), variant: 'settle', only: 'license_issue' }) : [],
        };
        return paid
          ? await recordSettlementOperation(tx, { ...draft, kind: 'order_paid_transition' })
          : await recordSettlementOperation(tx, { ...draft, kind: 'admin_draft_create' });
      });
      await tx.insert(s.orderLine).values(priced.map((p, idx) => ({ storeId: st.storeId, orderId, variantId: p.v.id, variantSku: p.v.sku, variantName: p.v.name, quantity: p.qty, unitPrice: p.unitPrice, lineSubtotal: totals.lines[idx]!.lineSubtotal, lineDiscount: totals.lines[idx]!.lineDiscount, lineTax: 0, lineTotal: totals.lines[idx]!.lineTotal, ...(p.backorder ? { metadata: { backorder: true, shipLabel: normalizeBackorderLabel(p.v.backorderLabel) } } : {}) })));
      await executeEffectsNow(tx, settled.effectIds);
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'order', entityId: orderId, action: 'draft_create', toState: paid ? 'Paid' : 'PendingPayment' });
      return { kind: 'ok' as const, code, state: paid ? 'Paid' : 'PendingPayment', grandTotal: totals.grandTotal };
    }).catch((e: unknown) => {
      stockChanged = false; // the attempt above rolled back — nothing committed
      if (e instanceof StockReservationError) return { kind: 'blocked' as const, skus: e.skus };
      throw e;
    });
    if (stockChanged) onStockChanged(st.slug);
    if (res.kind === 'blocked') return errJson(c, 409, 'OUT_OF_STOCK', 'unavailable or out of stock', { extra: { skus: res.skus } });
    return c.json({ code: res.code, state: res.state, grandTotal: res.grandTotal }, 200);
  }),
);

// ── abandoned carts ──────────────────────────────────────────────────────────
adminOrderOps.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/abandoned-carts', summary: 'Carts not converted to an order',
    request: { query: z.object({ page: z.coerce.number().int().min(1).default(1), pageSize: z.coerce.number().int().min(1).max(100).default(25) }) },
    responses: { 200: { description: 'OK', content: J(Page) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { page, pageSize } = c.req.valid('query');
    const out = await withStore(st.storeId, async (tx) => {
      const where = isNull(s.cart.convertedOrderId);
      const rows = await tx
        .select({
          token: s.cart.token, status: s.cart.status, updatedAt: s.cart.updatedAt, email: sql<string | null>`coalesce(${s.cart.email}, ${s.customer.email})`,
          items: sql<number>`(select coalesce(sum(cl.quantity),0) from cart_line cl where cl.cart_id = ${s.cart.id})::int`,
        })
        .from(s.cart).leftJoin(s.customer, eq(s.customer.id, s.cart.customerId))
        .where(where).orderBy(desc(s.cart.updatedAt)).limit(pageSize).offset((page - 1) * pageSize);
      const cnt = await tx.select({ n: sql<number>`count(*)::int` }).from(s.cart).where(where);
      return { items: rows.filter((r) => r.items > 0).map((r) => ({ ...r, updatedAt: r.updatedAt.toISOString() })), total: cnt[0]?.n ?? 0, page, pageSize };
    });
    return c.json(out, 200);
  }),
);

// ── order export (CSV + XLSX) ────────────────────────────────────────────────
// Filters, column catalog and the row query live in orders/export.ts; both
// formats share them. Query params: from/to (YYYY-MM-DD), days (fallback),
// state (legacy), status, paymentStatus, fulfillmentStatus, preOrder, excludeDemo, trashed,
// paymentMethod, shippingMethod (code or __none__), country, coupon, q, rows=order|line, columns=a,b,c.
// Column order shared by both formats — the default (no `columns` param) set.
export const ORDER_EXPORT_COLUMNS = DEFAULT_EXPORT_COLUMNS;

const exportFiltersFrom = (c: { req: { query: (k: string) => string | undefined } }) => parseExportFilters((k) => c.req.query(k));

adminOrderOps.get('/v1/admin/export/orders/columns', async (c) => {
  try {
    const { admin } = await requireAdmin(c);
    requireStore(admin, c);
    return c.json({ columns: exportColumnCatalog(), defaults: [...DEFAULT_EXPORT_COLUMNS], lineDefaults: [...DEFAULT_LINE_COLUMNS], cap: EXPORT_ROW_CAP }, 200);
  } catch (e) {
    if (e instanceof HttpError) return c.json(errorEnvelope(c, e.code, e.message, { param: e.param, extra: e.extra }), e.status);
    throw e;
  }
});

// Plain handler (not .openapi) so it can stream text/csv as a download.
adminOrderOps.get('/v1/admin/export/orders', async (c) => {
  try {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const mode = parseExportMode(c.req.query('rows'));
    const cols = resolveExportColumns(parseExportColumnList(c.req.query('columns')), mode);
    const rows = await fetchExportRows(st.storeId, exportFiltersFrom(c), mode);
    const lines = [cols.map((x) => x.key).join(',')];
    for (const r of rows) {
      // Money columns are formatted to 2dp in the CSV, same as the original output.
      const vals = exportCellValues(cols, r, { guard: true });
      lines.push(vals.map((v, i) => csvCell(typeof v === 'number' && cols[i]!.money ? v.toFixed(2) : v)).join(','));
    }
    return c.body(lines.join('\n'), 200, { 'content-type': 'text/csv; charset=utf-8', 'content-disposition': `attachment; filename="orders-${st.slug}.csv"`, 'x-export-rows': String(rows.length), 'x-export-capped': rows.length >= EXPORT_ROW_CAP ? '1' : '0' });
  } catch (e) {
    if (e instanceof HttpError) return c.json(errorEnvelope(c, e.code, e.message, { param: e.param, extra: e.extra }), e.status);
    throw e;
  }
});

// Same columns/rows as the CSV export above, streamed as a real .xlsx workbook
// (ExcelJS's streaming writer — never buffers the whole file in memory).
adminOrderOps.get('/v1/admin/export/orders.xlsx', async (c) => {
  try {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const mode = parseExportMode(c.req.query('rows'));
    const cols = resolveExportColumns(parseExportColumnList(c.req.query('columns')), mode);
    const chunks = iterateExportRows(st.storeId, exportFiltersFrom(c), mode);
    // Fetch the first chunk before any header goes out so a query failure is still a clean HTTP error.
    const first = await chunks.next();

    const passThrough = new PassThrough();
    const workbook = new ExcelJS.stream.xlsx.WorkbookWriter({ stream: passThrough, useStyles: true });
    const sheet = workbook.addWorksheet('Orders');
    sheet.columns = cols.map((x) => ({ header: x.key, key: x.key }));
    // PERF C8: the consumer is attached below (Readable.toWeb) and the producer pauses on backpressure instead of
    // queueing the whole workbook; a client abort destroys passThrough, which stops the loop and the generator.
    const produce = async () => {
      let current = first;
      while (!current.done) {
        for (const r of current.value) sheet.addRow(exportCellValues(cols, r, { guard: false })).commit();
        if (passThrough.destroyed) { await chunks.return(undefined); return; }
        if (passThrough.writableNeedDrain) await new Promise<void>((res) => { passThrough.once('drain', res); passThrough.once('close', res); });
        if (passThrough.destroyed) { await chunks.return(undefined); return; }
        current = await chunks.next();
      }
      sheet.commit();
      await workbook.commit();
    };
    void produce().catch((e) => { passThrough.destroy(e instanceof Error ? e : new Error(String(e))); });

    const webStream = Readable.toWeb(passThrough) as ReadableStream;
    // Row count is unknown before streaming: x-export-rows / x-export-capped are not sent for the xlsx stream.
    return c.body(webStream, 200, {
      'content-type': 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
      'content-disposition': `attachment; filename="orders-${st.slug}.xlsx"`,
    });
  } catch (e) {
    if (e instanceof HttpError) return c.json(errorEnvelope(c, e.code, e.message, { param: e.param, extra: e.extra }), e.status);
    throw e;
  }
});

// ── tracking import (preview → confirm), open-orders grid feed, history ──────
const TrackingRow = z.object({ code: z.string().max(64), tracking: z.string().max(128), carrier: z.string().max(40).nullish() });
const TrackingBody = z.object({
  rows: z.array(TrackingRow).max(5000).optional(),
  /** Raw pasted/uploaded CSV text; parsed server-side with the same parser the tests cover. */
  csv: z.string().max(2_000_000).optional(),
}).refine((b) => (b.rows?.length ?? 0) > 0 || (b.csv ?? '').trim().length > 0, { message: 'provide rows or csv' });

type PlanTx = Parameters<Parameters<typeof withStore>[1]>[0];
type PlannedRow = {
  index: number; code: string; tracking: string; carrier: string | null; carrierSource: 'given' | 'detected' | 'unknown';
  status: TrackingStatus; message: string; items: Array<{ sku: string; name: string; quantity: number }>;
  suggestion?: string; customerEmail?: string | null;
  // internal (not sent to the client)
  _order?: typeof s.order.$inferSelect; _lines?: Array<typeof s.orderLine.$inferSelect>; _fulfillments?: Array<typeof s.fulfillment.$inferSelect>;
};

/** State carried across chunks of one file so duplicate-in-file detection and suggestion candidates stay file-wide. */
type PlanState = { seen: Set<string>; candidates: string[] | null };
const TRACKING_IMPORT_CHUNK = 100;

async function planTrackingRows(tx: PlanTx, rowsIn: TrackingRowInput[], lock: boolean, state: PlanState = { seen: new Set(), candidates: null }, startIndex = 0): Promise<PlannedRow[]> {
  const out: PlannedRow[] = [];
  const seen = state.seen;
  for (let index = startIndex; index < startIndex + rowsIn.length; index++) {
    const raw = rowsIn[index - startIndex]!;
    const code = normalizeOrderCode(raw.code);
    const tracking = normalizeTracking(raw.tracking);
    const { carrier, source } = resolveCarrier({ code, tracking, carrier: raw.carrier });
    const base = { index, code, tracking, carrier, carrierSource: source };
    const pre = precheckRow(code, tracking);
    if (pre) { out.push({ ...base, ...pre }); continue; }
    if (seen.has(code)) { out.push({ ...base, status: 'duplicate_in_file', message: 'this order already appears earlier in the file', items: [] }); continue; }
    const q = tx.select().from(s.order).where(sql`upper(${s.order.code}) = ${code}`).limit(1);
    const [o] = await (lock ? q.for('update') : q);
    if (!o) {
      state.candidates ??= (await tx.select({ code: s.order.code }).from(s.order)
        .where(and(isNull(s.order.deletedAt), inArray(s.order.state, ['Paid', 'PartiallyRefunded'])))
        .orderBy(desc(s.order.createdAt)).limit(5000)).map((r) => r.code);
      const suggestion = suggestOrderCode(code, state.candidates);
      out.push({ ...base, status: 'unknown_order', message: suggestion ? `no order ${code} — did you mean ${suggestion}?` : 'order not found', items: [], ...(suggestion ? { suggestion } : {}) });
      continue;
    }
    seen.add(code);
    if (importedFinancialReconciliationRequired(o.metadata)) {
      out.push({ ...base, code: o.code, status: 'not_shippable', message: new ImportedFinancialReconciliationError().message, items: [] });
      continue;
    }
    const lines = await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, o.id));
    const fulfillments = await tx.select().from(s.fulfillment).where(and(eq(s.fulfillment.orderId, o.id), sql`${s.fulfillment.state} <> 'Cancelled'`)).orderBy(desc(s.fulfillment.createdAt));
    const verdict = classifyTrackingRow(tracking, {
      state: o.state, deleted: !!o.deletedAt,
      lines: lines.map((l) => ({ sku: l.variantSku, name: orderLineLabel(l), quantity: l.quantity, fulfilledQty: l.fulfilledQty, cancelledQty: l.cancelledQty })),
      fulfillments: fulfillments.map((f) => ({ state: f.state, trackingCode: f.trackingCode })),
    });
    // Guests have no customerId: contact email from checkout, else the account email.
    const customerEmail = await resolveOrderRecipient(tx, o);
    out.push({ ...base, ...verdict, code: o.code, customerEmail, _order: o, _lines: lines, _fulfillments: fulfillments });
  }
  return out;
}

const publicRow = ({ _order, _lines, _fulfillments, ...r }: PlannedRow) => r;
const summarize = (rows: PlannedRow[]) => {
  const by: Record<string, number> = {};
  for (const r of rows) by[r.status] = (by[r.status] ?? 0) + 1;
  return { total: rows.length, importable: rows.filter((r) => IMPORTABLE.has(r.status)).length, byStatus: by };
};
/** Rows of the request plus, for an uploaded/pasted file, how it was read (#376: shown in the preview). */
function parsedBody(b: z.infer<typeof TrackingBody>): { rows: TrackingRowInput[]; info: TrackingParseInfo | null } {
  if (b.rows?.length) return { rows: b.rows.map((r) => ({ code: r.code ?? '', tracking: r.tracking ?? '', carrier: r.carrier })), info: null };
  const { rows, info } = parseTrackingFile(b.csv ?? '');
  return { rows, info };
}
const ParseInfoSchema = z.object({
  titleSkipped: z.boolean(), header: z.array(z.string()).nullable(),
  columns: z.object({ order: z.string(), tracking: z.string(), carrier: z.string().nullable() }),
  skipped: z.object({ blank: z.number().int(), amazon: z.number().int(), duplicate: z.number().int() }),
  skippedRows: z.array(z.object({ line: z.number().int(), code: z.string(), tracking: z.string(), reason: z.enum(['blank', 'amazon', 'duplicate']) })),
});

const PlannedRowSchema = z.object({
  index: z.number().int(), code: z.string(), tracking: z.string(), carrier: z.string().nullable(), carrierSource: z.enum(['given', 'detected', 'unknown']),
  status: z.string(), message: z.string(), items: z.array(z.object({ sku: z.string(), name: z.string(), quantity: z.number().int() })),
  suggestion: z.string().optional(), customerEmail: z.string().nullable().optional(),
});

adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/import-tracking/preview', summary: 'Dry-run a tracking import (no writes): per-row verdict + items that would ship',
    request: { body: { content: J(TrackingBody) } },
    responses: { 200: { description: 'OK', content: J(z.object({ rows: z.array(PlannedRowSchema), summary: z.object({ total: z.number().int(), importable: z.number().int(), byStatus: z.record(z.string(), z.number().int()) }), parse: ParseInfoSchema.nullable().optional() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { rows, info } = parsedBody(c.req.valid('json'));
    // A file whose rows were all left out (e.g. only Amazon orders) previews as 0 ready with the reasons; only a file
    // with nothing in it at all, or pasted rows that are empty, is an error.
    if (!rows.length && !(info && (info.skippedRows.length || info.header))) throw new HttpError(400, 'no rows found');
    if (rows.length > 5000) throw new HttpError(400, 'too many rows (max 5000)');
    const planned = await withStore(st.storeId, (tx) => planTrackingRows(tx, rows, false));
    return c.json({ rows: planned.map(publicRow), summary: summarize(planned), parse: info } as never, 200);
  }),
);

/**
 * Commit tracking rows: creates Shipped fulfilments, consumes stock, emits order.shipped and queues the customer email.
 * Shared by the admin import route and the VeraCore tracking job (integrations/veracore/sync.ts), so a row means the
 * same thing whoever supplies it. Rows that do not validate are skipped and reported, never partly applied.
 */
export async function applyTrackingImport(
  st: Pick<import('../auth/admin-session.js').AdminStoreAccess, 'storeId' | 'slug' | 'name' | 'currency'>,
  actor: string,
  rowsIn: TrackingRowInput[],
  meta: { source: string; fileName?: string | null },
) {
  const batchId = randomUUID();
  // PERF V42: bounded transactions (<= TRACKING_IMPORT_CHUNK rows each) instead of one for up to 5,000 rows. Duplicate
  // detection is file-wide (shared PlanState); each chunk re-plans under its own row locks. A failed chunk stops the
  // import: earlier chunks stay committed and the response reports the rest as not imported (re-running is safe: shipped rows classify as already-shipped).
  let stockChanged = false;
  const planState: PlanState = { seen: new Set(), candidates: null };
  const allPlanned: PlannedRow[] = [];
  const imported = new Set<number>();
  let updated = 0; let emailsQueued = 0;
  const [storeRow] = await withStore(st.storeId, (tx) => tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1));
  const storeCtx = { name: st.name, currency: st.currency, config: storeRow?.config ?? null };
  for (let start = 0; start < rowsIn.length; start += TRACKING_IMPORT_CHUNK) {
    const chunkRows = rowsIn.slice(start, start + TRACKING_IMPORT_CHUNK);
    try {
      const chunkResult = await withStore(st.storeId, async (tx) => {
        // Re-plan under row locks: the preview was a snapshot, this is the truth.
        const planned = await planTrackingRows(tx, chunkRows, true, planState, start);
        let cUpdated = 0; let cEmails = 0; let cStock = false;
        const cImported = new Set<number>();
        // The whole batch at once: orders of one file often share products.
        await lockStockOfLines(tx, st.storeId, planned.flatMap((r) => (r.status === 'ready' ? r._lines ?? [] : [])));
        for (const row of planned) {
      if (!IMPORTABLE.has(row.status) || !row._order) continue;
      // One order's refusal (e.g. INSUFFICIENT_ON_HAND: a backordered line whose stock was never received) rolls back
      // only that order's savepoint; the other rows still ship. Before this one stuck order stopped every VeraCore
      // tracking pass for two days (DD30370 blocked 6 other orders, 2026-12-16..18). Non-HttpError failures still stop
      // the chunk.
      try { await withSavepoint(tx, async () => {
      const o = row._order!;
      let fulfillmentId: string;
      let dedupe = `shipping_notification:${o.id}:Shipped`;
      const shipNow = (row._lines ?? []).map((l) => ({ l, ship: l.quantity - l.fulfilledQty - l.cancelledQty })).filter((x) => x.ship > 0);
      if (row.status === 'ready' && shipNow.length > 0) {
        const [f] = await tx.insert(s.fulfillment).values({ storeId: st.storeId, orderId: o.id, state: 'Shipped', trackingCode: row.tracking, carrier: row.carrier, notifyCustomer: true }).returning({ id: s.fulfillment.id });
        fulfillmentId = f!.id;
        dedupe = `shipping_notification:${fulfillmentId}:Shipped`;
        await tx.insert(s.fulfillmentLine).values(shipNow.map(({ l, ship }) => ({ storeId: st.storeId, fulfillmentId, orderLineId: l.id, quantity: ship })));
        for (const { l, ship } of shipNow) {
          await tx.update(s.orderLine).set({ fulfilledQty: l.quantity - l.cancelledQty }).where(eq(s.orderLine.id, l.id));
          if (l.variantId) {
            await consumeStockForShipment(tx, st.storeId, { variantId: l.variantId, sku: l.variantSku, quantity: ship }, { carrierShipped: true });
            await tx.insert(s.stockMovement).values({ storeId: st.storeId, variantId: l.variantId, delta: -ship, reason: 'fulfillment', refOrderId: o.id, actor: actor });
            cStock = true;
          }
        }
      } else {
        // Pending fulfillment -> Shipped, or a tracking-number correction on a Shipped one.
        const target = (row._fulfillments ?? []).find((f) => (row.status === 'ready' ? f.state === 'Pending' : f.state === 'Shipped'));
        if (!target) return;
        fulfillmentId = target.id;
        await tx.update(s.fulfillment).set({ state: 'Shipped', trackingCode: row.tracking, carrier: row.carrier, updatedAt: new Date() }).where(eq(s.fulfillment.id, target.id));
      }
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: actor, entity: 'order', entityId: o.id, action: 'tracking_import', toState: 'Shipped', data: { tracking: row.tracking, carrier: row.carrier, batchId, fulfillmentId, notify: true } });
      // WP2: emit order.shipped (same txn => atomic with the Shipped transition).
      await emitEvent(tx, st.storeId, 'order.shipped', { code: o.code, trackingCode: row.tracking, carrier: row.carrier });
      // SR-05/SR-12: durable outbox send inside the same txn — never an inline post-commit send.
      // #380: every shipment emails the customer (guests by their checkout contact); the dedupe key keeps it to one.
      if (row.customerEmail) {
        const queued = await enqueueShippingNotification(tx, st.storeId, storeCtx, row.customerEmail, { code: o.code, trackingCode: row.tracking, carrier: row.carrier, details: await loadOrderEmailDetails(tx, o.id), dedupeKey: dedupe });
        if (queued) cEmails++;
      }
      cImported.add(row.index);
      cUpdated++;
      }); } catch (e) {
        if (!(e instanceof HttpError)) throw e;
        row.message = `not shipped: ${e.message}`;
        console.error(`tracking import row refused ${row.code}: ${e.message}`);
      }
    }
        return { planned, cUpdated, cEmails, cStock, cImported };
      });
      allPlanned.push(...chunkResult.planned); updated += chunkResult.cUpdated; emailsQueued += chunkResult.cEmails;
      if (chunkResult.cStock) stockChanged = true;
      for (const i of chunkResult.cImported) imported.add(i);
    } catch (e) {
      for (let i = start; i < rowsIn.length; i++) {
        const raw = rowsIn[i]!;
        allPlanned.push({ index: i, code: normalizeOrderCode(raw.code), tracking: normalizeTracking(raw.tracking), carrier: null, carrierSource: 'unknown', status: 'interrupted' as never, message: 'import stopped before this row (an earlier batch failed); re-run the import', items: [] });
      }
      console.error('tracking import chunk failed', e instanceof Error ? e.message : e);
      break;
    }
  }
  const skipped = allPlanned.length - updated;
  const errors = allPlanned.filter((r) => !imported.has(r.index)).map((r) => ({ code: r.code || '(blank)', error: r.message }));
  await withStore(st.storeId, (tx) => tx.insert(s.auditLog).values({ storeId: st.storeId, actor: actor, entity: 'tracking_import', entityId: batchId, action: 'batch', data: { source: meta.source, fileName: meta.fileName ?? null, total: allPlanned.length, shipped: updated, skipped, emailsQueued, notify: true, errors: errors.slice(0, 50) } }));
  const result = { updated, errors, emailsQueued, skipped, rows: allPlanned.map((r) => ({ ...publicRow(r), imported: imported.has(r.index) })) };
  if (stockChanged) onStockChanged(st.slug);
  return { ...result, batchId };
}

adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/import-tracking', summary: 'Bulk import tracking numbers (creates Shipped fulfillments); only rows that validate are imported',
    request: { body: { content: J(TrackingBody.and(z.object({
      source: z.enum(['paste', 'csv', 'grid']).default('paste'),
      fileName: z.string().max(200).optional(),
    }))) } },
    responses: { 200: { description: 'OK', content: J(z.object({
      updated: z.number().int(), errors: z.array(z.object({ code: z.string(), error: z.string() })),
      emailsQueued: z.number().int(), skipped: z.number().int(), batchId: z.string(), rows: z.array(PlannedRowSchema.extend({ imported: z.boolean() })),
      parse: ParseInfoSchema.nullable().optional(),
    })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const body = c.req.valid('json');
    const { rows: rowsIn, info } = parsedBody(body);
    if (!rowsIn.length) throw new HttpError(400, 'no rows found');
    if (rowsIn.length > 5000) throw new HttpError(400, 'too many rows (max 5000)');
    const out = await applyTrackingImport(st, admin.email, rowsIn, { source: body.source, fileName: body.fileName });
    return c.json({ ...out, parse: info } as never, 200);
  }),
);

adminOrderOps.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/import-tracking/recent', summary: 'Recent tracking imports',
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const items = await withStore(st.storeId, async (tx) => {
      const rows = await tx.select().from(s.auditLog).where(and(eq(s.auditLog.entity, 'tracking_import'), eq(s.auditLog.action, 'batch'))).orderBy(desc(s.auditLog.at)).limit(20);
      return rows.map((r) => ({ id: r.entityId, at: r.at.toISOString(), actor: r.actor, ...(r.data as Record<string, unknown>) }));
    });
    return c.json({ items }, 200);
  }),
);

// Feed for the manual tracking grid: paid orders that still have items to ship,
// oldest first, with the remaining items per order. NOT under /orders/{code}'s
// namespace so it can never be shadowed by the order-detail route.
adminOrderOps.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/fulfillment/open-orders', summary: 'Paid orders awaiting shipment (unfulfilled or partially fulfilled)',
    // #376: The previous admin's manual page loaded every open order at once; 2000 covers any realistic backlog in one table.
    request: { query: z.object({ q: z.string().optional(), limit: z.coerce.number().int().min(1).max(2000).default(200) }) },
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()), total: z.number().int() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { q, limit } = c.req.valid('query');
    const contact = orderContactSql('cust');
    const out = await withStore(st.storeId, async (tx) => {
      // Search by order code, email, name or phone; guests by their own checkout contact (#374/#376).
      const where = sql`"order"."deleted_at" is null and "order"."state" in ('Paid','PartiallyRefunded') and ${fulfillmentStatusSql()} in ('unfulfilled','partially_fulfilled')${q ? sql` and ${orderSearchSql(q, 'cust')}` : sql``}`;
      const r = await tx.execute(sql`
        select "order"."id" as id, "order"."code" as code, "order"."placed_at" as placed_at, "order"."created_at" as created_at, "order"."is_pre_order" as is_pre_order,
          ${contact.email} as email, ${contact.name} as name, "order"."state"::text as state,
          "order"."shipping_address"->>'country' as country, ${fulfillmentStatusSql()} as fulfillment_status
        from "order" left join customer cust on cust.id = "order"."customer_id"
        where ${where}
        order by coalesce("order"."placed_at", "order"."created_at") asc, "order"."code"
        limit ${limit}`);
      const orders = (r as unknown as { rows: Array<{ id: string; code: string; placed_at: Date | null; created_at: Date; is_pre_order: boolean; email: string | null; name: string | null; state: string; country: string | null; fulfillment_status: string }> }).rows;
      const [cnt] = (await tx.execute(sql`select count(*)::int as n from "order" left join customer cust on cust.id = "order"."customer_id" where ${where}`) as unknown as { rows: Array<{ n: number }> }).rows;
      const ids = orders.map((o) => o.id);
      const lines = ids.length ? await tx.select().from(s.orderLine).where(inArray(s.orderLine.orderId, ids)) : [];
      const ful = ids.length ? await tx.select({ orderId: s.fulfillment.orderId, trackingCode: s.fulfillment.trackingCode, state: s.fulfillment.state }).from(s.fulfillment).where(and(inArray(s.fulfillment.orderId, ids), sql`${s.fulfillment.state} <> 'Cancelled'`)) : [];
      return {
        total: cnt?.n ?? 0,
        items: orders.map((o) => ({
          code: o.code, placedAt: new Date(o.placed_at ?? o.created_at).toISOString(), isPreOrder: o.is_pre_order, email: o.email, name: o.name, state: o.state, country: o.country, fulfillmentStatus: o.fulfillment_status,
          items: remainingItems(lines.filter((l) => l.orderId === o.id).map((l) => ({ sku: l.variantSku, name: orderLineLabel(l), quantity: l.quantity, fulfilledQty: l.fulfilledQty, cancelledQty: l.cancelledQty }))),
          shippedTracking: ful.filter((f) => f.orderId === o.id && f.trackingCode).map((f) => f.trackingCode),
        })),
      };
    });
    return c.json(out, 200);
  }),
);

// ── Auto-Delivered: run now, with dry-run preview (DD order-tools parity) ────
adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/jobs/auto-deliver', summary: 'Mark old Shipped fulfillments as Delivered (dry-run by default)',
    // #396: maxOrders caps one run (the previous admin's default was 100 orders).
    request: { body: { content: J(z.object({ dryRun: z.boolean().default(true), days: z.number().int().min(1).max(365).optional(), maxOrders: z.number().int().min(1).max(1000).optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({
      dryRun: z.boolean(), days: z.number().int(), maxOrders: z.number().int().optional(), cutoff: z.string(), count: z.number().int(),
      sample: z.array(z.object({ code: z.string(), trackingCode: z.string().nullable(), carrier: z.string().nullable(), shippedAt: z.string() })),
    })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { dryRun, days: reqDays, maxOrders } = c.req.valid('json');
    const days = reqDays ?? env.JOBS_AUTO_DELIVER_DAYS ?? 10;
    const r = await autoDeliverStore(st.storeId, { apply: !dryRun, days, exact: dryRun, maxBatches: dryRun ? 1 : 25, ...(maxOrders ? { maxOrders } : {}) });
    if (!dryRun) {
      await withStore(st.storeId, (tx) => tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'store', entityId: st.storeId, action: 'auto_deliver_run', data: { days, maxOrders: maxOrders ?? null, delivered: r.count } }));
    }
    return c.json({ dryRun, days, ...(maxOrders ? { maxOrders } : {}), cutoff: r.cutoff, count: r.count, sample: r.sample }, 200);
  }),
);

// ── bulk order management: cancel / soft-delete (trash) / restore / purge ──────
// All four mirror bulk-fulfill: dedup codes → per-order withStore → one result
// row each → { results, succeeded, skipped }. One bad order never fails the batch.

// ── bulk cancel (unpaid orders only — releases stock; paid orders are skipped,
//    use Refund for those so money is handled explicitly) ──────────────────────
adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/orders/bulk-cancel', summary: 'Cancel multiple unpaid orders (release stock)',
    request: { body: { content: J(z.object({ codes: z.array(z.string().min(1)).min(1).max(100) })) } },
    responses: { 200: { description: 'OK', content: J(BulkResult) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st); requirePermission(st, 'cancel_orders');
    const { codes } = c.req.valid('json');
    const results: { code: string; ok: boolean; error?: string; errorCode?: BulkErrorCode }[] = [];
    // PAYMENT-TIMING §3.4: the discovery flag is computed per store before any transaction (no I/O inside one).
    const [bulkStore] = await withStore(st.storeId, (tx) => tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1));
    const stripeDiscover = await stripeDiscoverable(st.storeId, bulkStore?.config ?? {});
    for (const code of [...new Set(codes)] as string[]) {
      // Fresh per iteration — each code is its own committed transaction.
      let stockChanged = false;
      const preId = await orderIdByCode(st.storeId, code);
      // X-46: L0 pay advisory per order (one at a time, never nested across codes), before its lock set.
      const r: { ok: true; orderId: string } | { ok: false; error: string; errorCode?: BulkErrorCode } = !preId ? { ok: false, error: 'order not found' } : await withAdvisoryLock(`pay:${st.storeId}:${code}`, () => withLockedSet(st.storeId, { kind: 'order', orderId: preId }, async (tx, held): Promise<{ ok: true; orderId: string } | { ok: false; error: string; errorCode?: BulkErrorCode }> => {
        const [o] = await tx.select().from(s.order).where(eq(s.order.code, code)).limit(1).for('update');
        if (!o) return { ok: false, error: 'order not found' };
        if (importedFinancialReconciliationRequired(o.metadata)) {
          const refusal = new ImportedFinancialReconciliationError();
          return { ok: false, error: refusal.message, errorCode: refusal.code };
        }
        if (await hasUnresolvedPayment(tx, o.id)) return { ok: false, error: 'Resolve the pending payment before cancelling' };
        if (o.state === 'Cancelled') return { ok: false, error: 'already cancelled' };
        if (o.state !== 'PendingPayment') return { ok: false, error: `paid order — use Refund (state ${o.state})` };
        if (!canTransition(o.state as OrderState, 'Cancelled')) return { ok: false, error: `cannot cancel from ${o.state}` };
        try {
          await assertNoPendingOrderEdit(tx, st.storeId, o.id);
        } catch (error) {
          if (error instanceof OrderEditError && error.code === 'ORDER_EDIT_PENDING') return { ok: false, error: error.message };
          throw error;
        }
        const lines = await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, o.id));
        await lockStockOfLines(tx, st.storeId, lines);
        for (const l of lines) {
          const rel = l.quantity - l.fulfilledQty - l.cancelledQty;
          if (rel > 0) {
            // D6: mark released units cancelled so a later refund can't release them again.
            await tx.update(s.orderLine).set({ cancelledQty: sql`${s.orderLine.cancelledQty} + ${rel}` }).where(eq(s.orderLine.id, l.id));
          }
          if (rel > 0 && l.variantId) {
            await tx.update(s.stock).set({ allocated: sql`greatest(${s.stock.allocated} - ${rel}, 0)` })
              .where(and(eq(s.stock.variantId, l.variantId), eq(s.stock.storeId, st.storeId)));
            stockChanged = true;
          }
        }
        await tx.update(s.order).set({ state: 'Cancelled', updatedAt: new Date() }).where(eq(s.order.id, o.id));
        // LOYALTY-1: release points reserved by this order (idempotent).
        await releaseOrderLoyalty(tx, st.storeId, o.id, admin.email);
        await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'order', entityId: o.id, action: 'cancel', fromState: o.state, toState: 'Cancelled' });
        // PAYMENT-TIMING §5.2 (R3/R4): request the release; settled now when quiescent, else left for the sweep.
        await release(tx, held, { storeId: st.storeId, orderId: o.id, reason: 'order_cancelled', stripeDiscoverable: stripeDiscover });
        return { ok: true, orderId: o.id };
      }));
      if (stockChanged) onStockChanged(st.slug);
      // After commit: cancel the order's open Stripe intents (best-effort, audited).
      if (r.ok) await cancelOrderStripeIntents(st.storeId, r.orderId, admin.email);
      results.push(r.ok ? { code, ok: true } : { code, ok: false, error: r.error, errorCode: r.errorCode });
    }
    const succeeded = results.filter((r) => r.ok).length;
    return c.json({ results, succeeded, skipped: results.length - succeeded }, 200);
  }),
);

// ── soft-delete (trash) / restore — reversible "remove from my view" ──────────
adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/orders/bulk-soft-delete', summary: 'Move orders to trash (reversible)',
    request: { body: { content: J(z.object({ codes: z.array(z.string().min(1)).min(1).max(100) })) } },
    responses: { 200: { description: 'OK', content: J(BulkResult) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { codes } = c.req.valid('json');
    const results: { code: string; ok: boolean; error?: string }[] = [];
    for (const code of [...new Set(codes)] as string[]) {
      const r = await withStore(st.storeId, async (tx): Promise<{ ok: true } | { ok: false; error: string }> => {
        const [o] = await tx.select({ id: s.order.id, deletedAt: s.order.deletedAt }).from(s.order).where(eq(s.order.code, code)).limit(1);
        if (!o) return { ok: false, error: 'order not found' };
        if (o.deletedAt) return { ok: false, error: 'already trashed' };
        await tx.update(s.order).set({ deletedAt: new Date(), updatedAt: new Date() }).where(eq(s.order.id, o.id));
        await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'order', entityId: o.id, action: 'soft_delete' });
        return { ok: true };
      });
      results.push(r.ok ? { code, ok: true } : { code, ok: false, error: r.error });
    }
    const succeeded = results.filter((r) => r.ok).length;
    return c.json({ results, succeeded, skipped: results.length - succeeded }, 200);
  }),
);

adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/orders/bulk-restore', summary: 'Restore orders from trash',
    request: { body: { content: J(z.object({ codes: z.array(z.string().min(1)).min(1).max(100) })) } },
    responses: { 200: { description: 'OK', content: J(BulkResult) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { codes } = c.req.valid('json');
    const results: { code: string; ok: boolean; error?: string }[] = [];
    for (const code of [...new Set(codes)] as string[]) {
      const r = await withStore(st.storeId, async (tx): Promise<{ ok: true } | { ok: false; error: string }> => {
        const [o] = await tx.select({ id: s.order.id, deletedAt: s.order.deletedAt }).from(s.order).where(eq(s.order.code, code)).limit(1);
        if (!o) return { ok: false, error: 'order not found' };
        if (!o.deletedAt) return { ok: false, error: 'not trashed' };
        await tx.update(s.order).set({ deletedAt: null, updatedAt: new Date() }).where(eq(s.order.id, o.id));
        await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'order', entityId: o.id, action: 'restore' });
        return { ok: true };
      });
      results.push(r.ok ? { code, ok: true } : { code, ok: false, error: r.error });
    }
    const succeeded = results.filter((r) => r.ok).length;
    return c.json({ results, succeeded, skipped: results.length - succeeded }, 200);
  }),
);

// ── purge (permanent) — only trashed orders; paid orders need force + reason.
//    Cascade order (children first): refund_line→refund, fulfillment_line→
//    fulfillment, return_line→return_request, license_activation→license,
//    promotion_usage, payment, order_line, order. The txn rolls back on any
//    error, so a wrong cascade fails the purge safely (no partial deletion). ────
adminOrderOps.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/orders/bulk-purge', summary: 'Permanently delete trashed orders (cascade)',
    // Purge is the heavy op (cascade per order) — cap at 50 (vs 100 for the cheap
    // ops) so one request can't hold locks too long. `reason` is trimmed + non-empty.
    request: { body: { content: J(z.object({ codes: z.array(z.string().min(1)).min(1).max(50), force: z.boolean().default(false), reason: z.string().trim().min(1).optional() })) } },
    responses: { 200: { description: 'OK', content: J(BulkResult) }, 401: { description: 'Unauthorized', ...errBody }, 403: { description: 'Forbidden', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireManage(st);
    const { codes, force, reason } = c.req.valid('json');
    const results: { code: string; ok: boolean; error?: string; errorCode?: BulkErrorCode }[] = [];
    // PAYMENT-TIMING §3.5: the Stripe discovery flag is evaluated before any transaction (no I/O inside one).
    const [purgeStore] = await withStore(st.storeId, (tx) => tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1));
    const stripeDiscover = await stripeDiscoverable(st.storeId, purgeStore?.config ?? {});
    for (const code of [...new Set(codes)] as string[]) {
      const preId = await orderIdByCode(st.storeId, code);
      const r: { ok: true; stockChanged: boolean } | { ok: false; error: string; errorCode?: BulkErrorCode } = !preId
        ? { ok: false, error: 'order not found' }
        : await withLockedSet(st.storeId, { kind: 'order', orderId: preId }, async (tx, held): Promise<{ ok: true; stockChanged: boolean } | { ok: false; error: string; errorCode?: BulkErrorCode }> => {
        const [o] = await tx.select().from(s.order).where(eq(s.order.code, code)).limit(1).for('update');
        if (!o) return { ok: false, error: 'order not found' };
        if (importedFinancialReconciliationRequired(o.metadata)) {
          const refusal = new ImportedFinancialReconciliationError();
          return { ok: false, error: refusal.message, errorCode: refusal.code };
        }
        if (!o.deletedAt) return { ok: false, error: 'trash the order first (purge only removes trashed orders)' };
        const refusal = await purgeRefusal(tx, st.storeId, o, { stripeDiscoverable: stripeDiscover, force, reason });
        if (refusal) return { ok: false, ...refusal };
        const { stockChanged } = await purgeOrderInSet(tx, held, { storeId: st.storeId, order: o, actor: admin.email, data: { force, reason: reason ?? null } });
        return { ok: true, stockChanged };
      });
      // Only the successful transaction result can publish a stock change.
      if (r.ok && r.stockChanged) onStockChanged(st.slug);
      results.push(r.ok ? { code, ok: true } : { code, ok: false, error: r.error, ...(r.errorCode ? { errorCode: r.errorCode } : {}) });
    }
    const succeeded = results.filter((r) => r.ok).length;
    return c.json({ results, succeeded, skipped: results.length - succeeded }, 200);
  }),
);

