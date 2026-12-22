import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, desc, eq, inArray, sql, isNull, lte, or } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import { resolveStoreFromCtx } from './store-context.js';
import * as s from '../db/schema.js';
import { promotionStackErrorJson, CouponCodesIn, quoteShippingMethods, ShippingQuoteOut } from './cart.js';
import { PromotionStackError } from '../money/promotion-stack.js';
import { customerToken } from '../auth/session.js';
import { enabledShippingMethods } from '../shipping/methods.js';
import { isMethodEligible, shippingRate } from '../shipping/calculator.js';
import { clientIp, giftCardLookupRetryAfter, recordGiftCardMiss } from '../auth/rate-limit.js';
import { newsletterRetryAfter, recordNewsletterAttempt } from './shop-extra.newsletter-limit.js';
import { enqueueEmail } from '../email/outbox.js';
import { persistSubscriberSignup } from './shop-extra.signup.js';
import { contactRoutes, turnstileSecret } from './contact.js';
import { verifyTurnstileToken } from '../security/turnstile.js';
import { restockRoutes } from './restock.js';
import { apiErrorSchema, errJson } from '../lib/api-error.js';
import {
  clearTrackingAttempts, clearTrackingEmailFailures, recordTrackingEmailFailure, redactShippingAddress, trackingEmailFailureRetryAfter,
  trackingEmailKey, trackingIpKey, trackingIpRetryAfter, trackingKey, trackingRetryAfter,
} from './shop-extra.tracking-limit.js';
import { tokensMatch } from './orders.js';
import { orderHasBackorder, loadOrderLines, loadOrderPayments, loadOrderStatusFacts } from './order-facts.js';
import { orderCodeCandidates } from '../orders/order-number.js';
import { MAX_CART_LINES } from '../cart/bounds.js';
import { consumeShippingQuote } from './shop-extra.public-limits.js';

export const shopExtra = new OpenAPIHono();

const J = (schema: z.ZodTypeAny) => ({ 'application/json': { schema } });

