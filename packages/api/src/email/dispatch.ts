/**
 * Event → email dispatch (WP2 wiring). Two flavors:
 *
 * - `enqueue*` (SR-12): render + enqueue into the transactional email outbox
 *   inside the caller's transaction — the required durable path for
 *   transactional mail (order confirmation, shipping, password reset, email
 *   verification, refund confirmation, email-address change). A rollback drops
 *   the email; the scheduler retries delivery with backoff + dead-letter.
 * - `send*` (legacy inline): best-effort direct send, used only where a durable
 *   retry is not required (staff invite) and kept for back-compat.
 *
 * Sender/URL identity (SR-05) resolves PER STORE, most specific wins:
 *   per-app env map (shared stores sell multiple brands under one tenant;
 *   EMAIL_FROM_BY_APP / EMAIL_NAME_BY_APP / STOREFRONT_URL_BY_APP keyed by product appKey)
 *   → store.config (storefrontUrl / emailFrom, set by the importer or admin)
 *   → global env (STOREFRONT_URL / SMTP_FROM).
 * A tenant store's mail must never link to another tenant's storefront just
 * because the deployment-wide env points elsewhere.
 */
import { sendEmail } from './mailer.js';
import {
  orderConfirmation,
  shippingNotification,
  staffInvite,
  adminPasswordReset,
  passwordReset,
  emailVerify,
  federatedLinkConfirm,
  passkeyManageConfirm,
  emailAddressChange,
  emailAddressChangedNotice,
  orderRefundConfirmation,
  magicLinkAccess,
  orderUpdated,
  orderBalanceDue,
  pointsEarned,
  reviewApproved,
  reviewRequest,
  trialLicenseKey,
} from './templates.js';
import type { OrderEmailDetails } from './order-details.js';
import { enqueueEmail } from './outbox.js';
import { afterCommit } from '../db/after-commit.js';
import { wakeEmailDelivery } from './wake.js';
import { resolveEmailTheme } from './theme.js';
import { env } from '../env.js';
import type { Tx } from '../db/client.js';
import { productPath, seoConfigFromStore } from '../seo/config.js';

/** Email outbox `kind` values. 'order-refund-confirmation' is the cross-lane
 *  PAR-03 contract key — the payments lane enqueues under exactly this key at
 *  definitive settlement, so the string is frozen even though the older kinds
 *  are snake_case. */
export const EMAIL_KIND = {
  ORDER_CONFIRMATION: 'order_confirmation',
  SHIPPING_NOTIFICATION: 'shipping_notification',
  PASSWORD_RESET: 'password_reset',
  EMAIL_VERIFY: 'email_verify',
  EMAIL_CHANGE: 'email_change',
  EMAIL_CHANGED_NOTICE: 'email_changed_notice',
  MAGIC_LINK: 'magic_link',
  FEDERATED_LINK_CONFIRM: 'federated_link_confirm',
  PASSKEY_MANAGE: 'passkey_manage',
  ORDER_REFUND_CONFIRMATION: 'order-refund-confirmation',
  ORDER_UPDATED: 'order_updated',
  ORDER_BALANCE_DUE: 'order_balance_due',
  POINTS_EARNED: 'points_earned',
  REVIEW_APPROVED: 'review_approved',
  /** #315: after an order is delivered, links to each product's write-review entry. */
  REVIEW_REQUEST: 'review_request',
  /** Free-trial Pro key. Production sends it inline via sendTrialKey (apps.ts);
   *  this outbox kind exists for the health canary (PLAN 7.16) only. */
  TRIAL_LICENSE_KEY: 'trial_license_key',
} as const;

export interface StoreEmailCtx {
  name: string;
  currency: string;
  appKey?: string | null;
  /** store.config JSONB — carries storefrontUrl / emailFrom when set (SR-05). */
  config?: unknown;
  /** WS-A: enables per-store SMTP resolution (env still wins globally) for the
   *  inline (legacy, non-durable) send* path below. Optional — omitting it
   *  just means those sends fall back to the env-only transporter, same as
   *  before WS-A. */
  storeId?: string;
}

