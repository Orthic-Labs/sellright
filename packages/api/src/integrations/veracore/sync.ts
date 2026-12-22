/**
 * VeraCore sync: the three scheduled passes that link a store to its warehouse (see client.ts for the contract).
 *
 *   - orders   (every 5 min):  paid, unshipped orders are posted to VeraCore with AddOrder. State lives on the order
 *     (`metadata.veracore`), so a pass is idempotent and a restart loses nothing. An order whose send got no clear answer
 *     is never re-sent blind: the next pass first asks VeraCore whether it holds the order.
 *   - tracking (every 30 min): each open order is looked up in VeraCore (GetOrderInfo) and a new tracking number is
 *     applied through the same code path as the admin's tracking import (fulfilment, stock, order.shipped event,
 *     customer email).
 *   - stock    (after each tracking pass, #473): VeraCore's on-hand count per SKU becomes SellRight's on_hand (with
 *     VERACORE_STOCK_APPLY=1; else compare and report). SKUs VeraCore does not know are reported for a person.
 *
 * Hold (#455): an order with `metadata.warehouseHold = true` is skipped by the order push and the tracking pull, so a
 * person can deal with it by hand (a duplicate or wrong shipment at the warehouse).
 * Mapping (#458): `metadata.warehouseOrderId` names the VeraCore order that really carries this order (a duplicate or
 * re-entered order there). The tracking pull reads that order instead of the order code, and the order push never sends
 * a mapped order.
 * Marked first (#516): an order is marked `unknown` in a committed statement, which also checks again that it is still due,
 * before the warehouse hears of it. A process that dies during a send so leaves an order that is looked up, not re-sent.
 * No duplicates (#455): before any send the pass asks VeraCore whether it already holds the order (sent the old way, by
 * file, or by an earlier unanswered send). An order it holds is recorded as sent and never posted again.
 *
 * Safe by default: orders are sent only with VERACORE_ORDERS_APPLY=1 AND a VERACORE_ORDERS_SINCE start time; tracking is
 * applied only with VERACORE_TRACKING_APPLY=1. Without them each pass logs what it would do.
 */
import { sql } from 'drizzle-orm';
import { pool, withStore } from '../../db/client.js';
import { applyTrackingImport } from '../../routes/admin-order-ops.js';
import { onStockChanged } from '../../manifest/stock-hook.js';
import { emitVariantProductChanged } from '../../webhooks/catalog.js';
import {
  addOrder, buildAddOrder, getOrderShipments, getPartStock, orderExists, sendDecision, veracoreConfig, warehouseOrderIdFor,
  type VeracoreConfig, type VeracoreFetch, type VeracoreOrderFacts,
} from './client.js';

type Rows<T> = { rows: T[] };
type StoreRow = { id: string; slug: string; name: string; currency: string };
type PassOpts = { log?: (m: string) => void; now?: Date; fetchImpl?: VeracoreFetch; config?: VeracoreConfig | null };

/** #455: orders a person has put on hold are invisible to the sync. */
const NOT_HELD = sql`coalesce(o.metadata->>'warehouseHold', 'false') <> 'true'`;

const MAX_TRIES = 8;
const MAX_BACKOFF_MS = 6 * 3_600_000;
export const backoffMs = (tries: number) => Math.min(5 * 60_000 * 2 ** Math.max(0, tries - 1), MAX_BACKOFF_MS);

export interface VeracoreOrderState {
  /** sent: VeraCore holds the order. unknown: a send got no clear answer. rejected: VeraCore refused it or it could not
   *  be built. failed: still unknown after MAX_TRIES. rejected and failed need a person. */
  status: 'sent' | 'unknown' | 'rejected' | 'failed';
  tries: number;
  at: string;
  nextAt?: string;
  orderId?: string | null;
  detail?: string;
}

async function loadStore(slug: string): Promise<StoreRow | null> {
  const r = await pool.query<StoreRow>('SELECT id, slug, name, currency FROM store WHERE slug = $1', [slug]);
  return r.rows[0] ?? null;
}