// ── guest order tracking (code + email) ──────────────────────────────────────
shopExtra.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/track', summary: 'Guest order tracking by code + email',
    request: { query: z.object({ code: z.string().min(1).max(128), email: z.string().trim().email().max(254), turnstileToken: z.string().max(2048).optional(), rt: z.string().max(256).optional() }) },
    responses: {
      200: { description: 'OK', content: J(z.object({
        /** #446: true when any line is a backorder line (checkout snapshot). */
        hasBackorder: z.boolean().optional(),
        lines: z.array(z.object({ backorder: z.boolean().optional(), shipLabel: z.string().nullable().optional() }).passthrough()).optional(),
      }).passthrough()) },
      403: { description: 'Bot check failed', content: J(apiErrorSchema()) },
      404: { description: 'Not found', content: J(apiErrorSchema()) },
      429: { description: 'Rate limited', content: J(apiErrorSchema()) },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { code, email, turnstileToken, rt } = c.req.valid('query');
    const ip = clientIp(c);
    // Audit 2026-11-02: three budgets. (1) per-IP across every code, (2) per-(IP, email) failures, (3) per-(IP, code).
    const ipRetry = await trackingIpRetryAfter(trackingIpKey(st.id, ip));
    const emailKey = trackingEmailKey(st.id, ip, email);
    const emailRetry = ipRetry ? 0 : await trackingEmailFailureRetryAfter(emailKey);
    if (ipRetry || emailRetry) {
      return errJson(c, 429, 'RATE_LIMITED', 'too many tracking attempts', { retryAfter: ipRetry || emailRetry });
    }
    // previous-platform parity (order-tracking.service.ts getClientKey): the per-code throttle key is IP + order code, never the email.
    const key = trackingKey(st.id, ip, code);
    const retry = await trackingRetryAfter(key);
    if (retry) {
      return errJson(c, 429, 'RATE_LIMITED', 'too many tracking attempts', { retryAfter: retry });
    }
    if (!(await verifyTurnstileToken({ secret: turnstileSecret(st.config), token: turnstileToken ?? null, remoteIp: ip }))) {
      return errJson(c, 403, 'BOT_CHECK_FAILED', 'verification failed');
    }
    const out = await withStore(st.id, async (tx) => {
      // #309: accept '#1001' for '1001' and the reverse, and lower-case input; exact match wins.
      const candidates = orderCodeCandidates(code);
      // A soft-deleted (trashed) order is hidden from every order read — it must not be trackable by code + email.
      const found = await tx.select().from(s.order).where(and(inArray(s.order.code, candidates), isNull(s.order.deletedAt)));
      const o = candidates.map((k) => found.find((r) => r.code === k)).find(Boolean);
      if (!o) return null;
      // email must match the order's customer or the checkout contact snapshot.
      let ok = (o.metadata as { contact?: { email?: string } } | null)?.contact?.email?.toLowerCase() === email.toLowerCase();
      if (!ok && o.customerId) { const [cu] = await tx.select({ email: s.customer.email }).from(s.customer).where(eq(s.customer.id, o.customerId)).limit(1); ok = cu?.email?.toLowerCase() === email.toLowerCase(); }
      if (!ok) return null;
      const fuls = await tx.select().from(s.fulfillment).where(eq(s.fulfillment.orderId, o.id)).orderBy(desc(s.fulfillment.createdAt));
      // Same line facts as the receipt/account detail (order-facts.ts), including the product image — the previous platform's tracking page showed line images.
      const lines = await loadOrderLines(tx, o.id);
      // R18: real payment facts alongside order.state, same as the public
      // receipt (orders.ts) and account order detail (account.ts).
      const payments = await loadOrderPayments(tx, o.id);
      const { status, paymentStatus, fulfillmentStatus } = await loadOrderStatusFacts(tx, o);
      return {
        code: o.code, state: o.state, status, paymentStatus, fulfillmentStatus, placedAt: o.placedAt?.toISOString() ?? null,
        currency: o.currency,
        subtotal: o.subtotal, shippingTotal: o.shippingTotal, taxTotal: o.taxTotal,
        discountTotal: o.discountTotal, grandTotal: o.grandTotal,
        // The receipt token (the 256-bit secret from the order confirmation) unlocks the full address; code + email alone
        // only see city / region / country.
        shippingAddress: tokensMatch(rt ?? c.req.header('x-receipt-token'), o.receiptToken) ? (o.shippingAddress ?? null) : redactShippingAddress(o.shippingAddress),
        payments,
        fulfillments: fuls.map(f => ({
          state: f.state, trackingCode: f.trackingCode, carrier: f.carrier,
          updatedAt: f.updatedAt?.toISOString() ?? null,
        })),
        lines: lines.map(({ productSlug: _productSlug, ...l }) => l),
        hasBackorder: orderHasBackorder(lines),
      };
    });
    if (!out) {
      await recordTrackingEmailFailure(emailKey);
      return errJson(c, 404, 'ORDER_NOT_FOUND', 'order not found for that code + email');
    }
    await clearTrackingAttempts(key);
    await clearTrackingEmailFailures(emailKey);
    return c.json(out, 200);
  },
);

// ── public blog ──────────────────────────────────────────────────────────────
shopExtra.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/blog', summary: 'Published blog posts',
    request: { query: z.object({ take: z.coerce.number().int().min(1).max(100).default(20), skip: z.coerce.number().int().min(0).max(100000).default(0) }) },
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()), totalItems: z.number() })) } },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { take, skip } = c.req.valid('query');
    const visible = and(eq(s.blogPost.isPublished, true), or(isNull(s.blogPost.publishDate), lte(s.blogPost.publishDate, new Date())));
    const result = await withStore(st.id, async (tx) => {
      const items = await tx.select({ id: s.blogPost.id, title: s.blogPost.title, slug: s.blogPost.slug, excerpt: s.blogPost.excerpt, authorName: s.blogPost.authorName, readingTime: s.blogPost.readingTime, publishDate: s.blogPost.publishDate, createdAt: s.blogPost.createdAt, updatedAt: s.blogPost.updatedAt, tags: s.blogPost.tags, featuredImage: { id: s.asset.id, path: s.asset.path } })
        .from(s.blogPost).leftJoin(s.asset, eq(s.asset.id, s.blogPost.featuredAssetId)).where(visible)
        .orderBy(sql`${s.blogPost.publishDate} DESC NULLS LAST`, desc(s.blogPost.id)).limit(take).offset(skip);
      const [count] = await tx.select({ total: sql<number>`count(*)::int` }).from(s.blogPost).where(visible);
      return { items, totalItems: count!.total };
    });
    return c.json({ ...result, items: result.items.map((p) => ({ ...p, publishDate: p.publishDate?.toISOString() ?? null, createdAt: p.createdAt.toISOString(), updatedAt: p.updatedAt.toISOString() })) }, 200);
  },
);

