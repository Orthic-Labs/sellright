import {
  component$,
  createContextId,
  useContext,
  useContextProvider,
  useStore,
  useOnDocument,
  $,
  Slot,
} from '@qwik.dev/core';
import { CartService, CartError, CART_COUNT_KEY } from '~/services/CartService';
export { COUPON_MAX_LENGTH, INVALID_COUPON_MESSAGE } from '~/services/CartService';
import { bindCartMirror, commitMirror, isDefinitiveCartFailure, setCartIfChanged } from './cart-mirror';
import type { Live } from '~/sellright/types/live';
import { EMPTY_CART, type Cart, type CartLineEnrichment, type CartMutationResult } from '~/sellright/types/cart';

/**
 * Single, server-owned cart context (cart-architecture plan: strangler flag
 * retired — CartService.getCart() is the only source of cart data, always).
 * `cart` mirrors CartService's in-memory snapshot; components never read
 * price/stock/coupon from anywhere else. See `~/sellright/types/cart.ts` for
 * the full API contract and the fail-closed stock rules.
 */

export interface CartContextState extends Live {
  cart: Cart;
  isLoading: boolean;
  lastError: string | null;
  /** #668: why the shopper's last change to the cart (a quantity, a removal, "Edit cart") was refused; the drawer shows it. Null once
   *  the next change starts or the drawer closes. A failed add on a product page is shown there instead. */
  changeError?: string | null;
  hasLoadedOnce: boolean;
  isRefreshingStock: boolean;
  /** Non-null exactly once, right after a mutation dropped lines the caller
   *  didn't ask to remove — consumers must show this, then clear it. */
  notice: string | null;
  /** The persisted item count from the last session of this browser's cart (null = none). The header badge shows it until
   *  the first server read lands (`hasLoadedOnce`); after that the lines are the count. Never cart data. */
  lastKnownQuantity?: number | null;
  /** #425: adds whose line is on screen (`showAddedLine`) but whose server write has not finished. While > 0 the drawer shows no
   *  subtotal or total (the line's own price is the page's displayed price; the server has not priced the cart yet) and Checkout
   *  waits for it to reach 0 before leaving. */
  pendingAdds?: number;
}

export const CartContextId = createContextId<CartContextState>('cart-context');

export const CartProvider = component$(() => {
  const cartState = useStore<CartContextState>({
    cart: EMPTY_CART,
    isLoading: true,
    lastError: null,
    changeError: null,
    hasLoadedOnce: false,
    isRefreshingStock: false,
    notice: null,
    lastKnownQuantity: null,
    pendingAdds: 0,
  });

  // Init on page boot: paint whatever CartService already has in memory (SPA
  // nav — instant), then always refresh from the server in the background so
  // stock/price is live on first paint too (a fresh document load starts
  // CartService with an empty mirror, so this is the only place the real
  // cart — if the sr_cart cookie names one — gets loaded back in).
  useOnDocument(
    'qinit',
    $(() => {
      // Follow the service mirror for the life of the provider: classified failures change it and then throw.
      bindCartMirror(cartState);
      bindCrossTabSync(cartState);
      if (cartState.hasLoadedOnce) return;
      setCartIfChanged(cartState, CartService.getCart());
      // Paint the last known count at once; the bootstrap read below replaces it.
      cartState.lastKnownQuantity = CartService.lastKnownQuantity();
      // V27: a document loaded AT checkout reads the cart once, at checkout entry (`refreshCartLive`): this boot
      // read and the entry read were the same live GET back to back on the same page load. #412: that one read starts here,
      // at document start (this handler is already loaded for every page), not when the checkout's own chunks have loaded;
      // the entry takes it over. The entry read is the LOCKED live check and always runs.
      if (startCheckoutEntryBoot(typeof location === 'undefined' ? '' : location.pathname)) return;
      // #415: the boot read takes the cart read this document started at parse (once), else reads live.
      CartService.bootstrap({ early: true })
        .then((res) => { applyResult(cartState, res); cartState.hasLoadedOnce = true; })
        .catch((e) => {
          console.error('CartContext: initial cart refresh failed:', e);
          reportError(cartState, e, 'Failed to load cart');
        })
        .finally(() => { cartState.isLoading = false; });
    }),
  );

  useContextProvider(CartContextId, cartState);

  return <Slot />;
});