/** Orders due a send: paid with a settled LIVE payment and no test one, placed at or after the start time, not a
 *  pre-order, nothing shipped yet, something left to ship, and either never sent or an unknown outcome whose retry time
 *  has come. */
function dueSql(storeId: string, since: Date, now: Date) {
  return sql`o.store_id = ${storeId} AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo AND NOT o.is_pre_order
    AND o.placed_at IS NOT NULL AND o.placed_at >= ${since} AND ${NOT_HELD} AND nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NULL
    AND EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'live')
    AND NOT EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'test')
    AND NOT EXISTS (SELECT 1 FROM fulfillment f WHERE f.order_id = o.id)
    AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)
    AND (o.metadata->'veracore' IS NULL
      OR (o.metadata->'veracore'->>'status' = 'unknown' AND (o.metadata->'veracore'->>'nextAt')::timestamptz <= ${now}))`;
}

async function loadFacts(storeId: string, orderId: string): Promise<VeracoreOrderFacts | null> {
  return withStore(storeId, async (tx) => {
    const r = await tx.execute(sql`SELECT o.code, o.metadata, o.shipping_address, o.shipping_method_code, o.shipping_method_name, o.shipping_total, c.email
      FROM "order" o LEFT JOIN customer c ON c.id = o.customer_id WHERE o.id = ${orderId}`);
    const o = (r as unknown as Rows<Record<string, unknown>>).rows[0];
    if (!o) return null;
    const lines = (await tx.execute(sql`SELECT variant_sku, quantity - cancelled_qty - fulfilled_qty AS remaining, quantity - edit_removed_qty AS billed, line_total
      FROM order_line WHERE order_id = ${orderId} ORDER BY id`) as unknown as Rows<Record<string, unknown>>).rows;
    const meta = (o.metadata ?? {}) as { contact?: { email?: string } };
    return {
      code: String(o.code),
      email: meta.contact?.email ?? (o.email as string | null) ?? null,
      shippingAddress: (o.shipping_address as Record<string, unknown>) ?? null,
      shippingMethodCode: (o.shipping_method_code as string | null) ?? null,
      shippingMethodName: (o.shipping_method_name as string | null) ?? null,
      shippingTotal: Number(o.shipping_total),
      lines: lines.map((l) => ({
        sku: (l.variant_sku as string | null) ?? null,
        quantity: Number(l.remaining),
        unitPrice: Number(l.billed) > 0 ? Number(l.line_total) / Number(l.billed) : 0,
      })),
    };
  });
}

/** An outcome nobody knows yet: looked up again after a growing pause, and handed to a person after MAX_TRIES. */
function unanswered(tries: number, now: Date, detail: string): VeracoreOrderState {
  const at = now.toISOString();
  return tries >= MAX_TRIES ? { status: 'failed', tries, at, detail }
    : { status: 'unknown', tries, at, nextAt: new Date(now.getTime() + backoffMs(tries)).toISOString(), detail };
}

/** Mark a due order as being sent. False when it is not due any more: put on hold, cancelled or shipped since the pass
 *  selected it, or marked by another process. */
async function claim(storeId: string, orderId: string, tries: number, since: Date, now: Date): Promise<boolean> {
  const mark = unanswered(Math.min(tries, MAX_TRIES - 1), now, 'the send did not finish');
  const r = await withStore(storeId, (tx) => tx.execute(sql`UPDATE "order" AS o SET metadata = jsonb_set(coalesce(o.metadata, '{}'::jsonb), '{veracore}', ${JSON.stringify(mark)}::jsonb)
    WHERE o.id = ${orderId} AND ${dueSql(storeId, since, now)}`));
  return (r as { rowCount?: number | null }).rowCount === 1;
}

async function saveState(storeId: string, orderId: string, state: VeracoreOrderState): Promise<void> {
  await withStore(storeId, (tx) => tx.execute(sql`UPDATE "order" SET metadata = jsonb_set(coalesce(metadata, '{}'::jsonb), '{veracore}', ${JSON.stringify(state)}::jsonb) WHERE id = ${orderId}`));
}

