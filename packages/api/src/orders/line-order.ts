/**
 * One fixed order for the lines of an order (#513, #517). `order_line` has no order of its own: the rows come as they lie
 * on disk, and a row moves when it is written, so an invoice printed after a shipment could list the lines differently
 * from the one before it. The lines take the order they have in the order's saved prices; lines those do not know, and
 * every line of an order without saved prices, follow by id. The order editor uses the same order
 * (orders/order-edit-service.ts, inSavedOrder).
 */
export function inSavedOrder<T extends { id: string }>(rows: readonly T[], pricingSnapshot: unknown): T[] {
  const saved = pricingSnapshot as { lines?: Array<{ orderLineId?: string }>; capture?: { lines?: Array<{ id?: string }> } } | null | undefined;
  const ids = saved?.capture?.lines?.map((line) => line.id) ?? saved?.lines?.map((line) => line.orderLineId) ?? [];
  const at = new Map(ids.map((id, index) => [id, index]));
  return [...rows].sort((a, b) => (at.get(a.id) ?? Infinity) - (at.get(b.id) ?? Infinity) || a.id.localeCompare(b.id));
}
