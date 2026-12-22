/**
 * PAR-02: public merchant product feeds — Google Merchant Center, Facebook/
 * Meta catalog, Pinterest. Per-store (host/x-store-slug resolution like every
 * shop route), one CSV row per enabled variant of an active product.
 *
 *   GET /v1/shop/feeds/{channel}   channel = google | facebook | pinterest
 *                                  (a ".csv" suffix is tolerated — merchant
 *                                  consoles conventionally register *.csv URLs)
 *
 * Refresh semantics (PAR-02): the feed renders from live tables on every
 * request — catalog, price, and stock changes appear on the next poll, no
 * cron/static-file regeneration. The response carries live availability, so it is
 * `private, no-store` (stock is never cached anywhere; app-wide policy in cache-policy.ts).
 *
 * Public-by-design: feed URLs are registered in third-party dashboards that
 * send no credentials — the data is the same public catalog/price/stock the
 * storefront exposes. No CSRF (GET, no cookies, no session).
 */
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, asc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import { resolveStoreFromCtx } from './store-context.js';
import * as s from '../db/schema.js';
import { env } from '../env.js';
import { errJson } from '../lib/api-error.js';
import {
  feedConfigFromStore, generateFeed, toFeedItem,
  type FeedRow,
} from '../feeds/feed.js';

export const feeds = new OpenAPIHono();

/**
 * G3: the feed materializes the whole catalog with live availability joined at response time (never a cached
 * availability TTL). Its cost scales with catalog size, so builds are bounded per process: one in flight per store,
 * FEED_MAX_CONCURRENT overall. An over-limit request gets 503 + Retry-After instead of queueing (merchant crawlers
 * retry). No response or promise is shared between requests — every 200 carries its own live stock read.
 */
export const FEED_MAX_CONCURRENT = 2;
const feedBuilds = new Set<string>();
export function admitFeedBuild(storeId: string): (() => void) | null {
  if (feedBuilds.has(storeId) || feedBuilds.size >= FEED_MAX_CONCURRENT) return null;
  feedBuilds.add(storeId);
  let released = false;
  return () => { if (!released) { released = true; feedBuilds.delete(storeId); } };
}

// `{channel}` with or without a ".csv" suffix.
const ChannelParam = z.preprocess(
  (v) => (typeof v === 'string' ? v.replace(/\.csv$/i, '') : v),
  z.enum(['google', 'facebook', 'pinterest']),
);

