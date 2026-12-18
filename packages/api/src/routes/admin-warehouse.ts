/**
 * #473 warehouse sync status for the admin: orders that did not reach the warehouse (or whose tracking was refused here)
 * and SKUs the warehouse does not know, plus the last stock pass. Only for the store the VeraCore sync serves.
 */
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { sql } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import { J, errBody, requireAdmin, requireStore, guard } from './admin-helpers.js';
import { veracoreConfig } from '../integrations/veracore/client.js';
import { latestStockReport, type WarehouseStockReport } from '../integrations/veracore/sync.js';

export const adminWarehouse = new OpenAPIHono();

/** An order counts as not sent once it has been due this long (the push runs every 5 minutes). */
const NOT_SENT_AFTER_MIN = 30;

export type WarehouseOrderIssue = {
  code: string; placedAt: string | null;
  problem: 'rejected' | 'failed' | 'retrying' | 'not_sent' | 'on_hold' | 'tracking_refused';
  detail: string | null;
};

export async function warehouseOrderIssues(storeId: string, since: Date | null, now = new Date()): Promise<WarehouseOrderIssue[]> {
  const notSentBefore = new Date(now.getTime() - NOT_SENT_AFTER_MIN * 60_000);
  const rows = await withStore(storeId, (tx) => tx.execute(sql`SELECT o.code, o.placed_at,
      o.metadata->'veracore'->>'status' AS status, coalesce((o.metadata->'veracore'->>'tries')::int, 0) AS tries,
      o.metadata->'veracore'->>'detail' AS detail, coalesce(o.metadata->>'warehouseHold', 'false') = 'true' AS held,
      nullif(btrim(o.metadata->>'warehouseOrderId'), '') IS NOT NULL AS mapped,
      o.metadata->'veracoreTracking'->>'status' AS tracking_status, o.metadata->'veracoreTracking'->>'detail' AS tracking_detail
    FROM "order" o
    WHERE o.store_id = ${storeId} AND o.state IN ('Paid', 'PartiallyRefunded') AND o.deleted_at IS NULL AND NOT o.is_demo AND NOT o.is_pre_order
      AND o.placed_at IS NOT NULL AND o.placed_at >= ${since ?? new Date(0)}
      AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.quantity - l.cancelled_qty - l.fulfilled_qty > 0)
      AND EXISTS (SELECT 1 FROM payment_attempt pa WHERE pa.order_id = o.id AND pa.status = 'settled' AND pa.mode = 'live')
    ORDER BY o.placed_at`));
  const out: WarehouseOrderIssue[] = [];
  for (const r of (rows as unknown as { rows: Array<{ code: string; placed_at: Date | null; status: string | null; tries: number; detail: string | null; held: boolean; mapped: boolean; tracking_status: string | null; tracking_detail: string | null }> }).rows) {
    const base = { code: r.code, placedAt: r.placed_at ? new Date(r.placed_at).toISOString() : null };
    if (r.tracking_status === 'refused') { out.push({ ...base, problem: 'tracking_refused', detail: r.tracking_detail }); continue; }
    if (r.held) { out.push({ ...base, problem: 'on_hold', detail: null }); continue; }
    if (r.mapped) continue;
    if (r.status === 'rejected' || r.status === 'failed') { out.push({ ...base, problem: r.status, detail: r.detail }); continue; }
    if (r.status === 'unknown' && Number(r.tries) >= 2) { out.push({ ...base, problem: 'retrying', detail: r.detail }); continue; }
    if (!r.status && r.placed_at && new Date(r.placed_at) < notSentBefore) out.push({ ...base, problem: 'not_sent', detail: null });
  }
  return out;
}

/** Issues count for the dashboard, or null when this store has no warehouse sync. */
export async function warehouseIssueCount(storeId: string, slug: string): Promise<number | null> {
  const cfg = veracoreConfig();
  if (!cfg || cfg.storeSlug !== slug) return null;
  const [orders, report] = await Promise.all([warehouseOrderIssues(storeId, cfg.ordersSince), latestStockReport(storeId)]);
  return orders.length + (report?.skuIssues.length ?? 0) + (report?.stopped ? 1 : 0);
}

adminWarehouse.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/warehouse', summary: 'Warehouse (VeraCore) sync status: unsynced orders, unmatched SKUs, last stock pass',
    responses: {
      200: { description: 'OK', content: J(z.object({
        enabled: z.boolean(),
        stockApplied: z.boolean(),
        orders: z.array(z.object({ code: z.string(), placedAt: z.string().nullable(), problem: z.string(), detail: z.string().nullable() })),
        stock: z.unknown().nullable(),
      })) },
      401: { description: 'Unauthorized', ...errBody }, 403: { description: 'Forbidden', ...errBody },
    },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const cfg = veracoreConfig();
    if (!cfg || cfg.storeSlug !== st.slug) return c.json({ enabled: false, stockApplied: false, orders: [], stock: null }, 200);
    const [orders, stock] = await Promise.all([warehouseOrderIssues(st.storeId, cfg.ordersSince), latestStockReport(st.storeId)]);
    return c.json({ enabled: true, stockApplied: cfg.stockApply, orders, stock: stock as WarehouseStockReport | null }, 200);
  }),
);