function parseAppMap(raw: string | undefined): Map<string, string> {
  const out = new Map<string, string>();
  if (!raw?.trim()) return out;
  for (const entry of raw.split(/[,\n;]/)) {
    const idx = entry.indexOf('=');
    if (idx <= 0) continue;
    const key = entry.slice(0, idx).trim().toLowerCase();
    const value = entry.slice(idx + 1).trim();
    if (key && value) out.set(key, value);
  }
  return out;
}

export function appValue(raw: string | undefined, appKey: string | null | undefined): string | undefined {
  const key = appKey?.trim().toLowerCase();
  if (!key) return undefined;
  return parseAppMap(raw).get(key);
}

export function pickEmailAppKey(appKeys: Array<string | null | undefined>): string | null {
  const unique = [...new Set(appKeys.map((key) => key?.trim().toLowerCase()).filter(Boolean))] as string[];
  return unique.length === 1 ? unique[0]! : null;
}

const configStr = (config: unknown, key: string): string | undefined => {
  if (!config || typeof config !== 'object') return undefined;
  const v = (config as Record<string, unknown>)[key];
  return typeof v === 'string' && v.trim() ? v.trim() : undefined;
};

/** Canonical storefront base URL for a store's emails (no trailing slash, so
 *  callers can append `/path` uniformly). Falls back to the global env only
 *  when neither an app override nor the store's own config supplies one; a
 *  malformed config value is ignored rather than shipped into a customer link. */
export function resolveStorefrontUrl(store: StoreEmailCtx): string {
  const candidate =
    appValue(env.STOREFRONT_URL_BY_APP, store.appKey)
    ?? configStr(store.config, 'storefrontUrl')
    ?? env.STOREFRONT_URL;
  const url = candidate.trim().replace(/\/+$/, '');
  try {
    const u = new URL(url);
    if (u.protocol !== 'https:' && u.protocol !== 'http:') return env.STOREFRONT_URL;
  } catch {
    return env.STOREFRONT_URL;
  }
  return url;
}

/** Canonical sender for a store's emails. `emailFrom` may be a bare address or
 *  a "Name <addr>" display form — nodemailer accepts both. */
export function resolveFromEmail(store: StoreEmailCtx): string {
  return appValue(env.EMAIL_FROM_BY_APP, store.appKey)
    ?? configStr(store.config, 'emailFrom')
    ?? configStr(store.config, 'fromEmail')
    ?? env.SMTP_FROM;
}

function emailCtx(store: StoreEmailCtx) {
  return {
    name: appValue(env.EMAIL_NAME_BY_APP, store.appKey) ?? store.name,
    currency: store.currency,
    storefrontUrl: resolveStorefrontUrl(store),
    fromEmail: resolveFromEmail(store),
    theme: resolveEmailTheme(store.config),
    storeId: store.storeId,
  };
}

// ── Durable path (SR-12): render + enqueue inside the caller's txn ──────────
// Each returns whether a new outbox row was inserted (dedupeKey suppression can
// make it a no-op) so callers can log/branch without a second query.

export async function enqueueOrderConfirmation(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; grandTotal: number; currency: string;
  lines: Array<{ name: string; quantity: number; lineTotal: number; backorder?: boolean; shipLabel?: string | null }>;
  details?: OrderEmailDetails | null;
  dedupeKey?: string;
}, canary = false): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = orderConfirmation(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.ORDER_CONFIRMATION,
    dedupeKey: data.dedupeKey,
    recipient: to,
    canary,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

export async function enqueueShippingNotification(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; trackingCode: string | null; carrier: string | null;
  details?: OrderEmailDetails | null;
  dedupeKey?: string;
}, canary = false): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = shippingNotification(ctx, data);
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.SHIPPING_NOTIFICATION,
    dedupeKey: data.dedupeKey,
    recipient: to,
    canary,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

