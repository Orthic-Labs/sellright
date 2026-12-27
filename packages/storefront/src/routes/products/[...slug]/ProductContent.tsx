import { showMessage } from '~/utils/show-message';
import { $, component$, useComputed$, useContext, useOnDocument, useSignal, useStore, useTask$, noSerialize, type NoSerialize } from '@qwik.dev/core';
import { APP_STATE } from '~/constants';
import { getProductStock } from '~/providers/shop/products/products';
import { mergeProductStock, withUncheckedStock } from '~/sellright/types/catalog';
import { useCart, addToCartWithOutcome, keepEarlyAdd, showAddedLine, ADD_FAILED_MESSAGE } from '~/contexts/CartContext';
import { loadCountryOnDemand } from '~/utils/addressStorage';
import { usePreloadCartDrawer } from '~/platform/controllers/cart-preload';
import { useImageGalleryTouchHandling } from '~/utils/optimized-touch-handling';
import { ProductPageView } from './ProductPageView';
import { closeModalDialog } from '~/utils/modal-dialog';
import { hasAuthoritativeRestockStock } from '~/platform/controllers/restock-form';
import { toCartEnrichment } from '~/platform/controllers/product-model';
import { useBfcacheStockRefresh, usePdpStockTrigger } from '~/platform/stock-triggers';
import { applyVariantPrices, useLiveRead } from '~/platform/live-values';
import { readProductValues, type ProductLiveValues } from '~/platform/product';
import { clearEarlyAdding, tappedSku } from '~/platform/early-add';
import { earlyJsonOr, liveReadUrl } from '~/platform/early-reads';
import { fillLiveOffers } from '~/platform/controllers/jsonld-offers';
import { pdpBackorderNotice } from '~/utils/backorder';
import { availableForGroup, findVariant, getOptionGroups, isPaintedSoldOut, paintStockHint, isPreOrderPresented, isSelectionOutOfStock, isStockHintPending, isTapReplaced, isVariantPurchasable, selectOptionValue } from './product-options';
import type { ProductLoaderResult } from './index';

/** One gallery image — native shape (no legacy `Asset` object, no `id`;
 *  images are matched by `preview` URL, which is unique within a product). */
export interface GalleryImage {
  preview: string;
}

const PLACEHOLDER_IMAGE: GalleryImage = { preview: '/asset_placeholder.webp' };