export async function veracoreOrdersPass(opts: PassOpts & { batchLimit?: number } = {}): Promise<{ sent: number; unknown: number; rejected: number; wouldSend: number }> {
  const cfg = opts.config === undefined ? veracoreConfig() : opts.config;
  const out = { sent: 0, unknown: 0, rejected: 0, wouldSend: 0 };
  if (!cfg || !cfg.ordersSince) return out;
  const log = opts.log ?? (() => {});
  const now = opts.now ?? new Date();
  const st = await loadStore(cfg.storeSlug);
  if (!st) { log(`[veracore-orders] store "${cfg.storeSlug}" not found`); return out; }
  const due = await withStore(st.id, (tx) => tx.execute(sql`SELECT o.id, o.code, coalesce((o.metadata->'veracore'->>'tries')::int, 0) AS tries, o.metadata->'veracore'->>'status' AS prev
    FROM "order" o WHERE ${dueSql(st.id, cfg.ordersSince!, now)} ORDER BY o.placed_at LIMIT ${opts.batchLimit ?? 25}`));
  const rows = (due as unknown as Rows<{ id: string; code: string; tries: number; prev: string | null }>).rows;
  if (!cfg.ordersApply) {
    const send: string[] = []; const held: string[] = []; const unclear: string[] = [];
    for (const r of rows) {
      const d = sendDecision(await orderExists(cfg, r.code, opts.fetchImpl));
      (d === 'send' ? send : d === 'already_held' ? held : unclear).push(r.code);
    }
    out.wouldSend = send.length;
    if (rows.length) log(`[veracore-orders] ${st.slug}: dry run, would send ${send.length} order(s): ${send.join(', ') || 'none'}; already at the warehouse (not sent): ${held.join(', ') || 'none'}; could not check: ${unclear.join(', ') || 'none'} (set VERACORE_ORDERS_APPLY=1 to send)`);
    return out;
  }
  for (const row of rows) {
    const tries = Number(row.tries) + 1;
    const at = now.toISOString();
    const unknown = (detail: string) => unanswered(tries, now, detail);
    let state: VeracoreOrderState;
    if (!await claim(st.id, row.id, tries, cfg.ordersSince, now)) continue;
    const facts = await loadFacts(st.id, row.id);
    if (!facts) continue;
    let resend = true;
    let held: VeracoreOrderState | null = null;
    {
      const decision = sendDecision(await orderExists(cfg, facts.code, opts.fetchImpl));
      if (decision === 'already_held') { held = { status: 'sent', tries, at, orderId: facts.code, detail: row.prev === 'unknown' ? 'found in VeraCore after an unanswered send' : 'already in VeraCore, not sent again' }; resend = false; }
      else if (decision === 'retry_later') { held = unknown('could not confirm whether VeraCore holds this order'); resend = false; }
    }
    if (!resend && held) state = held;
    else {
      const built = buildAddOrder(cfg, facts);
      if (!built.ok) state = { status: 'rejected', tries, at, detail: built.reason };
      else {
        const outcome = await addOrder(cfg, built.xml, opts.fetchImpl);
        if (outcome.kind === 'accepted') state = { status: 'sent', tries, at, orderId: outcome.orderId ?? facts.code };
        else if (outcome.kind === 'rejected') state = { status: 'rejected', tries, at, detail: `http=${outcome.status} ${outcome.detail}` };
        else state = unknown(`http=${outcome.status ?? 'none'} ${outcome.detail}`);
      }
    }
    await saveState(st.id, row.id, state);
    if (state.status === 'sent') out.sent++; else if (state.status === 'unknown') out.unknown++; else out.rejected++;
    log(`[veracore-orders] ${st.slug}: ${facts.code} ${state.status}${state.detail ? ` ${state.detail}` : ''}`);
  }
  return out;
}

const TRACKING_LOOKBACK_MS = 60 * 24 * 3_600_000;

