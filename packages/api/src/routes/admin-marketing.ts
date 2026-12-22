import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { randomBytes } from 'node:crypto';
import { and, desc, eq, inArray, ne, sql } from 'drizzle-orm';
import { withStore, type Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import { safeOutboundFetch } from '../security/outbound-url.js';
import { safeUrlFromAdmin } from './admin-outbound-url.js';
import { hasPgCode } from '../db/locks.js';
import { withRequestDeadline } from '../security/request-deadline.js';
import { broadcastStoreCacheInvalidation } from '../store-context.js';
import { HttpError, J, errBody, money, requireAdmin, requireStore, requireWrite, requireManage, requireHuman, requirePermission, guard, Page } from './admin-helpers.js';
import { err as logErr } from '../lib/logger.js';
import { applyGiftCardAdjust } from './admin-marketing-gift-card.js';
import { syncPromotionAffiliate } from '../affiliate/onboarding.js';

export const adminMarketing = new OpenAPIHono();

/** What a Postgres integer column holds: a larger number is the client's error, not a failure of the database. */
const INT4_MAX = 2_147_483_647;
const int4 = money.min(-INT4_MAX - 1).max(INT4_MAX);
/** The time an admin typed, or null for none. An unreadable one is the admin's error. */
function dateFrom(value: string | null | undefined, param: string): Date | null {
  if (!value) return null;
  const at = new Date(value);
  if (Number.isNaN(at.getTime())) throw new HttpError(400, 'invalid request', 'VALIDATION_ERROR', param);
  return at;
}

/** Serialises changes of a store's discount codes (there is no unique constraint) and refuses one that is taken: a shopper's
 *  code must name one discount. */
async function assertDiscountCodeFree(tx: Tx, storeId: string, code: string, exceptId?: string): Promise<void> {
  await tx.execute(sql`SELECT pg_advisory_xact_lock(hashtextextended(${'discount-codes:' + storeId}, 0))`);
  const [dupe] = await tx.select({ id: s.promotion.id }).from(s.promotion)
    .where(and(eq(s.promotion.storeId, storeId), eq(s.promotion.code, code), exceptId === undefined ? undefined : ne(s.promotion.id, exceptId))).limit(1);
  if (dupe) throw new HttpError(409, `discount code already exists: ${code}`);
}

// ── discounts manager ────────────────────────────────────────────────────────
// Admin API naming: the primary surface is `/v1/admin/discounts` — matches
// what the admin dashboard has always CALLED this feature
// (packages/admin/src/pages/Discounts.tsx) even though the route itself used
// to say "promotions". `/v1/admin/promotions*` remains mounted below as a
// DEPRECATED ALIAS (`deprecated: true` in its OpenAPI entry) for one release,
// with its handler body kept byte-for-byte identical to the `/discounts`
// version so the two paths can't drift, then removed. BREAKING (pre-1.0, see
// CHANGELOG.md): new API consumers should call `/discounts`.
const promoBodyBase = z.object({
  code: z.string().min(1).max(100).nullable().optional(), // null/omitted = AUTOMATIC discount
  type: z.enum(['percentage', 'fixed', 'free_shipping']),
  value: int4.default(0), // percentage: 0–100; fixed: cents
  // R24: layer free shipping on top of a percentage/fixed discount (DD's
  // combined discount + free_shipping action pair). Redundant (but harmless)
  // when type is already 'free_shipping'.
  freeShipping: z.boolean().default(false),
  conditions: z.array(z.unknown()).max(100).nullable().optional(),
  usageLimit: int4.nullable().optional(),
  perCustomerUsageLimit: int4.nullable().optional(),
  priority: int4.optional(), // automatic-discount tie-break (higher wins)
  exclusionGroup: z.string().max(100).nullable().optional(),
  startsAt: z.string().max(64).nullable().optional(),
  endsAt: z.string().max(64).nullable().optional(),
  enabled: z.boolean().default(true),
  // PAR affiliate parity: binding a recipient email auto-onboards the affiliate
  // (welcome mail) and rotates the access token on recipient change.
  affiliateEmail: z.string().email().max(320).nullable().optional(),
});
// #383: usage on a Cancelled order does not count (the previous platform coupon-validation.service.ts). promotion.used_count is a
// monotonic counter, so the shown/enforced figure is used_count less the ledger rows of Cancelled orders
// (money/promotion-resolver.ts applies the same subtraction to the limit check).
async function cancelledUsage(tx: Tx, promotionIds: string[]): Promise<Map<string, number>> {
  if (!promotionIds.length) return new Map();
  const rows = await tx.select({ id: s.promotionUsage.promotionId, n: sql<number>`count(*)::int` }).from(s.promotionUsage)
    .innerJoin(s.order, eq(s.order.id, s.promotionUsage.orderId))
    .where(and(inArray(s.promotionUsage.promotionId, promotionIds), eq(s.order.state, 'Cancelled')))
    .groupBy(s.promotionUsage.promotionId);
  return new Map(rows.map((r) => [r.id, r.n]));
}
// Percentage promotions must stay within 0–100; anything higher (or negative)
// can drive a negative order total downstream (money/totals.ts).
function checkPromoValueBound(type: string | undefined, value: number | undefined, ctx: z.RefinementCtx): void {
  if (type === 'percentage' && value !== undefined && (value < 0 || value > 100)) {
    ctx.addIssue({ code: z.ZodIssueCode.custom, path: ['value'], message: 'percentage promotion value must be between 0 and 100' });
  }
}
// PATCH body: every field optional with NO defaults. Zod 4 keeps `.default()` through `.partial()`, so a bare
// { enabled: false } used to also write value = 0 / freeShipping = false and a bare { value } re-enabled a disabled
// discount. Re-declare the defaulted fields as plain schemas before `.partial()` so only fields in the request apply.
const promoPatchBody = promoBodyBase.extend({ value: int4, freeShipping: z.boolean(), enabled: z.boolean() }).partial();
const promoBody = promoBodyBase.superRefine((val, ctx) => checkPromoValueBound(val.type, val.value, ctx));

for (const path of ['/v1/admin/discounts', '/v1/admin/promotions']) {
  const deprecated = path === '/v1/admin/promotions';
  const dep = deprecated ? { deprecated: true as const, description: 'Deprecated alias for GET /v1/admin/discounts — will be removed in a future release.' } : {};
  adminMarketing.openapi(
    createRoute({
      method: 'get', path, summary: 'List discounts', ...dep,
      responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
    }),
    async (c) => guard(c, async () => {
      const { admin } = await requireAdmin(c);
      const st = requireStore(admin, c);
      const items = await withStore(st.storeId, async (tx) => {
        const rows = await tx.select({ id: s.promotion.id, code: s.promotion.code, type: s.promotion.type, value: s.promotion.value, freeShipping: s.promotion.freeShipping, enabled: s.promotion.enabled, usedCount: s.promotion.usedCount, usageLimit: s.promotion.usageLimit, perCustomerUsageLimit: s.promotion.perCustomerUsageLimit, startsAt: s.promotion.startsAt, endsAt: s.promotion.endsAt })
          .from(s.promotion).orderBy(desc(s.promotion.enabled), s.promotion.code, s.promotion.id);
        const cancelled = await cancelledUsage(tx, rows.map((r) => r.id));
        return rows.map((r) => ({ ...r, usedCount: Math.max(0, r.usedCount - (cancelled.get(r.id) ?? 0)) }));
      });
      return c.json({ items: items.map((p) => ({ ...p, startsAt: p.startsAt?.toISOString() ?? null, endsAt: p.endsAt?.toISOString() ?? null })) }, 200);
    }),
  );

  adminMarketing.openapi(
    createRoute({
      method: 'post', path, summary: 'Create a discount',
      ...(deprecated ? { deprecated: true as const, description: 'Deprecated alias for POST /v1/admin/discounts — will be removed in a future release.' } : {}),
      request: { body: { content: J(promoBody) } },
      responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 409: { description: 'Code exists', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
    }),
    async (c) => guard(c, async () => {
      const { admin } = await requireAdmin(c);
      const st = requireStore(admin, c); requireWrite(st);
      const b = c.req.valid('json');
      const startsAt = dateFrom(b.startsAt, 'startsAt'), endsAt = dateFrom(b.endsAt, 'endsAt');
      const res = await withStore(st.storeId, async (tx) => {
        if (b.code) await assertDiscountCodeFree(tx, st.storeId, b.code);
        const [p] = await tx.insert(s.promotion).values({
          storeId: st.storeId, code: b.code ?? null, type: b.type, value: b.value, freeShipping: b.freeShipping ?? false,
          conditions: b.conditions ?? null, usageLimit: b.usageLimit ?? null, perCustomerUsageLimit: b.perCustomerUsageLimit ?? null,
          priority: b.priority ?? 0, exclusionGroup: b.exclusionGroup ?? null,
          startsAt, endsAt, enabled: b.enabled,
          affiliateEmail: b.affiliateEmail ?? null,
        }).returning({ id: s.promotion.id });
        await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'promotion', entityId: p!.id, action: 'create', data: { code: b.code } });
        await syncPromotionAffiliate(tx, st.storeId, p!.id, admin.email);
        return { id: p!.id };
      });
      return c.json({ id: res.id }, 200);
    }),
  );

  adminMarketing.openapi(
    createRoute({
      method: 'get', path: `${path}/{id}`, summary: 'Discount detail + recent usage',
      ...(deprecated ? { deprecated: true as const, description: 'Deprecated alias for GET /v1/admin/discounts/{id} — will be removed in a future release.' } : {}),
      request: { params: z.object({ id: z.string() }) },
      responses: { 200: { description: 'OK', content: J(z.any()) }, 404: { description: 'Not found', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
    }),
    async (c) => guard(c, async () => {
      const { admin } = await requireAdmin(c);
      const st = requireStore(admin, c);
      const { id } = c.req.valid('param');
      const out = await withStore(st.storeId, async (tx) => {
        const [p] = await tx.select().from(s.promotion).where(eq(s.promotion.id, id)).limit(1);
        if (!p) return null;
        const usage = await tx
          .select({ orderCode: s.order.code, email: s.customer.email, at: s.promotionUsage.createdAt })
          .from(s.promotionUsage)
          .innerJoin(s.order, eq(s.order.id, s.promotionUsage.orderId))
          .leftJoin(s.customer, eq(s.customer.id, s.promotionUsage.customerId))
          .where(eq(s.promotionUsage.promotionId, id)).orderBy(desc(s.promotionUsage.createdAt), desc(s.promotionUsage.id)).limit(50);
        const cancelled = (await cancelledUsage(tx, [id])).get(id) ?? 0;
        return {
          id: p.id, code: p.code, type: p.type, value: p.value, freeShipping: p.freeShipping, conditions: p.conditions, enabled: p.enabled,
          usedCount: Math.max(0, p.usedCount - cancelled), usageLimit: p.usageLimit, perCustomerUsageLimit: p.perCustomerUsageLimit,
          // #384: the editor round-trips every field the PATCH accepts, so none is silently reset on save.
          priority: p.priority, exclusionGroup: p.exclusionGroup, affiliateEmail: p.affiliateEmail,
          startsAt: p.startsAt?.toISOString() ?? null, endsAt: p.endsAt?.toISOString() ?? null,
          usage: usage.map((u) => ({ ...u, at: u.at.toISOString() })),
        };
      });
      if (!out) throw new HttpError(404, 'discount not found');
      return c.json(out, 200);
    }),
  );

  adminMarketing.openapi(
    createRoute({
      method: 'patch', path: `${path}/{id}`, summary: 'Update a discount',
      ...(deprecated ? { deprecated: true as const, description: 'Deprecated alias for PATCH /v1/admin/discounts/{id} — will be removed in a future release.' } : {}),
      request: { params: z.object({ id: z.string() }), body: { content: J(promoPatchBody) } },
      responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 404: { description: 'Not found', ...errBody }, 409: { description: 'Code exists', ...errBody }, 400: { description: 'Invalid value', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
    }),
    async (c) => guard(c, async () => {
      const { admin } = await requireAdmin(c);
      const st = requireStore(admin, c); requireWrite(st);
      const { id } = c.req.valid('param');
      const b = c.req.valid('json');
      const res = await withStore(st.storeId, async (tx) => {
        const [p] = await tx.select().from(s.promotion).where(eq(s.promotion.id, id)).for('update').limit(1);
        if (!p) return { kind: 'notfound' as const };
        // A PATCH can change value without type (or vice versa) — validate the
        // EFFECTIVE (merged) type/value pair, not just whatever fields were sent.
        const effectiveType = b.type ?? p.type;
        const effectiveValue = b.value ?? p.value;
        if (effectiveType === 'percentage' && (effectiveValue < 0 || effectiveValue > 100)) {
          return { kind: 'invalid' as const };
        }
        const patch: Record<string, unknown> = {};
        for (const k of ['code', 'type', 'value', 'freeShipping', 'conditions', 'usageLimit', 'perCustomerUsageLimit', 'priority', 'exclusionGroup', 'enabled', 'affiliateEmail'] as const) if (b[k] !== undefined) patch[k] = b[k];
        if (b.startsAt !== undefined) patch.startsAt = dateFrom(b.startsAt, 'startsAt');
        if (b.endsAt !== undefined) patch.endsAt = dateFrom(b.endsAt, 'endsAt');
        if (b.code && b.code !== p.code) await assertDiscountCodeFree(tx, st.storeId, b.code, id);
        if (Object.keys(patch).length > 0) {
          await tx.update(s.promotion).set(patch).where(eq(s.promotion.id, id));
          const before = Object.fromEntries(Object.keys(patch).map((k) => [k, p[k as keyof typeof p]]));
          await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'promotion', entityId: id, action: 'update', data: { before, after: patch } });
        }
        await syncPromotionAffiliate(tx, st.storeId, id, admin.email);
        return { kind: 'ok' as const };
      });
      if (res.kind === 'notfound') throw new HttpError(404, 'discount not found');
      if (res.kind === 'invalid') throw new HttpError(400, 'percentage discount value must be between 0 and 100');
      return c.json({ id }, 200);
    }),
  );

  adminMarketing.openapi(
    createRoute({
      method: 'delete', path: `${path}/{id}`, summary: 'Delete a discount (only if unused)',
      ...(deprecated ? { deprecated: true as const, description: 'Deprecated alias for DELETE /v1/admin/discounts/{id} — will be removed in a future release.' } : {}),
      request: { params: z.object({ id: z.string() }) },
      responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 404: { description: 'Not found', ...errBody }, 409: { description: 'In use', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
    }),
    async (c) => guard(c, async () => {
      const { admin } = await requireAdmin(c);
      const st = requireStore(admin, c); requireWrite(st);
      const { id } = c.req.valid('param');
      const res = await withStore(st.storeId, async (tx) => {
        const [p] = await tx.select({ used: s.promotion.usedCount, code: s.promotion.code, type: s.promotion.type, value: s.promotion.value }).from(s.promotion).where(eq(s.promotion.id, id)).for('update').limit(1);
        if (!p) return 'notfound' as const;
        if (p.used > 0) return 'inuse' as const; // keep history; disable instead
        await tx.delete(s.promotion).where(eq(s.promotion.id, id));
        await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'promotion', entityId: id, action: 'delete', data: { code: p.code, type: p.type, value: p.value } });
        return 'ok' as const;
      }).catch((e: unknown) => {
        if (hasPgCode(e, ['23503'])) return 'inuse' as const; // an affiliate, an order or account credit still refers to it
        throw e;
      });
      if (res === 'notfound') throw new HttpError(404, 'discount not found');
      if (res === 'inuse') throw new HttpError(409, 'discount has been used — disable it instead of deleting');
      return c.json({ id }, 200);
    }),
  );
}

