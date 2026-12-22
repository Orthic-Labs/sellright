import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, desc, eq, inArray, ne, or, sql } from 'drizzle-orm';
import { deleteCustomerPasskeysForRecovery } from '../auth/passkeys-shop.js';
import { withStore, type Tx } from '../db/client.js';
import { withLockedSet } from '../db/locks.js';
import { resolveStoreFromCtx } from './store-context.js';
import * as s from '../db/schema.js';
import { customerToken, resolveCustomer, type SessionCustomer } from '../auth/session.js';
import { hashPassword, verifyPasswordBounded } from '../auth/password.js';
import { customerCsrfValid, clearCustomerCookies } from '../auth/cookies.js';
import { createHash } from 'node:crypto';
import { revokeDeviceRemote } from '../licensing/device-leases.js';
import { orderHasBackorder, loadOrderFulfillments, loadOrderFulfillmentsBatch, loadOrderLines, loadOrderLinesBatch, summarizeOrderForList, loadOrderPayments, loadOrderPromotionCode, loadOrderCouponCodes, loadOrderStatusFacts, loadOrderStatusFactsBatch } from './order-facts.js';
import { reviewedProductSlugs } from '../reviews/reviews.js';
import { orderProvenanceFilter } from '../auth/order-access.js';
import { apiErrorSchema, errJson } from '../lib/api-error.js';
import { attemptRetryAfter, clientIp } from '../auth/rate-limit.js';
import { appleClientIds, verifyAppleIdentityToken } from '../auth/apple.js';

const hashToken = (t: string) => createHash('sha256').update(t).digest('hex');

const Address = z.object({
  fullName: z.string().max(200).nullable().optional(),
  line1: z.string().min(1).max(200),
  line2: z.string().max(200).nullable().optional(),
  city: z.string().min(1).max(120),
  province: z.string().max(120).nullable().optional(),
  postalCode: z.string().max(40).nullable().optional(),
  country: z.string().min(2).max(2),
  phone: z.string().max(40).nullable().optional(),
  isDefaultShipping: z.boolean().optional(),
  isDefaultBilling: z.boolean().optional(),
});
const errSchema = apiErrorSchema();
const AddressDraft = z.object({
  id: z.string(), storeId: z.string(), customerId: z.string(), sourceKey: z.string(), sourceId: z.string(),
  sourceCustomerId: z.string(), sourceDigest: z.string(),
  fullName: z.string().nullable(), line1: z.string().nullable(), line2: z.string().nullable(),
  city: z.string().nullable(), province: z.string().nullable(), postalCode: z.string().nullable(), phone: z.string().nullable(),
  sourceCountryId: z.string().nullable(), countryCode: z.string().nullable(),
  isDefaultShipping: z.boolean().nullable(), isDefaultBilling: z.boolean().nullable(),
});

async function me(tx: Tx, token: string | null): Promise<SessionCustomer | null> {
  return token ? resolveCustomer(tx, token, false, { renew: false }) : null; // 0108: never row-lock the session inside a business transaction (design §5)
}

export const account = new OpenAPIHono();

