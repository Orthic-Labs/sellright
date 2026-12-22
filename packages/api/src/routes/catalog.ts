import { shippingLabelSql } from '../lib/shipping-label.js';
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, asc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import { resolveStoreFromCtx } from './store-context.js';
import * as s from '../db/schema.js';
import { convertMoney, rateFor, RATE_SCALE } from '../money/currency.js';
import { variantPriceRuleFromConfig } from '../money/pricing.js';
import { isStockLimited } from './cart.js';
import { sellableQuantity, shipsNowQuantity, isBackorder, normalizeBackorderLabel } from '../orders/availability.js';
import { apiErrorSchema, errJson } from '../lib/api-error.js';
import { clientIp } from '../auth/rate-limit.js';
import { consumeCatalogSearch } from './shop-extra.public-limits.js';

// Live, uncached: computed straight from stock.on_hand/allocated on every
// call — never persisted, never TTL'd (locked stock-architecture rule).
// null = not quantity-capped (pre-order or non-physical fulfillment; matches
// cart.ts's priceCart availability rule exactly, so a storefront never shows
// "N available" here and then has checkout's reservation reject it).
// A stock-limited variant with no `stock` row at all reads as 0 (fail
// closed), never "unlimited".
// #446: availableQuantity is SELLABLE = on_hand + incoming - allocated (orders/availability.ts, the one shared helper).
function availableQuantityFor(v: { isPreOrder: boolean; fulfillmentType: string | null; onHand: number | null; incoming?: number | null; allocated: number | null }): number | null {
  return isStockLimited(v) ? sellableQuantity(v) : null;
}
// #446: units that ship now / whether only incoming units remain; null/false for anything not stock-limited.
function shipsNowFor(v: { isPreOrder: boolean; fulfillmentType: string | null; onHand: number | null; incoming?: number | null; allocated: number | null }): { shipsNowQuantity: number | null; backorder: boolean } {
  return isStockLimited(v) ? { shipsNowQuantity: shipsNowQuantity(v), backorder: isBackorder(v) } : { shipsNowQuantity: null, backorder: false };
}

// Aggregate display price follows the same positive-override rule as checkout.
// Keep variants correlated so collection joins cannot change the price range.
function effectivePrice(config: unknown) {
  const rule = variantPriceRuleFromConfig(config);
  return sql`case
    when ${rule} = 'preorder' and pv.is_pre_order then
      case when pv.pre_order_price > 0 then pv.pre_order_price else pv.price end
    when pv.sale_price > 0 then pv.sale_price else pv.price end`;
}

// #499: written out, because Drizzle drops the table name in a single-table select and a bare "id" inside a subquery on
// product_variant is the variant's own id.
const PRODUCT_ID = sql.raw('"product"."id"');

function minimumPrice(config: unknown) {
  return sql<number | null>`(select min(${effectivePrice(config)})
    from product_variant pv where pv.product_id = ${PRODUCT_ID}
    and pv.deleted_at is null and pv.enabled = true)`;
}

// Metadata belongs to the variant supplying minPrice, not an unrelated variant.
function listingVariant(config: unknown) {
  return sql<{ sku: string; price: number; salePrice: number | null; preOrderPrice: number | null; isPreOrder: boolean; shipDate: string | null; shipDateLabel: string | null } | null>`(
    select jsonb_build_object('sku', pv.sku, 'price', pv.price, 'salePrice', pv.sale_price,
      'preOrderPrice', pv.pre_order_price, 'isPreOrder', pv.is_pre_order, 'shipDate', pv.ship_date, 'shipDateLabel', ${shippingLabelSql(sql`pv.metafields`)})
    from product_variant pv where pv.product_id = ${PRODUCT_ID}
    and pv.deleted_at is null and pv.enabled = true
    order by ${effectivePrice(config)}, pv.sku limit 1)`;
}

