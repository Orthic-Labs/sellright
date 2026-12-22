/** #473: live stock sync from VeraCore (SOAP GetProductAvailabilities), SKU mismatch flags, unsynced order flags. */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { sql } from 'drizzle-orm';

vi.mock('../../manifest/stock-hook.js', () => ({ onStockChanged: vi.fn() }));
vi.mock('../../email/wake.js', () => ({ wakeEmailDelivery: vi.fn() }));

import { pool, withStore } from '../../db/client.js';
import { env } from '../../env.js';
import { onStockChanged } from '../../manifest/stock-hook.js';
import { veracoreStockPass, latestStockReport } from './sync.js';
import { warehouseOrderIssues } from '../../routes/admin-warehouse.js';
import type { VeracoreConfig, VeracoreFetch } from './client.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'stock-sync.db.test.ts');

const STORE = 'f0730000-0000-4000-8000-000000000001';
const SLUG = 'stock-sync-test';
const cfg: VeracoreConfig = {
  baseUrl: 'https://vc.test', username: 'u', password: 'p', systemId: null, storeSlug: SLUG, ordersSince: new Date('2026-01-01T00:00:00Z'),
  ordersApply: true, trackingApply: true, stockApply: true, sendPrices: false, freightCodes: {},
};

/** The warehouse: part number -> on hand. Orders: code -> tracking numbers shipped. */
function warehouse(parts: Record<string, number>, shipped: Record<string, string[]> = {}): VeracoreFetch {
  return (async (_url: string, init?: RequestInit) => {
    const body = String(init?.body ?? '');
    const pn = /<partNumber>([\s\S]*?)<\/partNumber>/.exec(body)?.[1];
    if (pn !== undefined) {
      if (!(pn in parts)) return new Response('<soap:Envelope><soap:Body><soap:Fault><faultstring>ValidationException: Invalid Search Criteria. Can not retrieve any information.</faultstring></soap:Fault></soap:Body></soap:Envelope>', { status: 500 });
      return new Response(`<soap:Envelope><soap:Body><GetProductAvailabilitiesResponse><GetProductAvailabilitiesResult><ProductAvailabilities><Warehouses><WarehouseLevels><Warehouse><ID>W</ID></Warehouse><PartNumber>${pn}</PartNumber><OnHand>${parts[pn]}</OnHand><Available>${parts[pn]}</Available></WarehouseLevels></Warehouses></ProductAvailabilities></GetProductAvailabilitiesResult></GetProductAvailabilitiesResponse></soap:Body></soap:Envelope>`, { status: 200 });
    }
    const code = /<orderId>([\s\S]*?)<\/orderId>/.exec(body)?.[1] ?? '';
    const pk = (shipped[code] ?? []).map((t) => `<PackagesType><TrackingId>${t}</TrackingId><DateShipped>2026-12-18T00:00:00</DateShipped><DateVoided>0001-01-01T00:00:00</DateVoided><Carrier>USPS</Carrier></PackagesType>`).join('');
    return new Response(`<soap:Envelope><soap:Body><GetOrderInfoResponse><OrdHead/>${pk}</GetOrderInfoResponse></soap:Body></soap:Envelope>`, { status: 200 });
  }) as unknown as VeracoreFetch;
}

let n = 0;
async function variant(tx: Parameters<Parameters<typeof withStore>[1]>[0], productId: string, sku: string, onHand: number, incoming = 0, allocated = 0) {
  const id = `f0730000-0000-4000-8000-0000000001${String(++n).padStart(2, '0')}`;
  await tx.execute(sql`INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES (${id}, ${STORE}, ${productId}, ${sku}, ${sku}, 1000)`);
  await tx.execute(sql`INSERT INTO stock (variant_id, store_id, on_hand, allocated, incoming) VALUES (${id}, ${STORE}, ${onHand}, ${allocated}, ${incoming})`);
  return id;
}

const stockOf = (sku: string) => withStore(STORE, async (tx) => (await tx.execute(sql`SELECT s.on_hand, s.incoming FROM stock s JOIN product_variant v ON v.id = s.variant_id WHERE v.sku = ${sku}`)).rows[0]);