/** #399: one `storage` listener per page. Cross-tab sync: another tab's cart change rewrites CART_COUNT_KEY (`storage` fires
 *  only in the OTHER tabs; `null` key = storage cleared); re-read the live cart and the mirror binding commits it, so the badge
 *  and the drawer follow adds, quantity changes and removals (the old store's LocalCartService storage sync). Registered from
 *  the provider's qinit handler, not `useOnWindow`: the provider renders only <Slot/>, so a `useOnWindow` binding had no element
 *  to live on and never fired. Before the first read lands the boot read is already the latest; a read that writes the same
 *  count does not wake the sender again. */
let crossTabBound = false;
function bindCrossTabSync(cartState: CartContextState): void {
  if (crossTabBound || typeof window === 'undefined') return;
  crossTabBound = true;
  window.addEventListener('storage', (event) => {
    if (event.key !== null && event.key !== CART_COUNT_KEY) return;
    if (!cartState.hasLoadedOnce) return;
    CartService.syncFromOtherTab().catch((e) => {
      console.error('CartContext: cross-tab cart refresh failed:', e);
      reportError(cartState, e, 'Failed to refresh cart');
    });
  });
}

/** #394: the header badge count. Before the first server read lands it is the persisted count from this browser's
 *  last session (so the badge does not flash 0); after that it is the live lines. Brand headers (layer slots) use the
 *  same helper so every header shows the same number. */
export function cartBadgeCount(state: { hasLoadedOnce?: boolean; lastKnownQuantity?: number | null; cart: { lines: ReadonlyArray<{ quantity: number }> } }): number {
  // lastKnownQuantity first: with no persisted count `hasLoadedOnce` is never read, so a header computed from this does not
  // subscribe to it and the boot's hasLoadedOnce flip (no visible change) does not re-run the header before the first paint.
  if (typeof state.lastKnownQuantity === 'number' && !state.hasLoadedOnce) return state.lastKnownQuantity;
  return state.cart.lines.reduce((sum, line) => sum + line.quantity, 0);
}

export const useCart = () => useContext(CartContextId);

/** Hook: does the cart contain any pre-order line? */
export const useHasPreOrder = () => {
  const { cart } = useCart();
  return { value: cart.lines.some((l) => !!l.isPreOrder) };
};

/** Hook: a MIXED cart — at least one pre-order AND at least one regular line. */
export const useHasMixedPreOrder = () => {
  const { cart } = useCart();
  const hasPreOrder = cart.lines.some((l) => !!l.isPreOrder);
  const hasRegular = cart.lines.some((l) => !l.isPreOrder);
  return { value: hasPreOrder && hasRegular };
};

function applyResult(cartState: CartContextState, res: { cart: Cart; dropped: string[] }): void {
  // The mirror at commit time, not the returned snapshot: a newer operation may have moved it on since.
  commitMirror(cartState);
  cartState.notice =
    res.dropped.length > 0
      ? `${res.dropped.length} item${res.dropped.length > 1 ? 's' : ''} in your cart ${res.dropped.length > 1 ? 'are' : 'is'} no longer available and ${res.dropped.length > 1 ? 'were' : 'was'} removed.`
      : cartState.notice;
}

function reportError(cartState: CartContextState, error: unknown, fallback: string): void {
  // A classified failure already changed the mirror (converted snapshot installed / missing cart retired).
  commitMirror(cartState);
  cartState.lastError = cartErrorMessage(error, fallback);
}

/** `reportError` for a change the shopper made: the drawer says it too (#668). */
function reportChangeError(cartState: CartContextState, error: unknown, fallback: string): void {
  reportError(cartState, error, fallback);
  cartState.changeError = cartState.lastError;
}

/** #401: what the shopper reads when a cart call fails. The cart's own classified errors are written for shoppers; anything
 *  else (a 5xx, a network failure, a client exception) shows the plain fallback, never a transport message such as
 *  "Request failed with status 500". */
