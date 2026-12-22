import { createHash, randomBytes, randomUUID } from 'node:crypto';
import { withOrderNumber } from '../orders/order-number.js';
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, asc, count, eq, gte, inArray, isNull, lte, or, sql } from 'drizzle-orm';
import { withStore, type Tx } from '../db/client.js';
import { hasPgCode, LockSetUnstable, withLockedSet, type LockSubject } from '../db/locks.js';
import { resolveStoreFromCtx } from './store-context.js';
import * as s from '../db/schema.js';
import { type OrderTotals } from '../money/totals.js';
import { resolvePromotionStack } from '../money/promotion-resolver.js';
import { calculatePromotionStack, canonicalCouponCodes, PromotionStackError, type StackInput } from '../money/promotion-stack.js';
import { buildOrderPricingSnapshot } from '../money/pricing-snapshot.js';
import { reserve as reserveAccountCredit } from '../account-credit/service.js';
import { AccountCreditError } from '../account-credit/types.js';
import { couponItemsFromFacts, loadCouponMatchContext } from '../money/coupon-context.js';
import { resolveTaxRate } from '../money/tax.js';
import { selectUnitPrice, variantPriceRuleFromConfig } from '../money/pricing.js';
import { applyGiftCard } from '../money/gift-card.js';
import { earnableCents, loyaltySettingsFromConfig, multiplierBonusPoints, planRedemption, pointsEarned, type RedeemRejection } from '../money/loyalty.js';
import { customerOwnsOrder } from '../auth/order-access.js';
import { lockedAvailable, orderLoyaltySnapshot, reserveRedemption, type OrderLoyaltySnapshot } from '../loyalty/ledger.js';
import { emitEvent } from '../webhooks/emit.js';
import { paidOrderEffects, recordSettlementOperation, type PaymentInsert } from '../payments/settlement/record.js';
import { customerToken, resolveCustomer } from '../auth/session.js';
import { normalizeEmail } from '../auth/email.js';
import { normalizeBackorderLabel } from '../orders/availability.js';
import { reserveStock, StockReservationError, validateReservableItems } from '../orders/stock-reservation.js';
import { onStockChanged } from '../manifest/stock-hook.js';
import { isMethodEligible, shippingRate, ShippingUnavailableError } from '../shipping/calculator.js';
import { enabledShippingMethods } from '../shipping/methods.js';
import { checkoutIpRetryAfter, clientIp, loginRetryAfter } from '../auth/rate-limit.js';
import { legalReceiptForOrder, type OrderLegalReceipt } from '../legal/acceptance.js';
import { legalManifestForApp } from '../legal/manifests.js';
import { isStorePublished } from '../store-publish.js';
import { normalizeAttribution, OrderAttributionIn } from '../orders/attribution.js';
import { adMatchFor, OrderTrackingIn } from '../orders/ad-match.js';
import { cartResponse, priceCart, promotionStackErrorJson, CartOut, EstimateOut, CouponCodeIn, CouponCodesIn, type PricedCart } from './cart.js';
import { CartTooLargeError, MAX_LINE_QUANTITY, boundedCartItems, cartTooLargeFields } from '../cart/bounds.js';
import { apiErrorSchema, errJson } from '../lib/api-error.js';
import { checkPlacement, hasCheckoutOrderPolicy, hasCheckoutReplayPolicy, parseCheckoutExtensions, runCheckoutEligibility, runCheckoutReplayAllowed, runLegacyCheckoutFingerprints, runOnCheckoutOrder } from '../payments/policy/host.js';
import { PaymentPolicyRefusalError, PaymentPolicyUnavailableError, PaymentPolicyVetoError } from '../payments/policy/registry.js';
import { addressErrors, firstAddressError } from '../checkout/address-check.js';
import { shippingPhoneRequired, PHONE_REQUIRED_MESSAGE } from '../checkout/phone-policy.js';
import { ReservationConflict } from '../payments/reservation.js';
import type { CheckoutFingerprintBasis, CheckoutRefusal, CheckoutReplayOrigin, PolicyCustomer, PolicyOrder, PolicyVeto } from '../payments/policy/types.js';

/**
 * Canonical address shape for the order snapshot — matches the `address` table
 * (line1/line2/country), so the snapshot and the saved-address book agree.
 * Accepts either the canonical keys OR the storefront's Vendure-ish ones
 * (streetLine1/countryCode) and maps to canonical. Unknown extras are dropped.
 */
function normalizeAddress(a: Record<string, unknown> | null | undefined): Record<string, unknown> | null {
  if (!a) return null;
  // Trimmed, and blank means absent (#407): "  José " is stored as "José", and "" as null.
  const g = (k: string) => (a[k] != null && String(a[k]).trim() ? String(a[k]).trim() : null);
  return {
    fullName: g('fullName') ?? ([g('firstName'), g('lastName')].filter(Boolean).join(' ') || null),
    line1: g('line1') ?? g('streetLine1'),
    line2: g('line2') ?? g('streetLine2'),
    city: g('city'),
    province: g('province') ?? g('state'),
    postalCode: g('postalCode') ?? g('postal_code') ?? g('zip'),
    country: g('country') ?? g('countryCode'),
    phone: g('phone') ?? g('phoneNumber'),
  };
}

/** A points redemption the server refuses; thrown so the checkout txn (and
 *  its stock reservation) rolls back. */
/** #446: the reservation marked a line backorder that the shopper was not shown as shipping later. */
class BackorderChangedError extends Error {
  constructor(public skus: string[]) { super(`shipping time changed: ${skus.join(', ')}`); }
}
class LoyaltyRedeemError extends Error {
  constructor(readonly reason: RedeemRejection) { super(reason); }
}

class CreditPaymentUnavailableError extends Error {
  constructor(readonly quote: PricedCart) { super('This credit order needs a payable shipping or tax balance'); }
}

class QuoteChangedError extends Error {
  constructor(readonly quote: PricedCart, readonly revision?: number) { super('Quote changed'); }
}

/**
 * CART-01: stable fingerprint of the semantic checkout payload, persisted on
 * the order (metadata.checkoutFingerprint) so an Idempotency-Key replay can be
 * validated — the same key with a CHANGED payload is a 409 conflict, not a
 * silent replay of an order the client didn't mean to resubmit.
 *
 * Canonicalized: items are sorted (a retry may serialize a differently-ordered
 * local cart) and addresses go through normalizeAddress (drops unknown extras,
 * unifies key aliases). Client `items` are EXCLUDED when cartToken is present
 * — with a server cart the items are derived from the cart itself (never the
 * client list), so a retry carrying a stale local list still replays.
 */
/** Canonicalize a client JSON claim for fingerprinting: object keys sorted
 *  recursively so a semantically-identical resubmission hashes the same even
 *  if the client serialized keys in a different order. */
function stableJson(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(stableJson);
  if (value && typeof value === 'object') {
    return Object.fromEntries(
      Object.entries(value as Record<string, unknown>)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([k, v]) => [k, stableJson(v)]),
    );
  }
  return value ?? null;
}

type FingerprintBody = {
  items: Array<{ sku: string; quantity: number }>;
  cartToken?: string;
  couponCode?: string;
  couponCodes?: string[]; acceptedQuoteHash?: string;
  giftCardCode?: string;
  redeemPoints?: number;
  shippingMethodCode?: string;
  email?: string;
  shippingAddress?: Record<string, unknown>;
  billingAddress?: Record<string, unknown>;
  legalAcceptance?: Record<string, unknown>;
};

/** The canonical request a fingerprint hashes (everything but policy extensions). Key order is the hashed order. */
function fingerprintBasis(body: FingerprintBody): CheckoutFingerprintBasis {
  const items = body.cartToken
    ? null
    : [...body.items]
        .map((i) => ({ sku: i.sku, quantity: i.quantity }))
        .sort((a, b) => a.sku.localeCompare(b.sku) || a.quantity - b.quantity);
  return {
    v: 1,
    cartToken: body.cartToken ?? null,
    items,
    couponCode: body.couponCode ?? null,
    ...(body.couponCodes !== undefined ? { couponCodes: body.couponCodes } : {}),
    ...(body.acceptedQuoteHash !== undefined ? { acceptedQuoteHash: body.acceptedQuoteHash } : {}),
    giftCardCode: body.giftCardCode ?? null,
    // Only present when set, so fingerprints of pre-loyalty payloads (and
    // their Idempotency-Key replays) are byte-identical to before.
    ...(body.redeemPoints ? { redeemPoints: body.redeemPoints } : {}),
    shippingMethodCode: body.shippingMethodCode ?? null,
    email: body.email ? normalizeEmail(body.email) : null,
    shippingAddress: normalizeAddress(body.shippingAddress),
    billingAddress: normalizeAddress(body.billingAddress),
    // The legal-acceptance claim is part of the semantic payload: a replayed
    // key carrying a DIFFERENT acceptance is a payload mismatch (409), never a
    // silent re-verification skip.
    legalAcceptance: stableJson(body.legalAcceptance),
  };
}

