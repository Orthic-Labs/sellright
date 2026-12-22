/**
 * #521: `sellright functional-check` must pass on a healthy store that sells something, fail on a cart that cannot be
 * made, and leave no cart behind under the restricted runtime role. Runs the script itself, as deploy/sellright.sh does.
 */
import { spawnSync } from 'node:child_process';
import { createRequire } from 'node:module';
import { fileURLToPath } from 'node:url';
import { sql } from 'drizzle-orm';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { closePools, unsafeUnscopedDb as db, withStore } from '../db/client.js';
import { requireDisposablePostgresUrl } from '../db/test-database-url.js';

const DB = process.env.DATABASE_URL;
requireDisposablePostgresUrl(DB, 'functional-check.db.test.ts');

const SLUG = `fc-${process.pid}-${Date.now()}`;
const script = fileURLToPath(new URL('./functional-check.ts', import.meta.url));
const tsx = createRequire(import.meta.url).resolve('tsx/cli');
let storeId = '';

function check() {
  const run = spawnSync(process.execPath, [tsx, script], {
    encoding: 'utf8', timeout: 60_000,
    env: { ...process.env, DATABASE_URL: process.env.DATABASE_URL_NONOWNER ?? DB!, FUNCTIONAL_CHECK_STORE_SLUG: SLUG, JOBS_ENABLED: '0' },
  });
  return { code: run.status, lines: run.stdout.split('\n').filter((l) => l.startsWith('[functional-check]')).join('\n') };
}

async function count(table: 'cart' | 'cart_line'): Promise<number> {
  return withStore(storeId, async (tx) => {
    const res = await tx.execute(sql`SELECT count(*)::int AS n FROM ${sql.identifier(table)} WHERE store_id = ${storeId}`);
    return (res.rows[0] as { n: number }).n;
  });
}

/** One active product with one variant; `onHand` null means no stock row. */
async function product(name: string, onHand: number | null, enabled = true): Promise<void> {
  await withStore(storeId, async (tx) => {
    const p = await tx.execute(sql`INSERT INTO product (store_id, slug, name, status) VALUES (${storeId}, ${name}, ${name}, 'active') RETURNING id`);
    const v = await tx.execute(sql`INSERT INTO product_variant (store_id, product_id, sku, name, price, enabled)
      VALUES (${storeId}, ${(p.rows[0] as { id: string }).id}, ${`SKU-${name}`}, ${name}, 1200, ${enabled}) RETURNING id`);
    if (onHand !== null) await tx.execute(sql`INSERT INTO stock (variant_id, store_id, on_hand) VALUES (${(v.rows[0] as { id: string }).id}, ${storeId}, ${onHand})`);
  });
}

beforeAll(async () => {
  const res = await db.execute(sql`INSERT INTO store (slug, name, currency) VALUES (${SLUG}, ${SLUG}, 'USD') RETURNING id`);
  storeId = (res.rows[0] as { id: string }).id;
});

afterAll(async () => {
  await withStore(storeId, async (tx) => {
    for (const table of ['cart_line', 'cart', 'stock', 'product_variant', 'product', 'restock_event']) {
      await tx.execute(sql`DELETE FROM ${sql.identifier(table)} WHERE store_id = ${storeId}`);
    }
  });
  await db.execute(sql`DELETE FROM store WHERE id = ${storeId}`);
  await closePools();
});

describe('functional-check (#521)', () => {
  it('skips the cart step when the store has nothing to buy', async () => {
    expect(check().lines).toContain('PASS cart — skipped (test store has no products)');
    await product('a-sold-out', 0);
    await product('b-disabled', 5, false);
    const run = check();
    expect(run.lines).toContain('PASS cart — skipped (test store has no buyable product)');
    expect(run.code).toBe(0);
  }, 150_000);

  it('buys past the products that cannot be bought, and leaves no cart behind', async () => {
    await product('c-in-stock', 3);
    const run = check();
    expect(run.lines).toContain('PASS catalog — 3 product(s) visible');
    expect(run.lines).toContain('PASS cart — created, priced and cleaned up');
    expect(run.code).toBe(0);
    expect(await count('cart')).toBe(0);
    expect(await count('cart_line')).toBe(0);
  }, 80_000);
});