export function cartErrorMessage(error: unknown, fallback: string): string {
  if (error instanceof CartError && error.message) return error.message;
  // #668: too many requests in a minute. The change was refused, not lost, and the answer says when the next one is taken.
  if ((error as { status?: number } | null)?.status === 429) {
    const seconds = Number(/(\d+)s\b/.exec(error instanceof Error ? error.message : '')?.[1]);
    return seconds > 0 ? `Too many changes in a short time. Please try again in ${seconds} second${seconds === 1 ? '' : 's'}.` : 'Too many changes in a short time. Please try again in a minute.';
  }
  return fallback;
}

/** V27: the checkout page's own path (not confirmation, alias seeds or the payment redirect). */
export const isCheckoutEntryPath = (pathname: string): boolean => pathname === '/checkout' || pathname === '/checkout/';

/** Set by the provider when it left this document's first cart read to checkout entry; consumed (once) by that entry.
 *  Object holder so the minifier cannot fold it. Not a cache: it holds no cart data, only "nobody has read yet" and, from
 *  #412, the one live boot read this document started for its checkout entry (`read`, taken once by `refreshCartLive`). */
const checkoutBoot: { deferred: boolean; started: boolean; read?: Promise<CartMutationResult> } = { deferred: false, started: false };

/** Provider side of V27: on a fresh document at the checkout path, skip the boot read and mark it for checkout entry. */
export function deferBootToCheckoutEntry(pathname: string): boolean {
  if (!isCheckoutEntryPath(pathname)) return false;
  checkoutBoot.deferred = true;
  return true;
}

/** The country cookie the root layout copies into the shipping address at document start (`COUNTRY_COOKIE`). */
const COUNTRY_COOKIE_RE = /(?:^|;\s*)countryCode=([^;]*)/;

/**
 * #412: the checkout entry's live cart read, started at document start (the provider's qinit, or the checkout shell's own qinit
 * when it runs first): the boot of V27, begun before the checkout page's code has loaded. One live `no-store` GET (through
 * `CartService.bootstrap()`, so the one-time legacy claim still runs first), under the quote context the checkout's pricing read
 * sets first (checkout intent, the country cookie's destination), so that read is not repeated. `refreshCartLive` takes it over
 * at entry, once; any other boot (`loadCartIfNeeded`) drops it. Once per document. Nothing here is kept beyond that hand-over.
 */
export function startCheckoutEntryBoot(pathname: string): boolean {
  if (!deferBootToCheckoutEntry(pathname)) return false;
  if (checkoutBoot.started) return true;
  checkoutBoot.started = true;
  const cookie = typeof document === 'undefined' ? null : COUNTRY_COOKIE_RE.exec(document.cookie);
  const shipCountry = cookie?.[1] || undefined;
  CartService.setQuoteContext({ pricingIntent: 'checkout', ...(shipCountry ? { shipCountry } : {}) });
  // #415: started at document parse by the early-reads script (same query); taken over here once, else read live.
  const read = CartService.bootstrap({ ...CHECKOUT_ENTRY_READ, early: true });
  // The entry awaits it and reports its failure; this only keeps an unawaited rejection from being reported twice.
  read.catch(() => undefined);
  checkoutBoot.read = read;
  return true;
}

/** #412: every checkout-entry read also asks for the shipping quote, so the entry needs no separate shipping POST nor a second,
 *  method-priced cart GET: the checkout takes the quote over once (`CartService.takeShippingQuote`). Same live no-store read. */
const CHECKOUT_ENTRY_READ = { includeShippingMethods: true } as const;

/** Test seam: forget a deferred boot. */
export function resetCheckoutBootForTest(): void {
  checkoutBoot.deferred = false;
  checkoutBoot.started = false;
  checkoutBoot.read = undefined;
}

export const loadCartIfNeeded = $(async (cartState: CartContextState) => {
  if (cartState.hasLoadedOnce) return;
  // Someone else (e.g. a cart open) booted first: checkout entry then makes its own live read after this boot (V27).
  checkoutBoot.deferred = false;
  checkoutBoot.read = undefined;
  const result = await CartService.bootstrap();
  applyResult(cartState, result);
  cartState.hasLoadedOnce = true;
});