/** Orders that may have shipped at the warehouse: paid in the last 60 days with something left to ship, however they
 *  reached VeraCore (this sync, or a file sent the old way). Each comes with the tracking numbers already recorded here. */
async function openOrders(storeId: string, now: Date, limit: number): Promise<Array<{ code: string; warehouseOrderId: string; tracking: Set<string> }>> {
  const res = await withStore(storeId, (tx) => tx.execute(sql`SELECT o.code, nullif(btrim(o.metadata->>'warehouseOrderId'), '') AS wh,
      coalesce((SELECT array_agg(f.tracking_code) FROM fulfillment f WHERE f.order_id = o.id AND f.tracking_code IS NOT NULL), '{}') AS tracking
    FROM "order" o WHERE o.store_id = ${storeId} AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo
      AND o.placed_at IS NOT NULL AND o.placed_at >= ${new Date(now.getTime() - TRACKING_LOOKBACK_MS)} AND ${NOT_HELD}
      AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)
    ORDER BY o.placed_at LIMIT ${limit}`));
  return (res as unknown as Rows<{ code: string; wh: string | null; tracking: string[] }>).rows.map((r) => ({ code: r.code, warehouseOrderId: warehouseOrderIdFor(r.code, r.wh), tracking: new Set(r.tracking) }));
}

export async function veracoreTrackingPass(opts: PassOpts & { batchLimit?: number } = {}): Promise<{ checked: number; found: number; applied: number; wouldApply: number; errors: number }> {
  const cfg = opts.config === undefined ? veracoreConfig() : opts.config;
  const out = { checked: 0, found: 0, applied: 0, wouldApply: 0, errors: 0 };
  if (!cfg) return out;
  const log = opts.log ?? (() => {});
  const now = opts.now ?? new Date();
  const st = await loadStore(cfg.storeSlug);
  if (!st) { log(`[veracore-tracking] store "${cfg.storeSlug}" not found`); return out; }
  const rows: Array<{ code: string; tracking: string; carrier: string | null }> = [];
  let firstError = '';
  for (const o of await openOrders(st.id, now, opts.batchLimit ?? 300)) {
    out.checked++;
    const shipments = await getOrderShipments(cfg, o.warehouseOrderId, opts.fetchImpl);
    if (shipments.kind === 'error') { out.errors++; firstError ||= `${o.code}: ${shipments.detail}`; if (out.errors >= 5) break; continue; }
    // #458: a mapped order is a person's claim about the warehouse, so say each pass what the warehouse answers for it.
    const mapped = o.warehouseOrderId !== o.code;
    if (shipments.kind === 'missing') { if (mapped) log(`[veracore-tracking] ${st.slug}: ${o.code} is mapped to warehouse order ${o.warehouseOrderId}, which the warehouse does not hold`); continue; }
    if (mapped && !shipments.packages.length) log(`[veracore-tracking] ${st.slug}: ${o.code} is mapped to warehouse order ${o.warehouseOrderId}: found, nothing shipped yet`);
    // One row per order: the import ships everything left on the order with the first new tracking number.
    const fresh = shipments.packages.find((p) => !o.tracking.has(p.tracking));
    if (fresh) rows.push({ code: o.code, tracking: fresh.tracking, carrier: fresh.carrier });
  }
  if (out.errors) log(`[veracore-tracking] ${st.slug}: ${out.errors} lookup(s) failed${out.errors >= 5 ? ', pass stopped' : ''}; first: ${firstError}`);
  out.found = rows.length;
  if (!rows.length) return out;
  if (!cfg.trackingApply) {
    out.wouldApply = rows.length;
    log(`[veracore-tracking] ${st.slug}: dry run, would ship ${rows.length} order(s): ${rows.slice(0, 10).map((r) => `${r.code}=${r.tracking}`).join(', ')}${rows.length > 10 ? ', ...' : ''} (set VERACORE_TRACKING_APPLY=1 to apply)`);
    return out;
  }
  const result = await applyTrackingImport({ storeId: st.id, slug: st.slug, name: st.name, currency: st.currency }, 'veracore-sync', rows, { source: 'veracore', fileName: null });
  out.applied = result.updated;
  const refused = result.errors.filter((e) => e.error.startsWith('not shipped:') || e.error.startsWith('import stopped'));
  // #473: the warehouse shipped these but this store refused the tracking; keep why on the order so admin flags it.
  for (const e of refused) {
    await withStore(st.id, (tx) => tx.execute(sql`UPDATE "order" SET metadata = jsonb_set(coalesce(metadata, '{}'::jsonb), '{veracoreTracking}',
      ${JSON.stringify({ status: 'refused', at: now.toISOString(), detail: e.error })}::jsonb) WHERE store_id = ${st.id} AND code = ${e.code}`));
  }
  log(`[veracore-tracking] ${st.slug}: shipped=${result.updated} skipped=${result.skipped} emails=${result.emailsQueued}${refused.length ? `; not shipped: ${refused.slice(0, 5).map((e) => `${e.code} (${e.error})`).join('; ')}${refused.length > 5 ? '; ...' : ''}` : ''}`);
  return out;
}