function checkoutFingerprint(basis: CheckoutFingerprintBasis, extensions?: Record<string, unknown>): string {
  return createHash('sha256').update(JSON.stringify({
    ...basis,
    // Policy-declared extension blocks (validated by parseCheckoutExtensions); absent = byte-identical fingerprint.
    ...(extensions && Object.keys(extensions).length ? { extensions: stableJson(extensions) } : {}),
  })).digest('hex');
}

/** Does this stored order satisfy a replay of `fingerprint`? A stored
 *  fingerprint always validates; orders predating fingerprinting have none
 *  and replay as before (scoped legacy compatibility — the window where an
 *  old key could be replayed with a mutated payload is bounded by the fact
 *  that keys were already treated as single-use). */
export function fingerprintMatches(orderMetadata: unknown, fingerprint: string, legacyCandidates: readonly string[] = []): boolean {
  const stored = (orderMetadata as { checkoutFingerprint?: unknown } | null)?.checkoutFingerprint;
  // A legacy candidate (policy-supplied, D9) is accepted only by exact equality with THIS order's stored fingerprint.
  return typeof stored !== 'string' || stored === fingerprint || legacyCandidates.includes(stored);
}

/** Uniform replay payload for "this checkout already produced an order" —
 *  used by both the Idempotency-Key replay and the converted-cart recovery
 *  paths so retries always describe the same order. giftCardApplied is
 *  re-derived from the settled gift_card tender rows so the replay matches
 *  the original response. */
async function orderReplayResult(
  tx: Tx,
  o: { id: string; code: string; state: string; grandTotal: number; discountTotal: number; receiptToken: string | null; metadata?: unknown },
) {
  const r = await tx.execute(sql`SELECT coalesce(sum(amount), 0)::int AS applied FROM payment WHERE order_id = ${o.id} AND method = 'gift_card' AND state = 'Settled'`);
  const giftCardApplied = Number((r.rows[0] as { applied: number } | undefined)?.applied ?? 0);
  const loyalty = orderLoyaltySnapshot(o.metadata);
  return {
    code: o.code, state: o.state, grandTotal: o.grandTotal, discountTotal: o.discountTotal,
    couponApplied: o.discountTotal - (loyalty?.pointsDiscount ?? 0) > 0, giftCardApplied, replay: true as const, receiptToken: o.receiptToken ?? '',
    pointsRedeemed: loyalty?.redeemPoints ?? 0, pointsDiscount: loyalty?.pointsDiscount ?? 0,
  };
}

/** The session customer as a policy sees it (null for a guest checkout). */
async function policyCustomerOf(tx: Tx, token: string | null): Promise<PolicyCustomer | null> {
  if (!token) return null;
  const c = await resolveCustomer(tx, token);
  return c ? { id: c.id, email: c.email ?? '', emailVerified: c.emailVerified } : null;
}

type PolicyReplayOrder = { id: string; code: string; state: string; grandTotal: number; customerId: string | null; metadata: unknown };
const policyOrderOf = (st: { id: string; currency: string }, o: PolicyReplayOrder): PolicyOrder =>
  ({ id: o.id, storeId: st.id, code: o.code, state: o.state, currency: st.currency, grandTotal: o.grandTotal, customerId: o.customerId, metadata: o.metadata });

/** Replay gate for the three idempotency replay sites: the stored order is returned only if every policy allows it. */
function replayAllowed(
  tx: Tx,
  st: { id: string; currency: string },
  o: PolicyReplayOrder,
  extensions: Record<string, unknown>,
  token: string | null,
  origin: CheckoutReplayOrigin,
  held: import('../db/locks.js').HeldLocks,
): Promise<true | CheckoutRefusal> {
  return policyCustomerOf(tx, token).then((customer) => runCheckoutReplayAllowed(tx, {
    existingOrder: policyOrderOf(st, o), extensions, customer, origin, held,
  }));
}

/**
 * A replay of an Idempotency-Key must carry the stored order's fingerprint. A policy may also offer a legacy
 * candidate (D9); it is consulted only when the normal fingerprint does not match, only after replayAllowed returned
 * true, and is accepted only by equality with this order's own stored fingerprint. Nothing is rewritten.
 */
async function replayFingerprintOk(
  tx: Tx,
  st: { id: string; currency: string },
  o: PolicyReplayOrder,
  fingerprint: string,
  request: CheckoutFingerprintBasis,
  extensions: Record<string, unknown>,
  token: string | null,
  origin: 'idempotency_key' | 'unique_violation',
  held: import('../db/locks.js').HeldLocks,
): Promise<boolean> {
  if (fingerprintMatches(o.metadata, fingerprint)) return true;
  const customer = await policyCustomerOf(tx, token);
  const candidates = await runLegacyCheckoutFingerprints(tx, { existingOrder: policyOrderOf(st, o), extensions, customer, origin, request, held });
  return fingerprintMatches(o.metadata, fingerprint, candidates);
}

type ReplaySource = { idemKey: string; origin: 'idempotency_key' | 'unique_violation' } | 'cart';

const CheckoutOut = z.object({ code: z.string(), state: z.string(), grandTotal: z.number().int(), discountTotal: z.number().int(), currency: z.string(), couponApplied: z.boolean(), giftCardApplied: z.number().int(), receiptToken: z.string(), pointsRedeemed: z.number().int(), pointsDiscount: z.number().int() });

export const checkout = new OpenAPIHono();

/** A policy refusal on the wire: its own status, code and message, `extra` as top-level siblings of `error`, and no synthetic `state`. */
function refusalJson(c: import('hono').Context, r: CheckoutRefusal) {
  const extra = r.extra as Record<string, unknown> | undefined;
  return r.status === 422 ? errJson(c, 422, r.code, r.message, { extra }) : errJson(c, 409, r.code, r.message, { extra });
}

