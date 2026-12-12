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
import { orderLineLabel } from '../orders/line-label.js';
import { escape } from './layout.js';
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
  const lines = await tx.select({
    variantName: s.orderLine.variantName, productName: s.orderLine.productName, sku: s.orderLine.variantSku,
    quantity: billedQuantitySql, unitPrice: s.orderLine.unitPrice, lineTotal: s.orderLine.lineTotal, metadata: s.orderLine.metadata,
  }).from(s.orderLine).where(eq(s.orderLine.orderId, o.id));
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

const money = (cents: number, currency: string) => `${(cents / 100).toFixed(2)} ${escape(currency)}`;

export function renderAddress(a: EmailAddress): string {
  const cityLine = [a.city, [a.province, a.postalCode].filter(Boolean).join(' ')].filter(Boolean).join(', ');
  return [a.fullName, a.company, a.line1, a.line2, cityLine, a.country, a.phone ? `Phone: ${a.phone}` : null]
    .filter((x) => x && String(x).trim()).map((x) => escape(String(x).trim())).join('<br>');
}

const H = 'margin:20px 0 6px;font-size:15px';

/** The items table (with unit prices) and the totals breakdown. */
export function renderOrderItems(d: OrderEmailDetails): string {
  const c = d.currency;
  // Points, store credit or anything else the order total includes that the columns above do not name.
  const adj = d.grandTotal - (d.subtotal - Math.abs(d.discountTotal) + d.shippingTotal + d.taxTotal);
  const rows = d.lines.map((l) => `<tr><td style="padding:4px 0">${escape(l.name)}<br><span style="font-size:12px">SKU ${escape(l.sku)} · ${l.quantity} × ${money(l.unitPrice, c)}${l.notice ? ` · ${escape(l.notice)}` : ''}</span><br></td><td style="padding:4px 0;text-align:right;vertical-align:top">${money(l.lineTotal, c)}<br></td></tr>`).join('');
  const tot = [
    `Subtotal: ${money(d.subtotal, c)}`,
    d.discountTotal ? `Discount${d.couponCodes.length ? ` (${escape(d.couponCodes.join(', '))})` : ''}: -${money(Math.abs(d.discountTotal), c)}` : null,
    `Shipping${d.shippingMethod ? ` (${escape(d.shippingMethod)})` : ''}: ${d.shippingTotal ? money(d.shippingTotal, c) : 'Free'}`,
    d.taxTotal ? `Tax: ${money(d.taxTotal, c)}` : null,
    adj ? `${adj < 0 ? 'Rewards / credit' : 'Adjustment'}: ${adj < 0 ? '-' : ''}${money(Math.abs(adj), c)}` : null,
    `<strong>Total: ${money(d.grandTotal, c)}</strong>`,
  ].filter(Boolean).join('<br>');
  return `<table style="width:100%;border-collapse:collapse;margin:12px 0">${rows}</table><p style="text-align:right">${tot}</p>`;
}

/** Ship-to, bill-to, contact, payment and order date. */
export function renderOrderParties(d: OrderEmailDetails): string {
  const parts: string[] = [];
  parts.push(`<h3 style="${H}">Shipping address</h3><p>${d.shippingAddress ? renderAddress(d.shippingAddress) : 'No shipping address on this order.'}</p>`);
  if (d.shippingAddress) parts.push(`<p style="font-size:13px">If this address is wrong, reply to this email right away so we can fix it before your order ships.</p>`);
  if (d.billingAddress) parts.push(`<h3 style="${H}">Billing address</h3><p>${renderAddress(d.billingAddress)}</p>`);
  const info = [
    d.email ? `Email: ${escape(d.email)}` : null,
    d.payment ? `Payment: ${escape(d.payment)}` : null,
    d.placedAt ? `Order date: ${escape(d.placedAt.toISOString().slice(0, 10))}` : null,
  ].filter(Boolean);
  if (info.length) parts.push(`<h3 style="${H}">Order details</h3><p>${info.join('<br>')}</p>`);
  return parts.join('\n     ');
}