function productInStock() {
  return sql<boolean>`exists (select 1 from product_variant pv left join stock stk on stk.variant_id = pv.id
    where pv.product_id = ${PRODUCT_ID} and pv.deleted_at is null and pv.enabled = true
    and (pv.fulfillment_type <> 'physical' or pv.is_pre_order or (stk.on_hand + stk.incoming - stk.allocated) > 0))`;
}

// Featured-asset path as a scalar subquery (mirrors productInStock/minimumPrice
// style) so callers can select it without a join + group by product.id.
function productImage() {
  return sql<string | null>`(select a.path from asset a where a.id = ${s.product.featuredAssetId})`;
}

const Money = z.number().int().describe('integer minor units (cents)');

const ProductListItem = z.object({
  slug: z.string(),
  name: z.string(),
  status: z.string(),
  inStock: z.boolean(),
  tags: z.array(z.string()).nullable(),
  minPrice: Money.nullable(),
  pricingVariant: z.object({ sku: z.string(), price: Money, salePrice: Money.nullable(), preOrderPrice: Money.nullable(), isPreOrder: z.boolean(), shipDateLabel: z.string().nullable().optional(), shipDate: z.string().nullable() }).nullable(),
  image: z.string().nullable(),
});

const Variant = z.object({
  // Restock-request (POST /v1/shop/restock-request) and other variant-scoped
  // calls need the real id, not just the sku — expose it alongside sku
  // rather than requiring a second lookup.
  id: z.string(),
  sku: z.string(),
  name: z.string(),
  price: Money,
  salePrice: Money.nullable(),
  preOrderPrice: Money.nullable(),
  shipDateLabel: z.string().nullable().optional(), shipDate: z.string().nullable(),
  compareAtPrice: Money.nullable(),
  isPreOrder: z.boolean(),
  enabled: z.boolean(),
  // position: merchant-controlled display order (see migration 0080) —
  // group.position orders the groups, the outer position orders values
  // within that group. Storefronts building a selector from the flattened
  // per-variant options list group by group.id and sort by these, never by
  // name.
  options: z.array(z.object({ id: z.string(), code: z.string(), name: z.string(), position: z.number().int(), group: z.object({ id: z.string(), code: z.string(), name: z.string(), position: z.number().int() }) })),
  assets: z.array(z.object({ preview: z.string() })),
  // Storefronts must know a variant is a software license before checkout: the
  // legal gate keys off these two, and the API rejects a licensed order that
  // arrives without an acceptance receipt. Both are product metadata, not
  // fulfillment internals — nothing sensitive is exposed by publishing them.
  fulfillmentType: z.enum(['physical', 'digital_download', 'license', 'update_pass']),
  appKey: z.string().nullable(),
  // Live, uncached — see availableQuantityFor(). inStock kept for callers
  // that only need the toggle; availableQuantity is the exact remaining
  // count a qty selector should cap against (null = uncapped).
  inStock: z.boolean(),
  availableQuantity: z.number().int().nullable(),
  /** #446: per-variant ship copy for backordered units ("Ships in 3 weeks"); null when none set. Optional so a storefront tolerates an older API. */
  backorderLabel: z.string().nullable().optional(),
});

const ProductDetail = z.object({
  /** Product UUID — keys loyalty product multipliers on the storefront. Optional so a storefront built against this contract tolerates an older API. */
  productId: z.string().optional(),
  slug: z.string(),
  name: z.string(),
  description: z.string().nullable(),
  tags: z.array(z.string()).nullable(),
  status: z.string(),
  seoTitle: z.string().nullable(),
  seoDescription: z.string().nullable(),
  currency: z.string(),
  images: z.array(z.string()),
  variants: z.array(Variant),
});

export const catalog = new OpenAPIHono();

