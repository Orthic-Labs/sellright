/**
 * WP3: Stripe provider. Two-phase model — the storefront confirms a
 * PaymentIntent client-side (Stripe.js handles 3DS), then calls `/pay` with the
 * intent id as `token`; the provider VERIFIES the intent server-side rather than
 * charging (never trust client-reported success). Amount/currency/orderCode are
 * re-checked against the SellRight-computed order before settling.
 *
 * No key configured → createPayment/refund fail loudly; the route layer gates on
 * isPaymentMethodEnabled so this only runs when a store has stripe turned on.
 */
import type Stripe from 'stripe';
import { newStripeClient } from './stripe-client.js';
import { env } from '../env.js';
import { withStore, unsafeUnscopedDb } from '../db/client.js';
import { store as storeTable } from '../db/schema-core.js';
import { resolveField } from '../security/settings-resolver.js';
import type { PaymentProvider, CreatePaymentInput, PaymentResult, RefundInput, RefundResult } from './provider.js';

export type StripeMode = 'test' | 'live';

export interface StripeCreds { secretKey?: string; webhookSecret?: string; publishableKey?: string }

/** Resolve the env credential set for a mode. Prefer explicit test/live envs,
 *  but fall back to the legacy single-key vars during migration. */
export function stripeCreds(mode: StripeMode): StripeCreds {
  if (mode === 'live') {
    return {
      secretKey: env.STRIPE_SECRET_KEY_LIVE ?? env.STRIPE_SECRET_KEY,
      webhookSecret: env.STRIPE_WEBHOOK_SECRET_LIVE ?? env.STRIPE_WEBHOOK_SECRET,
      publishableKey: env.STRIPE_PUBLISHABLE_KEY_LIVE ?? env.STRIPE_PUBLISHABLE_KEY,
    };
  }
  return {
    secretKey: env.STRIPE_SECRET_KEY_TEST ?? env.STRIPE_SECRET_KEY,
    webhookSecret: env.STRIPE_WEBHOOK_SECRET_TEST ?? env.STRIPE_WEBHOOK_SECRET,
    publishableKey: env.STRIPE_PUBLISHABLE_KEY_TEST ?? env.STRIPE_PUBLISHABLE_KEY,
  };
}

/** Read the active Stripe mode from a store's config; defaults to 'test'
 *  (fail-safe) until a store explicitly flips to live. */
export function stripeModeFromConfig(config: unknown): StripeMode {
  const m = (config as { stripe?: { mode?: unknown } } | null | undefined)?.stripe?.mode;
  return m === 'live' ? 'live' : 'test';
}

/** A Stripe key embeds its mode (`sk_test_…` / `sk_live_…`, likewise `pk_`/`rk_`).
 *  Guard against a test key sitting in a live slot (or vice-versa) — the legacy
 *  single-key fallback in stripeCreds() means a bare key could otherwise silently
 *  back BOTH modes, so a flip to live could run on a test key (→ Stripe 401). */
function keyMatchesMode(key: string | undefined, mode: StripeMode): boolean {
  if (!key) return false;
  return mode === 'live' ? key.includes('_live_') : key.includes('_test_');
}

// Cache keyed by the resolved secret key (not just mode) so a changed key always
// yields a fresh client. `env` is parsed once at boot so in practice this holds
// one client per mode, but keying by secret is correct even if that changes.
const _clients = new Map<string, Stripe>();

/**
 * WS-A env>db resolution (one-click install plan §1.6): the environment's
 * per-mode credentials (stripeCreds) ALWAYS win — an existing deployment with
 * STRIPE_SECRET_KEY_* set behaves identically, byte for byte, to before this
 * change. Only a field the environment leaves empty is read (decrypted) from
 * the store's `store_secret` row. Self-manages a short-lived, store-scoped
 * transaction (withStore) so every call site — most of which must NOT hold a
 * DB transaction open across the subsequent Stripe network call — stays a
 * simple `await resolveStripeCreds(storeId, mode)` with no tx to thread.
 */
