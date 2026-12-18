/**
 * #471: one order the tracking import must refuse (a backordered line whose incoming stock was never received) no
 * longer stops the other orders in the same batch. 2026-12-16..18 DD30370 (PFBFENBLK, on_hand 0, incoming 3) made every
 * VeraCore tracking pass ship nothing, holding back six orders Avid had already shipped.
 */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { sql } from 'drizzle-orm';

vi.mock('../manifest/stock-hook.js', () => ({ onStockChanged: vi.fn() }));
vi.mock('../email/wake.js', () => ({ wakeEmailDelivery: vi.fn() }));

import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import { applyTrackingImport } from './admin-order-ops.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'tracking-import-isolation.db.test.ts');

const STORE = 'f0690000-0000-4000-8000-000000000001';
const SLUG = 'tracking-isolation-test';
const BACKORDERED = 'f0690000-0000-4000-8000-000000000002';
const IN_STOCK = 'f0690000-0000-4000-8000-000000000003';

async function wipe() { await pool.query('TRUNCATE store CASCADE'); }

async function order(tx: Parameters<Parameters<typeof withStore>[1]>[0], code: string, variant: string, sku: string) {
  const o = await tx.execute(sql`INSERT INTO "order" (store_id, code, state, currency, grand_total, placed_at, metadata)
    VALUES (${STORE}, ${code}, 'Paid', 'USD', 1000, now(), '{"contact":{"email":"guest@tracking-isolation.test"}}'::jsonb) RETURNING id`);
  const id = (o.rows[0] as { id: string }).id;
  await tx.execute(sql`INSERT INTO order_line (store_id, order_id, variant_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total, fulfilled_qty)
    VALUES (${STORE}, ${id}, ${variant}, ${sku}, ${sku}, 1, 1000, 1000, 1000, 0)`);
}

beforeEach(async () => {
  await wipe();
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO store (id, slug, name, currency) VALUES (${STORE}, ${SLUG}, 'Tracking isolation', 'USD')`);
    const p = await tx.execute(sql`INSERT INTO product (store_id, slug, name, status) VALUES (${STORE}, 'iso-product', 'Iso product', 'active') RETURNING id`);
    const productId = (p.rows[0] as { id: string }).id;
    await tx.execute(sql`INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES
      (${BACKORDERED}, ${STORE}, ${productId}, 'ISO-BACK', 'Backordered', 1000),
      (${IN_STOCK}, ${STORE}, ${productId}, 'ISO-STOCK', 'In stock', 1000)`);
    await tx.execute(sql`INSERT INTO stock (variant_id, store_id, on_hand, allocated, incoming) VALUES
      (${BACKORDERED}, ${STORE}, 0, 1, 1), (${IN_STOCK}, ${STORE}, 5, 1, 0)`);
    await order(tx, 'ISO-1', BACKORDERED, 'ISO-BACK');
    await order(tx, 'ISO-2', IN_STOCK, 'ISO-STOCK');
  });
});

afterAll(async () => { await wipe(); await pool.end(); });

describe('tracking import: per-order isolation', () => {
  it('ships the other orders when one is refused, and names the refused one', async () => {
    const result = await applyTrackingImport({ storeId: STORE, slug: SLUG, name: 'Tracking isolation', currency: 'USD' }, 'test', [
      { code: 'ISO-1', tracking: '9400111899223344556677', carrier: 'USPS' },
      { code: 'ISO-2', tracking: '9400111899223344556688', carrier: 'USPS' },
    ], { source: 'veracore' });

    expect(result.updated).toBe(1);
    expect(result.errors).toEqual([{ code: 'ISO-1', error: expect.stringMatching(/^not shipped: cannot ship 1 x ISO-BACK: only 0 on hand/) }]);

    const state = await withStore(STORE, async (tx) => {
      const f = await tx.execute(sql`SELECT o.code, count(f.id)::int AS n FROM "order" o LEFT JOIN fulfillment f ON f.order_id = o.id GROUP BY o.code ORDER BY o.code`);
      const st = await tx.execute(sql`SELECT variant_id, on_hand, allocated, incoming FROM stock ORDER BY variant_id`);
      const mail = await tx.execute(sql`SELECT count(*)::int AS n FROM email_outbox WHERE store_id = ${STORE}`);
      return { f: f.rows, st: st.rows, mail: (mail.rows[0] as { n: number }).n };
    });
    expect(state.f).toEqual([{ code: 'ISO-1', n: 0 }, { code: 'ISO-2', n: 1 }]);
    // The refused order's stock is untouched; the shipped one consumed its unit.
    expect(state.st).toEqual([
      { variant_id: BACKORDERED, on_hand: 0, allocated: 1, incoming: 1 },
      { variant_id: IN_STOCK, on_hand: 4, allocated: 0, incoming: 0 },
    ]);
    expect(state.mail).toBe(1);
  });
});