/** V27: checkout entry asks whether the provider left this document's boot to it. When true, the entry skips
 *  `loadCartIfNeeded` and its `refreshCartLive` IS the boot (one live GET instead of two identical ones). */
export function isBootDeferredToCheckoutEntry(cartState: { hasLoadedOnce: boolean }): boolean {
  return checkoutBoot.deferred && !cartState.hasLoadedOnce;
}

/** Live stock/price/coupon refresh — LOCKED to fire on cart open, checkout
 *  entry, and pre-submit. No cache, no TTL, no debounce, ever. */
export const refreshCartStock = $(async (cartState: CartContextState) => {
  if (!cartState.cart.lines.length) return;
  if (cartState.isRefreshingStock) return;

  cartState.isRefreshingStock = true;
  try {
    const res = await CartService.refresh();
    applyResult(cartState, res);
  } catch (error) {
    console.error('CartContext: Failed to refresh stock levels:', error);
    reportError(cartState, error, 'Failed to refresh stock levels');
  } finally {
    cartState.isRefreshingStock = false;
  }
});

/** Live cart read that does not need lines in the mirror: checkout entry on a freshly loaded document starts with an
 *  empty mirror, and a converted cart must be recognised before any gate. Same live read as `refreshCartStock`; no
 *  cache, TTL or debounce. Resolves to `'failed'` when the read failed WITHOUT a definitive outcome (network, timeout,
 *  5xx): the mirror then proves nothing, and the caller must not pick the normal checkout from it. A classified
 *  outcome (cart gone / merged / converted) is `'ok'` — the mirror already carries the answer. */
export const refreshCartLive = $(async (cartState: CartContextState): Promise<'ok' | 'failed'> => {
  // V27: on a document loaded at checkout the provider skipped its boot read; this live read is the boot
  // (`CartService.bootstrap()`: legacy-intent migration, then the same live GET). Consumed once; every later call, and
  // every call on any other document, is the plain live read. Never a reused result or promise.
  const boot = isBootDeferredToCheckoutEntry(cartState);
  // #412: the boot read this document started at document start (`startCheckoutEntryBoot`), taken over once.
  const started = boot ? checkoutBoot.read : undefined;
  checkoutBoot.deferred = false;
  checkoutBoot.read = undefined;
  try {
    let res = boot ? await (started ?? CartService.bootstrap(CHECKOUT_ENTRY_READ)) : await CartService.refresh(CHECKOUT_ENTRY_READ);
    // The read went out with the quote context of the moment it was sent. When the checkout's pricing inputs (destination,
    // method, points) changed while it was in flight, its response was superseded and not installed, or it priced the old
    // inputs: read once more, live, under the current ones (#412: the read now starts earlier, so this window is wider).
    if (CartService.token() && !CartService.currentQuoteAlreadyRead()) res = await CartService.refresh(CHECKOUT_ENTRY_READ);
    applyResult(cartState, res);
    if (boot) cartState.hasLoadedOnce = true;
    return 'ok';
  } catch (error) {
    console.error('CartContext: Failed to read the live cart:', error);
    reportError(cartState, error, 'Failed to load cart');
    return isDefinitiveCartFailure(error) ? 'ok' : 'failed';
  } finally {
    if (boot) cartState.isLoading = false;
  }
});

export const addToCart = $(async (cartState: CartContextState, sku: string, quantity: number, enrichment?: CartLineEnrichment) => {
  await loadCartIfNeeded(cartState);
  cartState.isLoading = true;
  cartState.lastError = null;
  cartState.changeError = null;
  try {
    const res = await CartService.addLine(sku, quantity, enrichment);
    applyResult(cartState, res);
  } catch (error) {
    reportChangeError(cartState, error, ADD_FAILED_MESSAGE);
  } finally {
    cartState.isLoading = false;
  }
});