account.openapi(createRoute({
  method: 'get', path: '/v1/shop/account/address-drafts', summary: 'My addresses needing completion',
  responses: {
    200: { description: 'Retained drafts; unavailable for checkout', content: { 'application/json': { schema: z.object({ items: z.array(AddressDraft) }) } } },
    401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
  },
}), async c => {
  const st = await resolveStoreFromCtx(c);
  const items = await withStore(st.id, async tx => {
    const cust = await me(tx, customerToken(c));
    if (!cust) return null;
    return tx.select().from(s.customerAddressDraft).where(and(eq(s.customerAddressDraft.storeId, st.id), eq(s.customerAddressDraft.customerId, cust.id)));
  });
  if (items === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
  return c.json({ items }, 200);
});

account.openapi(createRoute({
  method: 'post', path: '/v1/shop/account/address-drafts/{id}/complete', summary: 'Complete my retained address',
  request: { params: z.object({ id: z.guid() }), body: { content: { 'application/json': { schema: Address } } } },
  responses: {
    201: { description: 'Native address created & draft removed atomically', content: { 'application/json': { schema: z.object({ id: z.string() }) } } },
    401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    404: { description: 'Not found', content: { 'application/json': { schema: errSchema } } },
  },
}), async c => {
  const st = await resolveStoreFromCtx(c), { id } = c.req.valid('param'), body = c.req.valid('json');
  // Match erasure's customer/session lock order before inserting a customer FK.
  const customerId = await withStore(st.id, async tx => (await me(tx, customerToken(c)))?.id ?? null);
  const out = customerId === null ? { kind: 'unauth' as const } : await withLockedSet(st.id, { kind: 'customer', customerId }, async tx => {
    const [owner] = await tx.select({ id: s.customer.id }).from(s.customer)
      .where(and(eq(s.customer.storeId, st.id), eq(s.customer.id, customerId))).for('update');
    if (!owner) return { kind: 'unauth' as const };
    const cust = await me(tx, customerToken(c));
    if (!cust || cust.id !== customerId) return { kind: 'unauth' as const };
    const where = and(eq(s.customerAddressDraft.storeId, st.id), eq(s.customerAddressDraft.id, id), eq(s.customerAddressDraft.customerId, cust.id));
    const [draft] = await tx.select({ id: s.customerAddressDraft.id }).from(s.customerAddressDraft).where(where).for('update');
    if (!draft) return { kind: 'missing' as const };
    const [address] = await tx.insert(s.address).values({ storeId: st.id, customerId: cust.id,
      fullName: body.fullName ?? null, line1: body.line1, line2: body.line2 ?? null,
      city: body.city, province: body.province ?? null, postalCode: body.postalCode ?? null,
      country: body.country.toUpperCase(), phone: body.phone ?? null,
      isDefaultShipping: body.isDefaultShipping ?? false, isDefaultBilling: body.isDefaultBilling ?? false,
    }).returning({ id: s.address.id });
    await tx.delete(s.customerAddressDraft).where(where);
    return { kind: 'created' as const, id: address!.id };
  });
  if (out.kind === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
  if (out.kind === 'missing') return errJson(c, 404, 'ADDRESS_DRAFT_NOT_FOUND', 'address draft not found');
  return c.json({ id: out.id }, 201);
});

account.openapi(createRoute({
  method: 'delete', path: '/v1/shop/account/address-drafts/{id}', summary: 'Delete my retained address',
  request: { params: z.object({ id: z.guid() }) },
  responses: {
    200: { description: 'Deleted', content: { 'application/json': { schema: z.object({ ok: z.boolean() }) } } },
    401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    404: { description: 'Not found', content: { 'application/json': { schema: errSchema } } },
  },
}), async c => {
  const st = await resolveStoreFromCtx(c), { id } = c.req.valid('param');
  const out = await withStore(st.id, async tx => {
    const cust = await me(tx, customerToken(c));
    if (!cust) return 'unauth';
    const rows = await tx.delete(s.customerAddressDraft).where(and(eq(s.customerAddressDraft.storeId, st.id), eq(s.customerAddressDraft.customerId, cust.id), eq(s.customerAddressDraft.id, id))).returning({ id: s.customerAddressDraft.id });
    return rows.length ? 'ok' : 'missing';
  });
  if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
  if (out === 'missing') return errJson(c, 404, 'ADDRESS_DRAFT_NOT_FOUND', 'address draft not found');
  return c.json({ ok: true }, 200);
});

// GET /v1/shop/account/orders — R20 parity: paginated (was a hard limit(50)
// with the returned array length silently reported as the total count by
// callers, since there was nothing else to report).
account.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/account/orders', summary: "Current customer's orders",
    request: { query: z.object({
      limit: z.coerce.number().int().min(1).max(50).default(20),
      offset: z.coerce.number().int().min(0).default(0),
    }) },
    responses: {
      200: { description: 'Orders', content: { 'application/json': { schema: z.object({
        items: z.array(z.object({
          code: z.string(), state: z.string(),
          // Wire-facing status split (BREAKING, pre-1.0 — see CHANGELOG.md).
          status: z.enum(['open', 'completed', 'cancelled', 'archived']),
          paymentStatus: z.enum(['pending', 'authorized', 'paid', 'partially_refunded', 'refunded', 'voided', 'failed', 'balance_due']),
          fulfillmentStatus: z.enum(['unfulfilled', 'partially_fulfilled', 'fulfilled', 'partially_delivered', 'delivered']),
          currency: z.string(), grandTotal: z.number().int(), placedAt: z.string().nullable(), lines: z.number().int(),
          // Order history parity with the previous platform's account page: totals breakdown, tracking, line thumbnails and pre-order facts.
          subtotal: z.number().int(), shippingTotal: z.number().int(), taxTotal: z.number().int(), discountTotal: z.number().int(),
          shippingMethodName: z.string().nullable(),
          trackingCode: z.string().nullable(), carrier: z.string().nullable(),
          isPreOrder: z.boolean(), shipDate: z.string().nullable(), shipDateLabel: z.string().nullable(),
          items: z.array(z.object({
            sku: z.string(), name: z.string(), productName: z.string().nullable(), quantity: z.number().int(), unitPrice: z.number().int(), lineTotal: z.number().int(),
            image: z.string().nullable(), isPreOrder: z.boolean(), shipDate: z.string().nullable(), shipDateLabel: z.string().nullable(),
            // #315: lets the order history link each line to its product's write-review entry.
            productSlug: z.string().nullable(), reviewed: z.boolean(),
            /** #446: checkout snapshot. */
            backorder: z.boolean().optional(), shipLabel: z.string().nullable().optional(),
          })),
          /** #446: true when any line is a backorder line. */
          hasBackorder: z.boolean().optional(),
        })),
        total: z.number().int(), limit: z.number().int(), offset: z.number().int(),
      }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { limit, offset } = c.req.valid('query');
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      // WP9.5: a guest order auto-linked to this account purely by email match
      // stays hidden until the account's email is verified. Registration does
      // NOT gate on verification, so without this an attacker who registers a
      // victim's email would see the victim's past guest orders.
      const where = and(
        eq(s.order.customerId, cust.id),
        orderProvenanceFilter(cust),
      );
      const [{ total } = { total: 0 }] = await tx.select({ total: sql<number>`count(*)::int` }).from(s.order).where(where);
      const items = await tx
        .select({
          id: s.order.id, code: s.order.code, state: s.order.state, status: s.order.status, currency: s.order.currency, grandTotal: s.order.grandTotal, placedAt: s.order.placedAt,
          subtotal: s.order.subtotal, shippingTotal: s.order.shippingTotal, taxTotal: s.order.taxTotal, discountTotal: s.order.discountTotal,
          shippingMethodName: s.order.shippingMethodName,
          lines: sql<number>`count(${s.orderLine.id})::int`,
        })
        .from(s.order)
        .leftJoin(s.orderLine, eq(s.orderLine.orderId, s.order.id))
        .where(where)
        .groupBy(s.order.id)
        .orderBy(desc(s.order.createdAt))
        .limit(limit)
        .offset(offset);
      const statusFacts = await loadOrderStatusFactsBatch(tx, items);
      // Three batched reads for the whole page (lines, fulfilments, status), never one per order.
      const ids = items.map((o) => o.id);
      const linesByOrder = await loadOrderLinesBatch(tx, ids);
      const fulfillmentsByOrder = await loadOrderFulfillmentsBatch(tx, ids);
      const reviewedSlugs = await reviewedProductSlugs(tx, cust, [...linesByOrder.values()].flat().flatMap((l) => (l.productSlug ? [l.productSlug] : [])));
      return {
        total,
        items: items.map((o) => {
          const facts = statusFacts.get(o.id)!;
          const lines = linesByOrder.get(o.id) ?? [];
          const list = summarizeOrderForList(lines, fulfillmentsByOrder.get(o.id) ?? []);
          return {
            code: o.code, state: o.state, status: facts.status, paymentStatus: facts.paymentStatus, fulfillmentStatus: facts.fulfillmentStatus, currency: o.currency, grandTotal: o.grandTotal, lines: o.lines, placedAt: o.placedAt ? o.placedAt.toISOString() : null,
            subtotal: o.subtotal, shippingTotal: o.shippingTotal, taxTotal: o.taxTotal, discountTotal: o.discountTotal, shippingMethodName: o.shippingMethodName,
            ...list,
            hasBackorder: orderHasBackorder(lines),
            items: lines.map((l) => ({ backorder: l.backorder, shipLabel: l.shipLabel, sku: l.sku, name: l.name, productName: l.productName, quantity: l.quantity, unitPrice: l.unitPrice, lineTotal: l.lineTotal, image: l.image, isPreOrder: l.isPreOrder, shipDate: l.shipDate, shipDateLabel: l.shipDateLabel, productSlug: l.productSlug, reviewed: !!l.productSlug && reviewedSlugs.has(l.productSlug) })),
          };
        }),
      };
    });
    if (out === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json({ items: out.items, total: out.total, limit, offset }, 200);
  },
);

// GET /v1/shop/account/licenses — issued licenses for the current customer
account.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/account/licenses', summary: "Current customer's licenses",
    responses: {
      200: { description: 'Licenses', content: { 'application/json': { schema: z.object({ items: z.array(z.object({
        licenseKey: z.string(), appKey: z.string(), status: z.string(), seats: z.number().int(),
        updatesUntil: z.string().nullable(), expiresAt: z.string().nullable(), createdAt: z.string(),
        orderCode: z.string().nullable(), latestVersion: z.string().nullable(),
      })) }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      const rows = await tx
        .select({
          licenseKey: s.license.licenseKey, appKey: s.license.appKey, status: s.license.status,
          seats: s.license.seats, updatesUntil: s.license.updatesUntil, expiresAt: s.license.expiresAt,
          createdAt: s.license.createdAt, orderCode: s.order.code,
        })
        .from(s.license)
        .leftJoin(s.order, eq(s.order.id, s.license.orderId))
        .where(and(
          eq(s.license.customerId, cust.id),
          // Same guest-email-match guard as orders: hide licenses from orders
          // auto-linked by unverified email match.
          orderProvenanceFilter(cust),
        ))
        .orderBy(desc(s.license.createdAt))
        .limit(100);
      // latest stable release version per appKey (for "update available" hints)
      const appKeys = [...new Set(rows.map((r) => r.appKey))];
      const latest = new Map<string, string>();
      if (appKeys.length) {
        const rel = await tx
          .select({ appKey: s.appRelease.appKey, version: s.appRelease.version, publishedAt: s.appRelease.publishedAt })
          .from(s.appRelease)
          .where(and(inArray(s.appRelease.appKey, appKeys), eq(s.appRelease.channel, 'stable')))
          .orderBy(desc(s.appRelease.publishedAt));
        for (const r of rel) if (!latest.has(r.appKey)) latest.set(r.appKey, r.version);
      }
      return rows.map((r) => ({
        licenseKey: r.licenseKey, appKey: r.appKey, status: r.status, seats: r.seats,
        updatesUntil: r.updatesUntil ? r.updatesUntil.toISOString() : null,
        expiresAt: r.expiresAt ? r.expiresAt.toISOString() : null,
        createdAt: r.createdAt.toISOString(), orderCode: r.orderCode ?? null,
        latestVersion: latest.get(r.appKey) ?? null,
      }));
    });
    if (out === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json({ items: out }, 200);
  },
);

// GET /v1/shop/account/orders/{code} — R20 parity: full order contract
// (currency/totals/addresses/payments/fulfillments/preorder), matching the
// public receipt (orders.ts) and guest tracking (/v1/shop/track) instead of
// substituting zeros/nulls for fields the adapter had simply never asked for.
account.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/account/orders/{code}', summary: 'Order detail (owned)',
    request: { params: z.object({ code: z.string() }) },
    responses: {
      200: { description: 'Order', content: { 'application/json': { schema: z.object({
        code: z.string(), state: z.string(),
        // Wire-facing status split (BREAKING, pre-1.0 — see CHANGELOG.md).
        status: z.enum(['open', 'completed', 'cancelled', 'archived']),
        paymentStatus: z.enum(['pending', 'authorized', 'paid', 'partially_refunded', 'refunded', 'voided', 'failed', 'balance_due']),
        fulfillmentStatus: z.enum(['unfulfilled', 'partially_fulfilled', 'fulfilled', 'partially_delivered', 'delivered']),
        currency: z.string(),
        shippingMethodName: z.string().nullable(), subtotal: z.number().int(), shippingTotal: z.number().int(), taxTotal: z.number().int(),
        discountTotal: z.number().int(), grandTotal: z.number().int(),
        placedAt: z.string().nullable(),
        shippingAddress: z.any(), billingAddress: z.any(),
        promotionCode: z.string().nullable(), couponCodes: z.array(z.string()),
        payments: z.array(z.object({
          method: z.string(), state: z.string(), amount: z.number().int(),
          providerRef: z.string().nullable(), errorMessage: z.string().nullable(), createdAt: z.string(),
          cardBrand: z.string().nullable(), cardLast4: z.string().nullable(),
        })),
        fulfillments: z.array(z.object({
          state: z.string(), trackingCode: z.string().nullable(), carrier: z.string().nullable(), updatedAt: z.string().nullable(),
        })),
        lines: z.array(z.object({
          sku: z.string(), name: z.string(), productName: z.string().nullable().optional(), quantity: z.number().int(), unitPrice: z.number().int(), lineTotal: z.number().int(),
          image: z.string().nullable(), isPreOrder: z.boolean(), shipDateLabel: z.string().nullable().optional(), shipDate: z.string().nullable(),
          productSlug: z.string().nullable(), reviewed: z.boolean(),
          /** #446: checkout snapshot. Optional so a storefront tolerates an older API. */
          backorder: z.boolean().optional(), shipLabel: z.string().nullable().optional(),
        })),
        /** #446: true when any line is a backorder line. */
        hasBackorder: z.boolean().optional(),
      }) } } },
      404: { description: 'Not found', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { code } = c.req.valid('param');
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return { kind: 'unauth' as const };
      const [order] = await tx.select().from(s.order).where(and(
        eq(s.order.code, code),
        eq(s.order.customerId, cust.id),
        // WP9.5: same email-match suppression as the list — an unverified account
        // cannot open a guest order linked to it purely by email match.
        orderProvenanceFilter(cust),
      )).limit(1);
      if (!order) return { kind: 'notfound' as const };
      const baseLines = await loadOrderLines(tx, order.id);
      // Whether this customer already reviewed each line's product (any status): the review form is refused as a duplicate then.
      const reviewedSlugs = await reviewedProductSlugs(tx, cust, baseLines.flatMap((l) => (l.productSlug ? [l.productSlug] : [])));
      const lines = baseLines.map((l) => ({ ...l, reviewed: !!l.productSlug && reviewedSlugs.has(l.productSlug) }));
      const payments = await loadOrderPayments(tx, order.id);
      const fulfillments = await loadOrderFulfillments(tx, order.id);
      const promotionCode = await loadOrderPromotionCode(tx, order.promotionId);
      const couponCodes = await loadOrderCouponCodes(tx, order);
      const statusFacts = await loadOrderStatusFacts(tx, order);
      return { kind: 'ok' as const, order, lines, payments, fulfillments, promotionCode, couponCodes, statusFacts };
    });
    if (out.kind !== 'ok') return out.kind === 'unauth' ? errJson(c, 404, 'NOT_AUTHENTICATED', 'not authenticated') : errJson(c, 404, 'ORDER_NOT_FOUND', 'order not found');
    return c.json({
      code: out.order.code, state: out.order.state, status: out.statusFacts.status, paymentStatus: out.statusFacts.paymentStatus, fulfillmentStatus: out.statusFacts.fulfillmentStatus, currency: out.order.currency,
      shippingMethodName: out.order.shippingMethodName, subtotal: out.order.subtotal, shippingTotal: out.order.shippingTotal, taxTotal: out.order.taxTotal,
      discountTotal: out.order.discountTotal, grandTotal: out.order.grandTotal,
      placedAt: out.order.placedAt ? out.order.placedAt.toISOString() : null,
      shippingAddress: out.order.shippingAddress ?? null, billingAddress: out.order.billingAddress ?? null,
      promotionCode: out.promotionCode, couponCodes: out.couponCodes,
      payments: out.payments, fulfillments: out.fulfillments, lines: out.lines, hasBackorder: orderHasBackorder(out.lines),
    }, 200);
  },
);

// GET /v1/shop/account/addresses
account.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/account/addresses', summary: 'List addresses',
    responses: {
      200: { description: 'Addresses', content: { 'application/json': { schema: z.object({ items: z.array(z.object({ id: z.string(), fullName: z.string().nullable(), line1: z.string(), line2: z.string().nullable(), city: z.string(), province: z.string().nullable(), postalCode: z.string().nullable(), country: z.string(), phone: z.string().nullable(), isDefaultShipping: z.boolean(), isDefaultBilling: z.boolean() })) }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      return tx.select({
        id: s.address.id, fullName: s.address.fullName, line1: s.address.line1, line2: s.address.line2,
        city: s.address.city, province: s.address.province, postalCode: s.address.postalCode,
        country: s.address.country, phone: s.address.phone,
        isDefaultShipping: s.address.isDefaultShipping, isDefaultBilling: s.address.isDefaultBilling,
      }).from(s.address).where(eq(s.address.customerId, cust.id)).orderBy(desc(s.address.isDefaultShipping));
    });
    if (out === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json({ items: out }, 200);
  },
);

// PATCH /v1/shop/account/me — edit profile (title/firstName/lastName/phone). WP4a.
account.openapi(
  createRoute({
    method: 'patch', path: '/v1/shop/account/me', summary: 'Update profile',
    request: { body: { content: { 'application/json': { schema: z.object({ title: z.string().max(40).nullable().optional(), firstName: z.string().max(120).nullable().optional(), lastName: z.string().max(120).nullable().optional(), phone: z.string().max(40).nullable().optional() }) } } } },
    responses: {
      200: { description: 'Updated', content: { 'application/json': { schema: z.object({ id: z.string(), email: z.string(), title: z.string().nullable(), firstName: z.string().nullable(), lastName: z.string().nullable(), phone: z.string().nullable() }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const body = c.req.valid('json');
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      const patch: Record<string, unknown> = { updatedAt: new Date() };
      // the previous platform's profile form had a Title (Mr/Ms/Dr…); '' clears it. Stored trimmed.
      if (body.title !== undefined) patch.title = body.title?.trim() || null;
      if (body.firstName !== undefined) patch.firstName = body.firstName;
      if (body.lastName !== undefined) patch.lastName = body.lastName;
      if (body.phone !== undefined) patch.phone = body.phone;
      const [row] = await tx.update(s.customer).set(patch).where(eq(s.customer.id, cust.id))
        .returning({ id: s.customer.id, email: s.customer.email, title: s.customer.title, firstName: s.customer.firstName, lastName: s.customer.lastName, phone: s.customer.phone });
      return row ?? null;
    });
    if (out === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json(out, 200);
  },
);

// POST /v1/shop/account/password — change password (verify current first). WP4a.
account.openapi(
  createRoute({
    method: 'post', path: '/v1/shop/account/password', summary: 'Change password',
    request: { body: { content: { 'application/json': { schema: z.object({ currentPassword: z.string().min(1), newPassword: z.string().min(8).max(200) }) } } } },
    responses: {
      200: { description: 'Changed', content: { 'application/json': { schema: z.object({ ok: z.boolean() }) } } },
      401: { description: 'Unauthenticated or wrong current password', content: { 'application/json': { schema: errSchema } } },
      409: { description: 'Password changed meanwhile (CREDENTIAL_CHANGED)', content: { 'application/json': { schema: errSchema } } },
      429: { description: 'Too many attempts', content: { 'application/json': { schema: errSchema } } },
      503: { description: 'Sign-in temporarily saturated; retry', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { currentPassword, newPassword } = c.req.valid('json');
    // 0108 (design §5): identification and the slow password verification outside the mutation transaction, with a
    // non-renewing session read; the transaction then locks the customer FIRST, re-reads the session with a plain
    // SELECT, re-checks the hash snapshot (a reset that committed meanwhile wins), then changes the password, ends
    // every passkey and pending passkey authorization (§4) and revokes the other sessions — atomically.
    const tok = customerToken(c);
    const probe = await withStore(st.id, async (tx) => (tok ? await me(tx, tok) : null));
    if (!probe) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    // Every attempt (the current-password check included) is counted per customer before any password work, so a
    // held session cannot be used to guess the current password. Same helper the email-change request uses.
    const attemptRetry = await attemptRetryAfter(clientIp(c), `password-change:${st.id}:${probe.id}`);
    if (attemptRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${attemptRetry}s`, { retryAfter: attemptRetry });
    const verifiedHash = (await withStore(st.id, async (tx) => (await tx.select({ passwordHash: s.customer.passwordHash }).from(s.customer).where(eq(s.customer.id, probe.id)).limit(1))[0]?.passwordHash)) ?? null;
    const verified = await verifyPasswordBounded(currentPassword, verifiedHash);
    if (verified === 'busy') {
      c.header('Retry-After', '2');
      return errJson(c, 503, 'BUSY', 'sign-in is busy — try again in a moment');
    }
    if (!verified) return errJson(c, 401, 'PASSWORD_INCORRECT', 'current password is incorrect');
    const hash = await hashPassword(newPassword);
    const out = await withStore(st.id, async (tx): Promise<'unauth' | 'changed' | 'ok'> => {
      const [locked] = await tx.select({ id: s.customer.id, passwordHash: s.customer.passwordHash }).from(s.customer).where(eq(s.customer.id, probe.id)).limit(1).for('update');
      if (!locked) return 'unauth';
      if (locked.passwordHash !== verifiedHash) return 'changed';
      const [live] = await tx.select({ id: s.session.id }).from(s.session).where(and(
        eq(s.session.tokenHash, hashToken(tok!)), eq(s.session.customerId, locked.id), eq(s.session.storeId, st.id),
        sql`${s.session.expiresAt} > clock_timestamp()`, or(sql`${s.session.legacyExpiresAt} IS NULL`, sql`${s.session.legacyExpiresAt} > clock_timestamp()`),
      )).limit(1);
      if (!live) return 'unauth';
      await tx.update(s.customer).set({ passwordHash: hash, updatedAt: new Date() }).where(eq(s.customer.id, locked.id));
      await deleteCustomerPasskeysForRecovery(tx, st.id, locked.id);
      // Invalidate OTHER sessions for this customer; the current token stays valid.
      await tx.delete(s.session).where(and(eq(s.session.customerId, locked.id), sql`${s.session.tokenHash} <> ${hashToken(tok!)}`));
      return 'ok';
    });
    if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (out === 'changed') return errJson(c, 409, 'CREDENTIAL_CHANGED', 'your password changed meanwhile — sign in again');
    return c.json({ ok: true }, 200);
  },
);

// POST /v1/shop/account/apple — link a verified Apple identity to the signed-in account (#349). The session is the
// proof of the mailbox, which is why this is the only way an existing account gains a Sign in with Apple identity when
// Apple hands the store a Hide My Email relay address (sign-in never links by relay address). Same audience rules as
// POST /v1/shop/auth/apple. An unverified account is refused: its holder has not proven the mailbox, and a binding made
// now would carry over to whoever verifies the address later.
account.openapi(
  createRoute({
    method: 'post', path: '/v1/shop/account/apple', summary: 'Link Sign in with Apple to my account',
    request: { body: { content: { 'application/json': { schema: z.object({ identityToken: z.string().min(20).max(16384) }) } } } },
    responses: {
      200: { description: 'Linked (also when this account already holds this Apple identity)', content: { 'application/json': { schema: z.object({ linked: z.literal(true) }) } } },
      401: { description: 'Unauthenticated, or invalid Apple identity token (APPLE_TOKEN_INVALID)', content: { 'application/json': { schema: errSchema } } },
      403: { description: 'CSRF', content: { 'application/json': { schema: errSchema } } },
      409: { description: 'Not configured (APPLE_SIGNIN_NOT_CONFIGURED), email unverified (EMAIL_UNVERIFIED), this Apple identity belongs to another account (APPLE_ALREADY_LINKED), or this account holds a different one (APPLE_ACCOUNT_MISMATCH)', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const tok = customerToken(c);
    // Authenticate BEFORE CSRF so an unauthenticated request gets 401 (not 403).
    if (!tok) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (!customerCsrfValid(c)) return errJson(c, 403, 'CSRF_INVALID', 'invalid CSRF token');
    // An invalid or expired session answers 401 before anything about the store's Apple setup or the identity token.
    if (!(await withStore(st.id, (tx) => resolveCustomer(tx, tok, false, { renew: false })))) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    const audiences = appleClientIds(st.config);
    if (!audiences.length) return errJson(c, 409, 'APPLE_SIGNIN_NOT_CONFIGURED', 'Sign in with Apple is not configured for this store');
    const { identityToken } = c.req.valid('json');
    let apple: Awaited<ReturnType<typeof verifyAppleIdentityToken>> = null;
    for (const aud of audiences) {
      apple = await verifyAppleIdentityToken(identityToken, aud);
      if (apple) break;
    }
    if (!apple) return errJson(c, 401, 'APPLE_TOKEN_INVALID', 'invalid Apple identity token');
    const sub = apple.sub;
    type LinkOutcome = 'unauth' | 'unverified' | 'ok' | 'taken' | 'other';
    let out: LinkOutcome;
    try {
      out = await withStore(st.id, async (tx): Promise<LinkOutcome> => {
        const cust = await me(tx, tok);
        if (!cust) return 'unauth';
        // Lock the account row: a concurrent link or sign-in that binds it waits, then sees the binding.
        const [row] = (await tx.execute(sql`SELECT email_verified, apple_user_id FROM customer WHERE id = ${cust.id} AND store_id = ${st.id} LIMIT 1 FOR UPDATE`)).rows as Array<{ email_verified: boolean; apple_user_id: string | null }>;
        if (!row) return 'unauth';
        if (!row.email_verified) return 'unverified';
        if (row.apple_user_id === sub) return 'ok';
        if (row.apple_user_id) return 'other';
        const linked = (await tx.execute(sql`
          UPDATE customer SET apple_user_id = ${sub}, updated_at = now()
          WHERE id = ${cust.id} AND store_id = ${st.id} AND apple_user_id IS NULL
            AND NOT EXISTS (SELECT 1 FROM customer o WHERE o.store_id = ${st.id} AND o.apple_user_id = ${sub})
          RETURNING id`)).rows;
        return linked.length ? 'ok' : 'taken';
      });
    } catch (e) {
      // Two accounts racing to claim one Apple subject: the per-store unique index lets exactly one win.
      const code = (e as { code?: string; cause?: { code?: string } } | null);
      if ((code?.code ?? code?.cause?.code) === '23505') return errJson(c, 409, 'APPLE_ALREADY_LINKED', 'this Apple account is already linked to another account');
      throw e;
    }
    if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (out === 'unverified') return errJson(c, 409, 'EMAIL_UNVERIFIED', 'verify your email address before linking Apple');
    if (out === 'taken') return errJson(c, 409, 'APPLE_ALREADY_LINKED', 'this Apple account is already linked to another account');
    if (out === 'other') return errJson(c, 409, 'APPLE_ACCOUNT_MISMATCH', 'this account is already linked to a different Apple account');
    return c.json({ linked: true as const }, 200);
  },
);

// POST /v1/shop/account/addresses — create. WP4a.
account.openapi(
  createRoute({
    method: 'post', path: '/v1/shop/account/addresses', summary: 'Add address',
    request: { body: { content: { 'application/json': { schema: Address } } } },
    responses: {
      201: { description: 'Created', content: { 'application/json': { schema: z.object({ id: z.string() }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const body = c.req.valid('json');
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      const [row] = await tx.insert(s.address).values({
        storeId: st.id, customerId: cust.id,
        fullName: body.fullName ?? null, line1: body.line1, line2: body.line2 ?? null,
        city: body.city, province: body.province ?? null, postalCode: body.postalCode ?? null,
        country: body.country.toUpperCase(), phone: body.phone ?? null,
        isDefaultShipping: body.isDefaultShipping ?? false, isDefaultBilling: body.isDefaultBilling ?? false,
      }).returning({ id: s.address.id });
      return row!.id;
    });
    if (out === null) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json({ id: out }, 201);
  },
);

// PATCH /v1/shop/account/addresses/{id} — update (own only). WP4a.
account.openapi(
  createRoute({
    method: 'patch', path: '/v1/shop/account/addresses/{id}', summary: 'Update address',
    request: { params: z.object({ id: z.guid() }), body: { content: { 'application/json': { schema: Address.partial() } } } },
    responses: {
      200: { description: 'Updated', content: { 'application/json': { schema: z.object({ ok: z.boolean() }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
      404: { description: 'Not found', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { id } = c.req.valid('param');
    const body = c.req.valid('json');
    const out = await withStore(st.id, async (tx): Promise<'unauth' | 'notfound' | 'ok'> => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return 'unauth';
      const patch: Record<string, unknown> = {};
      for (const k of ['fullName', 'line1', 'line2', 'city', 'province', 'postalCode', 'phone', 'isDefaultShipping', 'isDefaultBilling'] as const) {
        if (body[k] !== undefined) patch[k] = body[k];
      }
      if (body.country !== undefined) patch.country = body.country.toUpperCase();
      if (Object.keys(patch).length === 0) return 'ok';
      // Ownership: customerId in the WHERE (RLS already scopes to the store).
      const res = await tx.update(s.address).set(patch).where(and(eq(s.address.id, id), eq(s.address.customerId, cust.id))).returning({ id: s.address.id });
      return res.length ? 'ok' : 'notfound';
    });
    if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (out === 'notfound') return errJson(c, 404, 'ADDRESS_NOT_FOUND', 'address not found');
    return c.json({ ok: true }, 200);
  },
);

// DELETE /v1/shop/account/addresses/{id} — delete (own only). WP4a.
account.openapi(
  createRoute({
    method: 'delete', path: '/v1/shop/account/addresses/{id}', summary: 'Delete address',
    request: { params: z.object({ id: z.guid() }) },
    responses: {
      200: { description: 'Deleted', content: { 'application/json': { schema: z.object({ ok: z.boolean() }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
      404: { description: 'Not found', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { id } = c.req.valid('param');
    const out = await withStore(st.id, async (tx): Promise<'unauth' | 'notfound' | 'ok'> => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return 'unauth';
      const res = await tx.delete(s.address).where(and(eq(s.address.id, id), eq(s.address.customerId, cust.id))).returning({ id: s.address.id });
      return res.length ? 'ok' : 'notfound';
    });
    if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (out === 'notfound') return errJson(c, 404, 'ADDRESS_NOT_FOUND', 'address not found');
    return c.json({ ok: true }, 200);
  },
);

// GET /v1/shop/account/export — GDPR data portability: the customer's own
// profile, addresses, and an order-history summary as a single JSON export.
// Order line detail is intentionally excluded (the /account/orders/{code}
// route already exposes it); this is a portable snapshot, not a full re-dump
// of every relational table.
account.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/account/export', summary: 'Export my data (GDPR)',
    responses: {
      200: {
        description: 'Export', content: { 'application/json': { schema: z.object({
          exportedAt: z.string(),
          addressDrafts: z.array(AddressDraft),
          profile: z.object({ id: z.string(), email: z.string(), firstName: z.string().nullable(), lastName: z.string().nullable(), phone: z.string().nullable(), createdAt: z.string().nullable() }),
          addresses: z.array(z.object({ id: z.string(), fullName: z.string().nullable(), line1: z.string(), line2: z.string().nullable(), city: z.string(), province: z.string().nullable(), postalCode: z.string().nullable(), country: z.string(), phone: z.string().nullable(), isDefaultShipping: z.boolean(), isDefaultBilling: z.boolean() })),
          orders: z.array(z.object({ code: z.string(), state: z.string(), grandTotal: z.number().int(), placedAt: z.string().nullable() })),
        }) } },
      },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const out = await withStore(st.id, async (tx) => {
      const cust = await me(tx, customerToken(c));
      if (!cust) return null;
      const [profile] = await tx.select({
        id: s.customer.id, email: s.customer.email, firstName: s.customer.firstName,
        lastName: s.customer.lastName, phone: s.customer.phone, createdAt: s.customer.createdAt,
      }).from(s.customer).where(eq(s.customer.id, cust.id)).limit(1);
      const addresses = await tx.select({
        id: s.address.id, fullName: s.address.fullName, line1: s.address.line1, line2: s.address.line2,
        city: s.address.city, province: s.address.province, postalCode: s.address.postalCode,
        country: s.address.country, phone: s.address.phone,
        isDefaultShipping: s.address.isDefaultShipping, isDefaultBilling: s.address.isDefaultBilling,
      }).from(s.address).where(eq(s.address.customerId, cust.id));
      const orders = await tx.select({
        code: s.order.code, state: s.order.state, grandTotal: s.order.grandTotal, placedAt: s.order.placedAt,
      }).from(s.order).where(and(eq(s.order.customerId, cust.id), orderProvenanceFilter(cust))).orderBy(desc(s.order.createdAt));
      const addressDrafts = await tx.select().from(s.customerAddressDraft).where(and(eq(s.customerAddressDraft.storeId, st.id), eq(s.customerAddressDraft.customerId, cust.id)));
      return { profile, addresses, addressDrafts, orders };
    });
    if (out === null || !out.profile) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    return c.json({
      exportedAt: new Date().toISOString(),
      profile: { ...out.profile, createdAt: out.profile.createdAt ? out.profile.createdAt.toISOString() : null },
      addresses: out.addresses,
      addressDrafts: out.addressDrafts,
      orders: out.orders.map((o) => ({ ...o, placedAt: o.placedAt ? o.placedAt.toISOString() : null })),
    }, 200);
  },
);

// DELETE /v1/shop/account — GDPR erasure (COMP-2). Hard-deletes the customer
// row and every PII-bearing table that references it; ORDERS are financial
// records so they are ANONYMIZED (customerId + snapshot email/name nulled/
// scrubbed) rather than deleted — order history/accounting must survive an
// erasure request. Refuses (409) if the customer has a non-canceled
// subscription: an active Stripe subscription needs to be cancelled first so
// billing doesn't keep firing against a customer row that no longer exists
// (safer than silently cancelling on the customer's behalf inside a delete
// call — cancellation has its own confirmation UX elsewhere).
account.openapi(
  createRoute({
    method: 'delete', path: '/v1/shop/account', summary: 'Delete my account (GDPR erasure)',
    responses: {
      200: { description: 'Deleted', content: { 'application/json': { schema: z.object({ deleted: z.boolean() }) } } },
      401: { description: 'Unauthenticated', content: { 'application/json': { schema: errSchema } } },
      403: { description: 'CSRF', content: { 'application/json': { schema: errSchema } } },
      409: { description: 'Active subscription must be cancelled first', content: { 'application/json': { schema: errSchema } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    // Authenticate BEFORE CSRF so an unauthenticated request gets 401 (not 403).
    if (!customerToken(c)) return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (!customerCsrfValid(c)) return errJson(c, 403, 'CSRF_INVALID', 'invalid CSRF token');
    // Peek the customer unlocked to name the lock subject (STOREKIT §5.3). The set
    // re-resolves the session under the locks; a customer that moved restarts as 'unauth'.
    type ErasureOutcome = 'unauth' | 'unverified' | 'active_subscription' | 'ok';
    const peekedId = await withStore(st.id, async (tx) => (await me(tx, customerToken(c)))?.id ?? null);
    const out: ErasureOutcome = peekedId === null ? 'unauth' : await withLockedSet(st.id, { kind: 'customer', customerId: peekedId }, async (tx): Promise<ErasureOutcome> => {
      // Commerce locks come first; then serialize credentials, token claims and
      // session creation before me() can refresh a session that erasure removes.
      const [lockedCustomer] = await tx.select({ id: s.customer.id }).from(s.customer)
        .where(and(eq(s.customer.storeId, st.id), eq(s.customer.id, peekedId))).limit(1).for('update');
      if (!lockedCustomer) return 'unauth';
      const cust = await me(tx, customerToken(c));
      if (!cust || cust.id !== peekedId) return 'unauth';
      // Erasure affects email-keyed mail and guest orders, so require proof of
      // mailbox control before deleting data linked by email alone.
      if (!cust.emailVerified) return 'unverified';

      const activeSub = await tx.select({ id: s.subscription.id })
        .from(s.subscription)
        .where(and(eq(s.subscription.customerId, cust.id), ne(s.subscription.status, 'canceled')))
        .limit(1);
      if (activeSub.length) return 'active_subscription';

      // Anonymize orders FIRST (order rows are kept — financial records — but
      // scrubbed of the PII that links them back to this person).
      const erasedOrderIds = (await tx.select({ id: s.order.id }).from(s.order)
        .where(and(eq(s.order.storeId, st.id), eq(s.order.customerId, cust.id), orderProvenanceFilter(cust)))).map((o) => o.id);
      await tx.update(s.order)
        .set({
          customerId: null,
          shippingAddress: null,
          billingAddress: null,
          metadata: sql`coalesce(${s.order.metadata}, '{}'::jsonb) || jsonb_build_object('anonymized_at', now())`,
        })
        .where(and(eq(s.order.customerId, cust.id), orderProvenanceFilter(cust)));

      // Order-edit history and address audit rows snapshot the same address
      // PII. Drop the personal fields; amounts/lines/totals stay. Scoped to the
      // orders just anonymized (proven ownership only), explicit store predicate.
      if (erasedOrderIds.length) {
        await tx.update(s.orderEdit)
          .set({
            before: sql`(${s.orderEdit.before}::jsonb - 'shippingAddress' - 'billingAddress' - 'addresses')`,
            after: sql`(${s.orderEdit.after}::jsonb - 'shippingAddress' - 'billingAddress' - 'addresses')`,
            reason: null,
          })
          .where(and(eq(s.orderEdit.storeId, st.id), inArray(s.orderEdit.orderId, erasedOrderIds)));
        await tx.update(s.auditLog)
          .set({ data: sql`(coalesce(${s.auditLog.data}::jsonb, '{}'::jsonb) - 'before' - 'after' - 'reason')` })
          .where(and(eq(s.auditLog.storeId, st.id), eq(s.auditLog.entity, 'order'), eq(s.auditLog.action, 'edit_address'),
            inArray(s.auditLog.entityId, erasedOrderIds)));
        await tx.execute(sql`UPDATE imported_order_modification SET shipping_address_change = NULL, billing_address_change = NULL, source_record = '{}'
          WHERE store_id = ${st.id} AND order_id IN ${erasedOrderIds} AND (shipping_address_change IS NOT NULL OR billing_address_change IS NOT NULL)`);
      }

      // Account erasure hardening: tombstone every device lease on every
      // license this account owns BEFORE unlinking the license from the
      // customer below — once customerId is nulled there is no way to find
      // these rows again (no customer left to look them up by, no session/
      // portal access to the account, and support has lost the link too).
      // Reuses `revokeDeviceRemote` (the same function the account-facing
      // "remove device" route calls) rather than duplicating its
      // state='revoked' + generation-bump + pool-slot-free logic — two copies
      // of that logic could drift. All of this runs inside the SAME
      // transaction as the rest of erasure, so it cannot half-apply: either
      // every activation is revoked and the customer is deleted, or neither
      // happens (the withStore transaction wraps the whole handler).
      const ownedLicenses = await tx.select({ id: s.license.id })
        .from(s.license).leftJoin(s.order, eq(s.order.id, s.license.orderId)).where(and(eq(s.license.customerId, cust.id), orderProvenanceFilter(cust)));
      for (const lic of ownedLicenses) {
        const activeActivations = await tx.select({ id: s.licenseActivation.id })
          .from(s.licenseActivation)
          .where(and(eq(s.licenseActivation.licenseId, lic.id), eq(s.licenseActivation.state, 'active')));
        for (const activation of activeActivations) {
          await revokeDeviceRemote(tx, { storeId: st.id, licenseId: lic.id, activationId: activation.id });
        }
      }

      // Contact PII captured at checkout (metadata.contact.email, …) is scrubbed from the erased orders
      // too, not only addresses/customerId. Done AFTER the licence lookup above: its provenance filter
      // reads metadata.contact.email. Financial/legal fields (totals, legal_acceptance, loyalty) stay.
      if (erasedOrderIds.length) {
        await tx.update(s.order)
          .set({ metadata: sql`(coalesce(${s.order.metadata}, '{}'::jsonb) - 'contact' - 'email' - 'phone' - 'customerEmail' - 'guestEmail' - 'customerName' - 'customerNote')` })
          .where(and(eq(s.order.storeId, st.id), inArray(s.order.id, erasedOrderIds)));
      }

      // Unproven old-mailbox links may still reference this account. Detach
      // them without scrubbing the real shopper's order/address data.
      await tx.update(s.order).set({ customerId: null }).where(eq(s.order.customerId, cust.id));

      // Null customer refs that are allowed to be null (kept for reporting/
      // audit shape) before deleting rows that hard-require the FK.
      await tx.update(s.giftCard).set({ customerId: null }).where(eq(s.giftCard.customerId, cust.id));
      await tx.update(s.promotionUsage).set({ customerId: null }).where(eq(s.promotionUsage.customerId, cust.id));
      await tx.update(s.subscription).set({ customerId: null }).where(eq(s.subscription.customerId, cust.id));
      await tx.update(s.license).set({ customerId: null }).where(eq(s.license.customerId, cust.id));
      // The App Store purchase stays bound to its licence, like the licence itself; only the person goes.
      await tx.execute(sql`UPDATE storekit_purchase SET customer_id = NULL WHERE store_id = ${st.id} AND customer_id = ${cust.id}`);

      // Hard-delete PII-bearing / access-granting rows.
      // Loyalty points are personal, non-transferable value: erasure forfeits
      // them. The ledger is append-only (UPDATE rejected), so the rows go.
      await tx.delete(s.loyaltyLedger).where(eq(s.loyaltyLedger.customerId, cust.id));
      // Reviews carry the author's name + email: erasure removes them (REWARDS-1).
      await tx.delete(s.productReview).where(and(eq(s.productReview.storeId, st.id), or(eq(s.productReview.customerId, cust.id), eq(s.productReview.authorEmail, cust.email))));
      // Verification attempts say what this person is (student, military, ...): personal data, no record anyone must keep.
      await tx.execute(sql`DELETE FROM sheerid_verification WHERE store_id = ${st.id} AND customer_id = ${cust.id}`);
      await tx.delete(s.paymentMethod).where(eq(s.paymentMethod.customerId, cust.id));
      await tx.delete(s.customerToken).where(eq(s.customerToken.customerId, cust.id));
      await tx.delete(s.session).where(eq(s.session.customerId, cust.id));
      await tx.update(s.cart).set({ customerId: null }).where(eq(s.cart.customerId, cust.id)); // cart TTL job reaps it
      await tx.delete(s.address).where(eq(s.address.customerId, cust.id));
      await tx.delete(s.customerAddressDraft).where(and(eq(s.customerAddressDraft.storeId, st.id), eq(s.customerAddressDraft.customerId, cust.id)));

      // Email outbox rows are queued/sent mail keyed by recipient address, not
      // customerId — they'd otherwise survive erasure holding this person's
      // email + rendered message body forever. Scrub the recipient and payload
      // rather than deleting: sent/delivery history stays auditable for
      // deliverability/ops without retaining the readable address or content.
      await tx.update(s.emailOutbox)
        .set({ recipient: 'erased@deleted.invalid', payload: sql`jsonb_build_object('erased', true)` })
        // The team's copy of a contact message goes to the store but names this person in reply-to and body.
        .where(and(eq(s.emailOutbox.storeId, st.id), or(eq(s.emailOutbox.recipient, cust.email), sql`${s.emailOutbox.payload} ->> 'replyTo' = ${cust.email}`)));

      // Marketing subscriptions (newsletter/waitlist) are opt-in PII keyed by
      // email, independent of the customer row — erasure must remove them too,
      // not just the shop account.
      await tx.delete(s.subscriber).where(and(eq(s.subscriber.storeId, st.id), eq(s.subscriber.email, cust.email)));

      // Tables that hold the address as text, without a customer reference (#505). Both forms store it lower-cased.
      await tx.execute(sql`DELETE FROM restock_request WHERE store_id = ${st.id} AND email = ${cust.email}`);
      await tx.execute(sql`DELETE FROM contact_submission WHERE store_id = ${st.id} AND email = ${cust.email}`);
      await tx.execute(sql`UPDATE cart SET email = NULL WHERE store_id = ${st.id} AND lower(btrim(email)) = ${cust.email}`);
      // The audit trail stays, under the customer's id instead of the address.
      await tx.execute(sql`UPDATE audit_log SET actor = ${'customer:' + cust.id} WHERE store_id = ${st.id} AND actor = ${cust.email}`);
      await tx.execute(sql`UPDATE audit_log SET data = data - 'email' - 'previousEmail'
        WHERE store_id = ${st.id} AND entity = 'customer' AND entity_id = ${cust.id} AND action = 'email_changed'`);

      await tx.delete(s.customer).where(eq(s.customer.id, cust.id));
      return 'ok';
    });
    if (out === 'unauth') return errJson(c, 401, 'NOT_AUTHENTICATED', 'not authenticated');
    if (out === 'unverified') return errJson(c, 403, 'EMAIL_NOT_VERIFIED', 'Verify your email before deleting your account.');
    if (out === 'active_subscription') return errJson(c, 409, 'ACTIVE_SUBSCRIPTION_EXISTS', 'cancel your active subscription before deleting your account');
    clearCustomerCookies(c);
    return c.json({ deleted: true }, 200);
  },
);
