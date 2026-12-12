/**
 * Email templates (WP2b; design pass #468). Plain TS functions — no template engine dep. Each returns
 * {subject, html, text} so the mailer stays dumb. Shell, helpers and theme tokens live in layout.ts / theme.ts; the
 * full order block (items, totals, addresses, payment) in order-details.ts.
 */
import { renderEmailShell, escape, colorsOf, button, linkFallback, panel, codeBox, note, detailRows, sectionHeading, type StoreCtx } from './layout.js';

export type { StoreCtx } from './layout.js';
import { renderOrderItems, renderOrderParties, formatMoney, type OrderEmailDetails } from './order-details.js';
export type { OrderEmailDetails } from './order-details.js';

const wrap = (store: StoreCtx, title: string, body: string, preheader?: string, subject?: string) => renderEmailShell(store, title, body, { preheader, subject });
const money = (cents: number, currency: string) => escape(formatMoney(cents, currency));
const orderUrl = (store: StoreCtx, code: string) => `${store.storefrontUrl}/orders/${encodeURIComponent(code)}`;
const firstName = (d?: OrderEmailDetails | null) => d?.shippingAddress?.fullName?.trim().split(/\s+/)[0] || '';
const hi = (d?: OrderEmailDetails | null) => (firstName(d) ? `, ${escape(firstName(d))}` : '');

/** Order number + date strip at the top of every order email. */
const orderStrip = (store: StoreCtx, code: string, d?: OrderEmailDetails | null) => {
  const c = colorsOf(store);
  const date = d?.placedAt ? escape(d.placedAt.toLocaleDateString('en-US', { year: 'numeric', month: 'long', day: 'numeric', timeZone: 'UTC' })) : '';
  return panel(store, `<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0"><tr>
<td style="vertical-align:top"><p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Order</p><p style="margin:2px 0 0;font-size:17px;font-weight:700;color:${c.text}">${escape(code)}</p></td>
${date ? `<td align="right" style="vertical-align:top"><p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Date</p><p style="margin:2px 0 0;font-size:15px;color:${c.text}">${date}</p></td>` : ''}
</tr></table>`);
};

export const BACKORDER_ORDER_NOTICE = 'Your whole order ships together when these items arrive.';
const BACKORDER_LINE_FALLBACK = 'Ships later';

// #446: a backordered line gets a notice under its name with the ship label the shopper was shown at checkout
// (snapshot, order_line.metadata.shipLabel); the order gets ONE sentence that it ships together.
export const orderConfirmation = (store: StoreCtx, data: { code: string; grandTotal: number; currency: string; lines: Array<{ name: string; quantity: number; lineTotal: number; backorder?: boolean; shipLabel?: string | null }>; details?: OrderEmailDetails | null }) => {
  const c = colorsOf(store);
  const anyBackorder = data.lines.some((l) => l.backorder === true) || !!data.details?.lines.some((l) => l.notice);
  const lineNotice = (l: { backorder?: boolean; shipLabel?: string | null }) => (l.backorder ? (l.shipLabel?.trim() || BACKORDER_LINE_FALLBACK) : null);
  // Without the order details (canary fixtures, legacy callers) the lines and total still render.
  const simpleItems = `${sectionHeading(store, 'Items')}<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0">${data.lines.map((l) => { const n = lineNotice(l); return `<tr><td style="padding:12px 12px 12px 0;border-bottom:1px solid ${c.rule}"><strong>${escape(l.name)}</strong> × ${l.quantity}${n ? `<br><span style="font-size:13px;color:${c.muted}">${escape(n)}</span>` : ''}</td><td align="right" style="padding:12px 0;border-bottom:1px solid ${c.rule};white-space:nowrap">${money(l.lineTotal, data.currency)}</td></tr>`; }).join('')}
<tr><td style="padding:12px 12px 0 0;font-weight:700">Total</td><td align="right" style="padding:12px 0 0;font-weight:700;font-size:17px">${money(data.grandTotal, data.currency)}</td></tr></table>`;
  return wrap(store, 'Thanks for your order',
    `<p>${firstName(data.details) ? `Hi ${escape(firstName(data.details))}, w` : 'W'}e've received your order and we'll email you again as soon as it ships.</p>
${orderStrip(store, data.code, data.details)}
${data.details ? renderOrderItems(store, data.details) : simpleItems}
${anyBackorder ? panel(store, `<p style="margin:0;font-size:14px"><strong>Ships later:</strong> ${escape(BACKORDER_ORDER_NOTICE)}</p>`) : ''}
${data.details ? renderOrderParties(store, data.details) : ''}
${button(store, orderUrl(store, data.code), 'View your order')}`,
    `Order ${data.code} confirmed · ${formatMoney(data.grandTotal, data.currency)}`, `Order confirmed — ${data.code}`);
};

