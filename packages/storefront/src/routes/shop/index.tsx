import { $, component$, useComputed$, useSignal, useStore, useTask$ } from '@qwik.dev/core';
import { useLocation } from '@qwik.dev/router';
import { ProductCard, ShopFilters as Filters, hasView, platformAction } from '~/platform/gateway';
import { BrandShopMount } from '~/platform/controllers/shop';
import { useBfcacheStockRefresh, useShopListingOnLoad } from '~/platform/stock-triggers';
import { liveListingAvailability, readLiveListing as fetchLiveListing } from '~/platform/listing-availability';
import { searchProducts } from '~/providers/shop/products/products';
import type { CatalogListItem } from '~/sellright/types/catalog';
import { FacetWithValues } from '~/types';
import { shopCategoryFilters } from '~/theme/theme.config';
import { categoryFacets, filterCategoryProducts } from '~/config/shop-categories';
import { readShopCatalog, useCatalogLoader } from '~/platform/shop';
import { earlyJsonOr, liveReadUrl } from '~/platform/early-reads';
import { PRICE_PLACEHOLDER, useLiveRead } from '~/platform/live-values';
import type { BrowseCatalog } from '~/services/browse-catalog';
import { projectFacetIds, projectFacets } from '~/platform/controllers/project';
import { productPath } from '~/platform/product-path';
import { SHOP_PRICE_RANGE, listingRank } from '~/platform/brand-data';
import { earlyHintsOnRequest } from '~/platform/early-reads.server';

export { useCatalogLoader };
export { useConfiguratorDetail } from '~/platform/configurator-detail';
export { head, onStaticGenerate } from '~/platform/shop';
// ADR-0001: the shell's `Link: rel=preload` header (Early Hints), only on a shell render (platform/early-reads.server.ts).
export const onRequest = earlyHintsOnRequest;

// Both shop and search use the same configured category identities and tags.
const SHOP_FILTERS = categoryFacets(shopCategoryFilters);