shopExtra.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/blog/{slug}', summary: 'Blog post by slug',
    request: { params: z.object({ slug: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.any()) }, 404: { description: 'Not found', content: J(apiErrorSchema()) } },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { slug } = c.req.valid('param');
    const out = await withStore(st.id, async (tx) => {
      const [post] = await tx.select().from(s.blogPost).where(and(eq(s.blogPost.slug, slug), eq(s.blogPost.isPublished, true), or(isNull(s.blogPost.publishDate), lte(s.blogPost.publishDate, new Date())))).limit(1);
      if (!post) return null;
      const [featuredImage] = post.featuredAssetId ? await tx.select({ id: s.asset.id, path: s.asset.path }).from(s.asset).where(eq(s.asset.id, post.featuredAssetId)).limit(1) : [];
      return { ...post, featuredImage: featuredImage ?? null };
    });
    if (!out) return errJson(c, 404, 'POST_NOT_FOUND', 'post not found');
    return c.json({ id: out.id, title: out.title, slug: out.slug, excerpt: out.excerpt, bodyHtml: out.bodyHtml, authorName: out.authorName, readingTime: out.readingTime, publishDate: out.publishDate?.toISOString() ?? null, createdAt: out.createdAt.toISOString(), updatedAt: out.updatedAt.toISOString(), seoTitle: out.seoTitle, seoDescription: out.seoDescription, tags: out.tags, featuredImage: out.featuredImage }, 200);
  },
);

// ── eligible shipping methods (country + subtotal gating) ────────────────────
shopExtra.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/shipping-methods', summary: 'Eligible shipping methods for a cart',
    request: { query: z.object({ country: z.string().optional(), subtotal: z.coerce.number().int().default(0), discountedSubtotalWithTax: z.coerce.number().int().nonnegative().optional() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ methods: z.array(z.unknown()) })) } },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { country, subtotal, discountedSubtotalWithTax } = c.req.valid('query');
    const methods = await withStore(st.id, async (tx) => enabledShippingMethods(tx));
    const eligible = methods
      .filter((m) => isMethodEligible(m.calculator, { subtotal, country, discountedSubtotalWithTax }))
      .map((m) => ({ code: m.code, name: m.name, rate: shippingRate(m.calculator) }));
    return c.json({ methods: eligible }, 200);
  },
);