export async function resolveStripeCreds(storeId: string, mode: StripeMode): Promise<StripeCreds> {
  const envCreds = stripeCreds(mode);
  return withStore(storeId, async (tx) => {
    const secretKey = await resolveField(tx, { storeId, provider: 'stripe', mode, field: 'secretKey' }, envCreds.secretKey);
    const webhookSecret = await resolveField(tx, { storeId, provider: 'stripe', mode, field: 'webhookSecret' }, envCreds.webhookSecret);
    const publishableKey = await resolveField(tx, { storeId, provider: 'stripe', mode, field: 'publishableKey' }, envCreds.publishableKey);
    return {
      secretKey: secretKey.value || undefined,
      webhookSecret: webhookSecret.value || undefined,
      publishableKey: publishableKey.value || undefined,
    };
  });
}

/** The store has no usable Stripe key. Distinct from an outage while reading it, which leaves the outcome unknown (#488). */
export class StripeNotConfiguredError extends Error {}

export async function resolveStripeClient(storeId: string, mode: StripeMode): Promise<Stripe> {
  const key = (await resolveStripeCreds(storeId, mode)).secretKey;
  if (!key) throw new StripeNotConfiguredError(`Stripe secret key is not configured for this store (${mode} mode)`);
  let client = _clients.get(key);
  if (!client) { client = newStripeClient(key); _clients.set(key, client); }
  return client;
}

/** True only when this mode has a secret key that is actually a secret key
 *  (`sk_`/`rk_`) AND embeds this mode — so a test key in the live slot, or a
 *  publishable key pasted into the secret slot, reads as NOT configured. */
export async function resolveStripeConfigured(storeId: string, mode: StripeMode): Promise<boolean> {
  return stripeConfiguredFromCreds(await resolveStripeCreds(storeId, mode), mode);
}

export async function resolveStripePublishableForClient(storeId: string, mode: StripeMode): Promise<string | null> {
  return stripePublishableFromCreds(await resolveStripeCreds(storeId, mode), mode);
}

/** resolveStripeConfigured over already-resolved credentials (no DB read). */
export function stripeConfiguredFromCreds(creds: Pick<StripeCreds, 'secretKey'>, mode: StripeMode): boolean {
  const sk = creds.secretKey;
  return !!sk && (sk.startsWith('sk_') || sk.startsWith('rk_')) && keyMatchesMode(sk, mode);
}

/** resolveStripePublishableForClient over already-resolved credentials (no DB read). */
export function stripePublishableFromCreds(creds: Pick<StripeCreds, 'publishableKey'>, mode: StripeMode): string | null {
  const pk = creds.publishableKey;
  return pk && pk.startsWith('pk_') && keyMatchesMode(pk, mode) ? pk : null;
}

/** The storefront's view of one mode — publishable key and the usable gate — from ONE credential resolution (#362):
 *  /v1/shop/config used to resolve (and decrypt) the same credentials three times per request. */
export async function resolveStripeClientConfig(storeId: string, mode: StripeMode): Promise<{ publishableKey: string | null; usable: boolean }> {
  const creds = await resolveStripeCreds(storeId, mode);
  const publishableKey = stripePublishableFromCreds(creds, mode);
  return { publishableKey, usable: stripeConfiguredFromCreds(creds, mode) && !!publishableKey };
}

/** A customer can complete a Stripe payment in this mode: both a valid secret
 *  key (mint + verify) and a matching publishable key (Stripe.js confirm) exist.
 *  This is the single gate the storefront (/shop/config) and the payment-intent
 *  endpoint both use, so they can never disagree. */
export async function resolveStripeUsable(storeId: string, mode: StripeMode): Promise<boolean> {
  return (await resolveStripeClientConfig(storeId, mode)).usable;
}

/** All store ids, for the inbound-webhook signature-matching fallback (below).
 *  The `store` table carries no RLS (registry/ACL, resolved pre-context — see
 *  db/assert-force-rls.ts's EXEMPT set), so this is not an RLS bypass. Kept
 *  out of src/routes/** so the unsafeUnscopedDb lint restriction never applies
 *  here (payment-webhooks.ts imports this function, never the raw client). */
