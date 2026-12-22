import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, expect, it } from 'vitest';
import { sql } from 'drizzle-orm';
import { pool, withStore } from '../db/client.js';
import * as s from '../db/schema.js';
import { env } from '../env.js';
import { enabledShippingMethods } from './methods.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'methods.db.test.ts');
const STORE = 'e5010000-0000-4000-8000-000000000001';
const wipe = () => pool.query('TRUNCATE store CASCADE');
beforeEach(wipe);
afterAll(wipe);

it('#501: lists the methods cheapest first, then by code, wherever the rows lie on disk', async () => {
  await withStore(STORE, async (tx) => {
    await tx.insert(s.store).values({ id: STORE, slug: 'shipping-order', name: 'S', currency: 'USD' });
    const method = (code: string, flat: number | undefined, enabled = true) => ({ storeId: STORE, code, name: code, calculator: flat === undefined ? {} : { flat }, enabled });
    await tx.insert(s.shippingMethod).values([method('express', 1500), method('b', 500), method('a', 500), method('pickup', undefined), method('off', 0, false)]);
  });
  const codes = () => withStore(STORE, async (tx) => (await enabledShippingMethods(tx)).map((m) => m.code));
  expect(await codes()).toEqual(['pickup', 'a', 'b', 'express']);
  await withStore(STORE, (tx) => tx.execute(sql`UPDATE shipping_method SET name = 'moved' WHERE code = 'a'`)); // the row moves to the end
  expect(await codes()).toEqual(['pickup', 'a', 'b', 'express']);
});