/** #473: what the last stock pass found, kept as the newest `audit_log` row (entity `warehouse_sync`, action `stock`). */
export interface WarehouseStockReport {
  at: string;
  applied: boolean;
  checked: number;
  /** Stock rows set to the warehouse's on-hand count (or that would be, when not applied). */
  changes: Array<{ sku: string; onHandFrom: number; onHandTo: number; incomingFrom: number; incomingTo: number }>;
  /** Active products whose SKU the warehouse does not know as-is. `warehouseId` = the warehouse's ID when it only
   *  differs by surrounding spaces (the " montibb" case, 2026-12-18). */
  skuIssues: Array<{ sku: string; problem: 'not_in_warehouse' | 'id_mismatch'; warehouseId?: string }>;
  /** SKUs left alone this pass: lookup failed, or an order holding them shipped at the warehouse mid-pass. */
  skipped: Array<{ sku: string; reason: string }>;
  stopped?: string;
}

const STOCK_REPORT = { entity: 'warehouse_sync', action: 'stock' } as const;
const MAX_LOOKUP_ERRORS = 5;

/** Orders the warehouse holds that are not shipped here yet, with the SKUs left to ship and the tracking recorded here. */
async function ordersAtWarehouse(storeId: string): Promise<Array<{ code: string; warehouseOrderId: string; skus: string[]; tracking: Set<string> }>> {
  const res = await withStore(storeId, (tx) => tx.execute(sql`SELECT o.code, nullif(btrim(o.metadata->>'warehouseOrderId'), '') AS wh,
      (SELECT array_agg(DISTINCT l.variant_sku) FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0) AS skus,
      coalesce((SELECT array_agg(f.tracking_code) FROM fulfillment f WHERE f.order_id = o.id AND f.tracking_code IS NOT NULL), '{}') AS tracking
    FROM "order" o WHERE o.store_id = ${storeId} AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo
      AND (o.metadata->'veracore'->>'status' = 'sent' OR nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NOT NULL)
      AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)`));
  return (res as unknown as Rows<{ code: string; wh: string | null; skus: string[] | null; tracking: string[] }>).rows
    .map((r) => ({ code: r.code, warehouseOrderId: warehouseOrderIdFor(r.code, r.wh), skus: r.skus ?? [], tracking: new Set(r.tracking) }));
}

/**
 * #473 stock sync: the warehouse's on-hand count becomes the store's on_hand for every active, physical, non-pre-order
 * variant (on_hand = units at the fulfilment centre). Runs right after the tracking pass, so shipments the warehouse
 * has made are already recorded here; an order that ships at the warehouse during the pass keeps its SKUs out of this
 * write (the next pass picks them up), so a shipment is never subtracted twice.
 *
 * A rise is first taken as incoming units arriving (incoming -= the rise, up to what is incoming; sellable unchanged)
 * and only the rest adds sellable stock. Each write is compare-and-set against the counts read, with a stock_movement
 * row (reason `warehouse_sync`). SKUs the warehouse does not know are reported, never written.
 */