export async function listAllStoreIds(): Promise<string[]> {
  const rows = await unsafeUnscopedDb.select({ id: storeTable.id }).from(storeTable);
  return rows.map((r) => r.id);
}

// constructEvent is pure crypto (no API call), so webhook signature verification
// must NOT depend on the mode's API secret key being present — only the webhook
// secret. A throwaway client is fine for this.
let _webhookVerifier: Stripe | null = null;
export function verifyStripeWebhook(rawBody: string, signature: string, webhookSecret: string): Stripe.Event {
  _webhookVerifier ??= newStripeClient('sk_test_webhook_verify_only');
  return _webhookVerifier.webhooks.constructEvent(rawBody, signature, webhookSecret);
}

/** The minimal PaymentIntent shape the verification reads (keeps verifyIntent SDK-free + unit-testable). */
export interface IntentLike {
  id: string;
  amount: number;
  currency: string;
  status: string;
  metadata?: Record<string, string> | null;
  latest_charge?: unknown;
}

/**
 * PURE server-side verification — the security core. Given the retrieved intent
 * and the SellRight order facts, decide the PaymentResult. Never trusts the
 * client: an intent whose amount/currency/orderCode doesn't match the order is
 * Failed, regardless of what the client claims.
 *
 * SR-03: every outcome carries `metadata.gateway.mode` = the mode the CALLER
 * verified under (input.stripeMode — from store config on /pay, or the webhook
 * signature's verifying secret on the reconcile path). settle.ts persists it
 * onto payment.gateway_mode, so a later refund never has to guess which Stripe
 * account/mode the money actually moved through.
 */
const STRIPE_BRAND: Record<string, string> = { visa: 'Visa', mastercard: 'Mastercard', amex: 'American Express', discover: 'Discover', diners: 'Diners Club', jcb: 'JCB', unionpay: 'UnionPay', cartes_bancaires: 'Cartes Bancaires', eftpos_au: 'eftpos', interac: 'Interac' };

/** #393: brand + last 4 of the card that paid (expanded latest_charge.payment_method_details.card), or null. */
export function stripeCardFacts(latestCharge: unknown): { brand: string; last4: string } | null {
  const card = (latestCharge as { payment_method_details?: { card?: { brand?: unknown; last4?: unknown } } } | null | undefined)?.payment_method_details?.card;
  const last4 = typeof card?.last4 === 'string' && /^\d{4}$/.test(card.last4) ? card.last4 : null;
  const brand = typeof card?.brand === 'string' ? STRIPE_BRAND[card.brand] ?? null : null;
  return last4 && brand ? { brand, last4 } : null;
}

export function verifyIntent(pi: IntentLike, input: CreatePaymentInput): PaymentResult {
  const gateway = input.stripeMode ? { gateway: { mode: input.stripeMode } } : undefined;
  if (pi.amount !== input.amount || pi.currency.toUpperCase() !== input.currency.toUpperCase()) {
    return { state: 'Failed', providerRef: pi.id, errorMessage: 'amount/currency mismatch', metadata: gateway };
  }
  if (pi.metadata?.orderCode !== input.orderCode) {
    return { state: 'Failed', providerRef: pi.id, errorMessage: 'order mismatch', metadata: gateway };
  }
  if (pi.status === 'succeeded') {
    // latest_charge is retrieved expanded (#393) only to read the card's brand + last 4: the payment row keeps the
    // charge id as before, never the charge object (it carries billing details).
    const lc = pi.latest_charge;
    const chargeId = typeof lc === 'string' ? lc : lc && typeof lc === 'object' && typeof (lc as { id?: unknown }).id === 'string' ? (lc as { id: string }).id : null;
    const card = stripeCardFacts(lc);
    return { state: 'Settled', providerRef: pi.id, metadata: { latest_charge: chargeId, ...(card ? { card } : {}), ...gateway } };
  }
  if (pi.status === 'requires_capture') return { state: 'Authorized', providerRef: pi.id, metadata: gateway };
  // D12: async payment methods (automatic_payment_methods is enabled) sit in
  // 'processing' while money may still settle — that is Pending, never
  // Declined. The succeeded/payment_failed webhook (or reconcileStripeOrder)
  // resolves the Pending row later.
  if (pi.status === 'processing') return { state: 'Pending', providerRef: pi.id, errorMessage: null, metadata: gateway };
  return { state: 'Declined', providerRef: pi.id, errorMessage: `status: ${pi.status}`, metadata: gateway };
}