/** What one configurator add did, from its own server response (brand views PR2 §5). Plain data: the controller maps it to an AddResult. */
export type AddOutcome =
  | { kind: 'applied'; line: { quantity: number; available: boolean; availableQuantity: number | null } | null }
  | { kind: 'not-applied' }
  | { kind: 'error'; message: string | null };

/** `addToCart` with an outcome: the same state handling (mirror, notice, lastError, isLoading), plus what the add's own response
 *  says. A thrown cart error, a response for a cart this tab no longer points at, and a missing line never read as success. */
/** #401: the add-to-cart failure every PDP shows (announced via role=alert). */
export const ADD_FAILED_MESSAGE = "Couldn't add to cart. Please try again.";

/** #427 local first: put the line the shopper just added into the cart state on the click, before the server write, so the
 *  drawer can open at once. The caller has already judged it purchasable from its own live stock read. The add's response
 *  replaces it (server price and availability); a failed or unapplied add commits the mirror, which never had it. */
export function showAddedLine(cartState: CartContextState, sku: string, quantity: number, name: string, unitPrice: number, enrichment?: CartLineEnrichment): void {
  const lines = cartState.cart?.lines;
  if (!lines) return;
  // #425: counted here, synchronously with the click, not when the write starts: the write's code may still be loading, and a
  // Checkout tap in that gap must not leave for a cart the server does not have yet. `addToCartWithOutcome` releases it.
  cartState.pendingAdds = (cartState.pendingAdds ?? 0) + 1;
  const same = lines.find((l) => l.sku === sku);
  if (same) {
    same.quantity += quantity;
    same.lineSubtotal = same.unitPrice * same.quantity;
    same.lineTotal = same.lineSubtotal - (same.lineDiscount ?? 0);
    return;
  }
  cartState.cart.lines = [
    ...lines,
    { ...enrichment, sku, name, unitPrice, quantity, lineSubtotal: unitPrice * quantity, lineDiscount: 0, lineTotal: unitPrice * quantity, available: true, availableQuantity: null } as (typeof lines)[number],
  ];
}

export const addToCartWithOutcome = $(async (cartState: CartContextState, sku: string, quantity: number, enrichment?: CartLineEnrichment): Promise<AddOutcome> => {
  try {
    await loadCartIfNeeded(cartState);
  } catch (error) {
    // The boot read failed before the add started: the shown line never reached the server. Roll it back and release it.
    reportError(cartState, error, ADD_FAILED_MESSAGE);
    if ((cartState.pendingAdds ?? 0) > 0) cartState.pendingAdds = (cartState.pendingAdds ?? 0) - 1;
    return { kind: 'error', message: cartState.lastError };
  }
  cartState.isLoading = true;
  cartState.lastError = null;
  try {
    const res = await CartService.addLine(sku, quantity, enrichment);
    applyResult(cartState, res);
    if (!res.applied) return { kind: 'not-applied' };
    const l = res.line;
    return {
      kind: 'applied',
      line: l
        ? {
            quantity: Number(l.quantity),
            available: l.available === true,
            availableQuantity: typeof l.availableQuantity === 'number' && Number.isFinite(l.availableQuantity) ? l.availableQuantity : l.availableQuantity === null ? null : 0,
          }
        : null,
    };
  } catch (error) {
    reportError(cartState, error, ADD_FAILED_MESSAGE);
    return { kind: 'error', message: cartState.lastError };
  } finally {
    cartState.isLoading = false;
    // Released after the mirror was committed (success: the server's cart; failure: the cart without the shown line).
    if ((cartState.pendingAdds ?? 0) > 0) cartState.pendingAdds = (cartState.pendingAdds ?? 0) - 1;
  }
});

/** #617: an add handler that ends without adding calls this: an item the early script already added, and said so, is kept and shown. */
export const keepEarlyAdd = $(async (cartState: CartContextState): Promise<void> => {
  try {
    await loadCartIfNeeded(cartState);
    const res = await CartService.keepEarlyAdd();
    if (res) applyResult(cartState, res);
  } catch (error) {
    reportError(cartState, error, ADD_FAILED_MESSAGE);
  }
});

/** #425: how long Checkout waits for a cart write that is still running before it gives up (the client's own request bound is 8 s). */
const CART_WRITES_WAIT_MS = 20_000;