const BaseShopPage = component$(() => {
 const catalog = useCatalogLoader();
 const location = useLocation();
 // ADR-0001 §2 / DP-6: a deferred (shell) listing is read in the browser from the LIVE catalog, no-store (started at document parse, early-paint.ts). Not deferred: no read.
 const listingKey = useComputed$(() => (catalog.value.deferred ? location.url.pathname : null));
 const liveCatalog = useLiveRead<BrowseCatalog>($(() => earlyJsonOr(liveReadUrl('shop-catalog'), () => readShopCatalog())), listingKey);
 /** The listing this view holds: the loader's, or the browser read's (empty until it lands; a failed read is empty). */
 const listingProducts = (): CatalogListItem[] => (catalog.value.deferred ? liveCatalog.value?.products ?? [] : catalog.value.products || []);
 const listingPending = catalog.value.deferred && (liveCatalog.status === 'idle' || liveCatalog.status === 'loading');

 // Fallback API data (only used when manifest is missing or for text search) —
 // same native CatalogListItem[] shape as the manifest, so the grid never has
 // to branch on where a product came from.
 const apiData = useSignal<{ items: CatalogListItem[]; total: number } | null>(null);
 const isSearching = useSignal(false);
 const searchTerm = useSignal('');
 const searchGen = useSignal(0);
 const facetIds = useSignal<string[]>([]);
 // #425 (architecture note step 1): on the cached shell the products are in the HTML and shown at once; only availability and price
 // are live. So the shell's listing starts on "all products", each sold-out one marked Sold Out in place when the live read lands
 // (never hidden, never moved); the in-stock toggle still filters on request. The normal (uncached) render keeps in-stock only.
 const inStockOnly = useSignal(!catalog.value.deferred);
 // Overrides populated ONLY when the in-stock toggle is flipped — live backend check
 // at that exact moment. Never consulted at any other time. Keyed by slug (the
 // catalog's stable identity — SellRight has no numeric product id).
 const liveStockOverride = useSignal<Record<string, boolean> | null>(null);

 const state = useStore<{
  showMenu: boolean;
  facetValues: FacetWithValues[];
 }>({
  showMenu: false,
  facetValues: SHOP_FILTERS.map(facet => ({
   ...facet,
   values: facet.values.map(value => ({ ...value, selected: false })),
  })),
 });

 // T13: Text search — fires when searchTerm changes (needs API call)
 useTask$(async ({ track }) => {
  const term = track(() => searchTerm.value);
  const inStock = track(() => inStockOnly.value);
  if (typeof document === 'undefined') return;

  const mine = ++searchGen.value; // only the latest search counts: an older answer can arrive after it
  if (term) {
   isSearching.value = true;
   try {
    const result = await searchProducts({ term, take: 200, inStock: inStock || undefined });
    if (mine === searchGen.value) apiData.value = result;
   } catch (err) {
    console.error('Shop search failed:', err);
   } finally {
    if (mine === searchGen.value) isSearching.value = false;
   }
  } else {
   apiData.value = null;
  }
 });

 const getDisplayProducts = () => {
  // If text search is active, use API data
  if (searchTerm.value && apiData.value) {
   const products = filterCategoryProducts(apiData.value.items, shopCategoryFilters, facetIds.value)
    .filter(item => !inStockOnly.value || item.inStock);
   return { products, count: products.length };
  }

  // Use manifest data with client-side filtering.
  // If the in-stock toggle was flipped, the live override from that moment
  // supersedes the manifest's inStock value.
  const override = liveStockOverride.value;
  let products: CatalogListItem[] = listingProducts().map(p =>
   override && Object.prototype.hasOwnProperty.call(override, p.slug)
    ? { ...p, inStock: override[p.slug] }
    : p,
  );

  // In-stock filter
  if (inStockOnly.value) {
   products = products.filter(p => p.inStock);
  }

  // Category filter
  products = filterCategoryProducts(products, shopCategoryFilters, facetIds.value);

  // Sort: in-stock first, then the brand's merchandising order (routes.json shop.listingOrder), then the loader's order. On the shell
  // the loader's order is the structure the grid already paints (and the early script revealed), so the live read re-sorts nothing.
  const structureOrder = new Map((catalog.value.products || []).map((p, i) => [p.slug, i] as const));
  const orderOf = (slug: string) => structureOrder.get(slug) ?? Number.MAX_SAFE_INTEGER;
  // #425: the shell keeps the order its HTML painted (merchandising order), so nothing moves when availability lands.
  const sorted = [...products].sort((a, b) => {
   if (catalog.value.deferred) {
    const byRank = listingRank(a.slug) - listingRank(b.slug);
    return byRank !== 0 ? byRank : orderOf(a.slug) - orderOf(b.slug);
   }
   if (a.inStock && !b.inStock) return -1;
   if (!a.inStock && b.inStock) return 1;
   const byRank = listingRank(a.slug) - listingRank(b.slug);
   return byRank !== 0 ? byRank : orderOf(a.slug) === orderOf(b.slug) ? 0 : orderOf(a.slug) < orderOf(b.slug) ? -1 : 1;
  });

  return { products: sorted, count: sorted.length };
 };

 const onFilterChange = $((id: string) => {
  if (id === 'CLEAR_ALL') {
   facetIds.value = [];
  } else {
   facetIds.value = [id];
  }
  // Update filter UI selected state
  state.facetValues = SHOP_FILTERS.map(facet => ({
   ...facet,
   values: facet.values.map(value => ({
    ...value,
    selected: id !== 'CLEAR_ALL' && value.id === id,
   })),
  }));
 });

 const onSearchChange = $((newTerm: string) => {
  searchTerm.value = newTerm;
 });

 // The listing's live read (the toggle, and shop.stockOnLoad = live on load): fail closed per platform/listing-availability.ts, and
 // only the latest request applies (an older response can never overwrite a newer one).
 const listingGen = useSignal(0);
 // #415: `early` only from the load trigger (useShopListingOnLoad): takes this document's early listing read once, else live.
 const readLiveListing = $(async (early?: boolean): Promise<boolean> => {
  const gen = ++listingGen.value;
  const live = await fetchLiveListing((p) => searchProducts(early === true ? { ...p, early: true } : p));
  if (live === null) console.error('[shop] Live stock read failed');
  if (gen !== listingGen.value) return live !== null;
  const listed = catalog.value.deferred ? liveCatalog.value?.products ?? [] : catalog.value.products || [];
  liveStockOverride.value = liveListingAvailability(listed.map((p) => p.slug), live);
  return live !== null;
 });

 // shop.stockOnLoad = live: one live listing read per view on load (platform/stock-triggers.ts). Default manifest: none.
 useShopListingOnLoad(readLiveListing);
 // #834: the browser's Back can show this very page again. Its catalog is read anew by useLiveRead; what a listing read put over it, here.
 useBfcacheStockRefresh($(() => { if (liveStockOverride.value || !catalog.value.deferred) void readLiveListing(false); }), 'shop');

 // Toggling the stock filter refreshes availability from SellRight.
 const onInStockChange = $(async (inStock: boolean) => {
  inStockOnly.value = inStock;
  isSearching.value = true;
  try {
   await readLiveListing(false);
  } finally {
   isSearching.value = false;
  }
 });

 // ADR-0001 #412: the shell's structure while the listing read is pending (never filtered or ordered by the redacted stock constant):
 // the category filter and the brand's merchandising order only. Empty with the switch off (the listing is never pending then).
 const shellProducts: CatalogListItem[] = listingPending
  ? [...filterCategoryProducts(catalog.value.products || [], shopCategoryFilters, facetIds.value)].sort((a, b) => listingRank(a.slug) - listingRank(b.slug))
  : [];

 const displayData = getDisplayProducts();
 const displayProducts = displayData.products;
 const displayCount = displayData.count;
 // The shell's live read failed (both the parse-time GET and the server$ fallback): nothing is purchasable that was not confirmed.
 const liveFailed = catalog.value.deferred && liveCatalog.status === 'error' && !searchTerm.value;
 const gridPending = listingPending && !searchTerm.value && shellProducts.length > 0;
 const showGrid = gridPending || (!(listingPending && !searchTerm.value) && !(isSearching.value && displayProducts.length === 0) && displayProducts.length > 0);

 return (
  <div class="bg-[var(--color-parchment)] min-h-screen">

   {/* ── PAGE HEADING (visually subtle, semantically correct) ── */}
   <h1 class="sr-only">Shop All Products</h1>

   {/* ── FILTERS BAR ── */}
   <div class="border-b border-[var(--color-card-border)] bg-[var(--color-parchment)]">
    <div class="max-w-[1920px] mx-auto px-4 sm:px-8 lg:px-12 py-4">
     <Filters
      facetsWithValues={projectFacets(state.facetValues)}
      facetValueIds={projectFacetIds(facetIds.value)}
      onFilterChange$={platformAction('filters.value', onFilterChange)}
      searchTerm={searchTerm.value}
      onSearchChange$={platformAction('filters.search', onSearchChange)}
     />
    </div>
   </div>

   {/* ── META ROW — stock toggle + count ── */}
   <div class="border-b border-[var(--color-card-border)] bg-[var(--color-parchment)]">
    <div class="max-w-[1920px] mx-auto px-4 sm:px-8 lg:px-12 py-3 flex items-center gap-4">
     <label class="flex items-center gap-2 cursor-pointer select-none">
      <input type="checkbox" class="sr-only peer" checked={inStockOnly.value} onChange$={(_event, element) => onInStockChange(element.checked)} />
      <div class="min-h-[48px] min-w-[48px] flex items-center justify-center flex-shrink-0 peer-focus-visible:outline peer-focus-visible:outline-2">
      <div
       class={`relative w-8 h-[18px] cursor-pointer transition-colors duration-150 ${
        inStockOnly.value ? 'bg-[var(--color-ink)]' : 'bg-[var(--color-card-border)]'
       }`}
      >
       <div
        class={`absolute top-[3px] w-3 h-3 bg-[var(--color-parchment)] transition-all duration-150 ${
         inStockOnly.value ? 'left-[17px]' : 'left-[3px]'
        }`}
       ></div>
      </div>
      </div>
      <span class="text-[13px] tracking-[1.5px] uppercase text-[var(--color-ink-muted)] font-heading">
       In stock only
      </span>
     </label>

     <span class="text-[var(--color-card-border)] text-xs">·</span>

     <span class="text-[13px] tracking-[0.5px] text-[var(--color-ink-soft)] font-body">
      {listingPending && !searchTerm.value
       ? (
        // The count is stock-derived: the shell holds its place until the listing read lands.
        <span aria-hidden="true" style={{ visibility: 'hidden' }}>Showing {PRICE_PLACEHOLDER}</span>
       ) : inStockOnly.value
       ? (
        <>
         Showing{' '}
         <span class="text-[var(--color-ink)]">{displayCount}</span>{' '}
         <span class="text-[var(--color-accent)]">in stock</span>
         {searchTerm.value && (
          <span class="text-[var(--color-ink-muted)]"> · "{searchTerm.value}"</span>
         )}
        </>
       ) : (
        <>
         Showing all{' '}
         <span class="text-[var(--color-ink)]">{displayCount}</span>
         {searchTerm.value && (
          <span class="text-[var(--color-ink-muted)]"> · "{searchTerm.value}"</span>
         )}
        </>
       )
      }
     </span>
    </div>
   </div>

   {/* ── PRODUCT GRID ── */}
   <div class="max-w-[1920px] mx-auto">
    {showGrid ? (
     <>
     {/* #425: ONE keyed grid for the pending shell and the live listing, so the browser's read updates the shell's cards in place
        (same nodes): a separate shell grid was replaced wholesale, and its re-created titles became a late LCP (~1.1 s).
        #425: on the shell the pending grid is VISIBLE from the cached HTML (names, images, links; no price, no availability); the
        live read then fills price and marks sold-out cards in place (same order, nothing hidden or moved). The wrapper is
        `display:contents`. */}
     <div
      class="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-px bg-[var(--color-card-border)]"
      style={{ contain: 'layout' }}
      data-listing-pending={gridPending ? '' : undefined}
     >
      {(gridPending ? shellProducts : displayProducts).map((item, index) => (
       <div key={item.slug} class="contents" data-slug={item.slug}>
        <ProductCard
         href={productPath(item.slug)}
         image={item.image}
         name={item.name}
         slug={item.slug}
         /* pending shell card: placeholder price, neither Sold Out nor in stock (ADR-0001 #412) */
         price={gridPending ? null : item.pricingVariant?.price ?? item.minPrice}
         pending={gridPending}
         pricePending={gridPending}
         maxPrice={!gridPending && SHOP_PRICE_RANGE ? item.maxPrice ?? null : null}
         inStock={gridPending ? undefined : item.inStock}
         priority={index === 0}
         eager={index > 0 && index < 4}
         /* #425: on a slow link the first card's image (the LCP) shared bandwidth with every eager card; the second card stays at normal
            priority (same row on mobile), the rest of the first desktop row loads after them. */
         lowPriority={index >= 2 && index < 4}
         salePrice={gridPending ? null : item.pricingVariant?.salePrice ?? null}
         preOrderPrice={gridPending ? null : item.pricingVariant?.preOrderPrice ?? null}
         isPreOrder={!gridPending && !!item.pricingVariant?.isPreOrder}
        />
       </div>
      ))}
     </div>
     {gridPending && (
      <p data-shop-slow="" role="status" class="px-4 sm:px-8 lg:px-12 py-6 text-[13px] tracking-[0.5px] text-[var(--color-ink-soft)] font-body">
       Still checking what is in stock. If this does not load, reload the page.
      </p>
     )}
     </>
    ) : listingPending && !searchTerm.value ? (
     /* ADR-0001: the shell's listing space (two rows at every breakpoint) until the browser's manifest read lands */
     <div
      class="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-px bg-[var(--color-card-border)]"
      style={{ contain: 'layout' }}
      data-listing-pending=""
     >
      <ProductCard skeleton slug="" />
      <ProductCard skeleton slug="" />
      <ProductCard skeleton slug="" />
      <ProductCard skeleton slug="" />
      <div class="hidden md:block"><ProductCard skeleton slug="" /></div>
      <div class="hidden md:block"><ProductCard skeleton slug="" /></div>
      <div class="hidden lg:block"><ProductCard skeleton slug="" /></div>
      <div class="hidden lg:block"><ProductCard skeleton slug="" /></div>
     </div>
    ) : isSearching.value && displayProducts.length === 0 ? (
     /* Skeleton grid — only during API search */
     <div
      class="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-px bg-[var(--color-card-border)]"
      style={{ contain: 'layout' }}
     >
      <ProductCard skeleton slug="" />
      <ProductCard skeleton slug="" />
      <div class="hidden md:block"><ProductCard skeleton slug="" /></div>
      <div class="hidden lg:block"><ProductCard skeleton slug="" /></div>
     </div>
    ) : displayProducts.length === 0 ? (
     /* Empty state */
     <div class="flex flex-col items-center justify-center py-32 text-center px-12">
      <div class="w-16 h-px bg-[var(--color-card-border)] mb-8"></div>
      <h3 class="font-heading font-normal text-2xl text-[var(--color-ink)] mb-3">
       {liveFailed ? 'We could not check what is in stock' : 'No products found'}
      </h3>
      <p class="text-[13px] text-[var(--color-ink-muted)] mb-8 max-w-xs leading-loose tracking-wide">
       {liveFailed
        ? 'Nothing is shown as available until it is confirmed. Reload the page to try again.'
        : searchTerm.value
        ? `Nothing matched "${searchTerm.value}".`
        : 'Nothing matches your current filters.'}
      </p>
      <button
       class="px-6 py-3 bg-[var(--color-ink)] text-[var(--color-ink-contrast)] text-[13px] tracking-[2.5px] uppercase font-heading cursor-pointer hover:bg-[var(--color-ink-hover)] transition-colors duration-150 min-h-[44px]"
       onClick$={() => {
        if (liveFailed) {
         window.location.reload();
         return;
        }
        facetIds.value = [];
        searchTerm.value = '';
        state.facetValues = SHOP_FILTERS.map(facet => ({
         ...facet,
         values: facet.values.map(value => ({ ...value, selected: false })),
        }));
       }}
      >
       {liveFailed ? 'Reload' : 'Clear filters'}
      </button>
     </div>
    ) : null}
   </div>

  </div>
 );
});

export default hasView('route.shop') ? BrandShopMount : BaseShopPage;
