/**
 * Ops-lane email templates (PAR-07 dispute alerts + affiliate welcome/rotation).
 * Lives separately from templates.ts (owned by another lane) — same contract:
 * a template returns {subject, html, text} and the caller sends/enqueues it
 * via the existing outbox/dispatch API.
 */
import { renderEmailShell, colorsOf, button, linkFallback, note, type StoreCtx } from './layout.js';

const escape = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));

const wrap = (store: StoreCtx, title: string, body: string) => renderEmailShell(store, title, body);

const money = (cents: number | null, currency: string | null) =>
  cents == null ? 'unknown amount' : `${(cents / 100).toFixed(2)} ${currency ?? ''}`.trim();

/** PAR-07: operator alert for a recorded dispute/chargeback (Stripe or NMI).
 *  Mirrors DD's nmi-chargeback-alert handler fields: order code, transaction/
 *  dispute id, amount, reason, outcome note. */
export const disputeAlert = (store: StoreCtx, data: {
  provider: string;
  providerRef: string;
  orderCode: string | null;
  amountCents: number | null;
  currency: string | null;
  reason: string | null;
  status: string;
}) =>
  wrap(store, `Chargeback/dispute opened — ${data.orderCode ?? data.providerRef}`,
    `<p>A ${escape(data.provider)} dispute was recorded${data.orderCode ? ` against order <strong>${escape(data.orderCode)}</strong>` : ''}. Disputes are never auto-refunded or auto-cancelled — review and respond in the ${escape(data.provider)} dashboard.</p>
     <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:16px 0">
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Provider</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.provider)}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Reference</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.providerRef)}</td></tr>
       ${data.orderCode ? `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Order</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.orderCode)}</td></tr>` : ''}
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Amount</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(money(data.amountCents, data.currency))}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Reason</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.reason ?? 'No reason supplied')}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Status</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.status)}</td></tr>
     </table>`);

/** Affiliate welcome (first onboard) — DD's AffiliateWelcomeEvent mail
 *  (static/email/templates/affiliate-welcome/body.hbs): the coupon code, what
 *  it gives the audience, the 10% commission on product subtotal, monthly
 *  payouts, and "reply to this email" to recover a lost link. */
export const affiliateWelcome = (store: StoreCtx, data: {
  code: string; dashboardUrl: string; accessUrl: string;
  /** "15%" / "5.00 USD"; null when the coupon's value can't be shown. */
  discount?: string | null; commissionPct?: number;
}) => {
  const pct = data.commissionPct ?? 10;
  const gives = data.discount ? `gives your audience <strong>${escape(data.discount)} off</strong>` : 'gives your audience a discount';
  return wrap(store, `You're a ${store.name} affiliate — here's your dashboard`,
    `<p>Welcome aboard. You're now a ${escape(store.name)} affiliate.</p>
     <p>Your code <strong>${escape(data.code)}</strong> ${gives}, and you earn <strong>${pct}%</strong> of every order's product subtotal (shipping and tax excluded). Payouts go out monthly.</p>
     ${button(store, data.accessUrl, 'Open my dashboard')}
     <p>Your dashboard link (keep it private — it IS the credential): ${escape(data.accessUrl)}</p>
     <p>Bookmark the link above — it's unique to you and won't expire. If you ever lose it, just reply to this email and we'll send a new one.</p>
     <p>Reply to this email with any questions.</p>`);
};

/** Affiliate recipient changed — the token rotated; the old link is dead. */
export const affiliateTokenRotated = (store: StoreCtx, data: {
  code: string; dashboardUrl: string; accessUrl: string;
  discount?: string | null; commissionPct?: number;
}) =>
  wrap(store, `Your ${store.name} affiliate link changed — code ${data.code}`,
    `<p>This affiliate coupon (<strong>${escape(data.code)}</strong>) was reassigned to you. For security the previous access link was revoked — use the new one below.</p>
     ${button(store, data.accessUrl, 'Open your dashboard')}
     <p>Your new dashboard link: ${escape(data.accessUrl)}</p>`);

/** Operator alert for payment money that needs manual reconciliation
 *  (payments audit D3/D4/D14): captured funds that could not be applied to the
 *  order automatically. Never auto-refunded — review in the gateway dashboard. */
export const paymentAlert = (store: StoreCtx, data: {
  kind: string;
  title: string;
  provider: string;
  providerRef: string | null;
  orderCode: string | null;
  amountCents: number | null;
  currency: string | null;
  detail: string;
}) =>
  wrap(store, `${data.title} — ${data.orderCode ?? data.providerRef ?? 'payment'}`,
    `<p>${escape(data.detail)}</p>
     <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:16px 0">
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Alert</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.kind)}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Provider</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.provider)}</td></tr>
       ${data.providerRef ? `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Reference</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.providerRef)}</td></tr>` : ''}
       ${data.orderCode ? `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Order</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.orderCode)}</td></tr>` : ''}
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Amount</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(money(data.amountCents, data.currency))}</td></tr>
     </table>
     <p>It is listed under Payment reconciliation in the admin.</p>`);

/** D14: operator alert — money settled on an order that could no longer be
 *  paid (e.g. a gateway capture landing after the stale sweeper cancelled it).
 *  Needs a human: refund the customer or reinstate the order. */
export const paymentAfterCancelAlert = (store: StoreCtx, data: {
  orderCode: string | null;
  orderState: string;
  method: string;
  providerRef: string | null;
  amountCents: number;
  currency: string | null;
}) =>
  wrap(store, `Payment received on ${data.orderState.toLowerCase()} order ${data.orderCode ?? ''}`.trim(),
    `<p>A ${escape(data.method)} payment settled against an order that is <strong>${escape(data.orderState)}</strong>, so it was not marked paid. The money was recorded in the payment ledger. Refund the customer or restore the order, then resolve it under Payment reconciliation.</p>
     <table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:16px 0">
       ${data.orderCode ? `<tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Order</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.orderCode)}</td></tr>` : ''}
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Method</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.method)}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Reference</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(data.providerRef ?? 'none')}</td></tr>
       <tr><td style="padding:7px 12px 7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px;color:${colorsOf(store).muted};white-space:nowrap;width:38%">Amount</td><td style="padding:7px 0;border-bottom:1px solid ${colorsOf(store).rule};font-size:14px">${escape(money(data.amountCents, data.currency))}</td></tr>
     </table>`);