/** Whether the shopper may leave for checkout: waits for every add / change still being written (the optimistic drawer shows lines
 *  before the server has them), then for the cart lock queue, and resolves to true only when the server cart exists and holds the
 *  lines the drawer shows. A failed add rolled its line back, so the cart is then empty or gone and this is false: never navigate
 *  to a checkout whose server cart is missing the shopper's lines. */
export const awaitCartWrites = $(async (cartState: CartContextState): Promise<boolean> => {
  const deadline = Date.now() + CART_WRITES_WAIT_MS;
  while ((cartState.isLoading || (cartState.pendingAdds ?? 0) > 0) && Date.now() < deadline) await new Promise((r) => setTimeout(r, 50));
  if (cartState.isLoading || (cartState.pendingAdds ?? 0) > 0) return false;
  await CartService.settled();
  return !!CartService.token() && cartState.cart.lines.length > 0;
});

export const updateCartLineQuantity = $(async (cartState: CartContextState, sku: string, quantity: number) => {
  await loadCartIfNeeded(cartState);
  cartState.isLoading = true;
  cartState.lastError = null;
  cartState.changeError = null;
  try {
    const res = await CartService.updateLine(sku, quantity);
    applyResult(cartState, res);
  } catch (error) {
    reportChangeError(cartState, error, "Couldn't change the quantity. Please try again.");
  } finally {
    cartState.isLoading = false;
  }
});

export const removeCartLine = $(async (cartState: CartContextState, sku: string) => {
  await loadCartIfNeeded(cartState);
  cartState.lastError = null;
  cartState.changeError = null;
  try {
    const res = await CartService.removeLine(sku);
    applyResult(cartState, res);
  } catch (error) {
    reportChangeError(cartState, error, "Couldn't remove the item. Please try again.");
  }
});

/** Free the cart slot once the order behind it is finished: under the cart lock, re-read the cookie's cart, look up its
 *  original order and retire it only if that order is settled or cancelled and — when `expectedCode` is given (the
 *  confirmation page) — is the order named by that page. Anything else (a newer cart, another order, a failed lookup,
 *  an unpaid order, no Web Locks) leaves the cart alone. Resolves to whether the cart was retired. */
export const retireSettledCart = $(async (cartState: CartContextState, expectedCode?: string): Promise<boolean> => {
  try {
    const retired = await CartService.retireSettled(expectedCode);
    commitMirror(cartState);
    if (retired) {
      cartState.lastError = null;
      cartState.changeError = null;
      cartState.notice = null;
    }
    return retired;
  } catch (error) {
    reportError(cartState, error, 'Failed to update your cart');
    return false;
  }
});

/** #370: the drawer's "Edit cart" — reopen a converted cart whose order is unpaid or cancelled, items kept. A refusal
 *  (the order is paid, or a payment is in flight) leaves the cart as it is and shows why. */
export const reopenCart = $(async (cartState: CartContextState): Promise<boolean> => {
  try {
    const res = await CartService.reopen();
    commitMirror(cartState);
    if (res.ok) {
      cartState.lastError = null;
      cartState.changeError = null;
      cartState.notice = null;
      return true;
    }
    cartState.lastError = res.message;
    cartState.changeError = res.message;
    return false;
  } catch (error) {
    reportChangeError(cartState, error, "Couldn't open your cart. Please try again.");
    return false;
  }
});

export const applyCoupon = $(async (cartState: CartContextState, code: string): Promise<{ valid: boolean; reason?: string }> => {
  try {
    const res = await CartService.applyCoupon(code);
    commitMirror(cartState);
    return res;
  } catch (error) {
    reportError(cartState, error, 'Failed to validate coupon');
    return { valid: false, reason: cartState.lastError ?? 'Failed to validate coupon' };
  }
});

export const removeCoupon = $(async (cartState: CartContextState, code?: string) => {
  try {
    const res = await CartService.removeCoupon(code);
    applyResult(cartState, res);
  } catch (error) {
    reportChangeError(cartState, error, "Couldn't remove the coupon. Please try again.");
  }
});