const CARRIER_TRACK: Array<{ name: string; match: RegExp; url: (n: string) => string }> = [
  { name: 'USPS', match: /usps|postal/i, url: (n) => `https://tools.usps.com/go/TrackConfirmAction?tLabels=${encodeURIComponent(n)}` },
  { name: 'UPS', match: /^ups$|united parcel/i, url: (n) => `https://www.ups.com/track?tracknum=${encodeURIComponent(n)}` },
  { name: 'FedEx', match: /fedex/i, url: (n) => `https://www.fedex.com/fedextrack/?trknbr=${encodeURIComponent(n)}` },
  { name: 'DHL', match: /dhl/i, url: (n) => `https://www.dhl.com/global-en/home/tracking/tracking-express.html?tracking-id=${encodeURIComponent(n)}` },
];
/** The carrier's own tracking page: by the carrier name, else by the number's well-known shape (USPS 9x… 20-22 digits, UPS 1Z…). */
export const trackingUrl = (carrier: string | null, tracking: string | null): string | null => {
  if (!tracking) return null;
  const n = tracking.replace(/\s+/g, '');
  const byName = carrier ? CARRIER_TRACK.find((x) => x.match.test(carrier.trim())) : undefined;
  if (byName) return byName.url(n);
  if (/^9\d{19,21}$/.test(n)) return CARRIER_TRACK[0]!.url(n);
  if (/^1Z[0-9A-Z]{16}$/i.test(n)) return CARRIER_TRACK[1]!.url(n);
  return null;
};