export async function veracoreStockPass(opts: PassOpts = {}): Promise<WarehouseStockReport | null> {
  const cfg = opts.config === undefined ? veracoreConfig() : opts.config;
  if (!cfg) return null;
  const log = opts.log ?? (() => {});
  const now = opts.now ?? new Date();
  const st = await loadStore(cfg.storeSlug);
  if (!st) { log(`[veracore-stock] store "${cfg.storeSlug}" not found`); return null; }
  const report: WarehouseStockReport = { at: now.toISOString(), applied: cfg.stockApply, checked: 0, changes: [], skuIssues: [], skipped: [] };

  const res = await withStore(st.id, (tx) => tx.execute(sql`SELECT v.id, v.sku, s.on_hand, s.incoming
    FROM stock s JOIN product_variant v ON v.id = s.variant_id JOIN product p ON p.id = v.product_id
    WHERE s.store_id = ${st.id} AND v.deleted_at IS NULL AND p.deleted_at IS NULL AND p.status = 'active'
      AND v.fulfillment_type = 'physical' AND NOT v.is_pre_order AND btrim(coalesce(v.sku, '')) <> ''
    ORDER BY v.sku`));
  const ours = (res as unknown as Rows<{ id: string; sku: string; on_hand: number; incoming: number }>).rows;

  const found: Array<{ id: string; sku: string; onHand: number; incoming: number; theirs: number }> = [];
  let errors = 0;
  for (const o of ours) {
    const r = await getPartStock(cfg, o.sku, opts.fetchImpl);
    if (r.kind === 'error') {
      report.skipped.push({ sku: o.sku, reason: `lookup failed: ${r.detail}` });
      if (++errors >= MAX_LOOKUP_ERRORS) { report.stopped = `${errors} lookups failed; no stock written`; break; }
      continue;
    }
    report.checked++;
    if (r.kind === 'missing') {
      let warehouseId: string | undefined;
      for (const v of [` ${o.sku}`, `${o.sku} `]) {
        const alt = await getPartStock(cfg, v, opts.fetchImpl);
        if (alt.kind === 'found') { warehouseId = v; break; }
      }
      report.skuIssues.push(warehouseId !== undefined ? { sku: o.sku, problem: 'id_mismatch', warehouseId } : { sku: o.sku, problem: 'not_in_warehouse' });
      continue;
    }
    found.push({ id: o.id, sku: o.sku, onHand: Number(o.on_hand), incoming: Number(o.incoming), theirs: r.onHand });
  }

  if (!report.stopped) {
    // Shipped at the warehouse during this pass but not recorded here yet: leave those SKUs for the next pass.
    const busy = new Set<string>();
    for (const o of await ordersAtWarehouse(st.id)) {
      const sh = await getOrderShipments(cfg, o.warehouseOrderId, opts.fetchImpl);
      if (sh.kind === 'error' || (sh.kind === 'found' && sh.packages.some((p) => !o.tracking.has(p.tracking)))) for (const s of o.skus) busy.add(s);
    }
    const changedIds: string[] = [];
    for (const f of found) {
      if (f.theirs === f.onHand) continue;
      if (busy.has(f.sku)) { report.skipped.push({ sku: f.sku, reason: 'an order with this SKU shipped at the warehouse during the pass' }); continue; }
      const received = f.theirs > f.onHand ? Math.min(f.incoming, f.theirs - f.onHand) : 0;
      const change = { sku: f.sku, onHandFrom: f.onHand, onHandTo: f.theirs, incomingFrom: f.incoming, incomingTo: f.incoming - received };
      if (!cfg.stockApply) { report.changes.push(change); continue; }
      const wrote = await withStore(st.id, async (tx) => {
        const u = await tx.execute(sql`UPDATE stock SET on_hand = ${change.onHandTo}, incoming = ${change.incomingTo}, updated_at = now()
          WHERE variant_id = ${f.id} AND store_id = ${st.id} AND on_hand = ${f.onHand} AND incoming = ${f.incoming}`);
        if ((u as { rowCount?: number | null }).rowCount !== 1) return false;
        await tx.execute(sql`INSERT INTO stock_movement (store_id, variant_id, delta, reason, actor)
          VALUES (${st.id}, ${f.id}, ${change.onHandTo - change.onHandFrom}, 'warehouse_sync', 'veracore-sync')`);
        await emitVariantProductChanged(tx, st.id, f.id);
        return true;
      });
      if (wrote) { report.changes.push(change); changedIds.push(f.id); }
      else report.skipped.push({ sku: f.sku, reason: 'stock changed here during the pass' });
    }
    if (changedIds.length) onStockChanged(st.slug, changedIds);
  }

  await saveStockReport(st.id, report);
  const fmt = (c: WarehouseStockReport['changes'][number]) => `${c.sku} ${c.onHandFrom}->${c.onHandTo}${c.incomingTo !== c.incomingFrom ? ` (incoming ${c.incomingFrom}->${c.incomingTo})` : ''}`;
  log(`[veracore-stock] ${st.slug}: ${cfg.stockApply ? 'set' : 'dry run, would set'} ${report.changes.length} of ${report.checked}${report.changes.length ? `: ${report.changes.slice(0, 25).map(fmt).join(', ')}` : ''}`
    + `${report.skuIssues.length ? `; not matched at the warehouse: ${report.skuIssues.map((i) => i.problem === 'id_mismatch' ? `${i.sku} (warehouse has "${i.warehouseId}")` : i.sku).join(', ')}` : ''}`
    + `${report.skipped.length ? `; skipped ${report.skipped.length}` : ''}${report.stopped ? `; STOPPED: ${report.stopped}` : ''}`);
  return report;
}