/** Metadata key stamped on provider refunds so inbound webhook events and
 *  operator verification can correlate a Stripe refund to OUR durable
 *  payment_attempt (SR-04). The value is the refund payment_attempt.id — the
 *  same id requestRefund uses as the provider idempotency key. */
export const STRIPE_REFUND_ATTEMPT_KEY = 'sellright_refund_attempt';

export const stripeProvider: PaymentProvider = {
  method: 'stripe',
  requiresRedirect: false,
  async createPayment(input: CreatePaymentInput): Promise<PaymentResult> {
    const intentId = typeof input.token === 'string'
      ? input.token
      : (input.token as { paymentIntentId?: string } | undefined)?.paymentIntentId;
    if (!intentId) return { state: 'Failed', providerRef: null, errorMessage: 'missing paymentIntentId' };
    // No silent default to 'test' — routing live money through the test client (or
    // vice-versa) must fail loudly, not silently mis-charge.
    if (!input.stripeMode) return { state: 'Failed', providerRef: null, errorMessage: 'stripeMode is required for Stripe payments' };
    if (!input.storeId) return { state: 'Failed', providerRef: null, errorMessage: 'storeId is required for Stripe payments' };
    const unknownOutcome = (): PaymentResult => ({ state: 'Pending', providerRef: intentId, errorMessage: 'Stripe payment outcome requires reconciliation', metadata: { gateway: { mode: input.stripeMode } } });
    let pi: Stripe.PaymentIntent;
    try {
      const client = await resolveStripeClient(input.storeId, input.stripeMode);
      pi = await client.paymentIntents.retrieve(intentId, { expand: ['latest_charge'] });
    } catch (e) {
      // #488: this only READS an intent the shopper already confirmed, so an error says nothing about whether the card was
      // charged. Definite failures: Stripe's own answer that the request is invalid (no such intent), and a store with no key,
      // which cannot have created the intent. A timeout, a
      // dropped connection, a 5xx or a key problem is unknown and stays Pending for the webhook or reconcile to resolve.
      if (e instanceof StripeNotConfiguredError || (e as { type?: unknown } | null)?.type === 'StripeInvalidRequestError') {
        return { state: 'Failed', providerRef: intentId, errorMessage: e instanceof Error ? e.message : 'retrieve failed' };
      }
      return unknownOutcome();
    }
    // An answer that is not a readable intent for this id (an error body the SDK let through, a truncated object) proves
    // neither payment nor failure.
    const got = pi as Partial<IntentLike> | null | undefined;
    if (got?.id !== intentId || typeof got.amount !== 'number' || !got.currency || !got.status) return unknownOutcome();
    return verifyIntent(pi as unknown as IntentLike, input);
  },
  async refundPayment(input: RefundInput): Promise<RefundResult> {
    if (!input.providerRef) return { state: 'Failed', providerRef: null, errorMessage: 'no payment_intent to refund' };
    if (!input.stripeMode) return { state: 'Failed', providerRef: null, errorMessage: 'stripeMode is required for Stripe refunds' };
    if (!input.storeId) return { state: 'Failed', providerRef: null, errorMessage: 'storeId is required for Stripe refunds' };
    try {
      // Idempotency key: a retry of the SAME logical refund (admin double-click,
      // or a retry after a transient network failure) reuses the key, so Stripe
      // returns the SAME re_... instead of issuing a second refund. Callers derive
      // the key from stable identifiers (order id / return request id + amount) —
      // see admin-orders.ts.
      const opts = input.idempotencyKey ? { idempotencyKey: input.idempotencyKey } : undefined;
      const client = await resolveStripeClient(input.storeId, input.stripeMode);
      const r = await client.refunds.create({
        payment_intent: input.providerRef, amount: input.amount,
        // SR-04: stamp the durable refund-attempt id onto the provider refund
        // itself. If our response is lost before refund.provider_ref is
        // persisted, the inbound refund.* webhook still carries this metadata
        // and can bind the outcome to the SAME attempt instead of recording a
        // second (duplicate) refund row.
        ...(input.idempotencyKey ? { metadata: { [STRIPE_REFUND_ATTEMPT_KEY]: input.idempotencyKey } } : {}),
      }, opts);
      // D11: 'requires_action' is still in flight (the refund can yet succeed);
      // mapping it to Failed would free the reservation and allow an over-refund.
      const state: RefundResult['state'] = stripeRefundState(r.status ?? '');
      return { state, providerRef: r.id, errorMessage: state === 'Failed' ? `refund status: ${r.status}` : null };
    } catch (e) {
      return { state: 'Pending', providerRef: null, errorMessage: 'Stripe refund outcome requires reconciliation' };
    }
  },
};

