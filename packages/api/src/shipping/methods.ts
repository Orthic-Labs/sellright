import { eq } from 'drizzle-orm';
import type { Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import { shippingRate } from './calculator.js';

/**
 * The store's active shipping methods, cheapest first, then by code (#501). A storefront may preselect the first one, so
 * the order must not depend on how the rows lie on disk.
 */
export async function enabledShippingMethods(tx: Tx): Promise<Array<typeof s.shippingMethod.$inferSelect>> {
  const methods = await tx.select().from(s.shippingMethod).where(eq(s.shippingMethod.enabled, true)).orderBy(s.shippingMethod.code, s.shippingMethod.id);
  return methods.sort((a, b) => shippingRate(a.calculator) - shippingRate(b.calculator)); // stable: equal rates stay in code order
}