// GET /v1/shop/catalog/products
catalog.openapi(
  createRoute({
    method: 'get',
    path: '/v1/shop/catalog/products',
    summary: 'List active products',
    request: {
      query: z.object({
        limit: z.coerce.number().int().min(1).max(100).default(24),
        offset: z.coerce.number().int().min(0).max(10000).default(0),
        // Filter to a single collection (manual or smart, published only) —
        // same shape/semantics as catalog/search's collectionSlug, so both
        // list endpoints stay consistent for storefront callers.
        collectionSlug: z.string().max(200).optional(),
      }),
    },
    responses: {
      200: {
        description: 'Products',
        content: { 'application/json': { schema: z.object({ items: z.array(ProductListItem), total: z.number() }) } },
      },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { limit, offset, collectionSlug } = c.req.valid('query');
    const result = await withStore(st.id, async (tx) => {
      const conds = [eq(s.product.status, 'active'), isNull(s.product.deletedAt)];
      if (collectionSlug) {
        conds.push(sql`exists (select 1 from collection_product cp join collection c2 on c2.id = cp.collection_id where cp.product_id = ${s.product.id} and c2.slug = ${collectionSlug} and c2.published = true)`);
      }
      const where = and(...conds);
      const items = await tx
        .select({
          slug: s.product.slug,
          name: s.product.name,
          status: s.product.status,
          inStock: productInStock(),
          tags: s.product.tags,
          minPrice: minimumPrice(st.config),
          pricingVariant: listingVariant(st.config),
          image: s.asset.path,
        })
        .from(s.product)
        .leftJoin(s.asset, eq(s.asset.id, s.product.featuredAssetId))
        .where(where)
        .orderBy(asc(s.product.name), asc(s.product.id))
        .limit(limit)
        .offset(offset);
      const totalRows = await tx
        .select({ total: sql<number>`count(*)::int` })
        .from(s.product)
        .where(where);
      return { items, total: totalRows[0]?.total ?? 0 };
    });
    return c.json(result);
  },
);

// GET /v1/shop/catalog/products/:slug
catalog.openapi(
  createRoute({
    method: 'get',
    path: '/v1/shop/catalog/products/{slug}',
    summary: 'Product detail',
    request: { params: z.object({ slug: z.string() }), query: z.object({ currency: z.string().optional() }) },
    responses: {
      200: { description: 'Product', content: { 'application/json': { schema: ProductDetail } } },
      404: { description: 'Not found', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { slug } = c.req.valid('param');
    const { currency } = c.req.valid('query');
    const detail = await withStore(st.id, async (tx) => {
      const [p] = await tx
        .select()
        .from(s.product)
        .where(and(eq(s.product.slug, slug), eq(s.product.status, 'active'), isNull(s.product.deletedAt)))
        .limit(1);
      if (!p) return null;
      // Presentment conversion (display-only): orders still charge in base currency.
      const displayCurrency = (currency ?? st.currency).toUpperCase();
      let rate = RATE_SCALE;
      if (displayCurrency !== st.currency.toUpperCase()) {
        const rates = await tx.select({ currency: s.currencyRate.currency, rate: s.currencyRate.rate, enabled: s.currencyRate.enabled }).from(s.currencyRate);
        rate = rateFor(rates, st.currency, displayCurrency);
      }
      const conv = (v: number | null) => (v == null ? null : convertMoney(v, rate));
      const optionRows = await tx.select({
        sku: s.productVariant.sku, id: s.productOption.id, name: s.productOption.value, position: s.productOption.position,
        groupId: s.productOptionGroup.id, groupName: s.productOptionGroup.name, groupPosition: s.productOptionGroup.position,
      })
        .from(s.variantOption)
        .innerJoin(s.productVariant, eq(s.productVariant.id, s.variantOption.variantId))
        .innerJoin(s.productOption, eq(s.productOption.id, s.variantOption.optionId))
        .innerJoin(s.productOptionGroup, eq(s.productOptionGroup.id, s.productOption.groupId))
        // Merchant-controlled order (migration 0080), id as a stable
        // tiebreak — never alphabetical (a group/value named later in the
        // alphabet must be able to display first, e.g. Color before Size).
        .where(eq(s.productVariant.productId, p.id))
        .orderBy(asc(s.productOptionGroup.position), asc(s.productOptionGroup.id), asc(s.productOption.position), asc(s.productOption.id));
      const variantAssetRows = await tx
        .select({ variantId: s.variantAsset.variantId, path: s.asset.path, position: s.variantAsset.position })
        .from(s.variantAsset)
        .innerJoin(s.asset, eq(s.asset.id, s.variantAsset.assetId))
        .innerJoin(s.productVariant, eq(s.productVariant.id, s.variantAsset.variantId))
        .where(eq(s.productVariant.productId, p.id))
        .orderBy(asc(s.variantAsset.position));
      const variants = (await tx
        .select({
          id: s.productVariant.id,
          sku: s.productVariant.sku,
          name: s.productVariant.name,
          price: s.productVariant.price,
          salePrice: s.productVariant.salePrice,
          preOrderPrice: s.productVariant.preOrderPrice,
          shipDate: s.productVariant.shipDate,
          shipDateLabel: shippingLabelSql(s.productVariant.metafields),
          compareAtPrice: s.productVariant.compareAtPrice,
          isPreOrder: s.productVariant.isPreOrder,
          enabled: s.productVariant.enabled,
          fulfillmentType: s.productVariant.fulfillmentType,
          appKey: s.productVariant.appKey,
          onHand: s.stock.onHand,
          incoming: s.stock.incoming,
          allocated: s.stock.allocated,
          backorderLabel: s.productVariant.backorderLabel,
        })
        .from(s.productVariant)
        .leftJoin(s.stock, eq(s.stock.variantId, s.productVariant.id))
        .where(and(eq(s.productVariant.productId, p.id), eq(s.productVariant.enabled, true), isNull(s.productVariant.deletedAt)))
        // Cheapest-effective-price first (sale price wins over list price),
        // matching minimumPrice()/listingVariant() above — NOT alphabetical
        // by name. A storefront with no formal option groups treats
        // variants[0] as the default selection (findVariant in
        // product-options.ts); ordering by name let a variant named e.g.
        // "Ink" sort before "Sage" regardless of which was actually cheaper,
        // so the PDP/cart could default to a different price than the one
        // the listing/shop-grid displays (minPrice always picks the cheapest).
        .orderBy(
          sql`case when ${s.productVariant.salePrice} is not null and ${s.productVariant.salePrice} > 0 then ${s.productVariant.salePrice} else ${s.productVariant.price} end`,
          asc(s.productVariant.sku),
        ))
        .map(({ onHand, incoming, allocated, backorderLabel, ...v }) => ({
          ...v, price: convertMoney(v.price, rate), salePrice: conv(v.salePrice), preOrderPrice: conv(v.preOrderPrice), shipDate: v.shipDate?.toISOString() ?? null, compareAtPrice: conv(v.compareAtPrice),
          options: optionRows.filter(o => o.sku === v.sku).map(o => ({ id: o.id, code: o.id, name: o.name, position: o.position, group: { id: o.groupId, code: o.groupId, name: o.groupName, position: o.groupPosition } })),
          assets: variantAssetRows.filter(a => a.variantId === v.id).map(a => ({ preview: a.path })),
          // Live, uncached (locked stock-architecture rule) — computed fresh
          // on every request straight from the stock join above, never
          // persisted/TTL'd.
          inStock: v.fulfillmentType !== 'physical' || v.isPreOrder || sellableQuantity({ onHand, incoming, allocated }) > 0,
          availableQuantity: availableQuantityFor({ isPreOrder: v.isPreOrder, fulfillmentType: v.fulfillmentType, onHand, incoming, allocated }),
          // #446: display copy only; whether a unit is a backorder unit comes from the live stock read, never from this.
          backorderLabel: normalizeBackorderLabel(backorderLabel),
        }));
      const imgs = await tx
        .select({ path: s.asset.path })
        .from(s.productAsset)
        .innerJoin(s.asset, eq(s.asset.id, s.productAsset.assetId))
        .where(eq(s.productAsset.productId, p.id))
        .orderBy(asc(s.productAsset.position));
      return {
        productId: p.id,
        slug: p.slug,
        name: p.name,
        description: p.description,
        tags: p.tags,
        status: p.status,
        seoTitle: p.seoTitle,
        seoDescription: p.seoDescription,
        currency: displayCurrency,
        images: imgs.map((i) => i.path),
        variants,
      };
    });
    if (!detail) return errJson(c, 404, 'PRODUCT_NOT_FOUND', 'not found');
    return c.json(detail, 200);
  },
);

// GET /v1/shop/catalog/collections
catalog.openapi(
  createRoute({
    method: 'get',
    path: '/v1/shop/catalog/collections',
    summary: 'List collections',
    responses: {
      200: {
        description: 'Collections',
        content: {
          'application/json': {
            schema: z.object({ items: z.array(z.object({ slug: z.string(), name: z.string(), products: z.number() })) }),
          },
        },
      },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const items = await withStore(st.id, (tx) =>
      tx
        .select({
          slug: s.collection.slug,
          name: s.collection.name,
          // Qualified on purpose: drizzle renders ${s.collection.id} as a bare "id" here, which binds to the subquery's p.id.
          products: sql<number>`(select count(*)::int from collection_product cp join product p on p.id = cp.product_id
            where cp.collection_id = "collection"."id" and p.status = 'active' and p.deleted_at is null)`,
        })
        .from(s.collection)
        .where(eq(s.collection.published, true))
        // PERF C13: hard cap (no contract field change; storefronts render a handful of collections).
        .orderBy(asc(s.collection.name), asc(s.collection.id)).limit(500),
    );
    return c.json({ items });
  },
);

// ── storefront collection browse (manual or smart; published only) ────────────
// PERF-16: smart collections used to load every active product in the store
// into JS and filter with productMatchesRules() in memory — dies at catalog
// scale. The rule DSL is now compiled to a SQL predicate (collection-rules-sql.ts)
// and applied in the WHERE clause, with the same page/pageSize pagination shape
// (cap 100) used by the rest of this file, instead of loading + filtering all rows.
import { parseRules } from '../catalog/collection-rules.js';
import { compileRulesToSql } from '../catalog/collection-rules-sql.js';

catalog.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/collections/{slug}', summary: 'Collection page (products + SEO)',
    request: {
      params: z.object({ slug: z.string() }),
      query: z.object({
        page: z.coerce.number().int().min(1).default(1),
        pageSize: z.coerce.number().int().min(1).max(100).default(24),
      }),
    },
    responses: {
      200: { description: 'Collection', content: { 'application/json': { schema: z.object({ slug: z.string(), name: z.string(), description: z.string().nullable(), seoTitle: z.string().nullable(), seoDescription: z.string().nullable(), products: z.array(ProductListItem.pick({ slug: true, name: true, minPrice: true, image: true, inStock: true, pricingVariant: true })), total: z.number().int(), page: z.number().int(), pageSize: z.number().int() }) } } },
      404: { description: 'Not found', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { slug } = c.req.valid('param');
    const { page, pageSize } = c.req.valid('query');
    const offset = (page - 1) * pageSize;
    // Full grid parity with catalog/search: image + inStock are computed live
    // from stock_level via the same productInStock()/productImage() subqueries
    // as every other listing endpoint — never search_index_item, never cached.
    const out = await withStore(st.id, async (tx) => {
      const [col] = await tx.select().from(s.collection).where(eq(s.collection.slug, slug)).limit(1);
      if (!col || !col.published) return null;
      const productCols = {
        slug: s.product.slug,
        name: s.product.name,
        minPrice: minimumPrice(st.config),
        pricingVariant: listingVariant(st.config),
        inStock: productInStock(),
        image: productImage(),
      };
      const parsed = parseRules(col.rules);
      const [products, total] = parsed
        ? await (async () => {
            const baseWhere = and(eq(s.product.status, 'active'), isNull(s.product.deletedAt), compileRulesToSql(parsed));
            const countRows = await tx.select({ count: sql<number>`count(*)::int` }).from(s.product).where(baseWhere);
            const rows = await tx
              .select(productCols)
              .from(s.product)
              .where(baseWhere)
              .orderBy(asc(s.product.name), asc(s.product.id))
              .limit(pageSize)
              .offset(offset);
            return [rows, countRows[0]?.count ?? 0] as const;
          })()
        : await (async () => {
            const baseWhere = and(eq(s.collectionProduct.collectionId, col.id), eq(s.product.status, 'active'), isNull(s.product.deletedAt));
            const countRows = await tx
              .select({ count: sql<number>`count(*)::int` })
              .from(s.collectionProduct).innerJoin(s.product, eq(s.product.id, s.collectionProduct.productId))
              .where(baseWhere);
            const rows = await tx
              .select(productCols)
              .from(s.collectionProduct).innerJoin(s.product, eq(s.product.id, s.collectionProduct.productId))
              .where(baseWhere)
              .orderBy(asc(s.collectionProduct.position), asc(s.product.name), asc(s.product.id))
              .limit(pageSize)
              .offset(offset);
            return [rows, countRows[0]?.count ?? 0] as const;
          })();
      return { slug: col.slug, name: col.name, description: col.description, seoTitle: col.seoTitle, seoDescription: col.seoDescription, products, total, page, pageSize };
    });
    if (!out) return errJson(c, 404, 'COLLECTION_NOT_FOUND', 'collection not found');
    return c.json(out, 200);
  },
);

// GET /v1/shop/currencies — enabled presentment currencies (+ base)
catalog.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/currencies', summary: 'Available presentment currencies',
    responses: { 200: { description: 'OK', content: { 'application/json': { schema: z.object({ base: z.string(), currencies: z.array(z.object({ currency: z.string(), rate: z.number().int() })) }) } } } },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const rates = await withStore(st.id, (tx) => tx.select({ currency: s.currencyRate.currency, rate: s.currencyRate.rate, enabled: s.currencyRate.enabled }).from(s.currencyRate).orderBy(asc(s.currencyRate.currency)));
    return c.json({ base: st.currency, currencies: rates.filter((r) => r.enabled).map((r) => ({ currency: r.currency, rate: r.rate })) }, 200);
  },
);

// GET /v1/shop/catalog/search — term search over active products (name, description, variant names),
// optional collection + in-stock filters, paginated. WP4a. The name+description ILIKE
// is backed by GIN trigram indexes (migration 0029) so it stays index-served as the
// catalog grows; `description ilike` (not coalesce) keeps that branch indexable —
// NULL ilike yields NULL (excluded by WHERE), identical filtering to coalesce('').
catalog.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/catalog/search', summary: 'Search products',
    request: { query: z.object({
      // PERF C13: one-character terms scan the whole catalog via ILIKE '%x%'; require 2+.
      term: z.string().min(2).max(120),
      collectionSlug: z.string().max(200).optional(),
      take: z.coerce.number().int().min(1).max(100).default(24),
      skip: z.coerce.number().int().min(0).max(10000).default(0),
      inStock: z.enum(['true', 'false']).transform(value => value === 'true').optional(),
    }) },
    responses: {
      200: { description: 'Results', content: { 'application/json': { schema: z.object({ items: z.array(ProductListItem), total: z.number().int() }) } } },
      429: { description: 'Rate limited', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const searchRetry = await consumeCatalogSearch(st.id, clientIp(c));
    if (searchRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many searches — try again in ${searchRetry}s`, { retryAfter: searchRetry });
    const { term, collectionSlug, take, skip, inStock } = c.req.valid('query');
    const like = `%${term}%`;
    const result = await withStore(st.id, async (tx) => {
      const conds = [
        eq(s.product.status, 'active'),
        isNull(s.product.deletedAt),
        // Variant names too ("Yokai / Black G10"): a shopper searching a colour or material finds the product that has it.
        sql`(${s.product.name} ilike ${like} or ${s.product.description} ilike ${like} or exists (select 1 from product_variant pv where pv.product_id = ${PRODUCT_ID} and pv.enabled and pv.deleted_at is null and pv.name ilike ${like}))`,
      ];
      if (collectionSlug) conds.push(sql`exists (select 1 from collection_product cp join collection c2 on c2.id = cp.collection_id where cp.product_id = ${s.product.id} and c2.slug = ${collectionSlug} and c2.published = true)`);
      if (inStock) conds.push(productInStock());
      const where = and(...conds);
      const items = await tx
        .select({
          slug: s.product.slug, name: s.product.name, status: s.product.status,
          inStock: productInStock(),
          tags: s.product.tags,
          minPrice: minimumPrice(st.config),
          pricingVariant: listingVariant(st.config),
          image: s.asset.path,
        })
        .from(s.product)
        .leftJoin(s.asset, eq(s.asset.id, s.product.featuredAssetId))
        .where(where).orderBy(asc(s.product.name), asc(s.product.id)).limit(take).offset(skip);
      const totalRows = await tx.select({ total: sql<number>`count(*)::int` }).from(s.product).where(where);
      return { items, total: totalRows[0]?.total ?? 0 };
    });
    return c.json(result, 200);
  },
);

// GET /v1/shop/catalog/products/{slug}/stock — lightweight per-variant availability. WP4a.
catalog.openapi(
  createRoute({
    method: 'get', path: '/v1/shop/catalog/products/{slug}/stock', summary: 'Per-variant stock',
    request: { params: z.object({ slug: z.string() }) },
    responses: {
      200: { description: 'Stock', content: { 'application/json': { schema: z.object({ variants: z.array(z.object({
        sku: z.string(), inStock: z.boolean(),
        // Exact remaining quantity (on_hand - allocated, floored at 0) for
        // stock-limited variants — null for pre-order/non-physical, which
        // are never quantity-capped. Storefronts that need to cap a qty
        // selector (rather than a plain in/out toggle) read this instead of
        // inventing a number from the boolean. `inStock` stays for backward
        // compatibility with callers that only need the toggle.
        availableQuantity: z.number().int().nullable(),
        // #446: units that ship now (on_hand - allocated, floored at 0); null = not stock-limited.
        shipsNowQuantity: z.number().int().nullable().optional(),
        // #446: true when nothing ships now but incoming units are still sellable.
        backorder: z.boolean().optional(),
        // #446: normalized ship copy from the same live read; null unless the variant has one.
        backorderLabel: z.string().nullable().optional(),
      })) }) } } },
      404: { description: 'Not found', content: { 'application/json': { schema: apiErrorSchema() } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const { slug } = c.req.valid('param');
    const out = await withStore(st.id, async (tx) => {
      const [p] = await tx.select({ id: s.product.id }).from(s.product).where(and(eq(s.product.slug, slug), eq(s.product.status, 'active'), isNull(s.product.deletedAt))).limit(1);
      if (!p) return null;
      const rows = await tx
        .select({ sku: s.productVariant.sku, isPreOrder: s.productVariant.isPreOrder, fulfillmentType: s.productVariant.fulfillmentType, onHand: s.stock.onHand, incoming: s.stock.incoming, allocated: s.stock.allocated, backorderLabel: s.productVariant.backorderLabel })
        .from(s.productVariant)
        .leftJoin(s.stock, eq(s.stock.variantId, s.productVariant.id))
        .where(and(eq(s.productVariant.productId, p.id), eq(s.productVariant.enabled, true), isNull(s.productVariant.deletedAt)))
        .orderBy(asc(s.productVariant.sku), asc(s.productVariant.id));
      return rows.map((r) => ({
        sku: r.sku,
        inStock: r.fulfillmentType !== 'physical' || r.isPreOrder || sellableQuantity(r) > 0,
        availableQuantity: availableQuantityFor(r),
        ...shipsNowFor(r),
        backorderLabel: normalizeBackorderLabel(r.backorderLabel),
      }));
    });
    if (out === null) return errJson(c, 404, 'PRODUCT_NOT_FOUND', 'not found');
    return c.json({ variants: out }, 200);
  },
);