/** Stripe refund status → our refund state. Only an explicit failure/cancel is
 *  Failed; succeeded is Settled; everything else (pending, requires_action,
 *  unknown future statuses) stays Pending for reconciliation (D11). */
export function stripeRefundState(status: string): 'Settled' | 'Pending' | 'Failed' {
  if (status === 'succeeded') return 'Settled';
  if (status === 'failed' || status === 'canceled') return 'Failed';
  return 'Pending';
}

/** Read-only provider truth for one PaymentIntent (settlement fallback, D1). */
export async function retrieveStripeIntent(storeId: string, mode: StripeMode, intentId: string): Promise<IntentLike & { last_payment_error?: { message?: string | null } | null }> {
  const client = await resolveStripeClient(storeId, mode);
  return (await client.paymentIntents.retrieve(intentId, { expand: ['latest_charge'] })) as unknown as IntentLike & { last_payment_error?: { message?: string | null } | null };
}

/** Discovery for PaymentIntents we never tracked (minted before intent
 *  tracking existed, or the attempt insert failed after Stripe created the
 *  PI): Stripe Search on the metadata every SellRight PI carries. Search is
 *  eventually consistent (~1 min), which the stale TTL comfortably covers.
 *  Only PIs whose metadata binds BOTH this order code and this store are
 *  returned. Throws on any Stripe error — callers must treat that as
 *  unresolved, never as "no payment". */
