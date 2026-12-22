/**
 * Ship or deliver an order as one (POST /v1/admin/orders/{code}/fulfill, and each order of bulk-fulfill).
 *
 * `Shipped` ships whatever is still open on the order (#517):
 *  - no shipment yet, or a prepared (Pending) one: that shipment leaves with everything open;
 *  - an earlier box has left and units are still open: they leave as a box of their own, as POST /fulfillments makes it,
 *    with its lines and its own customer email;
 *  - nothing is open: the newest shipment's tracking number is corrected. No stock moves and no email goes out.
 * A cancelled shipment is history: it is never revived and never stands in the way of a new one.
 * A pre-order line refuses the whole request, as it does in POST /fulfillments.
 *
 * Runs in the caller's transaction and takes the order row first. Any throw must roll it back.
 */
import { and, desc, eq, inArray } from 'drizzle-orm';
import type { Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import type { AdminStoreAccess } from '../auth/admin-session.js';
import { enqueueShippingNotification } from '../email/dispatch.js';
import { loadOrderEmailDetails } from '../email/order-details.js';
import { emitEvent } from '../webhooks/emit.js';
import { importedFinancialReconciliationRequired } from './imported-financial-reconciliation.js';
import { resolveOrderRecipient } from './recipient.js';
import { consumeStockForShipment, lockStockOfLines } from './stock-fulfilment.js';

/** #406, #517: the refusal shared by every manual shipment of a line whose variant is still on pre-order. */
export const PRE_ORDER_REFUSAL = 'pre-order items cannot be fulfilled until the pre-order ends';

/** True when one of these variants is still on pre-order: such a line cannot ship yet. */
export async function anyOnPreOrder(tx: Tx, variantIds: ReadonlyArray<string | null>): Promise<boolean> {
  const ids = variantIds.filter((v): v is string => !!v);
  if (!ids.length) return false;
  return (await tx.select({ id: s.productVariant.id }).from(s.productVariant)
    .where(and(inArray(s.productVariant.id, ids), eq(s.productVariant.isPreOrder, true))).limit(1)).length > 0;
}

export interface ShipOrderInput { code: string; state: 'Shipped' | 'Delivered'; trackingCode?: string; carrier?: string }
export type ShipOrderResult =
  | { kind: 'ok'; stockChanged: boolean }
  | { kind: 'notfound' } | { kind: 'quarantined' } | { kind: 'preorder' }
  | { kind: 'badstate' | 'regress'; state: string };

export async function shipOrder(tx: Tx, st: Pick<AdminStoreAccess, 'storeId' | 'name' | 'currency'>, actor: string, input: ShipOrderInput): Promise<ShipOrderResult> {
  const { storeId } = st;
  const { code, state } = input;
  // Shared with partial fulfillment and the tracking import: serialize before reading shipments or remaining units.
  const [o] = await tx.select().from(s.order).where(eq(s.order.code, code)).limit(1).for('update');
  if (!o) return { kind: 'notfound' };
  if (importedFinancialReconciliationRequired(o.metadata)) return { kind: 'quarantined' };
  if (o.state !== 'Paid' && o.state !== 'PartiallyRefunded') return { kind: 'badstate', state: o.state };
  const shipments = await tx.select().from(s.fulfillment).where(eq(s.fulfillment.orderId, o.id)).orderBy(desc(s.fulfillment.createdAt));
  const newest = shipments.find((f) => f.state !== 'Cancelled');
  if (state === 'Delivered' && newest?.state !== 'Shipped') return { kind: 'badstate', state: newest?.state ?? 'Unfulfilled' };

  const open = state === 'Shipped'
    ? (await tx.select().from(s.orderLine).where(eq(s.orderLine.orderId, o.id)))
      .map((line) => ({ line, quantity: line.quantity - line.fulfilledQty - line.cancelledQty })).filter((x) => x.quantity > 0)
    : [];
  if (newest?.state === 'Delivered' && state === 'Shipped' && !open.length) return { kind: 'regress', state: newest.state };
  if (await anyOnPreOrder(tx, open.map((x) => x.line.variantId))) return { kind: 'preorder' };

  // The box that leaves: the prepared one, else a new one while units are open or nothing was ever sent.
  const leaves = state === 'Shipped' && (!newest || newest.state === 'Pending' || open.length > 0);
  const nextBox = shipments.some((f) => f.state !== 'Pending'); // something left, or was cancelled, before
  let boxId = newest?.id;
  if (leaves && newest?.state !== 'Pending') {
    const [f] = await tx.insert(s.fulfillment).values({ storeId, orderId: o.id, state, trackingCode: input.trackingCode ?? null, carrier: input.carrier ?? null })
      .returning({ id: s.fulfillment.id });
    boxId = f!.id;
    // The first box needs no list: it holds the whole order. Every later one says what is in it.
    if (nextBox && open.length) await tx.insert(s.fulfillmentLine).values(open.map((x) => ({ storeId, fulfillmentId: f!.id, orderLineId: x.line.id, quantity: x.quantity })));
  } else {
    await tx.update(s.fulfillment).set({ state, trackingCode: input.trackingCode ?? newest!.trackingCode, carrier: input.carrier ?? newest!.carrier, updatedAt: new Date() })
      .where(eq(s.fulfillment.id, newest!.id));
  }

  let stockChanged = false;
  await lockStockOfLines(tx, storeId, open.map((x) => x.line));
  for (const { line, quantity } of open) {
    await tx.update(s.orderLine).set({ fulfilledQty: line.quantity - line.cancelledQty }).where(eq(s.orderLine.id, line.id));
    if (!line.variantId) continue;
    await consumeStockForShipment(tx, storeId, { variantId: line.variantId, sku: line.variantSku, quantity });
    await tx.insert(s.stockMovement).values({ storeId, variantId: line.variantId, delta: -quantity, reason: 'fulfillment', refOrderId: o.id, actor });
    stockChanged = true;
  }
  await tx.insert(s.auditLog).values({ storeId, actor, entity: 'order', entityId: o.id, action: 'fulfill', toState: state });

  if (leaves) {
    // WP2, SR-12: the event and the email commit with the shipment, so neither is lost after it nor sent without it.
    // The event goes out for every order; the email needs an address (guests: their checkout contact).
    await emitEvent(tx, storeId, 'order.shipped', { code, trackingCode: input.trackingCode ?? null, carrier: input.carrier ?? null });
    const recipient = await resolveOrderRecipient(tx, o);
    if (recipient) {
      const [storeRow] = await tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, storeId)).limit(1);
      await enqueueShippingNotification(tx, storeId, { name: st.name, currency: st.currency, config: storeRow?.config ?? null }, recipient, {
        code, trackingCode: input.trackingCode ?? null, carrier: input.carrier ?? null, details: await loadOrderEmailDetails(tx, o.id),
        // Keyed by the order for its first shipment; a later box is a shipment of its own and sends its own email.
        dedupeKey: `shipping_notification:${nextBox ? boxId : o.id}:Shipped`,
      });
    }
  }
  return { kind: 'ok', stockChanged };
}