// POST /v1/shop/checkout — create an order from a cart (PendingPayment).
// Re-prices server-side, RE-VALIDATES the coupon server-side (never trusts the
// client), allocates stock atomically (no oversell), persists order + snapshot
// lines + promotion linkage/usage. Payment is a separate step on the order.
checkout.openapi(
  createRoute({
    method: 'post',
    path: '/v1/shop/checkout',
    summary: 'Create an order from a cart',
    request: {
      headers: z.object({ 'idempotency-key': z.string().min(1).max(200).optional() }),
      body: {
        required: true, // without it a request with no body skips validation (#502)
        content: {
          'application/json': {
            schema: z.object({
              items: z.array(z.object({ sku: z.string(), quantity: z.number().int().min(1).max(MAX_LINE_QUANTITY) })).min(1).max(200),
              // Server-authoritative shipping. The legacy numeric `shipping`
              // field remains accepted for client compatibility but is ignored:
              // physical carts require a configured method; non-physical carts
              // are always zero-shipping.
              shippingMethodCode: z.string().optional(),
              shipping: z.number().int().min(0).default(0),
              couponCode: CouponCodeIn.optional(),
              couponCodes: CouponCodesIn.optional(), acceptedQuoteHash: z.string().regex(/^[0-9a-f]{64}$/).optional(),
              giftCardCode: z.string().optional(), // applied as a tender against the order total
              // Loyalty points to spend (signed-in customers only). A DISCOUNT
              // applied before tax, re-validated under a per-customer lock
              // here — never trusted from the client. Rejections are a 409
              // (reason) rather than a silent full-price order.
              redeemPoints: z.number().int().min(1).max(1_000_000_000).optional(),
              cartToken: z.string().optional(), // when set, the cart is marked converted on success
              // CART-03: REQUIRED optimistic-concurrency check against
              // cart.revision whenever cartToken is present — the cart
              // conversion is a non-append mutation (see mutationBlocker's
              // contract note in cart.ts). Missing → 409 'revision_required';
              // mismatched → 409 'stale' + the current cart snapshot instead
              // of converting a cart the client no longer recognizes.
              expectedRevision: z.number().int().optional(),

              email: z.string().email().optional(),
              shippingAddress: z.record(z.string(), z.unknown()).optional(),
              billingAddress: z.record(z.string(), z.unknown()).optional(),
              // Legal acceptance claim — required only when the cart contains
              // a licensed product whose appKey has a manifest configured under
              // store.config.legalManifests; verified server-side, never trusted.
              legalAcceptance: z.record(z.string(), z.unknown()).optional(),
              // Payment-policy extension blocks, keyed by policy id (X-57). Each block is validated by its policy's
              // checkoutExtensions schema; an unknown key or an invalid block is a 400. Absent for standalone SellRight.
              extensions: z.record(z.string(), z.unknown()).optional(),
              // Landing attribution (UTM + oppref) captured by the storefront; stored as metadata.attribution and never part
              // of the idempotency fingerprint. See orders/attribution.ts.
              attribution: OrderAttributionIn.optional(),
              // #446: SKUs the shopper was shown as shipping later (from the pre-submit live cart read). Absent = older storefront,
              // no acknowledgement check. Never part of the idempotency fingerprint.
              backorderSkus: z.array(z.string()).max(200).optional(),
              // #375: ad match keys (pixel __obref, first-party visitor id), stored as metadata.adMatch with the client IP
              // address and user agent; never part of the idempotency fingerprint. See orders/ad-match.ts.
              tracking: OrderTrackingIn.optional(),
            }),
          },
        },
      },
    },
    responses: {
      200: {
        description: 'Order created',
        content: { 'application/json': { schema: CheckoutOut } },
      },
      400: { description: 'Malformed checkout request body or Idempotency-Key header, or an invalid address (INVALID_ADDRESS, with one message per field in `fields`)', content: { 'application/json': { schema: apiErrorSchema().extend({ fields: z.record(z.string(), z.string()).optional() }) } } },
      409: { description: 'Out of stock / shipping unavailable / idempotency-payload or stale-cart conflict', content: { 'application/json': { schema: apiErrorSchema().extend({ code: z.string().optional(), skus: z.array(z.string()).optional(), reason: z.string().optional(), revision: z.number().int().optional(), cart: CartOut.optional(), quote: EstimateOut.optional(), quoteHash: z.string().optional() }) } } },
      422: { description: 'Required legal acceptance is missing or invalid', content: { 'application/json': { schema: apiErrorSchema() } } },
      429: { description: 'Rate limited', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const body = c.req.valid('json');
    const idemKey = c.req.header('idempotency-key') || null;
    const token = customerToken(c);
    // Bound identity-lookup work first, while allowing distinct customers on
    // a shared NAT their own fine budget. Neither key trusts raw credentials.
    const ip = clientIp(c);
    const ipRetry = await checkoutIpRetryAfter(ip, st.id);
    if (ipRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many checkouts — try again in ${ipRetry}s`);
    // Close this scoped transaction before the rate backend borrows a pool
    // client. The order transaction still resolves the session again below,
    // so revocation/expiry & customer benefits keep their original checks.
    const checkoutCustomerId = token
      ? await withStore(st.id, async (tx) => (await resolveCustomer(tx, token))?.id ?? null)
      : null;
    const checkoutBucket = `checkout:${st.id}:${checkoutCustomerId ?? 'guest'}`;
    const checkoutRetry = await loginRetryAfter(ip, checkoutBucket);
    if (checkoutRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many checkouts — try again in ${checkoutRetry}s`);

    const extensions = parseCheckoutExtensions(body.extensions);
    if (!extensions.ok) return errJson(c, 400, 'INVALID_CHECKOUT_REQUEST', 'Invalid checkout request', { param: 'extensions' });
    // #407: the storefront's address rules, enforced here too; one message per bad field.
    const shipTo = normalizeAddress(body.shippingAddress);
    let badAddress = addressErrors({ shippingAddress: shipTo, billingAddress: normalizeAddress(body.billingAddress) });
    // #451: a store may require a phone on orders shipped abroad. A location-only address (no street) is a quote, not an order.
    if (shipTo?.line1 && !shipTo.phone && !badAddress?.['shippingAddress.phone'] && shippingPhoneRequired(st.config, shipTo.country)) {
      badAddress = { ...(badAddress ?? {}), 'shippingAddress.phone': PHONE_REQUIRED_MESSAGE };
    }
    if (badAddress) {
      const first = firstAddressError(badAddress);
      return errJson(c, 400, 'INVALID_ADDRESS', first.message, { param: first.param, extra: { fields: badAddress } });
    }
    const basis = fingerprintBasis(body);
    const fingerprint = checkoutFingerprint(basis, extensions.value);
    // The request's discount/tender intent as sent, for policies (applied or not).
    const intent = { couponCode: body.couponCode, giftCardCode: body.giftCardCode, redeemPoints: body.redeemPoints };

    type Result = { cartTooLarge: CartTooLargeError } | { pricingError: PromotionStackError } | { creditPaymentUnavailable: PricedCart } | { quoteChanged: PricedCart; revision?: number } | { blocked: string[] } | { backorderChanged: string[] } | { shippingError: string } | { cartError: string } | { legalError: string } | { loyaltyError: RedeemRejection } | { policyVeto: PolicyVeto } | { policyRefusal: CheckoutRefusal } | { policyUnavailable: true } | { replayRefused: CheckoutRefusal } | { reservationConflict: true } | { replayOf: { orderId: string; source: ReplaySource } } | { cartConflict: { code: 'stale' | 'revision_required'; snapshot: z.infer<typeof CartOut> } } | { fingerprintConflict: true } | { lockRetry: true } | { code: string; state: string; grandTotal: number; discountTotal: number; couponApplied: boolean; replay?: boolean; giftCardApplied?: number; receiptToken: string; pointsRedeemed?: number; pointsDiscount?: number };
    // What a thrown refusal answers, for the attempt and for a replay alike (#502). An error it does not know is rethrown.
    const refusalFor = (e: unknown): Exclude<Result, { replayOf: unknown }> => {
      if (e instanceof CartTooLargeError) return { cartTooLarge: e };
      if (e instanceof CreditPaymentUnavailableError) return { creditPaymentUnavailable: e.quote };
      if (e instanceof PromotionStackError) return { pricingError: e };
      if (e instanceof QuoteChangedError) return { quoteChanged: e.quote, revision: e.revision };
      if (e instanceof LockSetUnstable) return { lockRetry: true };
      if (e instanceof StockReservationError) return { blocked: e.skus };
      if (e instanceof BackorderChangedError) return { backorderChanged: e.skus };
      if (e instanceof ShippingUnavailableError) return { shippingError: e.reason };
      if (e instanceof LoyaltyRedeemError) return { loyaltyError: e.reason };
      // PAYMENT-TIMING §3.6: a placement veto rolled the whole checkout back; the request is refused, statelessly.
      if (e instanceof PaymentPolicyVetoError) return { policyVeto: e.veto };
      if (e instanceof PaymentPolicyRefusalError) return { policyRefusal: e.refusal };
      if (e instanceof PaymentPolicyUnavailableError) return { policyUnavailable: true };
      // PAYMENT-TIMING §3.3 R1: the reservation is held by another live order, or released for this one.
      if (e instanceof ReservationConflict) return { reservationConflict: true };
      throw e;
    };
    // A replay is decided under the STORED order's own lock set (order, licences, reservations — L2/L3/L4), never
    // under the attempt's set, which covers only the rolled-back attempt's new order id. The set is taken in a fresh
    // transaction, so the global lock order holds; the order is reread under the locks before the policy hook runs.
    const replayUnderOrderLock = (orderId: string, source: ReplaySource): Promise<Exclude<Result, { replayOf: unknown }> | null> =>
      withLockedSet(st.id, [{ kind: 'checkout' }, { kind: 'order', orderId }], async (tx, held) => {
        const [o] = await tx
          .select({ id: s.order.id, code: s.order.code, state: s.order.state, grandTotal: s.order.grandTotal, discountTotal: s.order.discountTotal, receiptToken: s.order.receiptToken, metadata: s.order.metadata, customerId: s.order.customerId })
          .from(s.order)
          .where(source === 'cart'
            ? and(eq(s.order.id, orderId), isNull(s.order.deletedAt))
            : and(eq(s.order.id, orderId), eq(s.order.idempotencyKey, source.idemKey)))
          .limit(1);
        if (!o) return null;
        // The policy decides first (who may replay this order), then the key's fingerprint: a caller the policy
        // refuses learns nothing about whether the body matched. With no policy this order is unobservable.
        const allowed = await replayAllowed(tx, st, o, extensions.value, token, source === 'cart' ? 'converted_cart' : source.origin, held);
        if (allowed !== true) return { replayRefused: allowed };
        if (source !== 'cart' && !await replayFingerprintOk(tx, st, o, fingerprint, basis, extensions.value, token, source.origin, held)) return { fingerprintConflict: true as const };
        return orderReplayResult(tx, o);
      }).catch(refusalFor);
    // Zero-cache stock rule: set true only by a reserveStockOrThrow call whose
    // surrounding transaction actually reaches COMMIT. Every path below that
    // aborts the transaction (idempotency replay via unique-violation,
    // StockReservationError, ShippingUnavailableError, or any other rethrow)
    // resets it to false in the .catch — a rolled-back reservation never
    // happened and must never trigger a manifest regeneration.
    let stockChanged = false;
    // STOREKIT §5.8 #7 / PAYMENT-TIMING §3.5: the whole checkout transaction runs under the
    // {checkout} set (no licence subject in the standalone engine; the fork's policies extend
    // the plan). When points are redeemed, the session customer's loyalty set joins the plan
    // (N3-1) so its orders are locked (L3) before lockedAvailable takes the loyalty advisory.
    // The customer is peeked unlocked; a different customer under the lock fails closed below.
    const peekedCustomerId = body.redeemPoints && token
      ? await withStore(st.id, async (tx) => (await resolveCustomer(tx, token))?.id ?? null)
      : null;
    // The order this request creates is named up front, so its set (PAYMENT-TIMING §3.5) is held before any
    // row is written: the inline Paid transition and its licence issue then pass through the request's set.
    const newOrderId = randomUUID();
    const subjects: LockSubject[] = [
      { kind: 'checkout' },
      { kind: 'order', orderId: newOrderId },
      ...(peekedCustomerId ? [{ kind: 'loyalty' as const, customerId: peekedCustomerId }] : []),
    ];
    const attempt = await withLockedSet(st.id, subjects, async (tx, held): Promise<Result> => {
      // Idempotency: same key -> the same order (also guarded by a unique index),
      // bound to the request fingerprint — a reused key with a different payload
      // is a conflict, not a replay of an order the client didn't resubmit.
      if (idemKey) {
        const [existing] = await tx
          .select({ id: s.order.id, code: s.order.code, state: s.order.state, grandTotal: s.order.grandTotal, discountTotal: s.order.discountTotal, receiptToken: s.order.receiptToken, metadata: s.order.metadata, customerId: s.order.customerId })
          .from(s.order)
          .where(eq(s.order.idempotencyKey, idemKey))
          .limit(1);
        if (existing) {
          // A policy that gates replays decides first, under the stored order's lock set (replayUnderOrderLock checks the
          // policy, then the fingerprint). Without one the replay is unchanged.
          if (hasCheckoutReplayPolicy()) return { replayOf: { orderId: existing.id, source: { idemKey, origin: 'idempotency_key' as const } } };
          if (!fingerprintMatches(existing.metadata, fingerprint)) return { fingerprintConflict: true };
          return orderReplayResult(tx, existing);
        }
      }

      // Server-authoritative cart: when a cartToken is present the server cart is
      // the source of truth — derive the items from it and NEVER fall back to the
      // client item list (a fallback re-opens trust-the-client; council P1). With
      // no token (legacy local-cart path) client items are used, still re-priced.
      let items = body.items;
      let cartRow: typeof s.cart.$inferSelect | null = null;
      if (body.cartToken) {
        // CART-01/02/03: FOR UPDATE serializes conversion against every other
        // cart writer (line edits, identity capture, merge, lifecycle jobs)
        // for the rest of this txn — concurrent same-cart submissions queue on
        // this row and the loser finds the cart already converted, replays the
        // order, and never creates a second one.
        const [row] = await tx.select().from(s.cart).where(eq(s.cart.token, body.cartToken)).limit(1).for('update');
        if (!row) return { cartError: 'cart is empty, invalid, or already checked out' };
        if (row.status === 'converted') {
          // Terminal cart: resume the ORIGINAL order (payment recovery /
          // lost-response retry) — one cart, one order, always.
          const [o] = row.convertedOrderId
            ? await tx
                .select({ id: s.order.id, code: s.order.code, state: s.order.state, grandTotal: s.order.grandTotal, discountTotal: s.order.discountTotal, receiptToken: s.order.receiptToken, metadata: s.order.metadata, customerId: s.order.customerId })
                .from(s.order)
                .where(and(eq(s.order.id, row.convertedOrderId), isNull(s.order.deletedAt)))
                .limit(1)
            : [];
          if (o) {
            if (hasCheckoutReplayPolicy()) return { replayOf: { orderId: o.id, source: 'cart' as const } };
            return orderReplayResult(tx, o);
          }
          return { cartError: 'cart is empty, invalid, or already checked out' };
        }
        // 'merged' is terminal like 'converted' but has no order to resume —
        // its lines moved into another cart at merge time (CART-05).
        if (row.status === 'merged') {
          return { cartError: 'cart is empty, invalid, or already checked out' };
        }
        // The conversion is a non-append mutation: expectedRevision is
        // REQUIRED — a missing base 409s 'revision_required' (distinct from
        // 'stale'), a mismatched base 409s 'stale' + the current snapshot.
        const conflictShipCountry = (normalizeAddress(body.shippingAddress) as { country?: string } | null)?.country ?? null;
        if (body.expectedRevision == null) {
          return { cartConflict: { code: 'revision_required' as const, snapshot: await cartResponse(tx, st, row, body.couponCodes ?? body.couponCode, token, conflictShipCountry, { shippingMethodCode: body.shippingMethodCode, redeemPoints: body.redeemPoints, pricingIntent: 'checkout', conflictCode: 'revision_required' }) } };
        }
        if (row.revision !== body.expectedRevision) {
          return { cartConflict: { code: 'stale' as const, snapshot: await cartResponse(tx, st, row, body.couponCodes ?? body.couponCode, token, conflictShipCountry, { shippingMethodCode: body.shippingMethodCode, redeemPoints: body.redeemPoints, pricingIntent: 'checkout', conflictCode: 'stale' }) } };
        }
        const lines = await boundedCartItems(tx, row);
        if (!lines.length) return { cartError: 'cart is empty, invalid, or already checked out' };
        items = lines.map((l) => ({ sku: l.sku, quantity: l.quantity })); // fail-closed
        cartRow = row;
      }
      const skus = [...new Set(items.map((i) => i.sku))];

      const variants = await tx
        .select()
        .from(s.productVariant)
        .where(and(inArray(s.productVariant.sku, skus), isNull(s.productVariant.deletedAt)));
      const bySku = new Map(variants.map((v) => [v.sku, v]));

      const blocked = validateReservableItems(items, bySku);
      if (blocked.length) return { blocked };

      // Legal acceptance (ported upstream from RightSites). A licensed variant
      // opts in via catalog metadata — fulfillment_type 'license'/'update_pass'
      // plus app_key — AND a manifest configured under
      // store.config.legalManifests[appKey]. The submitted claim is verified
      // byte-for-byte against the CONFIGURED manifest (client-supplied
      // ids/versions/hashes are never trusted) and the resulting receipt is
      // persisted on the order below. Licensed products with no configured
      // manifest require NOTHING — zero behavior change for merchants that
      // haven't opted in.
      let legalReceipt: OrderLegalReceipt | null = null;
      {
        const coveredAppKeys = new Set<string>();
        for (const v of variants) {
          if (!v.appKey || !['license', 'update_pass'].includes(v.fulfillmentType)) continue;
          if (legalManifestForApp(st.config, v.appKey)) coveredAppKeys.add(v.appKey);
        }
        // One receipt per order → all manifest-covered licensed items must
        // resolve to a single configured app (upstream's same constraint).
        if (coveredAppKeys.size > 1) {
          return { legalError: 'licensed checkout must contain one configured app' };
        }
        if (coveredAppKeys.size === 1) {
          const appKey = [...coveredAppKeys][0]!;
          try {
            legalReceipt = legalReceiptForOrder(legalManifestForApp(st.config, appKey)!, body.legalAcceptance, new Date());
          } catch (error) {
            return { legalError: error instanceof Error ? error.message : 'legal acceptance is invalid' };
          }
        }
      }
      const checkoutQuote = await priceCart(tx, st, items, { customerEmail: normalizeEmail(body.email ?? '') || null, couponCodes: body.couponCodes ?? (body.couponCode !== undefined ? (body.couponCode ? [body.couponCode] : []) : cartRow?.couponCodes ?? []),
        token, shipCountry: (normalizeAddress(body.shippingAddress) as { country?: string } | null)?.country,
        shippingMethodCode: body.shippingMethodCode, redeemPoints: body.redeemPoints, pricingIntent: 'checkout' });
      if (checkoutQuote.grandTotal <= 0 && checkoutQuote.coupons.some(coupon => coupon.kind === 'account_credit' && coupon.appliedAmount > 0)) throw new CreditPaymentUnavailableError(checkoutQuote);
      const reservation = await reserveStock(tx, st.id, items, bySku);
      // #446 acknowledgement: a line the reservation (under the stock row lock) marks backorder must have been shown as such.
      // Throwing rolls the whole transaction back: no order, no allocation, no payment attempt. A listed SKU that is not
      // backorder now ships sooner, which is fine.
      if (body.backorderSkus) {
        const acknowledged = new Set(body.backorderSkus);
        const changedSkus = [...new Set(items.filter((i, idx) => reservation.backorder[idx] === true && !acknowledged.has(i.sku)).map((i) => i.sku))];
        if (changedSkus.length) throw new BackorderChangedError(changedSkus);
      }
      stockChanged = reservation.changed;

      const priceRule = variantPriceRuleFromConfig(st.config);
      const priced = items.map((i, idx) => {
        const v = bySku.get(i.sku)!;
        return { v, qty: i.quantity, unitPrice: selectUnitPrice(v, priceRule), backorder: reservation.backorder[idx] === true };
      });
      const couponFacts = await loadCouponMatchContext(tx, priced.map((p) => p.v.productId));
      const couponItems = couponItemsFromFacts(priced.map((p) => ({ quantity: p.qty, productId: p.v.productId })), couponFacts);

      // ── Shipping: always server-authoritative. Physical carts MUST use a
      // configured method; software/digital carts never need a shipping method
      // and are deterministically zero-shipping. Client-supplied body.shipping
      // is accepted for backwards wire compatibility but intentionally ignored.
      const subtotalCents = priced.reduce((a, p) => a + p.unitPrice * p.qty, 0);
      const shipCountry = (normalizeAddress(body.shippingAddress) as { country?: string } | null)?.country ?? null;
      const requiresShipping = priced.some((p) => p.v.fulfillmentType === 'physical');
      const methods = requiresShipping
        ? await enabledShippingMethods(tx)
        : [];
      let shippingAmount: number;
      let shippingCalculator: import('../shipping/calculator.js').ShippingCalculator | undefined;
      let shippingMethodChosen: { code: string; name: string } | null = null;
      if (!requiresShipping) {
        shippingAmount = 0;
      } else if (body.shippingMethodCode) {
        const m = methods.find((x) => x.code === body.shippingMethodCode);
        if (!m) throw new ShippingUnavailableError('method_not_found');
        shippingCalculator = m.calculator as import('../shipping/calculator.js').ShippingCalculator;
        shippingMethodChosen = { code: m.code, name: m.name };
        shippingAmount = shippingRate(m.calculator);
      } else if (methods.length > 0) {
        // Methods exist but none chosen — force an explicit, validated selection.
        throw new ShippingUnavailableError('method_required');
      } else {
        // A physical order with no server shipping configuration is a store
        // misconfiguration, not permission for the shopper to choose the price.
        throw new ShippingUnavailableError('not_configured');
      }

      // Verification BENEFITS require an authenticated session — a guest can't
      // claim another account's verified status via the email field (that was a
      // real auth-bypass). But still LINK the order to an existing account by
      // email so guest-checkout order history + per-customer coupon limits work.
      const sessionCustomer = token ? await resolveCustomer(tx, token) : null;
      const activeVerifications = sessionCustomer?.activeVerifications ?? [];
      let customerId = sessionCustomer?.id ?? null;
      let loyaltyOwner: {id: string; email: string; emailVerified: boolean} | null = sessionCustomer;
      // WP9.5: guest auto-link by email. Keep the link (so abandoned-cart
      // recovery + per-customer coupon limits work) but mark how it was linked
      // in the order metadata. The account-order list filters on this so an
      // unverified-email link doesn't surface someone else's orders in their
      // account until the email is verified.
      let linkedVia: 'session' | 'email_match' | null = sessionCustomer ? 'session' : null;
      if (!customerId && body.email) {
        const [byEmail] = await tx.select({ id: s.customer.id, email: s.customer.email, emailVerified: s.customer.emailVerified }).from(s.customer).where(eq(s.customer.email, normalizeEmail(body.email))).limit(1);
        customerId = byEmail?.id ?? null;
        if (customerId) { linkedVia = 'email_match'; loyaltyOwner = byEmail ?? null; }
      }

      // Policy request eligibility (X-57): runs before any discount, loyalty or tax step, so a policy's refusal is never
      // preempted by a loyalty error. The request intent is passed as sent. Throws on refusal (stock is already reserved).
      await runCheckoutEligibility(tx, {
        storeId: st.id, currency: st.currency,
        lines: priced.map((p) => ({ variantId: p.v.id, sku: p.v.sku, productId: p.v.productId, quantity: p.qty, unitPrice: p.unitPrice })),
        extensions: extensions.value,
        customer: sessionCustomer ? { id: sessionCustomer.id, email: sessionCustomer.email ?? '', emailVerified: sessionCustomer.emailVerified } : null,
        intent, held,
      });

      const couponCodes = canonicalCouponCodes(body.couponCodes ?? (body.couponCode !== undefined ? (body.couponCode ? [body.couponCode] : []) : cartRow?.couponCodes ?? []));
      let promoId: string | null = null;
      // Destination tax: the ship-to country's zone overrides the store flat rate.
      const taxZones = await tx
        .select({ countries: s.taxZone.countries, rate: s.taxZone.rate, priority: s.taxZone.priority })
        .from(s.taxZone)
        .where(eq(s.taxZone.enabled, true));
      const taxRate = resolveTaxRate(taxZones, shipCountry, st.taxRate);

      const stackBasis = {
        storeId: st.id, customerId: customerId ?? undefined, couponCodes, mode: 'payment' as const,
        // #383: a guest has no customer row; the per-customer coupon limit counts them by email (Vendure parity).
        customerEmail: normalizeEmail(sessionCustomer?.email ?? body.email ?? '') || undefined,
        phase: 'AddingItems' as const, currency: st.currency, pricesIncludeTax: st.taxInclusive,
        lines: priced.map((p, index) => ({ key: `${index}:${p.v.sku}`, quantity: p.qty, placedQuantity: p.qty,
          unitListPrice: p.unitPrice, priceIncludesTax: st.taxInclusive, taxRateBps: taxRate })),
        shipping: shippingAmount, shippingTaxRateBps: shippingCalculator?.taxRate ?? (st.shippingTaxable ? taxRate : 0),
        shippingIncludesTax: shippingCalculator?.taxInclusive ?? st.taxInclusive,
        couponContext: { activeVerifications, items: couponItems },
      };
      let stack = await resolvePromotionStack(tx, stackBasis);
      let stackInput: StackInput = { ...stackBasis, couponCodes: stack.coupons.map(coupon => coupon.code), promotions: stack.resolvedPromotions ?? [] };
      const discounted = calculatePromotionStack({ ...stackInput, shipping: 0 });
      promoId = stack.selectedCredit?.promotionId ?? stack.applied[0]?.promotionId ?? null;
      // A discount-dependent rejection is deferred only while a policy that may replace the promotion is registered;
      // it is decided once the effective promotion is known (below). With no such policy it throws here, as always.
      let shippingRejectionDeferred = false;
      if (shippingCalculator && !isMethodEligible(shippingCalculator, { subtotal: subtotalCents, country: shipCountry,
        discountedSubtotalWithTax: discounted.grandTotal })) {
        if (shippingCalculator.subtotalBasis === 'discounted_with_tax' && hasCheckoutOrderPolicy()) shippingRejectionDeferred = true;
        else throw new ShippingUnavailableError('not_eligible');
      }

      // ── Loyalty points (LOYALTY-1) ────────────────────────────────────────
      // Redemption: session customers only (an email-matched guest link is
      // not proof of account ownership). lockedAvailable takes the
      // per-customer advisory lock for the rest of this txn, writes off
      // expired points, then reads the ledger sum — a concurrent checkout for
      // the same customer waits here and sees this redemption once we commit.
      // The discount is fixed cents applied after the promotion, before tax.
      const loyalty = loyaltySettingsFromConfig(st.config);
      let redeem: { points: number; discountCents: number } | null = null;
      let availablePoints = 0;
      let redeemRejectionDeferred: RedeemRejection | null = null;
      if (body.redeemPoints) {
        // THROW (not return): stock is already reserved in this txn, so a
        // rejection must roll it back — the .catch below maps it to a 409.
        if (!loyalty.enabled) throw new LoyaltyRedeemError('disabled');
        if (!sessionCustomer?.emailVerified) throw new LoyaltyRedeemError('not_signed_in');
        // The loyalty set was planned for the peeked customer; a different session
        // customer under the lock cannot be covered, so the attempt is retried.
        if (sessionCustomer.id !== peekedCustomerId) throw new LockSetUnstable();
        availablePoints = await lockedAvailable(tx, st.id, sessionCustomer.id);
        const plan = planRedemption({ settings: loyalty, requestedPoints: body.redeemPoints, availablePoints,
          discountableCents: discounted.subtotal - discounted.discountTotal });
        // Balance and authentication rejections stay here. The discount-dependent ones (nothing_to_discount,
        // below_minimum) wait for the effective promotion only while a promotion-replacing policy may exist.
        if (!plan.ok) {
          if ((plan.reason === 'nothing_to_discount' || plan.reason === 'below_minimum') && hasCheckoutOrderPolicy()) redeemRejectionDeferred = plan.reason;
          else throw new LoyaltyRedeemError(plan.reason);
        } else redeem = { points: plan.points, discountCents: plan.discountCents };
      }
      stackInput = { ...stackInput, pointsDiscount: redeem?.discountCents ?? 0 };
      stack = calculatePromotionStack(stackInput);
      let totals = stack;
      // Earn snapshot: registered customers only, on merchandise after every
      // discount (promo + points), excluding shipping and tax. Posted to the
      // ledger only when the order reaches Paid (postPaidOrderRewards).
      const loyaltySnapshotFor = (t: OrderTotals): OrderLoyaltySnapshot | null => loyalty.enabled || redeem
        ? {
            redeemPoints: redeem?.points ?? 0,
            pointsDiscount: t.pointsDiscount,
            earnPoints: loyalty.enabled && customerOwnsOrder(loyaltyOwner, {customerId, metadata: { linked_via: linkedVia, contact: { email: normalizeEmail(sessionCustomer?.email ?? body.email ?? '') } }})
              ? (() => {
                const base = earnableCents({ subtotal: t.subtotal, discountTotal: t.discountTotal, taxRate, taxInclusive: st.taxInclusive });
                return pointsEarned(base, loyalty.earnRatePerDollar) + multiplierBonusPoints({
                  lines: priced.map((p) => ({ productId: p.v.productId, cents: p.unitPrice * p.qty })),
                  subtotal: t.subtotal, earnableCents: base, earnRatePerDollar: loyalty.earnRatePerDollar, multipliers: loyalty.productMultipliers,
                });
              })()
              : 0,
            expiryDays: loyalty.expiryDays,
            earnRatePerDollar: loyalty.earnRatePerDollar,
            ...(loyalty.productMultipliers.length ? { productMultipliers: loyalty.productMultipliers } : {}),
          }
        : null;
      let loyaltySnap = loyaltySnapshotFor(totals);

      const orderId = newOrderId;
      // High-entropy receipt token (32 bytes, base64url) → scopes the public
      // order-by-code read on the confirmation page (carried as ?rt=). Never
      // bare-code (P1): the order code is ~enumerable.
      const receiptToken = randomBytes(32).toString('base64url');
      const attribution = normalizeAttribution(body.attribution);
      const adMatch = adMatchFor(body.tracking, ip, c.req.header('user-agent'));
      const orderMetadata = { ...(linkedVia ? { linked_via: linkedVia } : {}),
        contact: { email: normalizeEmail(sessionCustomer?.email ?? body.email ?? '') },
        taxInclusive: st.taxInclusive,
        // CART-01: binds the idempotency key to this payload — a replay with
        // the same key but a different payload is a 409, not a silent replay.
        checkoutFingerprint: fingerprint,
        // Immutable legal-acceptance receipt (canonical configured values,
        // verified above) for manifest-configured licensed products.
        ...(legalReceipt ? { legal_acceptance: legalReceipt } : {}),
        ...(loyaltySnap ? { loyalty: loyaltySnap } : {}),
        ...(attribution ? { attribution } : {}),
        ...(adMatch ? { adMatch } : {}) };
      // #309: the store's next sequential code, taken in this transaction (orders/order-number.ts).
      const { code } = await withOrderNumber(tx, st.id, (code) => tx.insert(s.order).values({
        id: orderId, storeId: st.id, code, customerId, state: 'PendingPayment', currency: st.currency,
        idempotencyKey: idemKey, promotionId: promoId, couponCodes, receiptToken,
        shippingMethodCode: shippingMethodChosen?.code ?? null, shippingMethodName: shippingMethodChosen?.name ?? null,
        subtotal: totals.subtotal, discountTotal: totals.discountTotal, shippingTotal: totals.shippingTotal,
        taxTotal: totals.taxTotal, grandTotal: totals.grandTotal,
        isPreOrder: priced.some((p) => p.v.isPreOrder),
        // Plan §1.5: a store still in private-preview (unpublished) can't yet
        // have real customers — anything placed there is a demonstration
        // order, kept for the owner to see the flow work but excluded from
        // reports/KPIs (admin-reports.ts, admin-dashboard.ts).
        isDemo: !isStorePublished(st.config),
        shippingAddress: normalizeAddress(body.shippingAddress), billingAddress: normalizeAddress(body.billingAddress),
        // WP9.5: attach the link provenance to the order metadata. The account
        // order-list endpoint reads this to suppress email_match-linked orders
        // until the customer verifies the email.
        metadata: orderMetadata,
      }));
      const lineIds = priced.map(() => randomUUID());
      await tx.insert(s.orderLine).values(
        priced.map((p, idx) => ({
          id: lineIds[idx]!, storeId: st.id, orderId, variantId: p.v.id, variantSku: p.v.sku, variantName: p.v.name,
          quantity: p.qty, unitPrice: p.unitPrice,
          lineSubtotal: totals.lines[idx]!.lineSubtotal, lineDiscount: totals.lines[idx]!.lineDiscount,
          lineTax: 0, lineTotal: totals.lines[idx]!.lineTotal,
          // #446: what the shopper was told, snapshotted so a later variant edit cannot change it. Decided under the stock row
          // lock in reserveStock. Plain lines keep metadata NULL, as before.
          ...(p.backorder ? { metadata: { backorder: true, shipLabel: normalizeBackorderLabel(p.v.backorderLabel) } } : {}),
        })),
      );

      // ── Payment policy checkout hook (PAYMENT-TIMING §3.1, R1; X-57). Runs in this transaction, right after the
      // order and line inserts. A veto rolls the checkout back; reserve requests are held rows; metadata merges into
      // the order; price adjustments become order_adjustment rows and the totals (and stored grand total) are
      // recomputed before any tender is taken. The default (no policy) returns an empty outcome: no change.
      const checkoutPolicy = await runOnCheckoutOrder(tx, {
        order: { id: orderId, storeId: st.id, code, state: 'PendingPayment', currency: st.currency, grandTotal: totals.grandTotal, customerId, metadata: orderMetadata },
        lines: priced.map((p) => ({ variantId: p.v.id, sku: p.v.sku, productId: p.v.productId, quantity: p.qty, unitPrice: p.unitPrice })),
        extensions: extensions.value,
        customer: sessionCustomer ? { id: sessionCustomer.id, email: sessionCustomer.email ?? '', emailVerified: sessionCustomer.emailVerified } : null,
        intent, held,
      });
      // A policy that REPLACES the applied promotion with a fixed merchandise discount (X-57): the promotion is dropped
      // (no promotionId, no usage, couponApplied false), tax is computed on the discounted merchandise as for any promotion,
      // a redemption is re-planned against the new discountable base, and the order, line and loyalty snapshot are rewritten
      // here, before any tender is taken.
      const replacement = checkoutPolicy.promotionReplacement;
      if (replacement) {
        stackInput = { ...stackInput, promotions: [{ id: 'policy-replacement', code: null, kind: 'fixed', scope: 'order',
          value: replacement.fixedDiscount, priority: 0, sequence: 0, conditions: null, freeShipping: false }] };
        promoId = null;
        const replaced = calculatePromotionStack({ ...stackInput, shipping: 0, pointsDiscount: 0 });
        // Discount-dependent shipping eligibility, on the effective promotion's discounted merchandise total (either direction).
        if (shippingCalculator && (shippingRejectionDeferred || shippingCalculator.subtotalBasis === 'discounted_with_tax')
          && !isMethodEligible(shippingCalculator, { subtotal: subtotalCents, country: shipCountry,
            discountedSubtotalWithTax: replaced.grandTotal })) throw new ShippingUnavailableError('not_eligible');
        if ((redeem || redeemRejectionDeferred) && body.redeemPoints) {
          const plan = planRedemption({ settings: loyalty, requestedPoints: body.redeemPoints, availablePoints,
            discountableCents: replaced.subtotal - replaced.discountTotal });
          if (!plan.ok) throw new LoyaltyRedeemError(plan.reason);
          redeem = { points: plan.points, discountCents: plan.discountCents };
        }
        stackInput = { ...stackInput, pointsDiscount: redeem?.discountCents ?? 0 };
        totals = calculatePromotionStack(stackInput);
        loyaltySnap = loyaltySnapshotFor(totals);
        for (const [idx, l] of totals.lines.entries()) {
          await tx.update(s.orderLine).set({ lineDiscount: l.lineDiscount, lineTotal: l.lineTotal }).where(eq(s.orderLine.id, lineIds[idx]!));
        }
      } else {
        // No replacement: the deferred rejections stand, shipping first as before.
        if (shippingRejectionDeferred) throw new ShippingUnavailableError('not_eligible');
        if (redeemRejectionDeferred) throw new LoyaltyRedeemError(redeemRejectionDeferred);
      }
      if (checkoutPolicy.adjustments.length) {
        stackInput = { ...stackInput, adjustments: checkoutPolicy.adjustments.map((a) => ({ label: a.label, amount: a.amount })) };
        totals = calculatePromotionStack(stackInput);
        await tx.insert(s.orderAdjustment).values(checkoutPolicy.adjustments.map((a) => ({ storeId: st.id, orderId, label: a.label, amount: a.amount, actor: `policy:${a.policyId}` })));
      }
      // What the order row now holds; the placement check below must see the same metadata and total.
      let persisted: { grandTotal: number; metadata: unknown } = { grandTotal: totals.grandTotal, metadata: orderMetadata };
      const metadataPatch = { ...checkoutPolicy.metadata, ...(replacement && loyaltySnap ? { loyalty: loyaltySnap } : {}) };
      if (replacement || checkoutPolicy.adjustments.length || Object.keys(metadataPatch).length) {
        const [updated] = await tx.update(s.order)
          .set({
            grandTotal: totals.grandTotal,
            ...(replacement ? { discountTotal: totals.discountTotal, shippingTotal: totals.shippingTotal, taxTotal: totals.taxTotal, promotionId: null } : {}),
            metadata: sql`${s.order.metadata} || ${JSON.stringify(metadataPatch)}::jsonb`,
          })
          .where(eq(s.order.id, orderId))
          .returning({ grandTotal: s.order.grandTotal, metadata: s.order.metadata });
        persisted = updated!;
      }

      // Admit credit only after policies establish final economic facts. A stale
      // accepted quote throws through the transaction, undoing every provisional write.
      const quoteFor = (t: typeof totals): PricedCart => ({ ...checkoutQuote,
        lines: checkoutQuote.lines.map((line, index) => ({ ...line, ...t.lines[index] })),
        subtotal: t.subtotal, discountTotal: t.discountTotal, taxTotal: t.taxTotal, shippingTotal: t.shippingTotal,
        grandTotal: t.grandTotal, pointsDiscount: t.pointsDiscount,
        couponCodes: t.coupons.map(coupon => coupon.code), coupons: t.coupons.map(coupon => ({ ...coupon, appliedAmount: coupon.appliedAmount ?? 0 })), quoteHash: t.quoteHash });
      const selected = totals.selectedCredit;
      const hasCreditIntent = stack.resolvedPromotions?.some(p => p.kind === 'account_credit') || totals.coupons.some(c => c.kind === 'account_credit');
      if (selected && selected.appliedAmount > 0) {
        await tx.update(s.order).set({ grandTotal: totals.grandTotal }).where(eq(s.order.id, orderId));
        try {
          await reserveAccountCredit(tx, { storeId: st.id, orderId, accountId: selected.accountId, appliedAmount: selected.appliedAmount, phase: 'ArrangingPayment' });
        } catch (error) {
          if (!(error instanceof AccountCreditError) || error.code !== 'unavailable') throw error;
          const refreshed = await resolvePromotionStack(tx, { ...stackBasis, pointsDiscount: stackInput.pointsDiscount, adjustments: stackInput.adjustments });
          throw new QuoteChangedError(quoteFor(refreshed), cartRow?.revision);
        }
        if (!replacement) {
          const heldStack = await resolvePromotionStack(tx, { ...stackBasis, mode: 'quote', orderId, phase: 'ArrangingPayment',
            pointsDiscount: stackInput.pointsDiscount, adjustments: stackInput.adjustments });
          stackInput = { ...stackInput, couponCodes: heldStack.coupons.map(coupon => coupon.code), phase: 'ArrangingPayment', promotions: heldStack.resolvedPromotions ?? [] };
          totals = heldStack;
        }
      }
      if ((hasCreditIntent && !body.acceptedQuoteHash) || (body.acceptedQuoteHash !== undefined && body.acceptedQuoteHash !== totals.quoteHash)) {
        throw new QuoteChangedError(quoteFor(totals), cartRow?.revision);
      }
      const snapshot = buildOrderPricingSnapshot(stackInput, totals, new Map(priced.map((p, index) => [`${index}:${p.v.sku}`, lineIds[index]!]))) ;
      const appliedIds = replacement ? [] : [...new Set(totals.applied.map(entry => entry.promotionId))];
      promoId = totals.selectedCredit?.promotionId ?? appliedIds[0] ?? null;
      await tx.update(s.order).set({ pricingSnapshot: snapshot, couponCodes: stackInput.couponCodes, promotionId: promoId,
        subtotal: totals.subtotal, discountTotal: totals.discountTotal, shippingTotal: totals.shippingTotal, taxTotal: totals.taxTotal,
        grandTotal: totals.grandTotal }).where(eq(s.order.id, orderId));
      for (const [index, line] of totals.lines.entries()) await tx.update(s.orderLine).set({ lineSubtotal: line.lineSubtotal,
        lineDiscount: line.lineDiscount, lineTotal: line.lineTotal }).where(eq(s.orderLine.id, lineIds[index]!));
      persisted = { ...persisted, grandTotal: totals.grandTotal };
      for (const promotionId of appliedIds) {
        const inserted = await tx.insert(s.promotionUsage).values({ storeId: st.id, promotionId, customerId, orderId }).onConflictDoNothing().returning({ id: s.promotionUsage.id });
        if (inserted.length) await tx.update(s.promotion).set({ usedCount: sql`${s.promotion.usedCount} + 1` }).where(eq(s.promotion.id, promotionId));
      }

      // Reserve the redeemed points against this order (same txn as the
      // order: a rollback un-spends them). Released by cancellation (admin or
      // the stale-unpaid job) and proportionally restored by refunds.
      if (redeem && sessionCustomer) {
        await reserveRedemption(tx, { storeId: st.id, customerId: sessionCustomer.id, orderId, points: redeem.points, discountCents: redeem.discountCents });
      }

      let giftCardApplied = 0;
      let paid = false;

      // Cart → order conversion (atomic with the order): retire the cart + emit
      // a lifecycle event so funnel analytics / recovery can mark it converted.
      // The row lock was taken above and the UPDATE is status-guarded, so this
      // is the single transition to 'converted' — convertedOrderId is written
      // exactly once and is never moved after this (CART-02).
      if (cartRow) {
        const [converted] = await tx
          .update(s.cart)
          .set({ status: 'converted', convertedOrderId: orderId, revision: sql`${s.cart.revision} + 1`, updatedAt: new Date() })
          .where(and(eq(s.cart.id, cartRow.id), inArray(s.cart.status, ['active', 'abandoned']), isNull(s.cart.convertedOrderId)))
          .returning({ id: s.cart.id });
        // Unreachable while the FOR UPDATE lock above is held; if it ever
        // fires we MUST roll back the just-inserted order rather than leave an
        // orphan with an unconverted cart — hence a throw, not a cartError.
        if (!converted) throw new Error('cart conversion raced — cart was already converted');
        await emitEvent(tx, st.id, 'cart.converted', { token: body.cartToken, orderId, code });
      }

      // Webhook events (transactional outbox — enqueued in the same txn).
      await emitEvent(tx, st.id, 'order.created', { code, grandTotal: totals.grandTotal, currency: st.currency });
      // ── settlement of a server-settled order ────────────────────────────────────
      // A server-computed zero-total order has no payment operation to perform.
      // Settle it atomically here so the browser never has to invent a Paid
      // state and digital/license fulfillment follows the same issuance path as
      // a real settled tender. No synthetic zero-value payment ledger row is
      // created because no money moved. A gift card / store credit is a tender,
      // not a discount: the launch invariant requires it to cover the full amount
      // due (applyGiftCard returns inapplicable without drawing otherwise).
      //
      // Both go through the settlement chokepoint (payments/settlement.ts): the
      // Paid transition (operation: order.id) and its fan-out — issuance, account
      // bootstrap, loyalty rewards, and the order.paid event / owner push + Live
      // Activity / confirmation email — are effect rows written in THIS
      // transaction and executed before it commits, so a rolled-back order never
      // dings a phone or sends an email, exactly as before. Runs after the order
      // and cart events so webhook rows keep their order (created -> paid).
      // Placement tenders (PAYMENT-TIMING §4.6): the policy checks the order before any tender is recorded.
      const placementOrder: PolicyOrder = { id: orderId, storeId: st.id, code, state: 'PendingPayment', currency: st.currency, grandTotal: persisted.grandTotal, customerId, metadata: persisted.metadata };
      const paidEffects = (paidAt: Date) => paidOrderEffects({
        orderId, customerId, paidAt, variant: 'checkout', guestEmail: body.email ?? null,
        itemCount: priced.reduce((n, p) => n + p.qty, 0),
      });
      if (totals.grandTotal === 0) {
        await checkPlacement(tx, st.id, placementOrder, 'zero_total');
        const paidAt = new Date();
        await recordSettlementOperation(tx, {
          storeId: st.id, kind: 'order_paid_transition', operationId: orderId, orderId,
          mutations: [{ type: 'order_paid', orderId, placedAt: paidAt, updatedAt: paidAt }],
          effects: paidEffects(paidAt),
        });
        paid = true;
      } else if (body.giftCardCode) {
        const [gc] = await tx.select().from(s.giftCard).where(eq(s.giftCard.code, body.giftCardCode)).limit(1).for('update');
        if (gc) {
          const appn = applyGiftCard({ balance: gc.balance, enabled: gc.enabled, expiresAt: gc.expiresAt }, totals.grandTotal, new Date());
          if (appn.applicable) {
            await checkPlacement(tx, st.id, placementOrder, 'gift_card');
            const covered = appn.remainingDue <= 0;
            const paidAt = new Date();
            const tenderId = randomUUID();
            const tender: PaymentInsert = { id: tenderId, storeId: st.id, orderId, amount: appn.applied, method: 'gift_card', state: 'Settled' };
            // The tender and (when it covers the order) the Paid transition are one chokepoint operation.
            if (covered) {
              await recordSettlementOperation(tx, {
                storeId: st.id, kind: 'order_paid_transition', operationId: orderId, orderId,
                mutations: [{ type: 'payment_insert', rows: [tender] }, { type: 'order_paid', orderId, placedAt: paidAt, updatedAt: paidAt }],
                effects: paidEffects(paidAt),
              });
            } else {
              await recordSettlementOperation(tx, {
                storeId: st.id, kind: 'payment_settled', operationId: tenderId, effects: [],
                mutations: [{ type: 'payment_insert', rows: [tender] }],
              });
            }
            await tx.update(s.giftCard).set({ balance: appn.newBalance, updatedAt: new Date() }).where(eq(s.giftCard.id, gc.id));
            await tx.insert(s.giftCardTransaction).values({ storeId: st.id, giftCardId: gc.id, orderId, amount: -appn.applied });
            giftCardApplied = appn.applied;
            if (covered) paid = true;
          }
        }
      }

      return { code, state: paid ? 'Paid' : 'PendingPayment', grandTotal: totals.grandTotal, discountTotal: totals.discountTotal, couponApplied: promoId != null, giftCardApplied, receiptToken,
        pointsRedeemed: redeem?.points ?? 0, pointsDiscount: totals.pointsDiscount };
    }).catch(async (e: unknown): Promise<Result> => {
      // Every catch branch below means the attempt above's transaction did NOT
      // commit — any reservation it made was rolled back with it. The winner
      // of a unique-violation race committed in its OWN request and fires its
      // own onStockChanged() there; this request must not double-fire it.
      stockChanged = false;
      // Concurrent double-submit with the same Idempotency-Key: the unique
      // (store, key) index rejected the loser; its txn (incl. allocation) rolled
      // back. Return the winner's order in a fresh read — still fingerprint-bound.
      // drizzle wraps the driver error, so the 23505 sits on `cause`, not on `e` (hasPgCode walks the chain).
      if (idemKey && hasPgCode(e, ['23505'])) {
        const [winner] = await withStore(st.id, (tx) => tx.select({ id: s.order.id }).from(s.order).where(eq(s.order.idempotencyKey, idemKey)).limit(1));
        const replayed = winner ? await replayUnderOrderLock(winner.id, { idemKey, origin: 'unique_violation' }) : null;
        if (!replayed) throw e;
        return replayed;
      }
      return refusalFor(e);
    });
    // A replay decided under a policy's hook runs in its own locked transaction (see replayUnderOrderLock).
    const out = 'replayOf' in attempt
      ? await replayUnderOrderLock(attempt.replayOf.orderId, attempt.replayOf.source)
        ?? (attempt.replayOf.source === 'cart'
          ? { cartError: 'cart is empty, invalid, or already checked out' }
          : { lockRetry: true as const })
      : attempt;
    // Fire AFTER the transaction that actually reserved stock has committed —
    // never from inside it, and never on a rolled-back/replayed attempt.
    if (stockChanged) onStockChanged(st.slug);

    if ('cartTooLarge' in out) return errJson(c, 409, 'CART_TOO_LARGE', out.cartTooLarge.message, { extra: cartTooLargeFields(out.cartTooLarge) });
    if ('pricingError' in out) return promotionStackErrorJson(c, out.pricingError);
    if ('creditPaymentUnavailable' in out) return errJson(c, 409, 'CREDIT_PAYMENT_UNAVAILABLE', 'This credit order needs a payable shipping or tax balance', { extra: { reason: 'PAYABLE_BALANCE_REQUIRED', quote: out.creditPaymentUnavailable, quoteHash: out.creditPaymentUnavailable.quoteHash } });
    if ('quoteChanged' in out) return errJson(c, 409, 'QUOTE_CHANGED', 'price changed — review refreshed quote before paying', { extra: { quote: out.quoteChanged, quoteHash: out.quoteChanged.quoteHash, ...(out.revision !== undefined ? { revision: out.revision } : {}) } });
    if ('shippingError' in out) return errJson(c, 409, 'SHIPPING_UNAVAILABLE', 'shipping unavailable', { extra: { reason: out.shippingError } });
    if ('cartError' in out) return errJson(c, 409, 'CART_INVALID', out.cartError);
    if ('legalError' in out) return errJson(c, 422, 'LEGAL_ACCEPTANCE_REQUIRED', out.legalError);
    if ('replayRefused' in out) return refusalJson(c, out.replayRefused);
    if ('policyRefusal' in out) return refusalJson(c, out.policyRefusal);
    if ('loyaltyError' in out) return errJson(c, 409, 'LOYALTY_REDEEM_FAILED', 'points could not be redeemed', { extra: { reason: out.loyaltyError } });
    if ('policyVeto' in out) return errJson(c, 409, out.policyVeto.code, out.policyVeto.message, { extra: { state: out.policyVeto.extra?.state ?? out.policyVeto.code } });
    if ('policyUnavailable' in out) return errJson(c, 409, 'PAYMENT_POLICY_UNAVAILABLE', 'payment is temporarily unavailable, retry shortly');
    if ('reservationConflict' in out) return errJson(c, 409, 'RESERVATION_CONFLICT', 'an item in this order is reserved by another order');
    if ('backorderChanged' in out) return errJson(c, 409, 'BACKORDER_CHANGED', 'shipping time changed for an item in the cart', { extra: { skus: out.backorderChanged } });
    if ('blocked' in out) return errJson(c, 409, 'OUT_OF_STOCK', 'unavailable or out of stock', { extra: { skus: out.blocked } });
    if ('lockRetry' in out) return errJson(c, 409, 'CHECKOUT_RETRY', 'checkout is busy, retry shortly');
    if ('fingerprintConflict' in out) return errJson(c, 409, 'IDEMPOTENCY_PAYLOAD_MISMATCH', 'idempotency-key was already used with a different payload', { extra: { reason: 'payload_mismatch' } });
    if ('cartConflict' in out) return errJson(
      c, 409,
      out.cartConflict.code === 'revision_required' ? 'REVISION_REQUIRED' : 'CART_STALE',
      out.cartConflict.code === 'revision_required'
        ? 'expectedRevision is required for checkout — read the cart and echo its revision'
        : 'cart changed — refresh and retry',
      { extra: { code: out.cartConflict.code, revision: out.cartConflict.snapshot.revision, cart: out.cartConflict.snapshot } },
    );

    return c.json({ code: out.code, state: out.state, grandTotal: out.grandTotal, discountTotal: out.discountTotal, currency: st.currency, couponApplied: out.couponApplied, giftCardApplied: out.giftCardApplied ?? 0, receiptToken: out.receiptToken,
      pointsRedeemed: out.pointsRedeemed ?? 0, pointsDiscount: out.pointsDiscount ?? 0 }, 200);
  },
  // Per-route hook (NOT a global defaultHook — scoped to just this route,
  // same pattern as gateway-payments.ts): without it, `@hono/zod-openapi`'s
  // default validation-failure response is `c.json({ success: false, error:
  // <ZodError> }, 400)` — NOT this API's structured envelope — so a
  // malformed checkout body (or the optional idempotency-key header failing
  // its own shape check) would 400 with the wrong shape before the handler
  // above ever runs.
  (result, c) => {
    if (result.success) return undefined;
    if (result.target === 'header') {
      return errJson(c, 400, 'INVALID_CHECKOUT_REQUEST', 'Invalid Idempotency-Key header', { param: 'idempotency-key' });
    }
    return errJson(c, 400, 'INVALID_CHECKOUT_REQUEST', 'Invalid checkout request');
  },
);

// Read-only recovery by the opaque cart capability. Unlike POST /checkout,
// this can never create an order, even when the cart changed or has no priced
// lines left (e.g. a purchased variant was subsequently removed).
checkout.openapi(createRoute({
  method: 'get', path: '/v1/shop/cart/{token}/checkout', summary: 'Recover a converted cart checkout',
  request: { params: z.object({ token: z.string().min(1) }) },
  responses: {
    200: { description: 'Original checkout', content: { 'application/json': { schema: CheckoutOut } } },
    404: { description: 'No converted checkout', content: { 'application/json': { schema: apiErrorSchema() } } },
  },
}), async c => {
  c.header('Cache-Control', 'private, no-store');
  const st = await resolveStoreFromCtx(c);
  const { token } = c.req.valid('param');
  const out = await withStore(st.id, async tx => {
    const [row] = await tx.select({ status: s.cart.status, orderId: s.cart.convertedOrderId })
      .from(s.cart).where(and(eq(s.cart.token, token), eq(s.cart.storeId, st.id))).limit(1);
    if (row?.status !== 'converted' || !row.orderId) return null;
    const [order] = await tx.select().from(s.order)
      .where(and(eq(s.order.id, row.orderId), eq(s.order.storeId, st.id), isNull(s.order.deletedAt))).limit(1);
    return order ? { ...await orderReplayResult(tx, order), currency: order.currency } : null;
  });
  if (!out) return errJson(c, 404, 'ORDER_NOT_FOUND', 'order not found');
  return c.json(out, 200);
});
