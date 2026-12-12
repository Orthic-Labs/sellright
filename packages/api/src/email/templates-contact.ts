/**
 * Email templates for PAR-01 (contact form) + PAR-05 (back-in-stock).
 *
 * Lives beside templates.ts rather than inside it because that file is owned
 * by another lane. Same shape: plain functions returning {subject, html,
 * text}. The shell (wrap) is the shared renderEmailShell in layout.ts, so the
 * per-store theme tokens apply here too.
 */
import { renderEmailShell, colorsOf, button, linkFallback, note, panel, detailRows, type StoreCtx } from './layout.js';

const wrap = (store: StoreCtx, title: string, body: string) => renderEmailShell(store, title, body);

const escape = (s: string) => s.replace(/[&<>"]/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;' }[c]!));

// PAR-01: confirm-before-deliver. Sent to the SUBMITTER, not an account OTP —
// clicking the signed link is what releases the message to the team inbox.
export const contactConfirm = (store: StoreCtx, data: {
  name: string;
  subject: string;
  confirmUrl: string;
}) =>
  wrap(store, 'Confirm your submission',
    `<p>Hi ${escape(data.name)}, you submitted a message to ${escape(store.name)} about <strong>${escape(data.subject)}</strong>.</p>
     <p>Please confirm your email address to deliver it to our team:</p>
     ${button(store, data.confirmUrl, 'Confirm my submission')}
     ${linkFallback(store, data.confirmUrl)}
     <p>The link expires in 24 hours. If you didn't submit this form, ignore this email — nothing will be delivered.</p>`);

// PAR-01: the team inbox copy, sent once on the first valid confirm click.
// The submitter's email is also in the body; the delivery sets Reply-To to it
// (routes/contact.ts, #460) so Reply in the team inbox answers the customer.
export const contactTeamNotice = (store: StoreCtx, data: {
  name: string;
  email: string;
  subject: string;
  message: string;
}) =>
  wrap(store, `Contact Form: ${data.subject}`,
    `${detailRows(store, [['From', escape(data.name)], ['Email', `<a href="mailto:${escape(data.email)}">${escape(data.email)}</a>`], ['Subject', escape(data.subject)]])}
     ${panel(store, `<p style="margin:0;white-space:pre-wrap">${escape(data.message)}</p>`)}
     ${note(store, 'Reply to this email to answer the customer directly.')}`);

// PAR-01: customer acknowledgment, enqueued with the team delivery.
export const contactAck = (store: StoreCtx, data: { name: string; subject: string }) =>
  wrap(store, 'We received your message',
    `<p>Hi ${escape(data.name)}, thanks for contacting ${escape(store.name)} — we've received your message about <strong>${escape(data.subject)}</strong> and will get back to you soon.</p>`);

// PAR-05: one-shot restock notification. Includes the cancel link so the
// request can be revoked — consent for a single transactional email, not a
// subscription.
export const restockNotify = (store: StoreCtx, data: {
  productName: string;
  variantName: string;
  productUrl: string;
  cancelUrl: string;
}) =>
  wrap(store, `Back in stock: ${data.productName}`,
    `<p>Good news — <strong>${escape(data.productName)}</strong> (${escape(data.variantName)}) is back in stock at ${escape(store.name)}.</p>
     ${button(store, data.productUrl, 'View product')}
     <p style="color:${colorsOf(store).footer};font-size:12px">You asked to be notified once when this came back. This is that one email — or <a href="${escape(data.cancelUrl)}">cancel the request</a> if it already landed twice.</p>`);