export async function enqueuePasswordReset(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  url: string; ttlHours: number; dedupeKey?: string;
}, canary = false): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = passwordReset(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.PASSWORD_RESET,
    dedupeKey: data.dedupeKey,
    recipient: to,
    canary,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

export async function enqueueEmailVerify(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  url: string; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = emailVerify(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.EMAIL_VERIFY,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

/** Passwordless sign-in link. Enqueued inside the request txn so the email
 *  and the minted token commit together — a rolled-back request can't mail a
 *  dead link, and delivery retries through the outbox instead of dropping. */
export async function enqueueMagicLink(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  url: string; ttlMinutes: number; isNewAccount?: boolean; dedupeKey?: string;
  /** One-time code redeemable with the recipient address (#350), shown beside the link. */
  code?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = magicLinkAccess(ctx, { url: data.url, ttlMinutes: data.ttlMinutes, isNewAccount: data.isNewAccount ?? false, code: data.code });
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.MAGIC_LINK,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

/** Passkeys (0108): mailbox management proof (auth/passkeys-shop.ts branch D). */
export async function enqueuePasskeyManageLink(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: { url: string; ttlMinutes: number }): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = passkeyManageConfirm(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.PASSKEY_MANAGE,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

/** Confirmation link for a federated sign-in the provider could not vouch for (auth/federated-link.ts). */
export async function enqueueFederatedLinkConfirm(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  url: string; providerName: string; providerEmail: string; ttlMinutes: number; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = federatedLinkConfirm(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.FEDERATED_LINK_CONFIRM,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

export async function enqueueEmailAddressChange(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  url: string; newEmail: string; ttlHours: number; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = emailAddressChange(ctx, data);
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.EMAIL_CHANGE,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

/** Security notice to the OLD address once an email change is CONFIRMED —
 *  `to` is the address being abandoned, not the new one. See
 *  templates.ts::emailAddressChangedNotice for why this fires unconditionally
 *  on confirm (not on request), independent of session/consent state. */
export async function enqueueEmailAddressChangedNotice(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  newEmail: string; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = emailAddressChangedNotice(ctx, data);
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.EMAIL_CHANGED_NOTICE,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

/** PAR-03 template side. Call ONLY at definitive settlement (refund.state ===
 *  'Settled' — never Pending/unknown). Pass a dedupeKey derived from the refund
 *  id so a replayed settlement event can't send the customer a second mail. */
export async function enqueueRefundConfirmation(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; amount: number; currency: string; refundedTotal: number; grandTotal: number;
  details?: OrderEmailDetails | null;
  dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = orderRefundConfirmation(ctx, data);
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.ORDER_REFUND_CONFIRMATION,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

export async function enqueuePointsEarned(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  points: number; balance: number; lines: Array<{ label: string; points: number }>; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = pointsEarned(ctx, { ...data, accountUrl: `${ctx.storefrontUrl}/account/rewards` });
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.POINTS_EARNED,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

/** #315: ask the customer to review what they received. `items` are the order's distinct products; each link is the
 *  product page's write-review entry (`?review=1`), built from the store's own product path like the approved email. */
export async function enqueueReviewRequest(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; items: Array<{ name: string; slug: string }>; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const seo = seoConfigFromStore({ name: store.name, config: store.config });
  const rendered = reviewRequest(ctx, {
    code: data.code,
    items: data.items.map((i) => ({ name: i.name, url: `${ctx.storefrontUrl}${productPath(seo, i.slug)}?review=1` })),
  });
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.REVIEW_REQUEST,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

export async function enqueueReviewApproved(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  productName: string; productSlug: string; points: number; balance: number | null; dedupeKey?: string;
  /** The product page shows its reviews block (approved count at/over the threshold): the link gets #reviews. */
  reviewsVisible?: boolean;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  // The store's own product path (seo.productUrlPattern), as the sitemap and JSON-LD use it.
  const path = productPath(seoConfigFromStore({ name: store.name, config: store.config }), data.productSlug);
  const rendered = reviewApproved(ctx, { ...data, productUrl: `${ctx.storefrontUrl}${path}` });
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.REVIEW_APPROVED,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

/** Order editing (G13): customer "order updated" summary (diff + pay link when due). */
export async function enqueueOrderUpdated(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; currency: string; beforeTotal: number; afterTotal: number; changes: string[];
  balance: number; payUrl?: string; reason?: string | null; details?: OrderEmailDetails | null; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = orderUpdated(ctx, data);
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.ORDER_UPDATED,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

/** Order editing (G13): stand-alone pay link for a balance. */
export async function enqueueOrderBalanceDue(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  code: string; currency: string; amountDue: number; payUrl: string; dedupeKey?: string;
}): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = orderBalanceDue(ctx, data);
  const inserted = await enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.ORDER_BALANCE_DUE,
    dedupeKey: data.dedupeKey,
    recipient: to,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
  if (inserted) afterCommit(tx, wakeEmailDelivery);
  return inserted;
}

/** Trial Pro key through the outbox. Canary-only today (see EMAIL_KIND.TRIAL_LICENSE_KEY). */
export async function enqueueTrialLicenseKey(tx: Tx, storeId: string, store: StoreEmailCtx, to: string, data: {
  key: string; days: number; pricingUrl?: string;
}, canary = false): Promise<boolean> {
  const ctx = emailCtx(store);
  const rendered = trialLicenseKey(ctx, { ...data, pricingUrl: data.pricingUrl ?? `${ctx.storefrontUrl}/pricing` });
  return enqueueEmail(tx, storeId, {
    kind: EMAIL_KIND.TRIAL_LICENSE_KEY,
    recipient: to,
    canary,
    payload: { to, from: ctx.fromEmail, subject: rendered.subject, html: rendered.html, text: rendered.text },
  });
}

// ── Inline path (legacy; non-durable) ────────────────────────────────────────

export async function sendOrderConfirmation(store: StoreEmailCtx, to: string, data: {
  code: string; grandTotal: number; currency: string;
  lines: Array<{ name: string; quantity: number; lineTotal: number; backorder?: boolean; shipLabel?: string | null }>;
}): Promise<void> {
  const ctx = emailCtx(store);
  await sendEmail({ to, from: ctx.fromEmail, ...orderConfirmation(ctx, data) }, ctx.storeId);
}

export async function sendShippingNotification(store: StoreEmailCtx, to: string, data: {
  code: string; trackingCode: string | null; carrier: string | null;
}): Promise<void> {
  const ctx = emailCtx(store);
  await sendEmail({ to, from: ctx.fromEmail, ...shippingNotification(ctx, data) }, ctx.storeId);
}

/** Returns the delivery outcome: the invite route refuses (and discards the invite) when the
 *  mail was not delivered, because the accept token is never shown to the inviter (P0). */
export async function sendStaffInvite(store: StoreEmailCtx, to: string, data: {
  acceptUrl: string; role: string; inviterEmail: string;
}): Promise<{ delivered: boolean; reason?: string }> {
  const ctx = emailCtx(store);
  return sendEmail({ to, from: ctx.fromEmail, ...staffInvite(ctx, data) }, ctx.storeId);
}

/** Issue #333: admin password reset link (fire-and-forget at the route; the outcome is logged, never shown). */
export async function sendAdminPasswordReset(store: StoreEmailCtx, to: string, data: { url: string; ttlMinutes: number; passkeys: { label: string; createdAt: Date }[] }): Promise<{ delivered: boolean; reason?: string }> {
  const ctx = emailCtx(store);
  return sendEmail({ to, from: ctx.fromEmail, ...adminPasswordReset(ctx, data) }, ctx.storeId);
}

export async function sendTrialKey(store: StoreEmailCtx, to: string, data: {
  key: string; days: number; pricingUrl?: string;
}): Promise<void> {
  const ctx = emailCtx(store);
  await sendEmail({ to, from: ctx.fromEmail, ...trialLicenseKey(ctx, {
    ...data,
    pricingUrl: data.pricingUrl ?? `${ctx.storefrontUrl}/pricing`,
  }) }, ctx.storeId);
}
