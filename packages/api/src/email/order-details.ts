/**
 * The full order block every customer order email carries (#466): items with unit price, the totals breakdown, the
 * shipping method, ship-to and bill-to addresses, contact details and the payment method. Before this an order
 * confirmation listed only item names and a total, so a customer could not see (and correct) a wrong address
 * (DD30391, DD30399). One loader + one renderer so every order email shows the same thing.
 */
import { and, eq, inArray } from 'drizzle-orm';
import type { Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import { billedQuantitySql } from '../orders/line-quantity-sql.js';
import { inSavedOrder } from '../orders/line-order.js';
import { orderLineLabel } from '../orders/line-label.js';
import { escape, colorsOf, sectionHeading, type StoreCtx } from './layout.js';
import { backorderSnapshot } from '../routes/order-facts.js';

export interface EmailAddress {
  fullName?: string | null; company?: string | null; line1?: string | null; line2?: string | null;
  city?: string | null; province?: string | null; postalCode?: string | null; country?: string | null; phone?: string | null;
}

export interface OrderEmailDetails {
  placedAt: Date | null;
  email: string | null;
  currency: string;
  lines: Array<{ name: string; sku: string; quantity: number; unitPrice: number; lineTotal: number; notice?: string | null }>;
  subtotal: number; discountTotal: number; shippingTotal: number; taxTotal: number; grandTotal: number;
  couponCodes: string[];
  shippingMethod: string | null;
  shippingAddress: EmailAddress | null;
  billingAddress: EmailAddress | null;
  payment: string | null;
}

const METHOD_LABEL: Record<string, string> = { nmi: 'Card', stripe: 'Card', sezzle: 'Sezzle', paypal: 'PayPal', affirm: 'Affirm', klarna: 'Klarna' };

/** "Visa ending 4242" / "Sezzle"; null when the order has no settled/authorised payment row. */
export function paymentLabel(method: string, metadata: unknown): string {
  const card = (metadata as { card?: { brand?: string; last4?: string } } | null)?.card;
  const base = METHOD_LABEL[method] ?? method.charAt(0).toUpperCase() + method.slice(1);
  if (card?.last4) return `${card.brand ? card.brand.charAt(0).toUpperCase() + card.brand.slice(1) : base} ending ${card.last4}`;
  return base;
}

const asAddress = (v: unknown): EmailAddress | null => {
  if (!v || typeof v !== 'object') return null;
  const a = v as EmailAddress;
  return a.line1 || a.city || a.postalCode || a.fullName ? a : null;
};

/** A backordered line's ship label as the shopper saw it at checkout (#446). */
const lineNotice = (metadata: unknown): string | null => {
  const b = backorderSnapshot(metadata);
  return b.backorder ? (b.shipLabel?.trim() || 'Ships later') : null;
};

export async function loadOrderEmailDetails(tx: Tx, orderId: string): Promise<OrderEmailDetails | null> {
  const [o] = await tx.select().from(s.order).where(eq(s.order.id, orderId)).limit(1);
  if (!o) return null;
  const lines = inSavedOrder(await tx.select({
    id: s.orderLine.id, variantName: s.orderLine.variantName, productName: s.orderLine.productName, sku: s.orderLine.variantSku,
    quantity: billedQuantitySql, unitPrice: s.orderLine.unitPrice, lineTotal: s.orderLine.lineTotal, metadata: s.orderLine.metadata,
  }).from(s.orderLine).where(eq(s.orderLine.orderId, o.id)), o.pricingSnapshot);
  const pays = await tx.select({ method: s.payment.method, metadata: s.payment.metadata, createdAt: s.payment.createdAt })
    .from(s.payment).where(and(eq(s.payment.orderId, o.id), inArray(s.payment.state, ['Settled', 'Authorized'])));
  const methods = [...new Set(pays.map((p) => paymentLabel(p.method, p.metadata)))];
  const [cust] = o.customerId ? await tx.select({ email: s.customer.email }).from(s.customer).where(eq(s.customer.id, o.customerId)).limit(1) : [];
  const contactEmail = (o.metadata as { contact?: { email?: string } } | null)?.contact?.email;
  return {
    placedAt: o.placedAt ?? o.createdAt,
    email: contactEmail || cust?.email || null,
    currency: o.currency,
    lines: lines.filter((l) => l.quantity > 0).map((l) => ({ name: orderLineLabel(l), sku: l.sku, quantity: l.quantity, unitPrice: l.unitPrice, lineTotal: l.lineTotal, notice: lineNotice(l.metadata) })),
    subtotal: o.subtotal, discountTotal: o.discountTotal, shippingTotal: o.shippingTotal, taxTotal: o.taxTotal, grandTotal: o.grandTotal,
    couponCodes: o.couponCodes ?? [],
    shippingMethod: o.shippingMethodName,
    shippingAddress: asAddress(o.shippingAddress),
    billingAddress: asAddress(o.billingAddress),
    payment: methods.length ? methods.join(' + ') : null,
  };
}

/** "$38.00" (or "38.00 XYZ" for a currency Intl does not know). */
export const formatMoney = (cents: number, currency: string): string => {
  try {
    return new Intl.NumberFormat('en-US', { style: 'currency', currency }).format(cents / 100);
  } catch {
    return `${(cents / 100).toFixed(2)} ${currency}`;
  }
};
const money = (cents: number, currency: string) => escape(formatMoney(cents, currency));

export function renderAddress(a: EmailAddress): string {
  const cityLine = [a.city, [a.province, a.postalCode].filter(Boolean).join(' ')].filter(Boolean).join(', ');
  return [a.fullName, a.company, a.line1, a.line2, cityLine, a.country, a.phone ? `Phone: ${a.phone}` : null]
    .filter((x) => x && String(x).trim()).map((x) => escape(String(x).trim())).join('<br>');
}

/** The items (name, SKU, quantity × unit price, ship label) and the totals breakdown. */
export function renderOrderItems(store: StoreCtx, d: OrderEmailDetails): string {
  const c = colorsOf(store);
  const cur = d.currency;
  // Points, store credit or anything else the order total includes that the columns below do not name.
  const adj = d.grandTotal - (d.subtotal - Math.abs(d.discountTotal) + d.shippingTotal + d.taxTotal);
  const rows = d.lines.map((l) => `<tr>
<td style="padding:14px 12px 14px 0;border-bottom:1px solid ${c.rule};vertical-align:top"><span style="font-size:15px;font-weight:600;color:${c.text}">${escape(l.name)}</span><br><span style="font-size:13px;color:${c.muted}">SKU ${escape(l.sku)} · ${l.quantity} × ${money(l.unitPrice, cur)}</span>${l.notice ? `<br><span style="display:inline-block;margin-top:6px;padding:2px 8px;border-radius:4px;background:${c.surface};font-size:12px;font-weight:600;color:${c.text}">${escape(l.notice)}</span>` : ''}</td>
<td align="right" style="padding:14px 0;border-bottom:1px solid ${c.rule};vertical-align:top;font-size:15px;font-weight:600;white-space:nowrap;color:${c.text}">${money(l.lineTotal, cur)}</td></tr>`).join('');
  const sum = (label: string, value: string, strong = false) => strong
    ? `<tr><td style="padding:12px 12px 0 0;border-top:2px solid ${c.text};font-size:16px;font-weight:700;color:${c.text}">${label}</td><td align="right" style="padding:12px 0 0;border-top:2px solid ${c.text};font-size:18px;font-weight:700;white-space:nowrap;color:${c.text}">${value}</td></tr>`
    : `<tr><td style="padding:4px 12px 4px 0;font-size:14px;color:${c.muted}">${label}</td><td align="right" style="padding:4px 0;font-size:14px;white-space:nowrap;color:${c.text}">${value}</td></tr>`;
  const totals = [
    sum('Subtotal', money(d.subtotal, cur)),
    d.discountTotal ? sum(`Discount${d.couponCodes.length ? ` (${escape(d.couponCodes.join(', '))})` : ''}`, `-${money(Math.abs(d.discountTotal), cur)}`) : '',
    sum(`Shipping${d.shippingMethod ? ` · ${escape(d.shippingMethod)}` : ''}`, d.shippingTotal ? money(d.shippingTotal, cur) : 'Free'),
    d.taxTotal ? sum('Tax', money(d.taxTotal, cur)) : '',
    adj ? sum(adj < 0 ? 'Rewards / credit' : 'Adjustment', `${adj < 0 ? '-' : ''}${money(Math.abs(adj), cur)}`) : '',
    sum('Total', money(d.grandTotal, cur), true),
  ].join('');
  return `${sectionHeading(store, 'Items')}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0">${rows}</table>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:12px 0 8px">${totals}</table>`;
}

const card = (store: StoreCtx, heading: string, inner: string, side: 'left' | 'right') =>
  `<td class="sr-col" width="50%" style="width:50%;padding:${side === 'left' ? '0 8px 0 0' : '0 0 0 8px'};vertical-align:top"><table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr><td style="background:${colorsOf(store).surface};border-radius:8px;padding:16px 18px;font-size:14px;line-height:1.55;color:${colorsOf(store).text}"><p style="margin:0 0 6px;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${colorsOf(store).muted}">${escape(heading)}</p><p style="margin:0">${inner}</p></td></tr></table></td>`;

/** Ship-to and bill-to/payment cards side by side (stacked on a phone), then a check-your-address line. */
export function renderOrderParties(store: StoreCtx, d: OrderEmailDetails, opts: { addressNote?: boolean } = {}): string {
  const c = colorsOf(store);
  const ship = d.shippingAddress ? renderAddress(d.shippingAddress) : 'No shipping address on this order.';
  const payLines = [
    d.payment ? `Paid with ${escape(d.payment)}` : null,
    d.email ? escape(d.email) : null,
    d.placedAt ? `Ordered ${escape(d.placedAt.toLocaleDateString('en-US', { year: 'numeric', month: 'long', day: 'numeric', timeZone: 'UTC' }))}` : null,
  ].filter(Boolean).join('<br>');
  const second = d.billingAddress
    ? card(store, 'Billing address', `${renderAddress(d.billingAddress)}${payLines ? `<br><br>${payLines}` : ''}`, 'right')
    : card(store, 'Payment and contact', payLines || 'Not recorded', 'right');
  const note = opts.addressNote !== false && d.shippingAddress
    ? `<p style="font-size:13px;color:${c.muted}">Something wrong with the shipping address? Reply to this email right away so we can fix it before your order ships.</p>`
    : '';
  return `${sectionHeading(store, 'Delivery')}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:0 0 16px"><tr>${card(store, 'Shipping address', ship, 'left')}${second}</tr></table>${note}`;
}