// ── gift card balance check ───────────────────────────────────────────────────
shopExtra.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/gift-card/{code}', summary: 'Check a gift card balance',
    // G12e: gift-card codes are short; an unbounded path parameter only feeds the index lookup and the limiter key.
    request: { params: z.object({ code: z.string().min(1).max(128) }) },
    responses: {
      200: { description: 'OK', content: J(z.object({ code: z.string(), balance: z.number().int(), currency: z.string(), valid: z.boolean() })) },
      404: { description: 'Not found', content: J(apiErrorSchema()) },
      429: { description: 'Rate limited', content: J(apiErrorSchema()) },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { code } = c.req.valid('param');
    // G12a (P8): a balance answer is a code-validity oracle. Per (store, address): an hourly lookup ceiling and a much
    // smaller budget of misses (rate-limit.ts), checked before any database read.
    const ip = clientIp(c);
    const retry = await giftCardLookupRetryAfter(ip, st.id);
    if (retry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${retry}s`, { retryAfter: retry });
    const gc = await withStore(st.id, async (tx) => {
      const [g] = await tx.select({ code: s.giftCard.code, balance: s.giftCard.balance, currency: s.giftCard.currency, enabled: s.giftCard.enabled, expiresAt: s.giftCard.expiresAt }).from(s.giftCard).where(eq(s.giftCard.code, code)).limit(1);
      return g ?? null;
    });
    if (!gc) { await recordGiftCardMiss(ip, st.id); return errJson(c, 404, 'GIFT_CARD_NOT_FOUND', 'gift card not found'); }
    const valid = gc.enabled && gc.balance > 0 && (!gc.expiresAt || gc.expiresAt.getTime() > Date.now());
    return c.json({ code: gc.code, balance: gc.balance, currency: gc.currency, valid }, 200);
  },
);

// ── newsletter signup ────────────────────────────────────────────────────────
// SUBSCRIBER-1 (docs/plans/2026-07-19-subscriber-newsletter-waitlist.md):
// persist + enqueue a confirmation email in ONE transaction. The address and
// the email that proves it are committed atomically; the email scheduler owns
// delivery with retry + dead-letter (REL-4). The previous inline Listmonk
// call was silently dropping addresses on every failure mode (no Listmonk
// configured, Listmonk down, DNS-pinned fetch blocked); Listmonk is now a
// best-effort downstream sync pushed by the listmonk-sync job.
//
// Mailbomb guard: a per-IP limit does not stop a distributed attacker from
// repeatedly signing up a victim's address to make us send them confirmation
// emails. The cooldown is checked INSIDE the transaction against
// `last_sent_at` — at most one confirmation per address per hour, in
// addition to the per-IP throttle above.
// Topics are app keys (e.g. 'viewright'), 'restock:<variant id>' or empty for the general newsletter; the topic is shown in
// the confirmation email, so it is limited to those characters and a short length.
export const SignupTopic = z.string().max(64).regex(/^[A-Za-z0-9][A-Za-z0-9:_.-]*$|^$/);
// Free-form signup metadata is bounded: few keys, primitive values, short strings.
export const SignupMeta = z.record(z.string().max(64), z.union([z.string().max(500), z.number(), z.boolean()]))
  .refine((m) => Object.keys(m).length <= 20, { message: 'meta may have at most 20 keys' });

shopExtra.openapi(
  createRoute({
    method: 'post', path: '/v1/shop/newsletter-signup', summary: 'Subscribe an email to the newsletter',
    request: { body: { content: J(z.object({
      // Trim BEFORE validating: a browser text field routinely submits
      // "  user@example.com " and z.email() would reject it outright, so the
      // handler's own .trim() would never see the value. Normalizing at the
      // schema boundary means the 400 is reserved for genuinely malformed
      // addresses.
      email: z.string().trim().pipe(z.email()),
      name: z.string().max(200).optional(),
      // Waitlist vs newsletter (default). Both share this endpoint and the
      // confirmation/unsubscribe plumbing — only `topic` differs.
      kind: z.enum(['newsletter', 'waitlist']).optional(),
      // App key for waitlist (e.g. 'scraperight'); empty string for the
      // general newsletter. Migration 0041 marks topic NOT NULL DEFAULT ''
      // so this collides correctly with the UNIQUE constraint.
      topic: SignupTopic.optional(),
      // Source for analytics + audit. Defaults to 'storefront' for the
      // public route. Other callers (checkout, import) can override.
      source: z.enum(['storefront', 'checkout', 'import', 'api']).optional(),
      meta: SignupMeta.optional(),
      // Turnstile token from the storefront widget; required when the store has
      // a secret (or production with no secret and no TURNSTILE_DISABLED).
      turnstileToken: z.string().max(2048).optional(),
    }).refine(
      // An empty `topic` is the intended value for the general newsletter, but a
      // waitlist with no topic is a waitlist for nothing: it cannot be counted per
      // app, cannot pick a sender or confirm host, and renders "our product" in the
      // confirmation email. Caught here so the row is never written, rather than
      // surfacing later as an untagged entry an operator has to guess about.
      (v) => v.kind !== 'waitlist' || (v.topic ?? '').trim().length > 0,
      { path: ['topic'], message: 'topic is required when kind is "waitlist"' },
    )) } },
    responses: {
      200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) },
      403: { description: 'Bot check failed', content: J(apiErrorSchema()) },
      429: { description: 'Rate limited', content: J(apiErrorSchema()) },
    },
  }),
  async (c) => {
    // 1. Per-IP throttle (gate 1). Same shape as auth.ts's check-email probe.
    const ip = clientIp(c);
    const retry = await newsletterRetryAfter(ip);
    if (retry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${retry}s`, { retryAfter: retry });
    await recordNewsletterAttempt(ip);

    const st = await resolveStoreFromCtx(c);
    // zod-openapi v1 fails to infer valid('json') for this public POST — same
    // shape as the original comment above the inline-Listmonk block. Cast to
    // the validated schema; the request middleware has already parsed it.
    const { email, name, kind = 'newsletter', topic = '', source = 'storefront', meta, turnstileToken } = c.req.valid('json') as {
      email: string; name?: string; kind?: 'newsletter' | 'waitlist'; topic?: string;
      source?: 'storefront' | 'checkout' | 'import' | 'api'; meta?: Record<string, unknown>; turnstileToken?: string;
    };
    // 2. Turnstile (fail closed when configured / production without a secret).
    if (!(await verifyTurnstileToken({ secret: turnstileSecret(st.config), token: turnstileToken ?? null, remoteIp: ip }))) {
      return errJson(c, 403, 'BOT_CHECK_FAILED', 'verification failed');
    }

    // 2. Persist + enqueue in ONE transaction (the whole point — see file
    // header). The upsert semantics by existing status are:
    //   - no row              → insert pending, enqueue confirm
    //   - pending             → do NOT duplicate; re-enqueue only if
    //                           last_sent_at is older than the cooldown
    //   - confirmed           → no-op, no email (don't reveal they're on)
    //   - unsubscribed        → back to pending + re-send confirmation
    //                           (they asked again; re-consent is correct)
    //
    // We do NOT reveal status to the caller — every path returns the same
    // `{ok: true}`. The per-row work is silent; the public response is
    // enumeration-neutral.
    const { enqueued } = await persistSubscriberSignup(st, { email, name, kind, topic, source, meta });

    // `enqueued` is true when a confirmation actually entered the outbox and
    // false on every no-op path (already confirmed, within the cooldown, lost
    // the insert race). It is deliberately NOT surfaced to the caller —
    // returning it would turn this endpoint into a subscription oracle, which
    // is the enumeration leak the constant `{ok: true}` exists to prevent.
    void enqueued;
    return c.json({ ok: true }, 200);
  },
);