beforeEach(async () => {
  n = 0;
  vi.clearAllMocks();
  await pool.query('TRUNCATE store CASCADE');
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO store (id, slug, name, currency) VALUES (${STORE}, ${SLUG}, 'Stock sync', 'USD')`);
    const p = await tx.execute(sql`INSERT INTO product (store_id, slug, name, status) VALUES (${STORE}, 'active-p', 'Active', 'active') RETURNING id`);
    const d = await tx.execute(sql`INSERT INTO product (store_id, slug, name, status) VALUES (${STORE}, 'draft-p', 'Draft', 'draft') RETURNING id`);
    const active = (p.rows[0] as { id: string }).id; const draft = (d.rows[0] as { id: string }).id;
    await variant(tx, active, 'SAME', 5);
    await variant(tx, active, 'DOWN', 10);
    await variant(tx, active, 'UP', 2);
    await variant(tx, active, 'ARRIVED', 0, 3, 3);   // 3 incoming, all backordered; 4 arrive at the warehouse
    await variant(tx, active, 'montibb', 32);         // warehouse ID has a leading space
    await variant(tx, active, 'GONE', 0);             // unknown at the warehouse
    await variant(tx, draft, 'DRAFT', 99);            // draft products are not synced or flagged
  });
});

afterAll(async () => { await pool.query('TRUNCATE store CASCADE'); await pool.end(); });

describe('veracoreStockPass', () => {
  it('copies on-hand counts, takes rises off incoming first, and flags unmatched SKUs', async () => {
    const fetchImpl = warehouse({ SAME: 5, DOWN: 7, UP: 6, ARRIVED: 4, ' montibb': 32, DRAFT: 0 });
    const report = await veracoreStockPass({ config: cfg, fetchImpl });
    expect(report?.checked).toBe(6);
    expect(report?.changes).toEqual([
      { sku: 'ARRIVED', onHandFrom: 0, onHandTo: 4, incomingFrom: 3, incomingTo: 0 },
      { sku: 'DOWN', onHandFrom: 10, onHandTo: 7, incomingFrom: 0, incomingTo: 0 },
      { sku: 'UP', onHandFrom: 2, onHandTo: 6, incomingFrom: 0, incomingTo: 0 },
    ]);
    expect(report?.skuIssues).toEqual([{ sku: 'GONE', problem: 'not_in_warehouse' }, { sku: 'montibb', problem: 'id_mismatch', warehouseId: ' montibb' }]);
    expect(await stockOf('ARRIVED')).toEqual({ on_hand: 4, incoming: 0 });
    expect(await stockOf('DOWN')).toEqual({ on_hand: 7, incoming: 0 });
    expect(await stockOf('montibb')).toEqual({ on_hand: 32, incoming: 0 });
    expect(await stockOf('DRAFT')).toEqual({ on_hand: 99, incoming: 0 });
    expect(onStockChanged).toHaveBeenCalledTimes(1);
    const mv = await withStore(STORE, async (tx) => (await tx.execute(sql`SELECT v.sku, m.delta, m.reason FROM stock_movement m JOIN product_variant v ON v.id = m.variant_id ORDER BY v.sku`)).rows);
    expect(mv).toEqual([{ sku: 'ARRIVED', delta: 4, reason: 'warehouse_sync' }, { sku: 'DOWN', delta: -3, reason: 'warehouse_sync' }, { sku: 'UP', delta: 4, reason: 'warehouse_sync' }]);
    expect((await latestStockReport(STORE))?.skuIssues).toHaveLength(2);
  });

  it('compare-only when stock apply is off', async () => {
    const report = await veracoreStockPass({ config: { ...cfg, stockApply: false }, fetchImpl: warehouse({ SAME: 5, DOWN: 7, UP: 2, ARRIVED: 0, GONE: 0, montibb: 32 }) });
    expect(report?.changes).toEqual([{ sku: 'DOWN', onHandFrom: 10, onHandTo: 7, incomingFrom: 0, incomingTo: 0 }]);
    expect(await stockOf('DOWN')).toEqual({ on_hand: 10, incoming: 0 });
  });

  it('leaves a SKU alone when an order holding it shipped at the warehouse during the pass', async () => {
    await withStore(STORE, async (tx) => {
      const o = await tx.execute(sql`INSERT INTO "order" (store_id, code, state, currency, grand_total, placed_at, metadata)
        VALUES (${STORE}, 'SS-1', 'Paid', 'USD', 1000, now(), '{"veracore":{"status":"sent","tries":1,"at":"x"}}'::jsonb) RETURNING id`);
      const v = await tx.execute(sql`SELECT id FROM product_variant WHERE sku = 'DOWN'`);
      await tx.execute(sql`INSERT INTO order_line (store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total, fulfilled_qty)
        VALUES (${STORE}, ${(o.rows[0] as { id: string }).id}, ${(v.rows[0] as { id: string }).id}, 'DOWN', 'DOWN', 1, 1000, 1000, 1000, 0)`);
    });
    const report = await veracoreStockPass({ config: cfg, fetchImpl: warehouse({ SAME: 5, DOWN: 9, UP: 2, ARRIVED: 0, GONE: 0, montibb: 32 }, { 'SS-1': ['9400111899223344556677'] }) });
    expect(report?.changes).toEqual([]);
    expect(report?.skipped).toEqual([{ sku: 'DOWN', reason: 'an order with this SKU shipped at the warehouse during the pass' }]);
    expect(await stockOf('DOWN')).toEqual({ on_hand: 10, incoming: 0 });
  });

  it('leaves a SKU alone whose count the warehouse does not state (#516)', async () => {
    const level = (counts: string) => `<WarehouseLevels><PartNumber>DOWN</PartNumber>${counts}</WarehouseLevels>`;
    for (const counts of ['', '<OnHand></OnHand><Available>7</Available>', '<OnHand> </OnHand><Available>7</Available>', '<OnHand/><Available>7</Available>', '<Available>7</Available>', '<OnHand>7</OnHand>', '<OnHand>7</OnHand><Available></Available>', '<OnHand>many</OnHand><Available>7</Available>', '<OnHand>1.5</OnHand><Available>1</Available>']) {
      const others = warehouse({ SAME: 5, UP: 2, ARRIVED: 0, GONE: 0, montibb: 32 });
      const fetchImpl: VeracoreFetch = async (url, init) => (String(init.body).includes('<partNumber>DOWN<') ? new Response(level(counts)) : others(url, init));
      const report = await veracoreStockPass({ config: cfg, fetchImpl });
      expect(report?.changes, counts).toEqual([]);
      expect(report?.skipped, counts).toEqual([{ sku: 'DOWN', reason: 'lookup failed: unreadable stock levels' }]);
      expect(await stockOf('DOWN'), counts).toEqual({ on_hand: 10, incoming: 0 });
    }
  });

  it('writes nothing when lookups keep failing', async () => {
    const failing = (async () => new Response('oops', { status: 503 })) as unknown as VeracoreFetch;
    const report = await veracoreStockPass({ config: cfg, fetchImpl: failing });
    expect(report?.stopped).toMatch(/lookups failed/);
    expect(await stockOf('DOWN')).toEqual({ on_hand: 10, incoming: 0 });
  });
});

describe('warehouseOrderIssues', () => {
  it('flags rejected, stuck and tracking-refused orders', async () => {
    const now = new Date();
    await withStore(STORE, async (tx) => {
      const v = (await tx.execute(sql`SELECT id FROM product_variant WHERE sku = 'SAME'`)).rows[0] as { id: string };
      const mk = async (code: string, meta: object, minutesAgo: number) => {
        const o = await tx.execute(sql`INSERT INTO "order" (store_id, code, state, currency, grand_total, placed_at, metadata)
          VALUES (${STORE}, ${code}, 'Paid', 'USD', 1000, ${new Date(now.getTime() - minutesAgo * 60_000)}, ${JSON.stringify(meta)}::jsonb) RETURNING id`);
        const id = (o.rows[0] as { id: string }).id;
        await tx.execute(sql`INSERT INTO order_line (store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total, fulfilled_qty)
          VALUES (${STORE}, ${id}, ${v.id}, 'SAME', 'SAME', 1, 1000, 1000, 1000, 0)`);
        await tx.execute(sql`INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status) VALUES (${STORE}, ${id}, 'capture', 'stripe', 'acct', 'live', 1000, 'USD', ${'k-' + code}, 'fp', 'settled')`);
      };
      await mk('I-REJ', { veracore: { status: 'rejected', tries: 1, at: 'x', detail: 'Invalid Offer: montibb' } }, 120);
      await mk('I-OLD', {}, 60);
      await mk('I-NEW', {}, 5);
      await mk('I-OK', { veracore: { status: 'sent', tries: 1, at: 'x' } }, 60);
      await mk('I-TRK', { veracore: { status: 'sent', tries: 1, at: 'x' }, veracoreTracking: { status: 'refused', at: 'x', detail: 'not shipped: cannot ship' } }, 90);
    });
    const issues = await warehouseOrderIssues(STORE, cfg.ordersSince, now);
    expect(issues.map((i) => [i.code, i.problem])).toEqual([['I-REJ', 'rejected'], ['I-TRK', 'tracking_refused'], ['I-OLD', 'not_sent']]);
  });
});