export const ProductContent = component$(({ loaderResult }: { loaderResult: ProductLoaderResult | { failed: true; message?: string } | null | undefined }) => {
  const appState = useContext(APP_STATE);
  const cart = useCart();
  // #425: at idle, the cart drawer code and the visitor country, ahead of the Add to cart tap.
  usePreloadCartDrawer();
  if (!loaderResult || 'failed' in loaderResult || !('product' in loaderResult) || !loaderResult.product) {
    return (
      <div class="min-h-[50vh] flex flex-col items-center justify-center py-16 px-4">
        <h1 class="text-2xl font-bold text-gray-900 mb-3">Product Not Found</h1>
        <p class="text-gray-500 mb-6">This product may have been discontinued or is no longer available.</p>
        <a href="/shop/" class="inline-flex items-center px-6 py-2.5 bg-black text-white text-sm font-medium uppercase tracking-wider hover:bg-gray-800 transition-colors">Browse Products</a>
      </div>
    );
  }
  const product = useStore(loaderResult.product);
  if (!product || !product.variants || product.variants.length === 0) {
    return <div class="text-center py-8">Product not found</div>;
  }
  const isEnhancing = useSignal(false);
  const liveStockReady = useSignal(false);
  const enhancementError = useSignal<string | null>(null);
  // Manifest product-level in-stock hint (null when unknown). Only the pre-live paint trusts it; the live read is authoritative.
  const catalogInStock = loaderResult.catalogInStock ?? null;
  const liveStockLoaded = useSignal(false);
  const groups = useComputed$(() => getOptionGroups(product.variants));
  // Named variants without option groups use one selection slot containing the catalog SKU.
  const selectionSize = useComputed$(() => {
    const variants = product.variants;
    return getOptionGroups(variants).length || (variants.length > 1 ? 1 : 0);
  });
  const selectedValues = useSignal<(string | null)[]>([]);
  // Each read carries a generation; only the latest read's result applies (a restore re-read can overlap the load read).
  const stockReadGen = useSignal(0);
  // #415: `early` only from the document trigger: the read takes the stock read this document started at parse (once), else live.
  const refreshLiveStock = $(async (early?: boolean) => {
    const gen = ++stockReadGen.value;
    liveStockReady.value = false;
    isEnhancing.value = true;
    enhancementError.value = null;
    try {
      const stock = await getProductStock(product.slug, early === true ? { early: true } : {});
      if (gen !== stockReadGen.value) return;
      if (!stock) throw new Error('Stock response unusable');
      const waitlistStockReady = hasAuthoritativeRestockStock(product.variants, stock);
      const merged = mergeProductStock(product, stock);
      product.variants = merged.variants;
      liveStockReady.value = waitlistStockReady;
      liveStockLoaded.value = true;
      const isCompleteSelection =
        selectionSize.value > 0 &&
        selectedValues.value.length === selectionSize.value &&
        selectedValues.value.every(v => v !== null);
      if (isCompleteSelection) {
        const resolved = findVariant(product.variants, groups.value, selectedValues.value);
        if (!resolved) {
          selectedValues.value = Array(selectionSize.value).fill(null);
        }
      }
    } catch (error) {
      console.error('[PDP] Live stock refresh failed:', error);
      enhancementError.value = 'Failed to refresh stock';
    } finally {
      isEnhancing.value = false;
    }
  });
  // Lane 11: registered BEFORE every other document handler of the page body (the live prices below), so the LOCKED live stock
  // read is the first request the PDP starts and never waits behind another read. When the one automatic read starts
  // (pdp.stockRefreshTrigger, default qidle) and the optional back/forward-cache re-read
  // (pdp.bfcacheRefresh, default off): platform/stock-triggers.ts. Every read is live; nothing is cached.
  usePdpStockTrigger(refreshLiveStock);
  // A restored page first drops what it showed (every variant unchecked, fail closed; selections are kept), then reads again: a 404,
  // a malformed body or a failure leaves it unavailable instead of keeping the stock it had before it was cached.
  const refreshAfterRestore = $(async () => {
    product.variants = withUncheckedStock(product).variants;
    await refreshLiveStock();
  });
  useBfcacheStockRefresh(refreshAfterRestore);
  // ADR-0001 DP-1 (SHELL_CACHE=1): the shell's product carries no price (every price 0). The browser reads the prices once per view on
  // load (no-store, low fetch priority) and they render into the space the view holds; until then `pricesPending`. A failed read keeps
  // the placeholder. The same request carries the Product JSON-LD offers (DP-2), so the PDP sends one server$ call, not two.
  const valuesPending = loaderResult.valuesPending === true;
  const pricesPending = useSignal(valuesPending);
  const priceKey = useComputed$(() => (valuesPending ? product.slug : null));
  const livePrices = useLiveRead<ProductLiveValues>($(async () => {
    // #415: this document's early GET of the same values (once), else the server$ read.
    const values = await earlyJsonOr(liveReadUrl('product-values', product.slug), () => readProductValues(product.slug));
    fillLiveOffers(values?.offers);
    return values;
  }), priceKey);
  useTask$(({ track }) => {
    const status = track(() => livePrices.status);
    if (status !== 'ready' || !livePrices.value) return;
    product.variants = applyVariantPrices(product.variants, livePrices.value.variants);
    pricesPending.value = false;
  });
  const relatedPrices = useComputed$(() => (livePrices.status === 'ready' ? livePrices.value?.related ?? {} : null));
  const galleryImages: GalleryImage[] = product.images.length ? product.images.map((preview) => ({ preview })) : [PLACEHOLDER_IMAGE];
  const currentImageSig = useSignal<GalleryImage>(galleryImages[0]);
  const currentImageIndex = useSignal(0);
  const preOrderConsent = useSignal(false);
  const hasVariantAssets = product.variants.some((v) => (v.assets?.length || 0) > 0);
  const baseGalleryList: GalleryImage[] = galleryImages;
  const orderedAssets = useSignal<GalleryImage[]>(baseGalleryList);
  const showImageModal = useSignal(false);
  const modalImageSrc = useSignal('');
  const isImageLoading = useSignal(false);
  const modalImageIndex = useSignal(0);
  // The button that opened the zoom: focus goes back to it.
  const zoomOpener = useSignal<NoSerialize<HTMLElement>>();
  const openImageModal = $((imageSrc: string, imageIndex?: number, opener?: HTMLElement | null) => {
    zoomOpener.value = opener ? noSerialize(opener) : undefined;
    modalImageSrc.value = imageSrc;
    modalImageIndex.value = imageIndex ?? orderedAssets.value.findIndex(
      (a) => a.preview === imageSrc.replace(/\?preset=modal$/, ''),
    );
    showImageModal.value = true;
    // Closed by the browser and not yet taken down (see ProductImageModal): the same dialog is still there, so open it.
    const closed = document.querySelector<HTMLDialogElement>('dialog.sr-modal:not([open])');
    if (closed) {
      closed.showModal();
      closed.querySelector<HTMLElement>('.sr-modal-close')?.focus();
    }
    isImageLoading.value = true;
    setTimeout(() => { isImageLoading.value = false; }, 150);
    document.body.style.overflow = 'hidden';
  });
  const closeImageModal = $(() => {
    if (!showImageModal.value) return;
    closeModalDialog(document.querySelector<HTMLDialogElement>('dialog.sr-modal'), zoomOpener.value);
    showImageModal.value = false;
    modalImageSrc.value = '';
    isImageLoading.value = false;
    document.body.style.overflow = 'unset';
  });
  const navigateModal = $((direction: 'prev' | 'next') => {
    const len = orderedAssets.value.length;
    const newIndex = direction === 'next'
      ? (modalImageIndex.value + 1) % len
      : (modalImageIndex.value - 1 + len) % len;
    const newAsset = orderedAssets.value[newIndex];
    modalImageIndex.value = newIndex;
    modalImageSrc.value = newAsset.preview.includes('asset_placeholder')
      ? newAsset.preview : newAsset.preview + '?preset=modal';
    isImageLoading.value = true;
    setTimeout(() => { isImageLoading.value = false; }, 150);
    currentImageSig.value = newAsset;
  });
  // #615: an option marked available by the early script can be chosen before this view has applied its live read. The choice waits for that
  // read and is judged by it (a failed read chooses nothing: fail closed).
  const stockSettled = $(async (): Promise<boolean> => {
    if (!liveStockLoaded.value && !isEnhancing.value) void refreshLiveStock();
    for (let i = 0; i < 100 && !liveStockLoaded.value && (isEnhancing.value || !enhancementError.value); i++) await new Promise((r) => setTimeout(r, 100));
    return liveStockLoaded.value;
  });
  /** Options chosen that early and still waiting for the live read. */
  const choosing = useSignal(0);
  /** The add button is judged after the options tapped before it. */
  const choicesSettled = $(async (known = false) => {
    if (!liveStockLoaded.value) await stockSettled();
    // #617: a tap kept from before Qwik (`data-held`) can still be on its way: each handler loads by itself, so the add's may run first.
    for (let i = 0; !known && i < 100 && (choosing.value > 0 || document.querySelector('.sr-pdp [data-held]')); i++) await new Promise((r) => setTimeout(r, 50));
    clearEarlyAdding();
  });
  const handleGroupSelect$ = $(async (e: Event) => {
    const btn = (e.target as HTMLElement).closest('[data-group-name]') as HTMLElement;
    if (!btn) return;
    const name = btn.dataset.groupName!;
    const val = btn.dataset.val!;
    const idx = groups.value.findIndex(g => g.groupName === name);
    if (isTapReplaced(btn)) return;
    if (!liveStockLoaded.value) {
      choosing.value++;
      const known = await stockSettled();
      choosing.value--;
      if (!known || !availableForGroup(product.variants, groups.value, idx, []).has(val)) return btn.removeAttribute('data-held');
    }
    // #408: any order; choices the new value cannot pair with are cleared (it used to clear every later group on a first-group pick).
    const before = selectedValues.value.join('\n');
    selectedValues.value = selectOptionValue(product.variants, groups.value, selectedValues.value, idx, val);
    if (selectedValues.value.join('\n') !== before) preOrderConsent.value = false; // it was given for the other choice's date
    btn.removeAttribute('data-held');
    if (idx === 0 && hasVariantAssets) {
      const firstGroupName = groups.value[0]?.groupName;
      const firstSel = val;
      let list: GalleryImage[] = baseGalleryList;
      if (firstGroupName && firstSel) {
        const seen = new Set<string>();
        const union: GalleryImage[] = [];
        for (const v of product.variants) {
          const match = v.options?.some(
            (o) => o.group?.name === firstGroupName && o.name === firstSel,
          );
          if (!match) continue;
          for (const a of (v.assets || [])) {
            if (a?.preview && !seen.has(a.preview)) {
              seen.add(a.preview);
              union.push(a);
            }
          }
        }
        if (union.length > 0) list = union;
      }
      orderedAssets.value = list;
      currentImageSig.value = list[0];
      currentImageIndex.value = 0;
    }
  });
  const handleNamedVariantSelect$ = $(async (e: Event) => {
    const btn = (e.target as HTMLElement).closest<HTMLButtonElement>('[data-variant-sku]');
    if (!btn || btn.disabled) return;
    const sku = btn.dataset.variantSku;
    if (isTapReplaced(btn)) return;
    if (!liveStockLoaded.value) {
      choosing.value++;
      const known = await stockSettled();
      choosing.value--;
      if (!known) return btn.removeAttribute('data-held');
    }
    btn.removeAttribute('data-held');
    const variant = product.variants.find(v => v.sku === sku);
    if (!isVariantPurchasable(variant) || !variant) return;
    selectedValues.value = [variant.sku];
    preOrderConsent.value = false;
    const list = variant.assets?.length ? variant.assets : baseGalleryList;
    orderedAssets.value = list;
    currentImageSig.value = list[0];
    currentImageIndex.value = 0;
  });
  useOnDocument('keydown', $((event: Event) => {
    const e = event as KeyboardEvent;
    if (!showImageModal.value) return;
    switch (e.key) {
      // An open dialog closes itself on Escape (ProductImageModal); this handler may run after a second opening.
      case 'Escape': if (!document.querySelector('dialog.sr-modal[open]')) closeImageModal(); break;
      case 'ArrowLeft': if (orderedAssets.value.length > 1) navigateModal('prev'); break;
      case 'ArrowRight': if (orderedAssets.value.length > 1) navigateModal('next'); break;
    }
  }));
  const changeImage = $((newIndex: number) => {
    const newAsset = orderedAssets.value[newIndex];
    if (newAsset) {
      currentImageSig.value = newAsset;
    }
  });
  useTask$(({ track }) => {
    track(() => currentImageSig.value);
    track(() => orderedAssets.value);
    const list = orderedAssets.value;
    if (list.length === 0) return;
    const index = list.findIndex((a) => a.preview === currentImageSig.value.preview);
    if (index === -1) {
      currentImageSig.value = list[0];
      currentImageIndex.value = 0;
    } else {
      currentImageIndex.value = index;
    }
  });
  const galleryRef = useSignal<Element>();
  const scrollToImage = $((index: number) => {
    if (galleryRef.value) {
      const el = galleryRef.value as HTMLElement;
      el.scrollTo({ top: index * el.clientHeight, behavior: 'smooth' });
    }
    currentImageIndex.value = index;
    currentImageSig.value = orderedAssets.value[index];
  });
  const handleGalleryScroll = $((e: Event) => {
    const el = e.target as HTMLElement;
    const idx = Math.round(el.scrollTop / el.clientHeight);
    if (idx !== currentImageIndex.value && idx < orderedAssets.value.length) {
      currentImageIndex.value = idx;
      currentImageSig.value = orderedAssets.value[idx];
    }
  });
  const handleThumbClick$ = $((e: Event) => {
    const idx = Number((e.target as HTMLElement).closest('[data-idx]')?.getAttribute('data-idx'));
    if (!isNaN(idx)) scrollToImage(idx);
  });
  const handleGalleryItemClick$ = $((e: Event) => {
    const el = (e.target as HTMLElement).closest('[data-idx]') as HTMLElement;
    if (!el) return;
    const idx = Number(el.dataset.idx);
    const src = el.dataset.src || '';
    openImageModal(src, idx, el.querySelector<HTMLElement>('.sr-zoom-btn'));
  });
  const handleDotClick$ = $((e: Event) => {
    const idx = Number((e.target as HTMLElement).closest('[data-idx]')?.getAttribute('data-idx'));
    if (!isNaN(idx)) changeImage(idx);
  });
  const { handleTouchStart$, handleTouchMove$, handleTouchEnd$, touchState: _touchState } =
    useImageGalleryTouchHandling(orderedAssets, currentImageIndex, changeImage);
  useTask$(({ track }) => {
    track(() => selectionSize.value);
    if (selectedValues.value.length !== selectionSize.value)
      selectedValues.value = Array(selectionSize.value).fill(null);
  });
  const resolvedVariant = useComputed$(() =>
    findVariant(product.variants, groups.value, selectedValues.value)
  );
  const selectedVariantIdSignal = useSignal<string | undefined>(undefined);
  useTask$(({ track }) => {
    track(() => resolvedVariant.value);
    selectedVariantIdSignal.value = resolvedVariant.value?.sku;
  });
  // #617: computed from the choices themselves. It went through `selectedVariantIdSignal`, which a task sets a moment after a choice: an add in
  // that moment (a tap kept from before Qwik) found nothing selected, asked for a choice and was lost.
  const selectedVariant = useComputed$(() => resolvedVariant.value);
  const isPreOrder = useComputed$(() => {
    // Live stock wins: a pre-order flag only presents while the live read is in stock.
    return isPreOrderPresented(selectedVariant.value, product.variants);
  });
  const hasSale = useComputed$(() => {
    if (selectedVariant.value) {
      return typeof selectedVariant.value.salePrice === 'number' && selectedVariant.value.salePrice > 0;
    }
    return product.variants.some((v) => typeof v.salePrice === 'number' && v.salePrice > 0);
  });
  const stockHint = paintStockHint(valuesPending, catalogInStock);
  const allVariantsSoldOut = useComputed$(() => isPaintedSoldOut(product.variants, stockHint, liveStockLoaded.value));
  const allGroupsSelected = useComputed$(() =>
    selectedValues.value.length === selectionSize.value && selectedValues.value.every(v => v !== null)
  );
  const isOutOfStock = useComputed$(() => {
    return isSelectionOutOfStock(allGroupsSelected.value, selectedVariant.value, isStockHintPending(stockHint, liveStockLoaded.value));
  });
  // #446: from the same live read as availability (never the manifest or the shell): null until a read says the selected variant is a backorder.
  const backorderNotice = useComputed$(() => (isOutOfStock.value ? null : pdpBackorderNotice(selectedVariant.value, 1)));
  const showCtaTooltip = useSignal(false);
  const ctaTooltipFading = useSignal(false);
  const addItemToOrderErrorSignal = useSignal('');
  const isAddingToCart = useSignal(false);
  const quantitySignal = useSignal<Record<string, number>>({});
  const handleAddToCart = $(async (sku?: string) => {
    if (sku || !isOutOfStock.value) {
      try {
        isAddingToCart.value = true;
        addItemToOrderErrorSignal.value = '';
        // The paint may still be on the manifest hint: take the live read first, then judge (a failed read stays fail-closed).
        if (isStockHintPending(stockHint, liveStockLoaded.value)) await refreshLiveStock();
        const selectedVar = sku ? product.variants.find((v) => v.sku === sku) : selectedVariant.value;
        if (!selectedVar) throw new Error('No variant selected');
        // Fail closed on the live read, independent of the pre-order flag.
        if (!isVariantPurchasable(selectedVar)) throw new Error('Variant is out of stock');
        const image = (selectedVar.assets?.[0]) ?? orderedAssets.value[0] ?? galleryImages[0];
        const enrichment = toCartEnrichment(product, selectedVar, image);
        // #427: the line and the drawer show on the click; the server write follows.
        const unit = typeof selectedVar.salePrice === 'number' && selectedVar.salePrice > 0 ? selectedVar.salePrice : selectedVar.price || 0;
        showAddedLine(cart, selectedVar.sku, 1, product.name, unit, enrichment);
        appState.showCart = true;
        const outcome = await addToCartWithOutcome(cart, selectedVar.sku, 1, enrichment);
        // A rejected or unapplied add is not "added": the line is gone again (mirror), the drawer closes, the error shows, nothing is announced.
        if (outcome.kind !== 'applied') {
          appState.showCart = false;
          addItemToOrderErrorSignal.value = (outcome.kind === 'error' && outcome.message) || cart.lastError || ADD_FAILED_MESSAGE;
          showMessage('sr-add-error');
          return;
        }
        loadCountryOnDemand(appState);
        const announcement = document.createElement('div');
        announcement.setAttribute('role', 'status');
        announcement.setAttribute('aria-live', 'polite');
        announcement.className = 'sr-only';
        announcement.textContent = `${product.name} added to cart`;
        document.body.appendChild(announcement);
        setTimeout(() => announcement.remove(), 3000);
      } catch (error) {
        console.error('Error adding item to local cart:', error);
        addItemToOrderErrorSignal.value = ADD_FAILED_MESSAGE;
        showMessage('sr-add-error');
      } finally {
        isAddingToCart.value = false;
      }
    }
  });
  // Per-SKU quantity already in the cart — derived straight from the live
  // cart mirror (CartContext), never from local storage.
  useTask$(({ track }) => {
    track(() => cart.cart.lines);
    const map: Record<string, number> = {};
    for (const line of cart.cart.lines) map[line.sku] = (map[line.sku] ?? 0) + line.quantity;
    quantitySignal.value = map;
  });
  const displayPrice = useComputed$(() => {
    if (selectedVariant.value) return selectedVariant.value.price || 0;
    if (selectedValues.value[0] && groups.value.length > 1) {
      const gName = groups.value[0].groupName;
      const sel = selectedValues.value[0];
      const matching = product.variants.filter((v) =>
        v.options?.find((o) => o.group?.name === gName && o.name === sel)
      );
      if (matching.length) return Math.min(...matching.map((v) => v.price || 0));
    }
    return Math.min(...product.variants.map((v) => v.price || 0));
  });
  const showFromPrefix = useComputed$(() => groups.value.length > 1 && !selectedVariant.value);
  const ctaDisabled = useComputed$(() =>
    !selectedVariant.value || (isPreOrder.value && !preOrderConsent.value)
  );
  /** Both add buttons. A tap kept from before Qwik (#617) adds what it was for, not what has been chosen since. */
  const addFromButton = $(async (e: Event) => {
    const tapped = tappedSku(e);
    await choicesSettled(tapped !== undefined);
    const tappedVariant = tapped ? product.variants.find((v) => v.sku === tapped) : undefined;
    if (tappedVariant && isVariantPurchasable(tappedVariant) && !isPreOrderPresented(tappedVariant, product.variants)) await handleAddToCart(tappedVariant.sku);
    // Shown as added, and not carried out here after all: it stays, and shows.
    if (tapped) return keepEarlyAdd(cart);
    if (isOutOfStock.value) return;
    if (ctaDisabled.value) {
      showCtaTooltip.value = true;
      ctaTooltipFading.value = false;
      setTimeout(() => { ctaTooltipFading.value = true; }, 1700);
      setTimeout(() => { showCtaTooltip.value = false; ctaTooltipFading.value = false; }, 2000);
      return;
    }
    if (tapped === undefined) await handleAddToCart();
  });
  const ctaClass = useComputed$(() => {
    if (isOutOfStock.value && selectedVariant.value) return 'sr-cta-btn oos';
    if (ctaDisabled.value) return 'sr-cta-btn disabled';
    if (isPreOrder.value) return 'sr-cta-btn preorder';
    return 'sr-cta-btn ready';
  });
  const _firstUnselected = useComputed$(() =>
    selectedValues.value.findIndex(v => !v)
  );
  return (
    <ProductPageView
      addItemToOrderErrorSignal={addItemToOrderErrorSignal}
      catalogInStock={catalogInStock}
      pricesPending={pricesPending}
      relatedPrices={relatedPrices}
      enhancementError={enhancementError}
      isEnhancing={isEnhancing}
      refreshLiveStock={refreshLiveStock}
      allVariantsSoldOut={allVariantsSoldOut}
      backorderNotice={backorderNotice}
      changeImage={changeImage}
      closeImageModal={closeImageModal}
      ctaClass={ctaClass}
      ctaDisabled={ctaDisabled}
      ctaTooltipFading={ctaTooltipFading}
      currentImageIndex={currentImageIndex}
      currentImageSig={currentImageSig}
      displayPrice={displayPrice}
      galleryRef={galleryRef}
      groups={groups}
      handleGroupSelect$={handleGroupSelect$}
      handleNamedVariantSelect$={handleNamedVariantSelect$}
      handleDotClick$={handleDotClick$}
      handleGalleryItemClick$={handleGalleryItemClick$}
      handleGalleryScroll={handleGalleryScroll}
      handleThumbClick$={handleThumbClick$}
      handleTouchEnd$={handleTouchEnd$}
      handleTouchMove$={handleTouchMove$}
      handleTouchStart$={handleTouchStart$}
      hasSale={hasSale}
      isAddingToCart={isAddingToCart}
      isImageLoading={isImageLoading}
      isOutOfStock={isOutOfStock}
      isPreOrder={isPreOrder}
      liveStockReady={liveStockReady}
      liveStockLoaded={liveStockLoaded}
      addFromButton={addFromButton}
      earlyMarks={valuesPending}
      selectionSize={selectionSize}
      modalImageIndex={modalImageIndex}
      modalImageSrc={modalImageSrc}
      navigateModal={navigateModal}
      openImageModal={openImageModal}
      orderedAssets={orderedAssets}
      preOrderConsent={preOrderConsent}
      product={product}
      productId={loaderResult.productId ?? null}
      rating={loaderResult.rating ?? null}
      quantitySignal={quantitySignal}
      selectedValues={selectedValues}
      selectedVariant={selectedVariant}
      selectedVariantIdSignal={selectedVariantIdSignal}
      showCtaTooltip={showCtaTooltip}
      showFromPrefix={showFromPrefix}
      showImageModal={showImageModal}
    />
  );
});