async function loadFeedRows(storeId: string): Promise<FeedRow[]> {
  return withStore(storeId, async (tx) => {
    // Base row set: enabled variants of active, non-deleted products. Featured
    // asset is the primary image (matches manifest/generate.ts); a missing
    // stock row means zero availability for physical items.
    const rows = await tx
      .select({
        variantId: s.productVariant.id,
        sku: s.productVariant.sku,
        variantName: s.productVariant.name,
        price: s.productVariant.price,
        salePrice: s.productVariant.salePrice,
        compareAtPrice: s.productVariant.compareAtPrice,
        isPreOrder: s.productVariant.isPreOrder,
        preOrderPrice: s.productVariant.preOrderPrice,
        fulfillmentType: s.productVariant.fulfillmentType,
        barcode: s.productVariant.barcode,
        weightG: s.productVariant.weightG,
        productId: s.product.id,
        productSlug: s.product.slug,
        productName: s.product.name,
        productDescription: s.product.description,
        vendor: s.product.vendor,
        productType: s.product.productType,
        productMetafields: s.product.metafields,
        imagePath: s.asset.path,
        stockAvailable: sql<number | null>`${s.stock.onHand} + ${s.stock.incoming} - ${s.stock.allocated}`,
        stockShipsNow: sql<number | null>`greatest(${s.stock.onHand} - ${s.stock.allocated}, 0)`,
      })
      .from(s.productVariant)
      .innerJoin(s.product, eq(s.product.id, s.productVariant.productId))
      .leftJoin(s.asset, eq(s.asset.id, s.product.featuredAssetId))
      .leftJoin(s.stock, eq(s.stock.variantId, s.productVariant.id))
      .where(and(
        // RLS already confines this to the resolved store — the explicit
        // predicate is defense-in-depth so the feed can't cross stores even
        // if the connection role ever bypasses RLS.
        eq(s.productVariant.storeId, storeId),
        eq(s.product.status, 'active'),
        isNull(s.product.deletedAt),
        eq(s.productVariant.enabled, true),
        isNull(s.productVariant.deletedAt),
      ))
      .orderBy(asc(s.product.name), asc(s.productVariant.sku));

    if (!rows.length) return [];

    // Variant options (color/size/etc.) — one pass, grouped in JS.
    const variantIds = rows.map((r) => r.variantId);
    const optRows = await tx
      .select({
        variantId: s.variantOption.variantId,
        groupName: s.productOptionGroup.name,
        value: s.productOption.value,
      })
      .from(s.variantOption)
      .innerJoin(s.productOption, eq(s.productOption.id, s.variantOption.optionId))
      .innerJoin(s.productOptionGroup, eq(s.productOptionGroup.id, s.productOption.groupId))
      .where(and(inArray(s.variantOption.variantId, variantIds), eq(s.variantOption.storeId, storeId)))
      .orderBy(asc(s.productOptionGroup.position), asc(s.productOptionGroup.id), asc(s.productOption.position), asc(s.productOption.id));
    const optionsByVariant = new Map<string, Record<string, string>>();
    for (const o of optRows) {
      const m = optionsByVariant.get(o.variantId) ?? {};
      m[o.groupName.trim().toLowerCase()] = o.value;
      optionsByVariant.set(o.variantId, m);
    }

    // Images: a variant's own images (variant_asset, by position) come first —
    // its first is the item image, the rest its gallery; otherwise the
    // product's featured image + product gallery.
    const productIds = [...new Set(rows.map((r) => r.productId))];
    const gallery = await tx
      .select({ productId: s.productAsset.productId, path: s.asset.path })
      .from(s.productAsset)
      .innerJoin(s.asset, eq(s.asset.id, s.productAsset.assetId))
      .where(and(inArray(s.productAsset.productId, productIds), eq(s.productAsset.storeId, storeId)))
      .orderBy(asc(s.productAsset.position), asc(s.productAsset.assetId));
    const galleryByProduct = new Map<string, string[]>();
    for (const g of gallery) galleryByProduct.set(g.productId, [...(galleryByProduct.get(g.productId) ?? []), g.path]);
    const vImages = await tx
      .select({ variantId: s.variantAsset.variantId, path: s.asset.path })
      .from(s.variantAsset)
      .innerJoin(s.asset, eq(s.asset.id, s.variantAsset.assetId))
      .where(and(inArray(s.variantAsset.variantId, variantIds), eq(s.variantAsset.storeId, storeId)))
      .orderBy(asc(s.variantAsset.position));
    const imagesByVariant = new Map<string, string[]>();
    for (const g of vImages) imagesByVariant.set(g.variantId, [...(imagesByVariant.get(g.variantId) ?? []), g.path]);

    return rows.map(({ productMetafields, ...r }) => {
      const own = imagesByVariant.get(r.variantId) ?? [];
      const productImages = galleryByProduct.get(r.productId) ?? [];
      const imagePath = own[0] ?? r.imagePath ?? productImages[0] ?? null;
      const rest = (own.length > 1 ? own : productImages).filter((p) => p && p !== imagePath);
      const feedsMeta = (productMetafields as { feeds?: { title?: unknown } } | null)?.feeds;
      return {
        ...r,
        imagePath,
        additionalImagePaths: rest,
        feedTitle: typeof feedsMeta?.title === 'string' ? feedsMeta.title : null,
        options: optionsByVariant.get(r.variantId) ?? {},
      };
    });
  });
}

feeds.openapi(
  createRoute({
    method: 'get',
    path: '/v1/shop/feeds/{channel}',
    summary: 'Merchant product feed (CSV) for a channel',
    request: { params: z.object({ channel: ChannelParam }) },
    responses: {
      200: { description: 'CSV feed', content: { 'text/csv': { schema: z.string() } } },
      400: { description: 'Unknown channel', content: { 'application/json': { schema: z.object({ error: z.string() }) } } },
      404: { description: 'Unknown store', content: { 'application/json': { schema: z.object({ error: z.string() }) } } },
      503: { description: 'Feed build already in progress; retry later', content: { 'application/json': { schema: z.object({ error: z.string() }) } } },
    },
  }),
  async (c) => {
    const st = await resolveStoreFromCtx(c);
    const channel = c.req.valid('param').channel;
    const cfg = feedConfigFromStore({ name: st.name, currency: st.currency, config: st.config }, env.STOREFRONT_URL);
    const release = admitFeedBuild(st.id);
    if (!release) {
      c.header('cache-control', 'private, no-store');
      return errJson(c, 503, 'FEED_BUSY', 'feed busy', { retryAfter: 30 });
    }
    let csv: string;
    try {
      const rows = await loadFeedRows(st.id);
      csv = generateFeed(channel, rows.map((r) => toFeedItem(r, cfg)), cfg);
    } finally { release(); }
    return c.body(csv, 200, {
      'content-type': 'text/csv; charset=utf-8',
      // Live availability: never stored by a browser, proxy or CDN.
      'cache-control': 'private, no-store',
    });
  },
);