// ── Listmonk integration (managed IN the admin — no bouncing to Listmonk UI) ──
// Config lives in store.config.listmonk = { url, apiUser, apiToken, listId? }. The API
// proxies to the Listmonk REST API server-side (creds never reach the browser).
interface ListmonkCfg { url: string; apiUser: string; apiToken: string; listId?: number; }
async function getCfg(storeId: string): Promise<ListmonkCfg | null> {
  const [row] = await withStore(storeId, async (tx) =>
    tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, storeId)).limit(1),
  );
  const lm = (row?.config as { listmonk?: ListmonkCfg } | null)?.listmonk;
  return lm?.url && lm?.apiToken ? lm : null;
}
async function lm(cfg: ListmonkCfg, path: string, init: RequestInit = {}): Promise<unknown> {
  const auth = Buffer.from(`${cfg.apiUser}:${cfg.apiToken}`).toString('base64');
  const baseUrl = cfg.url.replace(/\/$/, '');
  return withRequestDeadline(10_000, async signal => {
    const res = await safeOutboundFetch(`${baseUrl}${path}`, { ...init, signal, headers: { authorization: `Basic ${auth}`, 'content-type': 'application/json', ...(init.headers as Record<string, string>) } });
    const text = await res.text();
    // What the server wrote never reaches the admin (#518).
    if (!res.ok) throw new HttpError(409, `listmonk ${path} ${res.status}: refused`, 'LISTMONK_REFUSED');
    if (!text) return {};
    let answer: unknown = null;
    try { answer = JSON.parse(text); } catch { /* answered below */ }
    if (!answer || typeof answer !== 'object' || Array.isArray(answer)) throw new HttpError(409, `listmonk ${path} gave no usable answer`, 'LISTMONK_BAD_ANSWER');
    return answer;
  }, init.signal).catch((e: unknown) => {
    if (e instanceof HttpError) throw e;
    logErr.error('listmonk request failed', e, { path });
    throw new HttpError(409, 'listmonk could not be reached');
  });
}

adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/marketing/config', summary: 'Listmonk connection status',
    responses: { 200: { description: 'OK', content: J(z.object({ configured: z.boolean(), url: z.string().nullable(), listId: z.number().int().positive().nullable() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const cfg = await getCfg(st.storeId);
    const listId = cfg?.listId;
    return c.json({ configured: !!cfg, url: cfg?.url ?? null, listId: typeof listId === 'number' && Number.isSafeInteger(listId) && listId > 0 ? listId : null }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'patch', path: '/v1/admin/marketing/config', summary: 'Set Listmonk connection',
    request: { body: { content: J(z.object({ url: z.string().url(), apiUser: z.string().min(1).max(255), apiToken: z.string().min(1).max(1024), listId: z.number().int().positive().optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean(), lists: z.number().int() })) }, 401: { description: 'Unauthorized', ...errBody }, 409: { description: 'Cannot connect', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireManage(st);
    const cfg = c.req.valid('json');
    const [snapshot] = await withStore(st.storeId, async (tx) =>
      tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1),
    );
    const previous = (snapshot?.config as { listmonk?: ListmonkCfg } | null)?.listmonk;
    const safeCfg = { ...cfg, url: await withRequestDeadline(10_000, signal => safeUrlFromAdmin(cfg.url, { signal })).catch((e: unknown) => {
      if (e instanceof HttpError) throw e;
      logErr.error('listmonk address check failed', e);
      throw new HttpError(409, 'listmonk could not be reached');
    }) };
    const listId = safeCfg.listId ?? previous?.listId;
    if (listId === undefined || !Number.isSafeInteger(listId) || listId <= 0) throw new HttpError(409, 'Configure a positive Listmonk list ID');
    // Both remote checks finish before taking a store-row lock.
    const lists = (await lm(safeCfg, '/api/lists')) as { data?: { total?: number } };
    const target = await lm(safeCfg, `/api/lists/${listId}`) as { data?: { id?: number } };
    if (target.data?.id !== listId) throw new HttpError(409, 'Listmonk list ID was not found');
    await withStore(st.storeId, async (tx) => {
      const [row] = await tx.select({ config: s.store.config }).from(s.store).where(eq(s.store.id, st.storeId)).limit(1).for('update');
      const current = (row?.config as { listmonk?: ListmonkCfg } | null)?.listmonk;
      if ((['url', 'apiUser', 'apiToken', 'listId'] as const).some(key => current?.[key] !== previous?.[key])) {
        throw new HttpError(409, 'Listmonk configuration changed; retry');
      }
      const config = { ...((row?.config as object) ?? {}), listmonk: { ...safeCfg, listId } };
      await tx.update(s.store).set({ config }).where(eq(s.store.id, st.storeId));
      // The token never enters the audit log, only whether the login changed.
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'store', entityId: st.storeId, action: 'settings_update', data: {
        section: 'listmonk', before: { url: current?.url ?? null, listId: current?.listId ?? null }, after: { url: safeCfg.url, listId },
        loginChanged: current?.apiUser !== safeCfg.apiUser || current?.apiToken !== safeCfg.apiToken,
      } });
    });
    await broadcastStoreCacheInvalidation(st.slug); // PERF-2 — match admin-settings.ts pattern
    return c.json({ ok: true, lists: lists.data?.total ?? 0 }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/marketing/lists', summary: 'Listmonk lists',
    responses: { 200: { description: 'OK', content: J(z.any()) }, 409: { description: 'Not configured', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const cfg = await getCfg(st.storeId);
    if (!cfg) throw new HttpError(409, 'Listmonk not configured');
    const data = (await lm(cfg, '/api/lists?per_page=100')) as { data?: { results?: Array<{ id: number; name: string; subscriber_count: number; type: string }> } };
    return c.json({ lists: (Array.isArray(data.data?.results) ? data.data.results : []).map((l) => ({ id: l.id, name: l.name, subscribers: l.subscriber_count, type: l.type })) }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/marketing/sync', summary: 'Push SellRight customers to a Listmonk list',
    request: { body: { content: J(z.object({ listId: z.number().int() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ synced: z.number().int(), failed: z.number().int() })) }, 409: { description: 'Not configured', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireManage(st);
    const { listId } = c.req.valid('json');
    const cfg = await getCfg(st.storeId);
    if (!cfg) throw new HttpError(409, 'Listmonk not configured');
    const customers = await withStore(st.storeId, async (tx) =>
      tx.select({ email: s.customer.email, firstName: s.customer.firstName, lastName: s.customer.lastName }).from(s.customer).where(and(eq(s.customer.emailVerified, true))).orderBy(s.customer.id).limit(5000),
    );
    let synced = 0; const failures: string[] = [];
    await withRequestDeadline(60_000, async signal => {
      for (let index = 0; index < customers.length; index++) {
        if (signal.aborted) {
          failures.push(...Array<string>(customers.length - index).fill('Listmonk sync deadline exceeded'));
          break;
        }
        const cu = customers[index]!;
        try {
          await lm(cfg, '/api/subscribers', { signal, method: 'POST', body: JSON.stringify({ email: cu.email, name: [cu.firstName, cu.lastName].filter(Boolean).join(' ') || cu.email, lists: [listId], status: 'enabled', preconfirm_subscriptions: true }) });
          synced++;
        } catch (e) {
          // Failed or unattempted rows remain visible in the existing counts.
          failures.push(e instanceof Error ? e.message : String(e));
        }
      }
    });
    if (failures.length) logErr.error('listmonk sync partial failure', undefined, { failed: failures.length, total: customers.length, firstError: failures[0] });
    await withStore(st.storeId, async (tx) => { await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'marketing', entityId: String(listId), action: 'listmonk_sync', data: { synced, failed: failures.length } }); });
    return c.json({ synced, failed: failures.length }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/marketing/campaigns', summary: 'Create a Listmonk campaign',
    request: { body: { content: J(z.object({ name: z.string().min(1).max(255), subject: z.string().min(1).max(998), listId: z.number().int(), body: z.string().max(500_000).default('') })) } },
    responses: { 200: { description: 'OK', content: J(z.any()) }, 409: { description: 'Not configured', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireManage(st);
    const b = c.req.valid('json');
    const cfg = await getCfg(st.storeId);
    if (!cfg) throw new HttpError(409, 'Listmonk not configured');
    const out = (await lm(cfg, '/api/campaigns', { method: 'POST', body: JSON.stringify({ name: b.name, subject: b.subject, lists: [b.listId], type: 'regular', content_type: 'html', body: b.body || '<p></p>' }) })) as { data?: { id?: number } };
    return c.json({ id: out.data?.id ?? null, name: b.name }, 200);
  }),
);

// ── subscriber list (SUBSCRIBER-1) ──────────────────────────────────────────
// The `subscriber` table is the source of truth for newsletter + waitlist
// signups. The endpoints here are operator-facing — listing for inspection,
// exporting to CSV for migrations, and counts for dashboard tiles.

adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/subscribers', summary: 'List subscribers',
    request: {
      query: z.object({
        kind: z.enum(['newsletter', 'waitlist']).optional(),
        topic: z.string().optional(),
        status: z.enum(['pending', 'confirmed', 'unsubscribed', 'bounced']).optional(),
        page: z.coerce.number().int().positive().default(1),
        pageSize: z.coerce.number().int().positive().max(500).default(50),
      }),
    },
    responses: { 200: { description: 'OK', content: J(Page) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const q = c.req.valid('query');
    const whereParts = [];
    if (q.kind) whereParts.push(sql`kind = ${q.kind}`);
    if (q.topic !== undefined) whereParts.push(sql`topic = ${q.topic}`);
    if (q.status) whereParts.push(sql`status = ${q.status}`);
    const where = whereParts.length ? sql`WHERE ${sql.join(whereParts, sql` AND `)}` : sql``;
    const offset = (q.page - 1) * q.pageSize;
    const items = await withStore(st.storeId, async (tx) =>
      tx.execute(
        sql`SELECT id, email, name, kind, topic, status, source, listmonk_synced_at AS "listmonkSyncedAt", confirmed_at AS "confirmedAt", created_at AS "createdAt"
            FROM subscriber ${where}
            ORDER BY created_at DESC, id DESC
            LIMIT ${q.pageSize} OFFSET ${offset}`,
      ).then((r) => r.rows as Array<Record<string, unknown>>),
    );
    const totalRow = await withStore(st.storeId, async (tx) =>
      tx.execute(sql`SELECT count(*)::int AS n FROM subscriber ${where}`).then((r) => (r.rows[0] as { n: number })),
    );
    return c.json({ items, total: totalRow.n, page: q.page, pageSize: q.pageSize }, 200);
  }),
);

// Export is a bulk PII read — we audit-log it the same way `marketing/sync`
// does above. CSV is plain text; the column order matches the list endpoint.
adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/subscribers/export', summary: 'Export subscribers as CSV',
    request: {
      query: z.object({
        kind: z.enum(['newsletter', 'waitlist']).optional(),
        topic: z.string().optional(),
        status: z.enum(['pending', 'confirmed', 'unsubscribed', 'bounced']).optional(),
      }),
    },
    responses: { 200: { description: 'OK', content: { 'text/csv': { schema: z.string() } } }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const q = c.req.valid('query');
    const whereParts = [];
    if (q.kind) whereParts.push(sql`kind = ${q.kind}`);
    if (q.topic !== undefined) whereParts.push(sql`topic = ${q.topic}`);
    if (q.status) whereParts.push(sql`status = ${q.status}`);
    const where = whereParts.length ? sql`WHERE ${sql.join(whereParts, sql` AND `)}` : sql``;
    const rows = await withStore(st.storeId, async (tx) =>
      tx.execute(
        sql`SELECT email, name, kind, topic, status, source, confirmed_at AS "confirmedAt", unsubscribed_at AS "unsubscribedAt", created_at AS "createdAt"
            FROM subscriber ${where}
            ORDER BY created_at DESC, id DESC`,
      ).then((r) => r.rows as Array<Record<string, unknown>>),
    );
    // Audit: this is bulk PII access. Pattern matches `marketing/sync` at
    // line 252 — operator + filters, no row bodies (they're in the CSV).
    await withStore(st.storeId, async (tx) => {
      await tx.insert(s.auditLog).values({
        storeId: st.storeId,
        actor: admin.email,
        entity: 'subscriber',
        entityId: null,
        action: 'export',
        data: { kind: q.kind ?? null, topic: q.topic ?? null, status: q.status ?? null, rows: rows.length },
      });
    });
    const header = 'email,name,kind,topic,status,source,confirmed_at,unsubscribed_at,created_at';
    const escape = (v: unknown) => {
      if (v === null || v === undefined) return '';
      let s = v instanceof Date ? v.toISOString() : String(v);
      // CSV formula injection (CWE-1236). `name` is attacker-controlled: it
      // arrives on the PUBLIC, unauthenticated /v1/shop/newsletter-signup and
      // lands here in a file an admin opens in Excel/LibreOffice, where a
      // leading =, +, -, @, TAB or CR makes the cell a live formula
      // (=cmd|'/c calc'!A1 and friends). Prefix with an apostrophe so the
      // spreadsheet renders it as literal text. Do this BEFORE the RFC 4180
      // quoting below so the apostrophe is inside any quotes we add.
      if (/^[=+\-@\t\r]/.test(s)) s = `'${s}`;
      // RFC 4180 minimal quoting — only what a real email/name/topic can hit.
      return /[",\r\n]/.test(s) ? `"${s.replace(/"/g, '""')}"` : s;
    };
    const body = rows.map((r) => [r.email, r.name, r.kind, r.topic, r.status, r.source, r.confirmedAt, r.unsubscribedAt, r.createdAt].map(escape).join(',')).join('\n');
    const csv = `${header}\n${body}\n`;
    return new Response(csv, { status: 200, headers: { 'content-type': 'text/csv; charset=utf-8', 'content-disposition': `attachment; filename="subscribers-${st.slug}.csv"` } });
  }),
);

// Per-app waitlist number on the dashboard. Counts grouped by (kind, topic,
// status) so the UI can render a single grid without per-cell round-trips.
adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/subscribers/stats', summary: 'Subscriber counts by kind/topic/status',
    responses: { 200: { description: 'OK', content: J(z.object({ counts: z.array(z.object({ kind: z.string(), topic: z.string(), status: z.string(), n: z.number().int() })) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const counts = await withStore(st.storeId, async (tx) =>
      tx.execute(
        sql`SELECT kind, topic, status, count(*)::int AS n
            FROM subscriber
            GROUP BY kind, topic, status
            ORDER BY kind, topic, status`,
      ).then((r) => r.rows as Array<{ kind: string; topic: string; status: string; n: number }>),
    );
    return c.json({ counts }, 200);
  }),
);

// ── gift cards / store credit ─────────────────────────────────────────────────
const giftCode = () => 'GC-' + randomBytes(6).toString('hex').toUpperCase().replace(/(.{4})(.{4})(.{4})/, '$1-$2-$3');

adminMarketing.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/gift-cards', summary: 'List gift cards',
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const items = await withStore(st.storeId, async (tx) => tx.select({ id: s.giftCard.id, code: s.giftCard.code, initialBalance: s.giftCard.initialBalance, balance: s.giftCard.balance, enabled: s.giftCard.enabled, expiresAt: s.giftCard.expiresAt }).from(s.giftCard).orderBy(desc(s.giftCard.createdAt), desc(s.giftCard.id)).limit(200));
    return c.json({ items: items.map((g) => ({ ...g, expiresAt: g.expiresAt?.toISOString() ?? null })) }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/gift-cards', summary: 'Issue a gift card',
    request: { body: { content: J(z.object({ balance: money.min(0).max(INT4_MAX), code: z.string().min(1).max(100).optional(), expiresAt: z.string().max(64).nullable().optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string(), code: z.string() })) }, 409: { description: 'Code exists', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requirePermission(st, 'giftcards');
    const b = c.req.valid('json');
    const code = b.code || giftCode();
    const expiresAt = dateFrom(b.expiresAt, 'expiresAt');
    const enabled = admin.kind !== 'agent'; // D12: a card an agent issues starts disabled; a human enables it
    const res = await withStore(st.storeId, async (tx) => {
      // Codes are unique over all stores, so a card of another store takes its code too.
      const [g] = await tx.insert(s.giftCard).values({ storeId: st.storeId, code, initialBalance: b.balance, balance: b.balance, enabled, expiresAt })
        .onConflictDoNothing({ target: s.giftCard.code }).returning({ id: s.giftCard.id });
      if (!g) return { dupe: true as const };
      await tx.insert(s.giftCardTransaction).values({ storeId: st.storeId, giftCardId: g.id, amount: b.balance });
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'gift_card', entityId: g.id, action: 'issue', data: { balance: b.balance, enabled } });
      return { id: g.id };
    });
    if ('dupe' in res) throw new HttpError(409, 'gift card code already exists');
    return c.json({ id: res.id, code }, 200);
  }),
);

adminMarketing.openapi(
  createRoute({
    method: 'patch', path: '/v1/admin/gift-cards/{id}', summary: 'Enable/disable or adjust a gift card',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ enabled: z.boolean().optional(), adjust: z.number().int().min(-100_000_000).max(100_000_000).optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string(), balance: money })) }, 404: { description: 'Not found', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireManage(st);
    const { id } = c.req.valid('param');
    const b = c.req.valid('json');
    if (b.enabled === true || b.adjust) requireHuman(admin); // D12: enabling or changing balance is a human act; disabling stays allowed
    const res = await withStore(st.storeId, async (tx) => {
      // Row lock: checkout draws down under the same lock, so the adjust applies to the balance it will commit against.
      const [g] = await tx.select().from(s.giftCard).where(eq(s.giftCard.id, id)).limit(1).for('update');
      if (!g) return null;
      const { balance, appliedDelta } = applyGiftCardAdjust(g.balance, b.adjust ?? 0);
      if (balance > INT4_MAX) throw new HttpError(400, 'gift card balance is too large');
      const enabled = b.enabled ?? g.enabled;
      if (enabled === g.enabled && appliedDelta === 0) return { balance }; // nothing changed
      await tx.update(s.giftCard).set({ enabled, balance, updatedAt: new Date() }).where(eq(s.giftCard.id, id));
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'gift_card', entityId: id, action: 'update',
        data: { before: { enabled: g.enabled, balance: g.balance }, after: { enabled, balance } } });
      // Ledger records the delta actually applied (clamped), so its sum equals the balance.
      if (appliedDelta !== 0) await tx.insert(s.giftCardTransaction).values({ storeId: st.storeId, giftCardId: id, amount: appliedDelta });
      return { balance };
    });
    if (!res) throw new HttpError(404, 'gift card not found');
    return c.json({ id, balance: res.balance }, 200);
  }),
);