export async function searchStripeIntentsForOrder(storeId: string, mode: StripeMode, orderCode: string): Promise<IntentLike[]> {
  const client = await resolveStripeClient(storeId, mode);
  const q = (v: string) => v.replace(/\\/g, '\\\\').replace(/'/g, "\\'");
  const out: IntentLike[] = [];
  let page: string | undefined;
  for (let i = 0; i < 5; i++) {
    const res = await client.paymentIntents.search({ query: `metadata['orderCode']:'${q(orderCode)}'`, limit: 100, ...(page ? { page } : {}) });
    for (const pi of res.data) {
      if (pi.metadata?.orderCode === orderCode && pi.metadata?.storeId === storeId) out.push(pi as unknown as IntentLike);
    }
    if (!res.has_more || !res.next_page) break;
    page = res.next_page;
  }
  return out;
}

/** Cancel an abandoned PaymentIntent at Stripe (stale sweeper, D5). Returns the
 *  PI as Stripe reports it after the call; a PI that can no longer be cancelled
 *  (e.g. it just succeeded) is re-retrieved instead of throwing. */
export async function cancelStripeIntent(storeId: string, mode: StripeMode, intentId: string): Promise<IntentLike> {
  const client = await resolveStripeClient(storeId, mode);
  try {
    return (await client.paymentIntents.cancel(intentId, {}, { idempotencyKey: `pi-cancel:${intentId}` })) as unknown as IntentLike;
  } catch {
    return (await client.paymentIntents.retrieve(intentId, { expand: ['latest_charge'] })) as unknown as IntentLike;
  }
}

export interface StripeRefundLike {
  id: string;
  amount: number;
  status: string;
  metadata?: Record<string, string> | null;
  payment_intent?: string | { id?: string } | null;
}

/** Read-only provider truth for refund reconciliation (SR-04): list the Stripe
 *  refunds attached to a PaymentIntent. Used by verifyGatewayAttempt's refund
 *  branch to resolve an attempt whose provider response was lost before
 *  refund.provider_ref was persisted. */
export async function listStripeRefunds(storeId: string, mode: StripeMode, paymentIntentId: string): Promise<StripeRefundLike[]> {
  const client = await resolveStripeClient(storeId, mode);
  const list = await client.refunds.list({ payment_intent: paymentIntentId, limit: 100 });
  return list.data.map((r) => ({
    id: r.id,
    amount: r.amount,
    status: r.status ?? '',
    metadata: (r.metadata ?? null) as Record<string, string> | null,
    payment_intent: r.payment_intent as StripeRefundLike['payment_intent'],
  }));
}

/**
 * Mint a PaymentIntent for an order, server-side. Amount comes from the order
 * row (never the client); orderCode + storeId go in metadata so the inbound
 * webhook and verifyIntent can bind the intent back to exactly this order.
 */
export async function createPaymentIntent(opts: { orderCode: string; storeId: string; amount: number; currency: string; mode: StripeMode; idempotencyKey?: string }): Promise<{ clientSecret: string; intentId: string }> {
  // Idempotent on the order: Stripe returns the SAME PaymentIntent (same
  // client_secret) for a repeated `idempotencyKey` within 24h, so a double-click
  // / retry of /payment-intent reuses the order's open PI instead of minting a
  // duplicate. The key is keyed on the order id by the caller.
  const client = await resolveStripeClient(opts.storeId, opts.mode);
  const pi = await client.paymentIntents.create({
    amount: opts.amount,
    currency: opts.currency.toLowerCase(),
    // mintKey: the mint-loop key (PAYMENT-TIMING §4.2). Lets the orphan sweep match a pre-mint row to its PI.
    metadata: { orderCode: opts.orderCode, storeId: opts.storeId, ...(opts.idempotencyKey ? { mintKey: opts.idempotencyKey } : {}) },
    automatic_payment_methods: { enabled: true },
  }, opts.idempotencyKey ? { idempotencyKey: opts.idempotencyKey } : undefined);
  return { clientSecret: pi.client_secret ?? '', intentId: pi.id };
}

/**
 * Create a Stripe Checkout Session in `subscription` mode for a recurring plan.
 * The metadata ({storeId, orderCode, customerId?}) is set BOTH on the session
 * (so `checkout.session.completed` can resolve our backing order + tenant) AND
 * on `subscription_data.metadata` — Stripe copies the latter onto every
 * invoice's `subscription_details.metadata`, a bonus path for invoice events.
 * The primary tenant anchor is still OUR subscription row (see
 * resolveStoreIdForSubscriptionEvent), so the implementation does not DEPEND on
 * that propagation.
 */
export async function createSubscriptionCheckout(storeId: string, mode: StripeMode, args: {
  priceId: string; successUrl: string; cancelUrl: string;
  customerEmail?: string; metadata: Record<string, string>; // {storeId, orderCode, customerId?}
  idempotencyKey?: string;
}): Promise<{ url: string; sessionId: string }> {
  const stripe = await resolveStripeClient(storeId, mode);
  const session = await stripe.checkout.sessions.create({
    mode: 'subscription',
    line_items: [{ price: args.priceId, quantity: 1 }],
    success_url: args.successUrl,
    cancel_url: args.cancelUrl,
    customer_email: args.customerEmail,
    subscription_data: { metadata: args.metadata },
    metadata: args.metadata,
  }, args.idempotencyKey ? { idempotencyKey: args.idempotencyKey } : undefined);
  if (!session.url) throw new Error('stripe did not return a checkout url');
  return { url: session.url, sessionId: session.id };
}

/** Open a Stripe Customer Portal session for self-serve cancel / card update. */
export async function createBillingPortal(storeId: string, mode: StripeMode, args: { customerId: string; returnUrl: string }): Promise<string> {
  const stripe = await resolveStripeClient(storeId, mode);
  const ps = await stripe.billingPortal.sessions.create({ customer: args.customerId, return_url: args.returnUrl });
  return ps.url;
}