/** Keep the newest report; a pass that changes nothing and finds the same issues as the last one adds no row. */
async function saveStockReport(storeId: string, report: WarehouseStockReport): Promise<void> {
  await withStore(storeId, async (tx) => {
    const last = await tx.execute(sql`SELECT data FROM audit_log WHERE store_id = ${storeId} AND entity = ${STOCK_REPORT.entity} AND action = ${STOCK_REPORT.action} ORDER BY at DESC LIMIT 1`);
    const prev = (last as unknown as Rows<{ data: WarehouseStockReport }>).rows[0]?.data;
    const same = prev && !report.changes.length && !report.stopped && prev.applied === report.applied
      && JSON.stringify(prev.skuIssues) === JSON.stringify(report.skuIssues) && JSON.stringify(prev.skipped) === JSON.stringify(report.skipped)
      && !prev.changes?.length;
    if (same) {
      await tx.execute(sql`UPDATE audit_log SET data = jsonb_set(data, '{at}', ${JSON.stringify(report.at)}::jsonb)
        WHERE id = (SELECT id FROM audit_log WHERE store_id = ${storeId} AND entity = ${STOCK_REPORT.entity} AND action = ${STOCK_REPORT.action} ORDER BY at DESC LIMIT 1)`);
      return;
    }
    await tx.execute(sql`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data)
      VALUES (${storeId}, 'veracore-sync', ${STOCK_REPORT.entity}, ${storeId}, ${STOCK_REPORT.action}, ${JSON.stringify(report)}::jsonb)`);
  });
}

/** The newest stock report for a store (admin warehouse page). */
export async function latestStockReport(storeId: string): Promise<WarehouseStockReport | null> {
  return withStore(storeId, async (tx) => {
    const r = await tx.execute(sql`SELECT data FROM audit_log WHERE store_id = ${storeId} AND entity = ${STOCK_REPORT.entity} AND action = ${STOCK_REPORT.action} ORDER BY at DESC LIMIT 1`);
    return (r as unknown as Rows<{ data: WarehouseStockReport }>).rows[0]?.data ?? null;
  });
}