export const shippingNotification = (store: StoreCtx, data: { code: string; trackingCode: string | null; carrier: string | null; details?: OrderEmailDetails | null }) => {
  const c = colorsOf(store);
  const track = trackingUrl(data.carrier, data.trackingCode);
  const trackBox = data.trackingCode || data.carrier
    ? panel(store, `${data.carrier ? `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">${escape(data.carrier)} tracking number</p>` : `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Tracking number</p>`}
${data.trackingCode ? `<p style="margin:4px 0 0;font-family:ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;font-size:17px;font-weight:700;letter-spacing:.5px;word-break:break-all;color:${c.text}">${escape(data.trackingCode)}</p>` : ''}`)
    : '';
  return wrap(store, 'Your order is on the way',
    `<p>Good news${hi(data.details)}: your order <strong>${escape(data.code)}</strong> has shipped.</p>
${trackBox}
${button(store, track ?? orderUrl(store, data.code), track ? 'Track your package' : 'View your order')}
${note(store, 'If tracking shows no update yet, check back later: the first scan can take a little while after the label is created.')}
${data.details ? `${renderOrderParties(store, data.details, { addressNote: false })}\n${renderOrderItems(store, data.details)}` : ''}
${track ? `<p style="font-size:14px"><a href="${escape(orderUrl(store, data.code))}">View your order</a></p>` : ''}`,
    `Order ${data.code} has shipped${data.trackingCode ? ` · tracking ${data.trackingCode}` : ''}`, `Your order ${data.code} is on the way`);
};

// PAR-03: refund confirmation. Enqueued ONLY at definitive settlement (the
// caller's job — see payments/refunds finalize); the copy always describes a
// completed refund, so it must never be rendered for a Pending/unknown result.
// `refundedTotal` is the cumulative settled amount vs the order's grandTotal,
// which is what distinguishes a partial refund from a full one in the copy.
export const orderRefundConfirmation = (store: StoreCtx, data: {
  code: string;
  amount: number;        // this refund, cents
  currency: string;
  refundedTotal: number; // cumulative settled refunds on the order, cents
  grandTotal: number;    // order grand total, cents
  details?: OrderEmailDetails | null;
}) => {
  const c = colorsOf(store);
  const full = data.refundedTotal >= data.grandTotal;
  const to = data.details?.payment ? ` to your ${escape(data.details.payment)}` : '';
  return wrap(store, 'Your refund is on its way',
    `<p>We've issued a refund${to} for order <strong>${escape(data.code)}</strong>.</p>
${panel(store, `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Refund amount</p>
<p style="margin:4px 0 0;font-size:28px;font-weight:700;color:${c.text}">${money(data.amount, data.currency)}</p>
<p style="margin:6px 0 0;font-size:14px;color:${c.muted}">${full
      ? `This fully refunds your order total of ${money(data.grandTotal, data.currency)}.`
      : `Refunded so far: ${money(data.refundedTotal, data.currency)} of ${money(data.grandTotal, data.currency)}.`}</p>`)}
${note(store, 'Depending on your bank, it can take a few business days for the refund to show on your statement.')}
${data.details ? `${orderStrip(store, data.code, data.details)}\n${renderOrderItems(store, data.details)}\n${renderOrderParties(store, data.details, { addressNote: false })}` : ''}
${button(store, orderUrl(store, data.code), 'View your order')}`,
    `${formatMoney(data.amount, data.currency)} refunded for order ${data.code}`, `Refund issued for order ${data.code}`);
};

// emailAddressChangeHandler parity: the verification link goes to the NEW
// address (proving the customer controls it) and is single-use + TTL'd.
export const emailAddressChange = (store: StoreCtx, data: { url: string; newEmail: string; ttlHours: number }) =>
  wrap(store, 'Confirm your new email address',
    `<p>You asked to change the email address on your ${escape(store.name)} account to <strong>${escape(data.newEmail)}</strong>.</p>
<p>Confirm the change within ${data.ttlHours} hours:</p>
${button(store, data.url, 'Confirm new email')}
${linkFallback(store, data.url)}
${note(store, "If you didn't request this, ignore this email — your sign-in address stays the same.")}`,
    'Confirm the change to your sign-in email');

// Security notice sent to the OLD address once an email-address change is
// CONFIRMED (not on request — only after the new address proved control).
// Independent of consent/session state: if an attacker used a hijacked
// session to change the sign-in address, the rightful owner still receives
// this at the address they can actually read, with a support contact.
export const emailAddressChangedNotice = (store: StoreCtx, data: { newEmail: string }) =>
  wrap(store, 'Your account email address was changed',
    `<p>The sign-in email address on your ${escape(store.name)} account was changed to <strong>${escape(data.newEmail)}</strong>.</p>
<p>If you made this change, no action is needed.</p>
${panel(store, `<p style="margin:0"><strong>Didn't make this change?</strong> Someone else may have access to your account. Reply to this email right away and we'll secure it.</p>`)}`,
    'Security notice: your sign-in email changed');

export const passwordReset = (store: StoreCtx, data: { url: string; ttlHours: number }) =>
  wrap(store, 'Reset your password',
    `<p>Someone (hopefully you) asked to reset the password for your ${escape(store.name)} account. The link works for ${data.ttlHours} hours:</p>
${button(store, data.url, 'Reset password')}
${linkFallback(store, data.url)}
${note(store, "If you didn't ask, ignore this email — your password stays the same.")}`,
    'Use this link to choose a new password');

export const emailVerify = (store: StoreCtx, data: { url: string }) =>
  wrap(store, 'Verify your email',
    `<p>Welcome to ${escape(store.name)}! Please confirm this is your email address:</p>
${button(store, data.url, 'Verify email')}
${linkFallback(store, data.url)}`,
    'One click to confirm your email address');

// Passwordless sign-in (ported from RightSites). Sent when a customer asks for
// a sign-in link — and downstream flows may pass isNewAccount when the account
// was created implicitly (e.g. by a purchase), so the copy can say so.
// `code` (#350): the one-time code redeemable with this address where the link cannot open the app or storefront.
export const magicLinkAccess = (store: StoreCtx, data: { url: string; ttlMinutes: number; isNewAccount: boolean; code?: string }) =>
  wrap(store, data.isNewAccount ? `Your ${store.name} account is ready` : 'Sign in to your account',
    `<p>${data.isNewAccount
      ? `Your ${escape(store.name)} account is ready — no password needed. Use the button below within ${data.ttlMinutes} minutes to open your account.`
      : `Use this link within ${data.ttlMinutes} minutes to sign in to your ${escape(store.name)} account. No password needed.`}</p>
${button(store, data.url, data.isNewAccount ? 'Open my account' : 'Sign in')}${data.code ? `
<p>Or type this code on the sign-in page, with this email address, within ${data.ttlMinutes} minutes:</p>
${codeBox(store, data.code)}
${note(store, 'The link and the code work once, and using either one cancels the other.')}` : ''}
${note(store, "If you didn't request this, you can ignore this email.")}`,
    data.code ? `Your sign-in code: ${data.code}` : `Your sign-in link for ${store.name}`);

// Confirmation link for a federated (Google/Apple) sign-in the provider could not vouch for. Names the provider and the
// account email it presented. Identical whether or not a customer already exists for the address — it says nothing
// about account state.
export const federatedLinkConfirm = (store: StoreCtx, data: { url: string; providerName: string; providerEmail: string; ttlMinutes: number }) =>
  wrap(store, `Confirm your ${data.providerName} sign-in`,
    `<p>Someone asked to sign in to ${escape(store.name)} with the ${escape(data.providerName)} account <strong>${escape(data.providerEmail)}</strong>. To continue, confirm within ${data.ttlMinutes} minutes:</p>
${button(store, data.url, 'Review and confirm')}
<p>Open this link in the same browser where you started signing in. If you're reading this on a different device, open this email in the browser where you started. Starting again sends a new link and replaces this one.</p>
${note(store, `If you didn't try to sign in with ${escape(data.providerName)}, ignore this email — nothing happens unless the link is confirmed.`)}`,
    `Confirm your ${data.providerName} sign-in`);

// Passkeys (0108): mailbox proof for managing passkeys on an account with neither a password nor a passkey
// (auth/passkeys-shop.ts branch D). Browser-bound exactly like the federated confirmation link.
export const passkeyManageConfirm = (store: StoreCtx, data: { url: string; ttlMinutes: number }) =>
  wrap(store, `Confirm passkey changes on ${store.name}`,
    `<p>Someone signed in to your ${escape(store.name)} account asked to add or remove a passkey. To allow it, confirm from the same browser:</p>
${button(store, data.url, 'Confirm passkey changes')}
<p>Open this link in the same browser where you asked, within ${data.ttlMinutes} minutes. It works once.</p>
${note(store, "If you didn't ask for this, ignore this email — nothing changes unless the link is confirmed, and you can sign out everywhere from your account page.")}`,
    'Confirm the passkey change on your account');

export const staffInvite = (store: StoreCtx, data: { acceptUrl: string; role: string; inviterEmail: string }) =>
  wrap(store, `${data.inviterEmail} invited you to ${store.name}`,
    `<p>You've been invited to help manage <strong>${escape(store.name)}</strong> as a <strong>${escape(data.role)}</strong>.</p>
${button(store, data.acceptUrl, 'Accept invite')}
${linkFallback(store, data.acceptUrl)}`,
    `Join ${store.name} as ${data.role}`);

// Issue #333: admin "Forgot password?" link. The reset changes only the password; 2FA still applies at the next sign-in.
export const adminPasswordReset = (store: StoreCtx, data: { url: string; ttlMinutes: number; passkeys: { label: string; createdAt: Date }[] }) =>
  wrap(store, `Reset your ${store.name} admin password`,
    `<p>Someone asked to reset the password for your ${escape(store.name)} admin account.</p>
${button(store, data.url, 'Choose a new password')}
<p>The link works once, for ${data.ttlMinutes} minutes. Resetting signs out every session; two-factor authentication stays on.</p>
${data.passkeys.length ? `${sectionHeading(store, 'Passkeys on this account')}
${detailRows(store, data.passkeys.map((p) => [p.label, `added ${escape(p.createdAt.toISOString().slice(0, 10))}`]))}
<p>After the reset, the next sign-in asks you to confirm which of these to keep. Remove any you don't recognise.</p>` : ''}
${note(store, "If you didn't ask for this, ignore this email — your password stays the same.")}`,
    'Admin password reset link');

// Free-trial license key delivery (licensing/trial.ts). The key is emailed,
// never returned in the API response, so an unreceived/throwaway address
// can't mint a working trial (see routes/apps.ts POST /licenses/trial).
export const trialLicenseKey = (store: StoreCtx, data: { key: string; days: number; pricingUrl: string }) =>
  wrap(store, `Your ${data.days}-day Pro key`,
    `<p>Here's your ${data.days}-day Pro trial key. Paste it into ${escape(store.name)} to activate. No card, no auto-renewal.</p>
${codeBox(store, data.key, 16)}
<p>When the ${data.days} days are up, the app stays free at its base tier.</p>
${button(store, data.pricingUrl, 'See Pro')}`,
    `Your ${data.days}-day Pro trial key`);

// SUBSCRIBER-1: double opt-in confirmation. Topic-aware copy so the waitlist
// template can read "you're on the ScrapeRight waitlist" without inventing a
// second template class for every product name. Topic = '' = the general
// newsletter (fallback wording).
export const subscriberConfirm = (store: StoreCtx, data: {
  confirmUrl: string;
  unsubscribeUrl: string;
  topic: string;
  topicLabel?: string;
}) => {
  const label = data.topicLabel ?? (data.topic ? `the ${data.topic} waitlist` : 'the newsletter');
  return wrap(store, `Confirm your subscription`,
    `<p>Thanks for signing up for <strong>${escape(label)}</strong> from ${escape(store.name)}. Please confirm your email to finish subscribing:</p>
${button(store, data.confirmUrl, 'Confirm subscription')}
${linkFallback(store, data.confirmUrl)}
${note(store, `If you didn't sign up, you can safely ignore this email — no subscription will be created. Or <a href="${escape(data.unsubscribeUrl)}">unsubscribe</a>.`)}`,
    'One click to confirm your subscription');
};

// SUBSCRIBER-1: a separate template for the waitlist to make the marketing copy
// product-aware. Kept tiny on purpose — the existing subscriberConfirm is the
// canonical template; this only exists so the body copy can say "ScrapeRight"
// instead of "the scraperight waitlist" when we know the human-readable label.
export const waitlistConfirm = (store: StoreCtx, data: {
  confirmUrl: string;
  unsubscribeUrl: string;
  productName: string;
}) =>
  wrap(store, `Confirm your spot on the ${data.productName} waitlist`,
    `<p>Thanks for joining the <strong>${escape(data.productName)}</strong> waitlist at ${escape(store.name)}. We'll email you the moment it's ready.</p>
${button(store, data.confirmUrl, 'Confirm my spot')}
${linkFallback(store, data.confirmUrl)}
${note(store, `Changed your mind? <a href="${escape(data.unsubscribeUrl)}">Unsubscribe</a>.`)}`,
    `Confirm your ${data.productName} waitlist spot`);

// REWARDS-1: points earned. `lines` itemizes this posting (e.g. order points +
// first-order bonus); `balance` is the spendable balance AFTER it. Copy states
// only facts from the ledger — no promises beyond the program's own rules.
export const pointsEarned = (store: StoreCtx, data: {
  points: number; balance: number; lines: Array<{ label: string; points: number }>; accountUrl?: string;
}) => {
  const c = colorsOf(store);
  return wrap(store, `You earned ${data.points.toLocaleString('en-US')} points`,
    `<p>Your points balance was updated.</p>
${detailRows(store, data.lines.map((l) => [l.label, `<strong>+${l.points.toLocaleString('en-US')}</strong>`]))}
${panel(store, `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">New balance</p><p style="margin:4px 0 0;font-size:26px;font-weight:700;color:${c.text}">${data.balance.toLocaleString('en-US')} points</p>`)}
${data.accountUrl ? button(store, data.accountUrl, 'See your points') : ''}`,
    `+${data.points.toLocaleString('en-US')} points · balance ${data.balance.toLocaleString('en-US')}`);
};

// REWARDS-1: review approved. `points` is 0 when no bonus applied (program
// off, guest review, or verified-buyer-only rule) — then no points copy.
export const reviewApproved = (store: StoreCtx, data: {
  productName: string; points: number; balance: number | null; productUrl?: string;
  /** The product page shows its public reviews block (enough approved reviews): link straight to it with #reviews. */
  reviewsVisible?: boolean;
}) =>
  wrap(store, 'Your review is live',
    `<p>Thanks for reviewing <strong>${escape(data.productName)}</strong>. Your review has been approved and is now published.</p>
${data.points > 0 ? panel(store, `<p style="margin:0">We added <strong>${data.points.toLocaleString('en-US')} points</strong> to your account${data.balance != null ? ` (balance: ${data.balance.toLocaleString('en-US')} points)` : ''}.</p>`) : ''}
${data.productUrl ? button(store, data.reviewsVisible ? `${data.productUrl}#reviews` : data.productUrl, 'View your review') : ''}`,
    `Your review of ${data.productName} is published`);

// #315: ask for a review after an order is delivered. Each link opens the product page's write-review entry
// (`?review=1`), which works under the public-reviews threshold too.
export const reviewRequest = (store: StoreCtx, data: { code: string; items: Array<{ name: string; url: string }> }) => {
  const c = colorsOf(store);
  return wrap(store, 'How was your order?',
    `<p>Your order <strong>${escape(data.code)}</strong> has been delivered. If you have a minute, tell other shoppers what you thought:</p>
<table role="presentation" width="100%" cellpadding="0" cellspacing="0" border="0" style="margin:16px 0">${data.items.map((i) => `<tr><td style="padding:14px 12px 14px 0;border-bottom:1px solid ${c.rule};font-size:15px;font-weight:600">${escape(i.name)}</td><td align="right" style="padding:14px 0;border-bottom:1px solid ${c.rule};white-space:nowrap"><a href="${escape(i.url)}" style="font-weight:600;color:${c.accent}">Write a review</a></td></tr>`).join('')}</table>
<p>Thanks for shopping with ${escape(store.name)}.</p>`,
    `Tell us what you think of your order ${data.code}`, `How was your order ${data.code}?`);
};

// Order editing (G13): "your order was updated". `changes` is a pre-rendered,
// human list of what changed (the server builds it from the line diff). When a
// balance is owed the pay link is included; a credit is described as such.
export const orderUpdated = (store: StoreCtx, data: {
  code: string; currency: string; beforeTotal: number; afterTotal: number;
  changes: string[]; balance: number; payUrl?: string; reason?: string | null; details?: OrderEmailDetails | null;
}) => {
  const c = colorsOf(store);
  return wrap(store, 'Your order was updated',
    `<p>We made changes to your order <strong>${escape(data.code)}</strong>${hi(data.details)}.</p>
${data.reason ? `<p>${escape(data.reason)}</p>` : ''}
${data.changes.length ? `${sectionHeading(store, 'What changed')}<ul>${data.changes.map((ch) => `<li>${escape(ch)}</li>`).join('')}</ul>` : ''}
${detailRows(store, [['Previous total', money(data.beforeTotal, data.currency)], ['New total', `<strong>${money(data.afterTotal, data.currency)}</strong>`]])}
${data.balance > 0
      ? `${panel(store, `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Amount due</p><p style="margin:4px 0 0;font-size:26px;font-weight:700;color:${c.text}">${money(data.balance, data.currency)}</p>`)}${data.payUrl ? `${button(store, data.payUrl, 'Pay the balance')}${linkFallback(store, data.payUrl)}` : ''}`
      : data.balance < 0 ? panel(store, `<p style="margin:0">The difference of <strong>${money(Math.abs(data.balance), data.currency)}</strong> is being returned to you.</p>`) : ''}
${data.details ? `${renderOrderItems(store, data.details)}\n${renderOrderParties(store, data.details)}` : ''}
${button(store, orderUrl(store, data.code), 'View your order')}`,
    `Order ${data.code} updated · new total ${formatMoney(data.afterTotal, data.currency)}`, `Your order ${data.code} was updated`);
};

// Order editing (G13): pay link for a balance, sent on its own when the
// customer is not also getting the "order updated" summary.
export const orderBalanceDue = (store: StoreCtx, data: { code: string; currency: string; amountDue: number; payUrl: string }) => {
  const c = colorsOf(store);
  return wrap(store, `Balance due on order ${data.code}`,
    `<p>There is a balance due on your order <strong>${escape(data.code)}</strong>.</p>
${panel(store, `<p style="margin:0;font-size:12px;font-weight:700;letter-spacing:1px;text-transform:uppercase;color:${c.muted}">Amount due</p><p style="margin:4px 0 0;font-size:26px;font-weight:700;color:${c.text}">${money(data.amountDue, data.currency)}</p>`)}
${button(store, data.payUrl, 'Pay the balance')}
${linkFallback(store, data.payUrl)}`,
    `${formatMoney(data.amountDue, data.currency)} due on order ${data.code}`);
};
