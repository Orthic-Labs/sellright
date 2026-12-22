import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { normalizeBackorderLabel, oversoldBackorderWarning } from '../orders/availability.js';
import { and, asc, count, desc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import * as s from '../db/schema.js';
import { HttpError, J, errBody, money, Page, requireAdmin, requireStore, requireWrite, guard, slugify } from './admin-helpers.js';
import { requireInStore, uniqueSlug } from './admin-catalog-utils.js';
import { registerCollectionRoutes } from './admin-catalog-collections.js';
import { emitProductChanged, emitVariantProductChanged } from '../webhooks/catalog.js';
import { onStockChanged } from '../manifest/stock-hook.js';
import { lockStockRowsInOrder } from '../db/locks.js';
import { applyLocationDelta } from './admin-catalog-location-stock.js';

export const adminCatalog = new OpenAPIHono();

// ── products: create / delete; variants: create / delete ────────────────────
adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/products', summary: 'Create a product',
    request: { body: { content: J(z.object({ name: z.string().min(1).max(255), slug: z.string().max(255).optional(), description: z.string().max(50000).optional(), status: z.enum(['draft', 'active']).default('draft') })) } },
    responses: { 200: { description: 'Created', content: J(z.object({ id: z.string(), slug: z.string() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const body = c.req.valid('json');
    const out = await withStore(st.storeId, async (tx) => {
      const slug = await uniqueSlug(tx, s.product, body.slug ? slugify(body.slug) : slugify(body.name));
      const [p] = await tx.insert(s.product).values({ storeId: st.storeId, name: body.name, slug, description: body.description ?? null, status: body.status }).returning({ id: s.product.id });
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'product', entityId: p!.id, action: 'create', data: { name: body.name, slug } });
      await emitProductChanged(tx, st.storeId, p!.id);
      return { id: p!.id, slug };
    });
    return c.json(out, 200);
  }),
);

// Product gallery (product_asset): add / remove an image. WP8c.
// (Product field/featured-image updates use the existing PATCH in admin.ts.)
adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/products/{id}/assets', summary: 'Attach a gallery image',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ assetId: z.guid(), position: z.number().int().min(0).optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) }, 404: { description: 'Not found', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const { assetId, position } = c.req.valid('json');
    const res = await withStore(st.storeId, async (tx): Promise<'notfound' | 'ok'> => {
      const [p] = await tx.select({ id: s.product.id }).from(s.product).where(and(eq(s.product.id, id), isNull(s.product.deletedAt))).limit(1);
      if (!p) return 'notfound';
      const [a] = await tx.select({ id: s.asset.id }).from(s.asset).where(eq(s.asset.id, assetId)).limit(1);
      if (!a) return 'notfound';
      await tx.insert(s.productAsset).values({ storeId: st.storeId, productId: id, assetId, position: position ?? 0 }).onConflictDoNothing();
      await emitProductChanged(tx, st.storeId, id);
      return 'ok';
    });
    if (res === 'notfound') throw new HttpError(404, 'product or asset not found');
    return c.json({ ok: true }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'delete', path: '/v1/admin/products/{id}/assets/{assetId}', summary: 'Detach a gallery image',
    request: { params: z.object({ id: z.string(), assetId: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id, assetId } = c.req.valid('param');
    await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'product', id, 'product or asset not found');
      await requireInStore(tx, st.storeId, 'asset', assetId, 'product or asset not found');
      await tx.delete(s.productAsset).where(and(eq(s.productAsset.productId, id), eq(s.productAsset.assetId, assetId)));
      await emitProductChanged(tx, st.storeId, id);
    });
    return c.json({ ok: true }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'delete', path: '/v1/admin/products/{id}', summary: 'Delete (archive) a product',
    request: { params: z.object({ id: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 404: { description: 'Not found', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const ok = await withStore(st.storeId, async (tx) => {
      const [p] = await tx.select({ id: s.product.id }).from(s.product).where(and(eq(s.product.id, id), isNull(s.product.deletedAt))).limit(1);
      if (!p) return false;
      // Soft-delete the product and its variants (order history keeps snapshots).
      await tx.update(s.product).set({ deletedAt: new Date(), status: 'draft' }).where(eq(s.product.id, id));
      await tx.update(s.productVariant).set({ deletedAt: new Date(), enabled: false }).where(eq(s.productVariant.productId, id));
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'product', entityId: id, action: 'delete' });
      await emitProductChanged(tx, st.storeId, id);
      return true;
    });
    if (!ok) throw new HttpError(404, 'product not found');
    return c.json({ id }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/products/{id}/variants', summary: 'Add a variant',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({
      sku: z.string().min(1).max(100),
      name: z.string().min(1).max(255),
      price: money,
      salePrice: money.nullable().optional(),
      isPreOrder: z.boolean().default(false),
      preOrderPrice: money.min(0).nullable().optional(),
      shipDate: z.iso.datetime({ offset: true }).nullable().optional(),
      shipDateLabel: z.string().max(255).nullable().optional(),
      onHand: z.number().int().min(0).max(100_000_000).default(0),
      /** #446: units not in the warehouse yet, sellable ahead of arrival; needs a non-empty backorderLabel when > 0. */
      incoming: z.number().int().min(0).max(100_000_000).default(0),
      backorderLabel: z.string().max(255).nullable().optional(),
      fulfillmentType: z.enum(['physical', 'digital_download', 'license', 'update_pass']).default('physical'),
      appKey: z.string().max(255).nullable().optional(),
      artifactKey: z.string().max(1024).nullable().optional(),
      licenseSeats: z.number().int().min(1).max(100).default(1),
      licenseDurationDays: z.number().int().positive().max(36500).nullable().optional(),
      updatesDurationDays: z.number().int().positive().max(36500).nullable().optional(),
      metafields: z.record(z.string(), z.any()).nullable().optional(),
    })) } },
    responses: { 200: { description: 'Created', content: J(z.object({ id: z.string() })) }, 404: { description: 'Not found', ...errBody }, 409: { description: 'SKU exists', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const body = c.req.valid('json');
    let stockChanged = false;
    const backorderLabel = normalizeBackorderLabel(body.backorderLabel);
    if (body.incoming > 0 && !backorderLabel) throw new HttpError(400, 'a non-empty backorderLabel is required when incoming is above zero', 'BACKORDER_LABEL_REQUIRED', 'backorderLabel');
    if (body.incoming > 0 && (body.fulfillmentType !== 'physical' || body.isPreOrder)) throw new HttpError(400, 'only physical, non-pre-order variants can have incoming stock', 'BACKORDER_UNSUPPORTED', 'incoming');
    const res = await withStore(st.storeId, async (tx) => {
      const [p] = await tx.select({ id: s.product.id }).from(s.product).where(and(eq(s.product.id, id), isNull(s.product.deletedAt))).limit(1);
      if (!p) return { kind: 'notfound' as const };
      const [dupe] = await tx.select({ id: s.productVariant.id }).from(s.productVariant).where(eq(s.productVariant.sku, body.sku)).limit(1);
      if (dupe) return { kind: 'dupe' as const };
      const [v] = await tx.insert(s.productVariant).values({
        storeId: st.storeId,
        productId: id,
        sku: body.sku,
        name: body.name,
        price: body.price,
        salePrice: body.salePrice ?? null,
        isPreOrder: body.isPreOrder,
        preOrderPrice: body.preOrderPrice ?? null,
        shipDate: body.shipDate ? new Date(body.shipDate) : null,
        fulfillmentType: body.fulfillmentType,
        appKey: body.appKey ?? null,
        artifactKey: body.artifactKey ?? null,
        licenseSeats: body.licenseSeats,
        licenseDurationDays: body.licenseDurationDays ?? null,
        updatesDurationDays: body.updatesDurationDays ?? null,
        backorderLabel,
        metafields: body.shipDateLabel === undefined ? body.metafields ?? null : { ...body.metafields, shipDateLabel: body.shipDateLabel },
      }).returning({ id: s.productVariant.id });
      if (body.fulfillmentType === 'physical') {
        await tx.insert(s.stock).values({ variantId: v!.id, storeId: st.storeId, onHand: body.onHand, incoming: body.incoming, allocated: 0 });
        if (body.onHand > 0) await tx.insert(s.stockMovement).values({ storeId: st.storeId, variantId: v!.id, delta: body.onHand, reason: 'admin_create' });
        stockChanged = true;
      }
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'variant', entityId: v!.id, action: 'create', data: { sku: body.sku } });
      await emitProductChanged(tx, st.storeId, id);
      return { kind: 'ok' as const, id: v!.id };
    });
    if (stockChanged) onStockChanged(st.slug);
    if (res.kind === 'notfound') throw new HttpError(404, 'product not found');
    if (res.kind === 'dupe') throw new HttpError(409, `sku already exists: ${body.sku}`);
    return c.json({ id: res.id }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'delete', path: '/v1/admin/variants/{id}', summary: 'Delete (archive) a variant',
    request: { params: z.object({ id: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 404: { description: 'Not found', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const ok = await withStore(st.storeId, async (tx) => {
      const [v] = await tx.select({ id: s.productVariant.id }).from(s.productVariant).where(and(eq(s.productVariant.id, id), isNull(s.productVariant.deletedAt))).limit(1);
      if (!v) return false;
      await tx.update(s.productVariant).set({ deletedAt: new Date(), enabled: false }).where(eq(s.productVariant.id, id));
      await tx.insert(s.auditLog).values({ storeId: st.storeId, actor: admin.email, entity: 'variant', entityId: id, action: 'delete' });
      await emitVariantProductChanged(tx, st.storeId, id);
      return true;
    });
    if (!ok) throw new HttpError(404, 'variant not found');
    return c.json({ id }, 200);
  }),
);

registerCollectionRoutes(adminCatalog);

// ── inventory ────────────────────────────────────────────────────────────────
adminCatalog.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/inventory', summary: 'Inventory list (stock per variant)',
    request: { query: z.object({ q: z.string().optional(), lowStock: z.enum(['true', 'false', '1', '0']).transform((v) => v === 'true' || v === '1').optional(), page: z.coerce.number().int().min(1).default(1), pageSize: z.coerce.number().int().min(1).max(100).default(50) }) },
    responses: { 200: { description: 'OK', content: J(Page) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { q, lowStock, page, pageSize } = c.req.valid('query');
    const out = await withStore(st.storeId, async (tx) => {
      const conds = [isNull(s.productVariant.deletedAt)] as never[];
      if (q) conds.push(sql`(${s.productVariant.sku} ilike ${'%' + q + '%'} or ${s.productVariant.name} ilike ${'%' + q + '%'})` as never);
      if (lowStock) conds.push(sql`(${s.stock.onHand} - ${s.stock.allocated}) <= 3` as never) // warehouse-low (ships-now), unchanged by #446;
      const where = and(...conds);
      const base = tx
        .select({
          variantId: s.productVariant.id, sku: s.productVariant.sku, name: s.productVariant.name,
          productName: s.product.name,
          onHand: s.stock.onHand, allocated: s.stock.allocated, incoming: s.stock.incoming, backorderLabel: s.productVariant.backorderLabel,
          // #446: available = sellable (on_hand + incoming - allocated); shipsNow = what leaves the warehouse now.
          available: sql<number>`coalesce(${s.stock.onHand},0) + coalesce(${s.stock.incoming},0) - coalesce(${s.stock.allocated},0)`,
          shipsNow: sql<number>`greatest(coalesce(${s.stock.onHand},0) - coalesce(${s.stock.allocated},0), 0)`,
        })
        .from(s.productVariant)
        .leftJoin(s.stock, eq(s.stock.variantId, s.productVariant.id))
        .innerJoin(s.product, eq(s.product.id, s.productVariant.productId))
        .$dynamic();
      const rows = await base.where(where).orderBy(asc(sql`coalesce(${s.stock.onHand},0) - coalesce(${s.stock.allocated},0)`), asc(s.productVariant.id)).limit(pageSize).offset((page - 1) * pageSize);
      const [cnt] = await tx.select({ n: count() }).from(s.productVariant).leftJoin(s.stock, eq(s.stock.variantId, s.productVariant.id)).where(where);
      return { items: rows, total: cnt?.n ?? 0, page, pageSize };
    });
    return c.json(out, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/variants/{id}/movements', summary: 'Stock movement history',
    request: { params: z.object({ id: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { id } = c.req.valid('param');
    const items = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'variant', id);
      return tx.select({ delta: s.stockMovement.delta, reason: s.stockMovement.reason, refOrderId: s.stockMovement.refOrderId, createdAt: s.stockMovement.createdAt })
        .from(s.stockMovement).where(eq(s.stockMovement.variantId, id)).orderBy(desc(s.stockMovement.createdAt), desc(s.stockMovement.id)).limit(100);
    });
    return c.json({ items: items.map((m) => ({ ...m, createdAt: m.createdAt.toISOString() })) }, 200);
  }),
);

// ── multi-location inventory (P3) ─────────────────────────────────────────────
adminCatalog.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/locations', summary: 'List inventory locations',
    responses: { 200: { description: 'OK', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const items = await withStore(st.storeId, async (tx) => tx.select().from(s.location).orderBy(desc(s.location.isDefault), s.location.name, s.location.id));
    return c.json({ items }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/locations', summary: 'Create a location',
    request: { body: { content: J(z.object({ name: z.string().min(1).max(255), code: z.string().min(1).max(64), isDefault: z.boolean().default(false), address: z.record(z.string(), z.any()).optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const b = c.req.valid('json');
    const id = await withStore(st.storeId, async (tx) => {
      if (b.isDefault) await tx.update(s.location).set({ isDefault: false }).where(eq(s.location.isDefault, true));
      const [l] = await tx.insert(s.location).values({ storeId: st.storeId, name: b.name, code: b.code, isDefault: b.isDefault, address: b.address ?? null }).returning({ id: s.location.id });
      return l!.id;
    });
    return c.json({ id }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'patch', path: '/v1/admin/variants/{id}/location-stock', summary: 'Set a variant on-hand at a location (change applied to the aggregate as a delta)',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ locationId: z.string().max(64), onHand: z.number().int().min(0).max(100_000_000) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string(), onHand: z.number().int(), warning: z.string().optional() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const b = c.req.valid('json');
    let warning: string | null = null;
    // Location figures are per-location counts applied to sellable stock as deltas (see
    // admin-catalog-location-stock.ts); the aggregate is never recomputed from the location sum.
    const total = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'variant', id);
      await requireInStore(tx, st.storeId, 'location', b.locationId);
      // Ensure a stock row exists, then take the standard stock row lock before touching location rows.
      await tx.insert(s.stock).values({ storeId: st.storeId, variantId: id, onHand: 0, allocated: 0 }).onConflictDoNothing();
      const [cur] = await lockStockRowsInOrder(tx, st.storeId, [id]);
      if (!cur) throw new HttpError(404, 'variant not found');
      const prevRows = await tx.execute(sql`SELECT on_hand FROM ${s.stockLocation} WHERE variant_id = ${id} AND location_id = ${b.locationId} AND store_id = ${st.storeId} FOR UPDATE`);
      const previousLocation = prevRows.rows[0] ? Number((prevRows.rows[0] as { on_hand: number }).on_hand) : 0;
      await tx.insert(s.stockLocation).values({ storeId: st.storeId, variantId: id, locationId: b.locationId, onHand: b.onHand })
        .onConflictDoUpdate({ target: [s.stockLocation.variantId, s.stockLocation.locationId], set: { onHand: b.onHand } });
      const r = applyLocationDelta({ previousLocation, newLocation: b.onHand, onHand: cur.onHand, allocated: cur.allocated });
      if (r.appliedDelta !== 0) {
        await tx.update(s.stock).set({ onHand: r.onHand }).where(eq(s.stock.variantId, id));
        await tx.insert(s.stockMovement).values({ storeId: st.storeId, variantId: id, delta: r.appliedDelta, reason: 'admin_adjust', actor: admin.email });
      }
      warning = oversoldBackorderWarning({ onHand: r.onHand, incoming: cur.incoming, allocated: cur.allocated });
      await emitVariantProductChanged(tx, st.storeId, id);
      return r.onHand;
    });
    onStockChanged(st.slug);
    return c.json({ id, onHand: total, ...(warning ? { warning } : {}) }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/variants/{id}/transfer', summary: 'Transfer stock between locations (aggregate unchanged)',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ fromLocationId: z.string().max(64), toLocationId: z.string().max(64), quantity: z.number().int().min(1).max(100_000_000) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 409: { description: 'Insufficient at source', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const b = c.req.valid('json');
    if (b.fromLocationId === b.toLocationId) throw new HttpError(400, 'source and destination locations must differ');
    const res = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'variant', id);
      await requireInStore(tx, st.storeId, 'location', [b.fromLocationId, b.toLocationId]);
      // Lock both location rows in a fixed (location id) order; the aggregate stock row is untouched.
      const ids = [b.fromLocationId, b.toLocationId].sort();
      for (const lid of ids) {
        await tx.execute(sql`SELECT 1 FROM ${s.stockLocation} WHERE variant_id = ${id} AND location_id = ${lid} AND store_id = ${st.storeId} FOR UPDATE`);
      }
      const dec = await tx.update(s.stockLocation).set({ onHand: sql`${s.stockLocation.onHand} - ${b.quantity}` })
        .where(and(eq(s.stockLocation.variantId, id), eq(s.stockLocation.locationId, b.fromLocationId), sql`${s.stockLocation.onHand} >= ${b.quantity}`))
        .returning({ onHand: s.stockLocation.onHand });
      if (dec.length === 0) return { ok: false as const };
      await tx.insert(s.stockLocation).values({ storeId: st.storeId, variantId: id, locationId: b.toLocationId, onHand: b.quantity })
        .onConflictDoUpdate({ target: [s.stockLocation.variantId, s.stockLocation.locationId], set: { onHand: sql`${s.stockLocation.onHand} + ${b.quantity}` } });
      return { ok: true as const };
    });
    if (!res.ok) throw new HttpError(409, 'insufficient stock at the source location');
    return c.json({ id }, 200);
  }),
);

// ── option-group editor (variant options) (P3) ────────────────────────────────
adminCatalog.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/products/{id}/options', summary: 'Option groups + values for a product',
    request: { params: z.object({ id: z.string() }) },
    responses: { 200: { description: 'OK', content: J(z.object({ groups: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { id } = c.req.valid('param');
    const groups = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'product', id);
      // position asc, id asc tiebreak — matches the storefront/manifest
      // ordering rule (migration 0080); the reorder endpoints below are the
      // only writers of position.
      const gs = await tx.select().from(s.productOptionGroup).where(eq(s.productOptionGroup.productId, id))
        .orderBy(asc(s.productOptionGroup.position), asc(s.productOptionGroup.id));
      const opts = gs.length
        ? await tx.select().from(s.productOption).where(inArray(s.productOption.groupId, gs.map((g) => g.id)))
          .orderBy(asc(s.productOption.position), asc(s.productOption.id))
        : [];
      return gs.map((g) => ({ id: g.id, name: g.name, position: g.position, options: opts.filter((o) => o.groupId === g.id).map((o) => ({ id: o.id, value: o.value, position: o.position })) }));
    });
    return c.json({ groups }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/products/{id}/option-groups', summary: 'Add an option group to a product',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ name: z.string().min(1).max(255), values: z.array(z.string().min(1).max(255)).max(200).optional() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const b = c.req.valid('json');
    const gid = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'product', id);
      // New group is appended after the product's existing groups — never
      // inserted mid-order underneath an admin who hasn't touched it yet.
      const groupCount = (await tx.select({ n: count() }).from(s.productOptionGroup).where(eq(s.productOptionGroup.productId, id)))[0]?.n ?? 0;
      const [g] = await tx.insert(s.productOptionGroup).values({ storeId: st.storeId, productId: id, name: b.name, position: groupCount }).returning({ id: s.productOptionGroup.id });
      if (b.values?.length) await tx.insert(s.productOption).values(b.values.map((v: string, i: number) => ({ storeId: st.storeId, groupId: g!.id, value: v, position: i })));
      await emitProductChanged(tx, st.storeId, id);
      return g!.id;
    });
    return c.json({ id: gid }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/option-groups/{groupId}/options', summary: 'Add a value to an option group',
    request: { params: z.object({ groupId: z.string() }), body: { content: J(z.object({ value: z.string().min(1).max(255) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { groupId } = c.req.valid('param');
    const b = c.req.valid('json');
    const oid = await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'option group', groupId);
      // Appended after the group's existing values, same rule as the group
      // create above.
      const optionCount = (await tx.select({ n: count() }).from(s.productOption).where(eq(s.productOption.groupId, groupId)))[0]?.n ?? 0;
      const [o] = await tx.insert(s.productOption).values({ storeId: st.storeId, groupId, value: b.value, position: optionCount }).returning({ id: s.productOption.id });
      const [group] = await tx.select({ productId: s.productOptionGroup.productId }).from(s.productOptionGroup).where(eq(s.productOptionGroup.id, groupId)).limit(1);
      if (group) await emitProductChanged(tx, st.storeId, group.productId);
      return o!.id;
    });
    return c.json({ id: oid }, 200);
  }),
);

// Bulk reorder (merchant-controlled ordering, migration 0080). `order` must
// be a permutation of the scoped parent's CURRENT children — not a partial
// list — so a stale client can never silently drop an item's position by
// omitting it, and an id from a different product/group can never be
// smuggled into this product/group's ordering. Applied as `position = index`
// for every id in one transaction (withStore wraps BEGIN..COMMIT), so a
// reader never observes a half-reordered set.
adminCatalog.openapi(
  createRoute({
    method: 'put', path: '/v1/admin/products/{id}/option-groups/reorder', summary: "Reorder a product's option groups",
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ order: z.array(z.string().max(64)).min(1).max(500) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) }, 400: { description: 'Bad request', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const { order } = c.req.valid('json');
    await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'product', id);
      const current = await tx.select({ id: s.productOptionGroup.id }).from(s.productOptionGroup).where(eq(s.productOptionGroup.productId, id));
      const currentIds = new Set(current.map((g) => g.id));
      if (order.length !== currentIds.size || order.some((oid: string) => !currentIds.has(oid)) || new Set(order).size !== order.length) {
        throw new HttpError(400, "order must be a permutation of the product's current option groups");
      }
      for (let i = 0; i < order.length; i++) {
        await tx.update(s.productOptionGroup).set({ position: i }).where(eq(s.productOptionGroup.id, order[i]!));
      }
      await emitProductChanged(tx, st.storeId, id);
    });
    return c.json({ ok: true }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'put', path: '/v1/admin/option-groups/{groupId}/options/reorder', summary: "Reorder an option group's values",
    request: { params: z.object({ groupId: z.string() }), body: { content: J(z.object({ order: z.array(z.string().max(64)).min(1).max(500) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) }, 400: { description: 'Bad request', ...errBody }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { groupId } = c.req.valid('param');
    const { order } = c.req.valid('json');
    await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'option group', groupId);
      const current = await tx.select({ id: s.productOption.id }).from(s.productOption).where(eq(s.productOption.groupId, groupId));
      const currentIds = new Set(current.map((o) => o.id));
      if (order.length !== currentIds.size || order.some((oid: string) => !currentIds.has(oid)) || new Set(order).size !== order.length) {
        throw new HttpError(400, "order must be a permutation of the group's current option values");
      }
      for (let i = 0; i < order.length; i++) {
        await tx.update(s.productOption).set({ position: i }).where(eq(s.productOption.id, order[i]!));
      }
      const [group] = await tx.select({ productId: s.productOptionGroup.productId }).from(s.productOptionGroup).where(eq(s.productOptionGroup.id, groupId)).limit(1);
      if (group) await emitProductChanged(tx, st.storeId, group.productId);
    });
    return c.json({ ok: true }, 200);
  }),
);

adminCatalog.openapi(
  createRoute({
    method: 'put', path: '/v1/admin/variants/{id}/options', summary: 'Set the option values for a variant (replaces the set)',
    request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ optionIds: z.array(z.string().max(64)).max(200) })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ id: z.string() })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c); requireWrite(st);
    const { id } = c.req.valid('param');
    const optionIds: string[] = [...new Set<string>(c.req.valid('json').optionIds)];
    await withStore(st.storeId, async (tx) => {
      await requireInStore(tx, st.storeId, 'variant', id);
      await requireInStore(tx, st.storeId, 'option', optionIds);
      await tx.delete(s.variantOption).where(eq(s.variantOption.variantId, id));
      if (optionIds.length) await tx.insert(s.variantOption).values(optionIds.map((oid) => ({ storeId: st.storeId, variantId: id, optionId: oid })));
      await emitVariantProductChanged(tx, st.storeId, id);
    });
    return c.json({ id }, 200);
  }),
);