const ShippingQuoteIn = z.object({
  country: z.string().length(2),
  items: z.array(z.object({ sku: z.string().min(1), quantity: z.number().int().min(1).max(10000) })).min(1).max(MAX_CART_LINES),
  couponCode: z.string().optional(), couponCodes: CouponCodesIn.optional(), redeemPoints: z.number().int().min(1).optional(),
});

// Quote from server-priced items so shipping thresholds include discounts and tax.
shopExtra.openapi(createRoute({
  method: 'post', path: '/v1/shop/shipping-methods', summary: 'Quote shipping from cart items',
  request: { body: { content: J(ShippingQuoteIn) } },
  responses: {
    200: { description: 'Quoted methods', content: J(ShippingQuoteOut) },
    409: { description: 'Credit quote unavailable', content: J(apiErrorSchema()) },
    429: { description: 'Rate limited', content: J(apiErrorSchema()) },
  },
}), async c => {
  const st = await resolveStoreFromCtx(c);
  const quoteRetry = await consumeShippingQuote(st.id, clientIp(c));
  if (quoteRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many requests — try again in ${quoteRetry}s`, { retryAfter: quoteRetry });
  const body = c.req.valid('json') as z.infer<typeof ShippingQuoteIn>;
  try {
    const result = await withStore(st.id, tx => quoteShippingMethods(tx, st, body.items,
      { country: body.country, couponCode: body.couponCode, couponCodes: body.couponCodes, token: customerToken(c) }));
    return c.json(result, 200);
  } catch (error) {
    if (error instanceof PromotionStackError) return promotionStackErrorJson(c, error);
    throw error;
  }
});

// PAR-01 / PAR-05: contact form (signed confirm-before-deliver) and the
// back-in-stock request endpoints. Mounted here so app.ts needs no edit —
// shopExtra is already on the app.
shopExtra.route('/', contactRoutes);
shopExtra.route('/', restockRoutes);
