import { $, component$, untrack, useContext, useOnDocument, useStore, useStyles$, useTask$, useVisibleTask$, useSignal, useComputed$ } from '@qwik.dev/core';
import { routeLoader$, useNavigate } from '@qwik.dev/router';
import { APP_STATE, COUNTRY_COOKIE, CUSTOMER_NOT_DEFINED_ID } from '~/constants';
import { getCookie } from '~/utils';
import { getMe, getAddresses } from '~/services/customer';
import { pageSessionCustomer } from '~/utils/session-customer';
import { CountryService } from '~/services/CountryService';
import { CountryPreferenceService } from '~/services/CountryPreferenceService';
import { canRestorePreferredCountry, resolveCheckoutCountry } from '~/components/checkout/checkout-country';
import { CheckoutAddressProvider } from '~/contexts/CheckoutAddressContext';
import { track } from '~/sellright/analytics';
import { useCart, startCheckoutEntryBoot, isBootDeferredToCheckoutEntry, refreshCartLive, refreshCartStock, retireSettledCart, loadCartIfNeeded, useHasMixedPreOrder, reopenCart } from '~/contexts/CartContext';
import { CartService, TOKEN_COOKIE } from '~/services/CartService';
import { sellright } from '~/sellright/client';
import { COUNTRY_COOKIE_OPTIONS } from './summary-cart';
import { CHECKOUT_SHELL, isCheckoutShell, readCheckoutSummaryCart, serverCartShipCountry, type CheckoutSummaryResponse, type ServerCartValue } from './summary-cart';
import { CHECKOUT_SUMMARY_URL, earlyJsonOr } from '~/platform/early-reads';
import { earlyHintsOnRequest } from '~/platform/early-reads.server';
import { shellRender } from '~/platform/shell-render';
import { validateCheckoutStock } from '~/hooks/pre-submit-stock';
import { CheckoutValidationProvider, useCheckoutValidation, useCheckoutValidationActions } from '~/contexts/CheckoutValidationContext';
import { useCheckout, type PaymentMethod } from '~/hooks/useCheckout';
import { formatCents, needsTotalConsent } from '~/hooks/checkout-total';
import { checkingUrl, confirmationUrl, type PayableOrder } from '~/components/checkout/payable-order';
import { paymentMessagingOptions } from '~/components/checkout/payment-messaging';
import { expressCheckoutOptions, type ExpressOrderForm, type ExpressOrderResult } from '~/components/checkout/express-checkout';
import { decideCheckoutEntry, defaultPaymentMethod, shouldApplyConfigDefault, shouldResumeLate } from '~/hooks/checkout-stage';
import { getShopConfig, getShippingQuote, type ShippingQuote } from '~/providers/shop/checkout/checkout';
import type { ShopConfig, ShopShippingMethod } from '~/sellright/types/checkout';
import { phoneRequiredFor, validateBillingSection, validateCustomerSection, validateShippingSection } from '~/utils/checkout-section-validation';
import { glideTo, watchPresses } from '~/utils/glide';
import { shownAddress } from '~/components/address-form/shown-address';
import { CheckoutPageView } from '~/components/checkout/CheckoutPageView';
import { CHECKOUT_STYLES } from './checkout-styles';
import { recoverCheckoutPaymentError, classifyResumePaymentError } from './checkout-payment-recovery';
import { isCardFieldMessage } from '~/services/NmiCollect';
import { keepReceipt } from '~/utils/receipt-link';
import { isUnresolvedChargeMessage } from '~/components/payment/card-charge';
import { acceptsMount, bumpView, isCurrentView } from '~/components/checkout/view-generation';
import type { ResumeQueue } from '~/components/checkout/resume-selection';
import { beginResumeFlow, cancelResumeFlow } from '~/components/checkout/resume-flow';
import { submitOrderFlow } from '~/components/checkout/place-order-flow';
import { chooseShippingMethod, pricingReadStep } from '~/components/checkout/checkout-pricing';
import { applyPaymentInitError, applyPaymentProcessingChange } from '~/components/checkout/payment-callbacks';
import { useLoyaltyOffer } from '~/platform/controllers/loyalty';


/** ADR-0001: the shell's `Link: rel=preload` header (Early Hints), only on a shell render (platform/early-reads.server.ts). */
export const onRequest = earlyHintsOnRequest;

/**
 * L11: the order summary at first paint. One extra live server-side read of the request's cart (checkout quote), per
 * document request, never cached (no cacheKey) and bounded by SERVER_CART_TIMEOUT_MS; null on any failure. Display only:
 * see ./summary-cart.ts. A client loader fetch (SPA navigation, `@loaderId` set) skips it: the client's entry read is then
 * the only read, exactly as before. Serialized into the (private, no-store) document so a client read never re-fetches it.
 */
export const useCheckoutServerCart = routeLoader$(async ({ cookie, sharedMap, request }) => {
  if (sharedMap.has('@loaderId')) return null;
  // ADR-0001: with SHELL_CACHE=1 /checkout/ is a cacheable shell: no per-visitor cart and no prices in it. The summary renders its
  // skeleton and the client's LOCKED checkout-entry read fills it (the path a null read always took). #412: the marker (no value)
  // tells the page it is the shell: the form paints in SSR and the entry reads start at document ready. Off: unchanged.
  if (shellRender()) return CHECKOUT_SHELL;
  const cart: ServerCartValue = await readCheckoutSummaryCart(
    (path, init) => sellright().GET(path, init),
    cookie.get(TOKEN_COOKIE)?.value,
    cookie.get(COUNTRY_COOKIE)?.value,
    request.headers.get('cf-ipcountry'),
  );
  return cart;
}, { serializationStrategy: 'always' });

/**
 * #425: the destination the server-rendered summary quoted (cookie, else the edge country, else US), for the client to adopt as
 * the geolocated country when the shopper has none stored. Without it the client priced its default (US) whenever the layout's
 * idle geolocation had not run yet, and the total changed a moment after the server's (live: $45 -> $33). Null when unknown: a
 * client loader fetch (SPA navigation) and the cacheable shell (whose summary read answers it instead).
 */
export const useCheckoutQuotedCountry = routeLoader$(({ cookie, sharedMap, request }) => {
  if (sharedMap.has('@loaderId') || shellRender()) return null;
  const fromCookie = cookie.get(COUNTRY_COOKIE)?.value;
  const quoted = serverCartShipCountry(fromCookie, request.headers.get('cf-ipcountry'));
  // #425: no country cookie yet: set it to the destination this document quoted, so the page's parse-time cart read and the checkout
  // entry boot (both read this cookie first) price the same destination from the start, instead of the US default and a re-quote.
  if (!fromCookie && quoted !== serverCartShipCountry(null, null)) cookie.set(COUNTRY_COOKIE, quoted, COUNTRY_COOKIE_OPTIONS);
  return quoted;
}, { serializationStrategy: 'always' });

/**
 * LCP: a document request with no cart cookie has no cart the server could read, so the page paints the empty-cart view from SSR
 * instead of the form and repainting it seconds later (Lighthouse: LCP 24 s, the empty view's heading). Display only: the LOCKED
 * checkout-entry live read still runs and decides (a cart it finds, e.g. a legacy local cart, replaces this view with the form).
 * False when unknown: a client loader fetch (SPA navigation) and the ADR-0001 cacheable shell (no per-visitor value in it).
 */
export const useCheckoutNoCartCookie = routeLoader$(({ cookie, sharedMap }) => {
  if (sharedMap.has('@loaderId') || shellRender()) return false;
  return !cookie.get(TOKEN_COOKIE)?.value;
}, { serializationStrategy: 'always' });

/** The checkout views whose entry has started (the shell's document-ready start and the visible task never both run it). A WeakSet
 *  keyed by the view's own store: it holds no cart data and nothing outlives the view. */
const enteredViews = new WeakSet<object>();
/** Claims the entry for a view: true once per view. */
function claimEntry(view: object): boolean {
  if (enteredViews.has(view)) return false;
  enteredViews.add(view);
  return true;
}

/** #412: the identity reads the shell's entry started early, per view and generation; taken once by that generation's normal
 *  checkout (a retry or a newer view reads again). Live reads only: nothing here outlives the entry that started it. */
const earlyIdentity = new WeakMap<object, { gen: number; read: Promise<CheckoutIdentity> }>();
function startEarlyIdentity(view: object, gen: number, read: Promise<CheckoutIdentity>): void {
  earlyIdentity.set(view, { gen, read });
}
function takeEarlyIdentity(view: object, gen: number): Promise<CheckoutIdentity> | null {
  const early = earlyIdentity.get(view);
  earlyIdentity.delete(view);
  return early && early.gen === gen ? early.read : null;
}

type CheckoutIdentity = [Awaited<ReturnType<typeof getMe>> | null, Awaited<ReturnType<typeof CountryService.getAvailableCountries>>];

/** The normal checkout's identity reads (session customer, then the account; the country list), each failure tolerated. The customer
 *  is filled in the browser (ADR-0001: no identity in the cached shell), so it may not be known yet: the storefront session endpoint
 *  makes no API call for a visitor without credentials (#362: no guest /auth/me). #412: "who is signed in" is the root layout's own
 *  session read for this page (joined, or its answer), never a second GET /api/session/ on the same page load. */
async function readCheckoutIdentity(customerId: string): Promise<CheckoutIdentity> {
  const signedIn = customerId !== CUSTOMER_NOT_DEFINED_ID
    || (await pageSessionCustomer().catch(() => ({ status: 'unknown' as const }))).status === 'signed-in';
  return Promise.all([
    signedIn ? getMe().catch(() => null) : null,
    CountryService.getAvailableCountries().catch(() => []),
  ]);
}

interface CheckoutState {
  loading: boolean;
  error: string | null;
}

const CheckoutContent = component$(() => {
  const go = useNavigate();
  const navigate = $((path: string) => go(keepReceipt(path)));
  const appState = useContext(APP_STATE);
  const localCart = useCart();
  const serverCart = useCheckoutServerCart();
  const quotedCountry = useCheckoutQuotedCountry();
  const noCartCookie = useCheckoutNoCartCookie();
  // L11: the LOCKED checkout-entry live read has landed (the summary then shows the client cart, not the server read).
  const entryReadDone = useSignal(false);
  const hasMixedPreOrder = useHasMixedPreOrder();
  const checkoutValidation = useCheckoutValidation();
  const validationActions = useCheckoutValidationActions();
  const { checkoutState, state: srState, placeOrder: placeOrderNative, resumeConverted, resetOrder } = useCheckout();

  const state = useStore<CheckoutState>({
    loading: false,
    error: '',
  });

  const stripePublishableKey = useSignal<string>('');
  const stripeConfirmTrigger = useSignal(0);
  // Which payment method the shopper has selected — defaults once shopConfig
  // resolves (see the useTask$ below): stripe > nmi > sezzle, whichever the
  // store actually has configured. gatewayConfirmTrigger is the NMI
  // equivalent of stripeConfirmTrigger. The NMI/Sezzle components mint their
  // own Idempotency-Key per PAY submit — a key shared across submits would
  // replay a declined attempt forever (see components/payment/NMI.tsx).
  const paymentMethod = useSignal<PaymentMethod>('stripe');
  const gatewayConfirmTrigger = useSignal(0);
  // Changed-total consent: the shopper's explicit OK of the server total when
  // it differs from the estimate they saw (reset on every PLACE ORDER).
  const totalConfirmed = useSignal(false);
  const confirmedQuoteHash = useSignal('');
  const quoteFormContext = useSignal('');
  const quoteCartContext = useSignal('');
  const pageLoading = useSignal(true);
  const promoExpanded = useSignal(false);
  // Loyalty points to spend on this order (0 = none) — written only by useLoyaltyOffer (the shopper's toggle, or a reset
  // when the discountable amount changes), re-validated server-side at order creation.
  const redeemPoints = useSignal(0);
  const discountableCents = useComputed$(() => Math.max(0, (localCart.cart.subtotal || 0) - (localCart.cart.discountTotal || 0) + (localCart.cart.pointsDiscount || 0)));
  const cartCurrency = useComputed$(() => localCart.cart.currency || 'USD');
  // Destructured on purpose, and the signal itself (not `.value`) goes down to CheckoutOrderSummary, which reads it in its own render.
  const { view: loyaltyView, onRedeemToggle$ } = useLoyaltyOffer(redeemPoints, discountableCents, cartCurrency);

  const isCartEmpty = useSignal(true);

  const isOrderProcessing = useSignal(false);
  const showProcessingModal = useSignal(false);

  // Server-authoritative shipping quote (cents). `null` = not yet known — the
  // server hasn't been asked (no destination country yet) or the request is
  // in flight. Never fall back to a client-guessed rate here: whatever the
  // server returns is what the order will actually be charged.
  const shippingCents = useSignal<number | null>(null);
  // The method the checkout submits — server-authoritative selection (cheapest
  // eligible, matching the displayed rate). POST /checkout 409s
  // 'method_required' for physical carts when this is absent.
  const shippingMethod = useSignal<ShopShippingMethod | null>(null);
  // Inputs of the last successful shipping quote on this page ('' = none): see the quote task below.
  const shippingQuoteKey = useSignal('');
  // V27: a shipping quote for new inputs is in flight. The checkout-pricing read waits for it, so a destination change
  // makes ONE pricing read (with the selected method) instead of one without the method and a second one with it.
  const shippingQuotePending = useSignal(false);
  // Public runtime config — decides whether the Stripe Payment Element mounts
  // once the order reaches PendingPayment.
  const shopConfig = useSignal<ShopConfig | null>(null);
  // The config's default method is applied once (see shouldApplyConfigDefault); a late completion must not overwrite
  // the selection nor the client secret that belongs to it.
  const configDefaultApplied = useSignal(false);
  // The mounted payment component could not LOAD (not a decline): `failed` shows a retry, `key` remounts it.
  // `gen` is the route's single view generation (see components/checkout/view-generation.ts): every async handler below
  // captures it at entry and stops without touching state once it changed.
  const paymentInit = useStore({ failed: false, key: 0, gen: 0 });

  useTask$(async ({ track, cleanup }) => {
    const countryCode = track(() => appState.shippingAddress?.countryCode);
    // The server quotes from the cart's own items and coupons; re-quote whenever either changes.
    const items = track(() => localCart.cart.lines.map((l) => ({ sku: l.sku, quantity: l.quantity })));
    const couponCodes = track(() => [...(localCart.cart.couponCodes ?? [])]);

    if (!countryCode) {
      shippingQuoteKey.value = '';
      shippingCents.value = null;
      shippingMethod.value = null;
      shippingQuotePending.value = false;
      return;
    }

    // Every live cart read replaces the mirror's lines array, which re-runs this task with the same items. Re-quote only
    // when the destination, items, coupons or totals (a repriced cart can move the free-shipping tier) changed since the
    // last successful quote on this page (#362).
    const quoteKey = JSON.stringify([countryCode, items, couponCodes, localCart.cart.subtotal, localCart.cart.discountTotal]);
    if (quoteKey === shippingQuoteKey.value) {
      // Back on the inputs of the last good quote (a superseded run never clears the flag itself).
      shippingQuotePending.value = false;
      return;
    }

    const install = (quote: ShippingQuote, pricedWith?: string | null) => {
      shippingQuoteKey.value = quoteKey;
      appState.freeShipping = quote.freeShipping;
      const chosen = chooseShippingMethod(quote.methods, pricedWith);
      shippingMethod.value = chosen;
      shippingCents.value = chosen ? chosen.rate : null;
    };
    // #412: the checkout-entry read quotes shipping itself (same live read): its quote, for exactly this cart revision and
    // destination, is taken here once, and neither this POST nor the method-priced cart read after it is made. A changed
    // destination, items or coupons (or an entry read without a quote) quote through the POST as before.
    const fromRead = CartService.takeShippingQuote(countryCode);
    if (fromRead) {
      install({ methods: fromRead.methods as unknown as ShopShippingMethod[], freeShipping: fromRead.freeShipping }, localCart.cart.shippingMethodCode);
      shippingQuotePending.value = false;
      return;
    }

    let cancelled = false;
    cleanup(() => { cancelled = true; });
    shippingQuotePending.value = true;

    // #412: not awaited. A task's promise holds back this component's re-render, so the summary the cart read just filled
    // waited for this quote (and the pricing read after it) before it painted. The run is still superseded by the next one.
    void (async () => {
      try {
        // Eligibility and rate are decided server-side from the cart (items, coupons, tax); nothing is computed here.
        const quote = await getShippingQuote(countryCode, items, couponCodes);
        if (cancelled) return;
        install(quote);
      } catch (e) {
        if (cancelled) return;
        console.warn('[Checkout] Failed to fetch server shipping quote:', e);
        shippingCents.value = null;
        shippingMethod.value = null;
      } finally {
        // A superseded run leaves the flag to the run that replaced it.
        if (!cancelled) shippingQuotePending.value = false;
      }
    })();
  });

  useTask$(async ({ track, cleanup }) => {
    // Only what the pricing read sends (shipCountry, method, points): address edits that do not change the country, and billing
    // edits, change nothing the API prices on, so they must not start another identical read.
    const country = track(() => appState.shippingAddress?.countryCode ?? '');
    const method = track(() => shippingMethod.value?.code);
    const points = track(() => redeemPoints.value);
    const shippingPending = track(() => shippingQuotePending.value);
    const context = JSON.stringify([country, method, points]);
    // Replacing an equal address/method object must not erase pending consent or start another quote read.
    const step = pricingReadStep({ context, recorded: quoteFormContext.value, shippingPending });
    if (step === 'same') return;
    confirmedQuoteHash.value = '';
    srState.quoteChange = null;
    CartService.setQuoteContext({ pricingIntent: 'checkout', shipCountry: appState.shippingAddress?.countryCode,
      shippingMethodCode: method, ...(points > 0 ? { redeemPoints: points } : {}) });
    // V27: while the shipping quote for new inputs is in flight the selected method is about to change; a pricing read
    // now would be replaced by the method's own read a moment later. The context is not recorded, so this task reads
    // when the flag clears (whether or not the method changed). Consent above is still reset at once.
    if (step === 'wait') return;
    quoteFormContext.value = context;
    let cancelled = false;
    cleanup(() => { cancelled = true; });
    // #412: until the checkout-entry read lands, that read IS this read: it is sent under the quote context set above, and when
    // the context moves while it is in flight the entry reads again under the new one (refreshCartLive). A read here as well
    // was a second identical GET, queued behind the entry's under the cart lock. Not tracked: SSR state is unchanged.
    if (!untrack(() => entryReadDone.value)) return;
    if (!CartService.token()) return;
    // The read that just finished (e.g. the checkout-entry read) already used this exact query on this cart revision.
    if (CartService.currentQuoteAlreadyRead()) return;
    // Not awaited (see the shipping quote task): the read must not hold back the summary's re-render.
    void (async () => {
      try {
        await CartService.refresh();
      } catch (error) {
        if (!cancelled) state.error = error instanceof Error ? error.message : 'Updated quote could not be loaded.';
      }
    })();
  });

  useVisibleTask$(({ cleanup }) => {
    cleanup(() => { CartService.setQuoteContext({}); });
  });

  useTask$(({ track }) => {
    const context = track(() => JSON.stringify([localCart.cart.token, localCart.cart.revision, localCart.cart.couponCodes]));
    // Every live read replaces the mirror object, even if its revision/membership stayed unchanged.
    if (context === quoteCartContext.value) return;
    quoteCartContext.value = context;
    confirmedQuoteHash.value = '';
    // Adoption of the refused quote must retain the explicit-confirmation prompt.
    if (srState.quoteChange?.quoteHash !== localCart.cart.quoteHash) srState.quoteChange = null;
  });

  useTask$(({ track }) => {
    const hash = track(() => localCart.cart.quoteHash);
    if (hash) shippingCents.value = localCart.cart.shippingTotal;
  });

  const checkoutTotalCents = useComputed$(() => {
    if (srState.quoteChange) return srState.quoteChange.quote.grandTotal;
    if (localCart.cart.quoteHash) return localCart.cart.grandTotal;
    const subtotal = localCart.cart.subtotal || 0;
    const discount = localCart.cart.discountTotal || 0;
    const discountedSubtotal = Math.max(subtotal - discount, 0);

    // Shipping unknown (no destination yet, or quote still loading/failed) —
    // don't guess. The displayed total reflects subtotal only until the
    // server-priced shipping quote resolves.
    const shipping = shippingCents.value ?? 0;

    return discountedSubtotal + shipping;
  });

  // Once the order exists its server-priced grandTotal is the amount that will
  // be charged, so every total on the page shows THAT, never the estimate.
  const chargeTotalCents = useComputed$(() => {
    const orderPlaced = srState.phase === 'paying' && srState.grandTotal > 0;
    return (orderPlaced ? srState.grandTotal : checkoutTotalCents.value) || 0;
  });
  const formattedTotal = useComputed$(() => {
    const cents = chargeTotalCents.value;
    if (cents === 0) return null;
    return formatCents(cents);
  });
  // Pay-over-time messaging at the top of checkout, for the same amount (see components/checkout/payment-messaging.ts).
  const paymentMessaging = useComputed$(() => paymentMessagingOptions({
    gatewayConfigured: shopConfig.value?.stripeConfigured,
    publishableKey: stripePublishableKey.value,
    amountCents: chargeTotalCents.value,
    currency: cartCurrency.value,
    countryCode: appState.shippingAddress.countryCode,
  }));

  // Express checkout (Apple Pay / Google Pay) at the top of checkout: only while no order exists for this view, the store's
  // card gateway is configured and a cart exists (see components/checkout/express-checkout.ts).
  const expressCheckout = useComputed$(() => expressCheckoutOptions({
    gatewayConfigured: shopConfig.value?.stripeConfigured,
    publishableKey: stripePublishableKey.value,
    currency: cartCurrency.value,
    cartToken: localCart.cart.token,
    cartEmpty: localCart.cart.lines.length === 0,
    noOrderYet: !srState.code && srState.resume === 'none' && (srState.phase === 'idle' || srState.phase === 'error') && !isOrderProcessing.value,
  }));

  const applyShopConfig = $((cfg: ShopConfig) => {
    shopConfig.value = cfg;
    if (cfg.stripePublishableKey) stripePublishableKey.value = cfg.stripePublishableKey;
    // Default selection: prefer whichever method the store actually has configured (stripe > nmi > sezzle). The
    // shopper can still switch via the method selector when more than one is available.
    if (!shouldApplyConfigDefault(configDefaultApplied.value)) return;
    configDefaultApplied.value = true;
    const method = defaultPaymentMethod(cfg);
    if (method) paymentMethod.value = method;
  });

  // EVERY read of the shop config goes through here: it resolves only after the config AND its default method are
  // applied, so no caller sees a null config or a not-yet-defaulted method. A failed fetch rejects.
  // A load that finishes after the view generation changed writes nothing (no config, no default method) and just returns
  // what it read; its caller re-checks the generation.
  // No default parameter for `gen`: a default that reads captured state is evaluated before the QRL's lexical scope is
  // restored and arrives as undefined, which made every stale check fail (see ensure-shop-config-gen.test.ts).
  const ensureShopConfig = $(async (genArg?: number): Promise<ShopConfig> => {
    const gen = genArg ?? paymentInit.gen;
    if (shopConfig.value) return shopConfig.value;
    const cfg = await getShopConfig();
    if (!isCurrentView(paymentInit, gen)) return cfg;
    await applyShopConfig(cfg);
    return shopConfig.value ?? cfg;
  });

  // Forget everything bound to the previous order (store fields, method lock via phase, confirm triggers, consent, init
  // failure). Run on every transition out of a resume state that is NOT a resume of the same order.
  const resetOrderState = $(async () => {
    // #403: remount the payment controls only when they may hold a previous order's state. On a plain checkout entry
    // there is none, and bumping the key there mounted a second card form during hydration (the replaced one was never
    // cleaned up, so Collect.js was configured twice).
    const stale = !!srState.code || paymentInit.failed;
    await resetOrder();
    stripeConfirmTrigger.value = 0;
    gatewayConfirmTrigger.value = 0;
    totalConfirmed.value = false;
    paymentInit.failed = false;
    if (stale) paymentInit.key = paymentInit.key + 1;
  });

  // Resume the ORIGINAL order of a converted cart: its own view and payment initialisation, never the new-order form
  // gates, the stock check or an order POST. `methodOverride` re-initialises payment for a method the shopper picked;
  // `probe` marks a lookup made because the live cart read failed (see enterCheckout).
  const resumeQueue = useStore<ResumeQueue<PaymentMethod>>({ busy: false, pending: null, epoch: 0 });
  // The resume logic itself lives in resume-flow.ts (so tests can drive it); this only wires it to the page's state.
  const beginResume = $(async (methodOverride?: PaymentMethod, probe = false) => {
    await beginResumeFlow(
      {
        queue: resumeQueue,
        view: paymentInit,
        srState,
        state,
        selectedMethod: () => paymentMethod.value,
        token: () => CartService.token(),
        ensureShopConfig: (gen) => ensureShopConfig(gen),
        resumeConverted: (token, method, isProbe, isCurrent) => resumeConverted(token, method, isProbe, isCurrent),
        navigate: (path) => navigate(path),
      },
      methodOverride,
      probe,
    );
  });

  // The normal new-order checkout's own initialisation (customer, countries, address, destination country).
  const loadNormalCheckout = $(async (gen: number) => {
    // The shell's entry (#412) started these reads at document ready, beside the cart read; otherwise they start here.
    const [customerData, countriesData] = await (takeEarlyIdentity(paymentInit, gen) ?? readCheckoutIdentity(appState.customer.id));
    if (!isCurrentView(paymentInit, gen)) return;

    if (countriesData && countriesData.length > 0) {
      appState.availableCountries = countriesData;
    }

    if (customerData) {
      // appState.customer's field names are the CheckoutAddresses form
      // state's own shape (title/emailAddress/phoneNumber), not the native
      // AuthCustomer wire shape (email/phone, no title) — map explicitly
      // rather than reshaping appState, which other checkout components
      // still bind by these names.
      appState.customer = {
        title: '',
        firstName: customerData.firstName ?? '',
        id: customerData.id,
        lastName: customerData.lastName ?? '',
        emailAddress: customerData.email,
        phoneNumber: customerData.phone ?? '',
      };

      try {
        const addresses = await getAddresses();
        if (!isCurrentView(paymentInit, gen)) return;
        const defaultShipping = addresses.find((a) => a.isDefaultShipping);
        if (defaultShipping) {
          appState.shippingAddress = {
            ...appState.shippingAddress,
            streetLine1: defaultShipping.line1 || '',
            streetLine2: defaultShipping.line2 || '',
            city: defaultShipping.city || '',
            province: defaultShipping.province || '',
            postalCode: defaultShipping.postalCode || '',
            countryCode: defaultShipping.country || appState.shippingAddress.countryCode || '',
            phoneNumber: defaultShipping.phone || customerData.phone || '',
          };
        }
      } catch (e) {
        console.warn('[Checkout] Failed to load customer addresses:', e);
      }
    }

    await loadCartIfNeeded(localCart);
    if (!isCurrentView(paymentInit, gen)) return;

    // Start on the cart's ship country (what the drawer showed and the cart quote priced), never on an empty select;
    // a saved or entered address keeps its own country. See components/checkout/checkout-country.ts.
    let sessionCountry: string | null = null;
    try { sessionCountry = sessionStorage.getItem('countryCode'); } catch { /* storage blocked */ }
    // #425: nothing stored yet: price the destination the server quoted (the document's, or on the shell its summary read's).
    if (CountryPreferenceService.needsGeolocation()) {
      const quoted = quotedCountry.value
        ?? (isCheckoutShell(serverCart.value) ? (await earlyJsonOr<CheckoutSummaryResponse | null>(CHECKOUT_SUMMARY_URL, async () => null).catch(() => null))?.shipCountry : null);
      if (quoted) CountryPreferenceService.setCountryFromGeolocation(quoted);
    }
    const startCountry = resolveCheckoutCountry({
      current: appState.shippingAddress.countryCode,
      addressEntered: !canRestorePreferredCountry(appState.shippingAddress),
      cartShipCountry: CountryPreferenceService.getCountry(),
      cookie: getCookie(COUNTRY_COOKIE),
      session: sessionCountry,
    }, appState.availableCountries ?? []);
    if (startCountry && startCountry !== appState.shippingAddress.countryCode) {
      appState.shippingAddress.countryCode = startCountry;
    }

    isCartEmpty.value = localCart.cart.lines.length === 0;
  });

  // Checkout ENTRY. LOCKED: live cart read first, so a converted cart is recognised before the empty-cart gate, the
  // stock task and the form/shipping validation — none of which apply to an order that already exists. A FAILED read
  // proves nothing about the cart, so it never selects the normal checkout: the original order is looked up read-only
  // (it needs no repriced cart) and, when there is none, the page stays on a retryable unresolved state.
  const enterCheckout = $(async () => {
    const gen = paymentInit.gen;
    const current = () => isCurrentView(paymentInit, gen);
    // Started first so it overlaps the cart read; awaited before the form shows. A failure is tolerated here (the
    // method list is then empty and PLACE ORDER refuses until the config loads) — the resume path treats it as fatal.
    const configRead = ensureShopConfig().catch((e) => console.warn('[Checkout] shop-config fetch failed:', e));
    // V27: on a document loaded at checkout the provider skipped its boot read, so the live entry read below is also the
    // boot (one GET, not two identical ones). Otherwise (SPA navigation, a cart opened first) boot first as before.
    if (!isBootDeferredToCheckoutEntry(localCart)) {
      await loadCartIfNeeded(localCart);
      if (!current()) return;
    }
    const read = await refreshCartLive(localCart);
    if (!current()) return;
    entryReadDone.value = true;
    const decision = decideCheckoutEntry({
      status: localCart.cart.status,
      readFailed: read === 'failed',
      hasToken: !!CartService.token(),
    });
    if (decision !== 'normal') {
      await beginResume(undefined, decision === 'probe');
      return;
    }
    // The cart is a normal active one. Even if this page was showing a resumed order (the cookie was replaced in
    // another tab between the failure and this retry), that order's code, receipt token, client secret, phase, method
    // lock and triggers must not survive into a different cart's checkout.
    await resetOrderState();
    if (!current()) return;
    // Plan v3.1 §3.5: begin_checkout once per normal checkout view (consent-gated by the analytics bus; minor units).
    track({
      name: 'begin_checkout', currency: localCart.cart.currency, value: localCart.cart.subtotal,
      itemCount: localCart.cart.lines.reduce((n, l) => n + l.quantity, 0),
      items: localCart.cart.lines.slice(0, 20).map((l) => ({ sku: l.sku, name: l.productName || l.name, price: l.unitPrice, quantity: l.quantity })),
    });
    await configRead;
    if (!current()) return;
    await loadNormalCheckout(gen);
  });

  // Retry from the error view re-runs the whole entry sequence (cart read included).
  const onResumeRetry$ = $(async () => {
    // A retry starts the view over.
    const gen = bumpView(paymentInit);
    srState.resume = 'loading';
    srState.error = null;
    try {
      await enterCheckout();
    } catch (error) {
      if (!isCurrentView(paymentInit, gen)) return;
      console.error('[Checkout] Retry failed:', error);
      srState.error = "We couldn't load your checkout. Please try again.";
      srState.resume = 'error';
    }
  });

  const onResumeMethod$ = $(async (method: PaymentMethod) => {
    await beginResume(method);
  });

  // Offered only for a cancelled order; `retireSettledCart` verifies that server-side before it frees the cart slot.
  const onStartNewCart$ = $(async () => {
    const gen = bumpView(paymentInit);
    const retired = await retireSettledCart(localCart);
    if (!isCurrentView(paymentInit, gen)) return;
    if (retired) {
      await resetOrderState();
      if (!isCurrentView(paymentInit, gen)) return;
      isCartEmpty.value = true;
      return;
    }
    srState.error = "We couldn't confirm that this order is finished. Please try again.";
    srState.resume = 'error';
  });

  // Leaving the page supersedes every in-flight handler. Its OWN task, and it reads nothing reactive: Qwik runs a task's
  // cleanup whenever the task re-runs, so this must never live in a task that subscribes to page state (the entry
  // task re-runs when the cart converts at order creation, which would discard the place-order result).
  useVisibleTask$(({ cleanup }) => {
    // Supersede the in-flight resume AND void any queued method selection, so nothing starts after the page is left.
    cleanup(() => { cancelResumeFlow(paymentInit, resumeQueue); });
  });

  useVisibleTask$(async () => {
    const gen = paymentInit.gen;
    if (pageLoading.value && claimEntry(paymentInit)) {
      try {
        appState.showCart = false;

        await enterCheckout();
      } catch (error) {
        console.error('[Checkout] Error during checkout initialization:', error);
        if (isCurrentView(paymentInit, gen)) state.error = 'Failed to load checkout. Please try again.';
      } finally {
        pageLoading.value = false;
      }
    }
  });

  // ADR-0001 #412: on the cacheable shell the entry starts at document ready (qinit), not when the page becomes visible, and its
  // reads run side by side: the LOCKED live cart read (it is this document's boot, V27), the shop config, and the identity reads
  // (session customer, account, countries) that the normal checkout needs once the cart read decides it. Every read is live,
  // nothing is kept. A client-side navigation has no qinit: the visible task above enters as before. Off: not registered.
  if (untrack(() => isCheckoutShell(serverCart.value))) {
    // Conditional on purpose: the switch-off document must not gain a qinit listener. The condition is the document's loader value
    // (fixed per document) and this is the component's only useOn* call, so the listener sequence never shifts.
    // eslint-disable-next-line qwik/use-method-usage
    useOnDocument('qinit', $(async () => {
      const gen = paymentInit.gen;
      if (!pageLoading.value || !claimEntry(paymentInit)) return;
      try {
        appState.showCart = false;
        // The cart provider's own qinit handler may not have run yet: start this document's boot read for the entry here too (once
        // per document, whichever runs first), so the entry makes one live GET (never a boot read and then the entry read).
        if (!localCart.hasLoadedOnce) startCheckoutEntryBoot(location.pathname);
        startEarlyIdentity(paymentInit, gen, readCheckoutIdentity(appState.customer.id));
        await enterCheckout();
      } catch (error) {
        console.error('[Checkout] Error during checkout initialization:', error);
        if (isCurrentView(paymentInit, gen)) state.error = 'Failed to load checkout. Please try again.';
      } finally {
        pageLoading.value = false;
      }
    }));
  }

  // A conversion discovered AFTER initialisation (a later cart refresh, a drawer action, another tab's order reaching
  // the mirror) switches to the resume view too: the original order must not stay behind the incomplete form or the
  // empty-cart view. Entry and PLACE ORDER resume on their own (the predicate excludes them).
  useVisibleTask$(async ({ track }) => {
    const status = track(() => localCart.cart.status);
    const loadingNow = track(() => pageLoading.value);
    const processing = track(() => isOrderProcessing.value);
    if (shouldResumeLate({ status, resume: srState.resume, orderCode: srState.code, phase: srState.phase, pageLoading: loadingNow, processing })) {
      await beginResume();
    }
  });

  useTask$(async ({ track }) => {
    track(() => localCart.cart.lines);
    // A converted cart recovers its own order (see validateCheckoutStock); its status arrives with the live read.
    track(() => localCart.cart.status);

    isCartEmpty.value = localCart.cart.lines.length === 0;

    if (localCart.cart.lines.length > 0) {
        const stockValidation = validateCheckoutStock();
        validationActions.updateStockValidation(stockValidation.valid, stockValidation.errors);
    } else {
        validationActions.updateStockValidation(true, []);
    }
  });

  const paymentScrollMounted = useSignal(false);
  const paymentWasValid = useSignal(false);
  useVisibleTask$(({ track, cleanup }) => {
    cleanup(watchPresses());
    const valid = track(() => checkoutValidation.isCustomerValid && checkoutValidation.isShippingAddressValid);
    if (!paymentScrollMounted.value) {
      paymentScrollMounted.value = true;
      paymentWasValid.value = valid;
      return;
    }
    if (valid && !paymentWasValid.value) {
      paymentWasValid.value = true;
      cleanup(glideTo('checkout-payment-section'));
    } else if (!valid && paymentWasValid.value) {
      paymentWasValid.value = false;
    }
  });

  const placeOrder = $(async () => {
    // An existing order is paid through its provider controls, including after an init failure.
    if (srState.phase === 'paying') return;
    if (isOrderProcessing.value) return;
    if (state.loading || checkoutState.isLoading) return;
    if (localCart.cart.pricingIntent !== 'checkout') {
      state.error = 'Your checkout quote is loading. Please review updated amounts before placing your order.';
      return;
    }
    if (srState.quoteChange && confirmedQuoteHash.value !== srState.quoteChange.quoteHash) {
      state.error = 'Review updated amounts & confirm this quote before placing your order.';
      return;
    }

    if (!checkoutValidation.isAllValid) {
      await validationActions.touchAll();
      const missing: string[] = [];
      if (!checkoutValidation.isCustomerValid) missing.push('customer info');
      if (!checkoutValidation.isShippingAddressValid) missing.push('shipping address');
      if (checkoutValidation.useDifferentBilling && !checkoutValidation.isBillingAddressValid) missing.push('billing address');
      if (!checkoutValidation.isPaymentValid) missing.push('payment');
      if (!checkoutValidation.isStockValid) missing.push('stock availability');
      state.error = missing.length
        ? `Please complete: ${missing.join(', ')}`
        : 'Please complete all required fields';
      return;
    }

    appState.shippingAddress = shownAddress(appState.shippingAddress);
    showProcessingModal.value = true;
    isOrderProcessing.value = true;
    state.error = null;
    const gen = paymentInit.gen;
    const current = () => isCurrentView(paymentInit, gen);

    try {
      const customerSection = validateCustomerSection(
        {
          firstName: appState.customer?.firstName || '',
          lastName: appState.customer?.lastName || '',
          emailAddress: appState.customer?.emailAddress || '',
          phoneNumber: appState.shippingAddress?.phoneNumber || '',
        },
        appState.shippingAddress?.countryCode || 'US',
        phoneRequiredFor(appState.shippingAddress?.countryCode || 'US', shopConfig.value?.checkout?.phoneRequiredOutside),
      );
      if (!customerSection.isValid) {
        if (customerSection.errors.phone && !customerSection.errors.email && !customerSection.errors.firstName && !customerSection.errors.lastName) throw new Error(customerSection.errors.phone);
        throw new Error('Please complete all required customer information.');
      }

      const shippingSection = validateShippingSection(appState.shippingAddress);
      if (!shippingSection.isValid) {
        throw new Error('Please complete all required shipping address information.');
      }

      if (checkoutValidation.useDifferentBilling) {
        const billingSection = validateBillingSection(appState.billingAddress);
        if (!billingSection.isValid) {
          throw new Error('Please complete all required billing address information.');
        }
      }

      const items = localCart.cart.lines
        .map((line) => ({ sku: line.sku, quantity: line.quantity }))
        .filter((i) => i.sku && i.quantity > 0);
      if (!items.length) throw new Error('Your cart is empty.');
      const sa: any = appState.shippingAddress || {};
      // Native field names (line1/country) going out — appState itself stays
      // in the CheckoutAddresses form shape (streetLine1/countryCode); this is
      // just the outgoing request body.
      const shippingAddress = {
        fullName: `${appState.customer?.firstName || ''} ${appState.customer?.lastName || ''}`.trim(),
        line1: sa.streetLine1, line2: sa.streetLine2, city: sa.city,
        province: sa.province, postalCode: sa.postalCode, country: sa.countryCode, phone: sa.phoneNumber,
      };
      const ba: any = appState.billingAddress || {};
      const billingAddress = checkoutValidation.useDifferentBilling
        ? {
            fullName: `${ba.firstName || ''} ${ba.lastName || ''}`.trim(),
            line1: ba.streetLine1, line2: ba.streetLine2, city: ba.city,
            province: ba.province, postalCode: ba.postalCode, country: ba.countryCode,
          }
        : undefined;

      const form = {
        items,
        email: appState.customer?.emailAddress || undefined,
        shippingAddress,
        shippingMethodCode: shippingMethod.value?.code,
        billingAddress,
        couponCodes: [...(localCart.cart.couponCodes ?? [])],
        acceptedQuoteHash: srState.quoteChange?.quoteHash ?? localCart.cart.quoteHash,
        redeemPoints: redeemPoints.value > 0 ? redeemPoints.value : undefined,
      };
      // From here to the payment view: place-order-flow.ts (it never bumps the view generation).
      await submitOrderFlow(
        {
          srState,
          state,
          flags: { processingModal: showProcessingModal, orderProcessing: isOrderProcessing, totalConfirmed },
          selectedMethod: () => paymentMethod.value,
          shownCents: () => checkoutTotalCents.value || 0,
          ensureShopConfig: () => ensureShopConfig(),
          placeOrder: (f, method, shown) => placeOrderNative(f, method, shown),
          beginResume: () => beginResume(),
          refreshStock: () => refreshCartStock(localCart),
          navigate: (path) => navigate(path),
          hasCartToken: () => !!CartService.token(),
          onPaying: () => {
            setTimeout(() => {
              document.getElementById('payment-method-section')?.scrollIntoView({ behavior: 'smooth', block: 'start' });
            }, 80);
          },
        },
        form,
        current,
      );
    } catch (error) {
      if (!current()) return;
      state.error = error instanceof Error ? error.message : 'An unknown error occurred. Please check your information and try again.';
    } finally {
      showProcessingModal.value = false;
      isOrderProcessing.value = false;
    }
  });

  // #372: PAY on the payment controls, which are mounted before any order exists. The first PAY creates the order
  // through PLACE ORDER's own path (validation, live stock read, POST /checkout, payment-intent for Stripe); a later PAY
  // (after a decline, or once a changed total is confirmed) returns the order the page already has. Null stops the charge:
  // the order could not be created (state.error says why) or its total changed and awaits the shopper's confirmation.
  const ensureOrder$ = $(async (): Promise<PayableOrder | null> => {
    if (srState.phase !== 'paying') await placeOrder();
    const phase: string = srState.phase;
    if (phase !== 'paying' || !srState.code) return null;
    if (needsTotalConsent(srState.shownTotal, srState.grandTotal, totalConfirmed.value)) return null;
    if (paymentMethod.value === 'stripe' && !srState.clientSecret) return null;
    return {
      code: srState.code,
      receiptToken: srState.receiptToken,
      clientSecret: srState.clientSecret,
      returnUrl: confirmationUrl(location.origin, srState.code, srState.receiptToken),
    };
  });

  // Express checkout confirm: the wallet's authorized details go through PLACE ORDER's own path (submitOrderFlow: shop
  // config, live stock read under the cart lock, POST /checkout with the wallet quote's hash as consent, converted-cart and
  // existing-order recovery), with the payment intent minted only for the wallet's exact total. Ok only when the order is
  // ready to pay at that total; the component then confirms the wallet payment, which redirects to confirmation.
  const expressPlaceOrder$ = $(async (form: ExpressOrderForm, expectedAmount: number): Promise<ExpressOrderResult> => {
    if (srState.phase === 'paying' || isOrderProcessing.value || state.loading || checkoutState.isLoading) {
      return { ok: false, message: 'Checkout is busy. Please try again.' };
    }
    showProcessingModal.value = true;
    isOrderProcessing.value = true;
    state.error = null;
    const gen = paymentInit.gen;
    const current = () => isCurrentView(paymentInit, gen);
    try {
      paymentMethod.value = 'stripe';
      await submitOrderFlow(
        {
          srState,
          state,
          flags: { processingModal: showProcessingModal, orderProcessing: isOrderProcessing, totalConfirmed },
          selectedMethod: () => 'stripe',
          shownCents: () => expectedAmount,
          ensureShopConfig: () => ensureShopConfig(),
          placeOrder: (f, method, shown) => placeOrderNative(f, method, shown, expectedAmount),
          beginResume: () => beginResume(),
          refreshStock: () => refreshCartStock(localCart),
          navigate: (path) => navigate(path),
          hasCartToken: () => !!CartService.token(),
          onPaying: () => { /* the wallet sheet confirms in place; the payment panel stays the fallback */ },
        },
        form,
        current,
      );
      if (!current()) return { ok: false, message: 'Checkout changed. Please try again.' };
      // Re-read after the await (the flow moved the phase on).
      const phaseNow: string = srState.phase;
      if (phaseNow === 'paying' && srState.clientSecret && srState.code && srState.grandTotal === expectedAmount) {
        return { ok: true, clientSecret: srState.clientSecret, code: srState.code, receiptToken: srState.receiptToken };
      }
      return { ok: false, message: srState.error || "We couldn't start your payment. Please try again." };
    } catch (error) {
      const message = error instanceof Error ? error.message : 'Checkout failed. Please try again.';
      if (current()) state.error = message;
      return { ok: false, message };
    } finally {
      showProcessingModal.value = false;
      isOrderProcessing.value = false;
    }
  });

  const onExpressError$ = $((message: string) => {
    state.error = message;
  });

  // Resume view: classify the order afresh and update the resume view — a decline keeps the controls and shows an
  // error, a cancelled / unknown / unreadable order removes them, a settled one goes to confirmation.
  const recoverResumePaymentError = $(async (message?: string) => {
    // Controls stay locked (state.loading) until the order status is resolved: a method switch during a slow or failed
    // status read would start a second payment whose view this recovery then overwrites. A recovery does not bump the
    // generation: the mounted component stays the one in charge after a decline.
    const gen = paymentInit.gen;
    const current = () => isCurrentView(paymentInit, gen);
    showProcessingModal.value = false;
    isOrderProcessing.value = false;
    state.loading = true;
    try {
      const outcome = await classifyResumePaymentError({ code: srState.code, receiptToken: srState.receiptToken });
      // Superseded (the view was replaced or the page was left): the newer view owns the state.
      if (!current()) return;
      if (outcome.kind === 'settled') {
        const rt = outcome.receiptToken ? `?rt=${encodeURIComponent(outcome.receiptToken)}` : '';
        navigate(`/checkout/confirmation/${encodeURIComponent(outcome.code)}${rt}`);
        return;
      }
      if (outcome.kind === 'payable') {
        srState.paymentError = message ?? outcome.message;
        return;
      }
      srState.clientSecret = '';
      srState.paymentError = null;
      if (outcome.kind === 'cancelled') {
        srState.resume = 'cancelled';
        return;
      }
      srState.error = outcome.message;
      srState.resume = 'error';
    } catch (e) {
      // An unexpected failure must not strand the locked, payable-looking view: show the retryable error instead.
      if (!current()) return;
      console.error('[Checkout] Resume payment recovery failed:', e);
      srState.clientSecret = '';
      srState.paymentError = null;
      srState.error = "We couldn't confirm your payment status. Please try again.";
      srState.resume = 'error';
    } finally {
      state.loading = false;
    }
  });

  const onPaymentError$ = $(async (_errorMessage: string, mountGen?: number) => {
    // A callback from a payment component that is no longer the current view says nothing about the current one.
    if (!acceptsMount(paymentInit, mountGen)) return;
    // An invalid card field is caught before any charge: name the field instead of the generic decline message.
    if (isCardFieldMessage(_errorMessage)) {
      showProcessingModal.value = false;
      isOrderProcessing.value = false;
      if (srState.resume !== 'none') srState.paymentError = _errorMessage;
      else state.error = _errorMessage;
      return;
    }
    // A charge without a clear answer: "try another card" would invite a second payment.
    const unresolved = isUnresolvedChargeMessage(_errorMessage) ? _errorMessage : undefined;
    if (srState.resume !== 'none') {
      await recoverResumePaymentError(unresolved);
      return;
    }
    const gen = paymentInit.gen;
    await recoverCheckoutPaymentError({
      isCurrent: () => isCurrentView(paymentInit, gen),
      isOrderProcessing,
      navigate,
      showProcessingModal,
      state,
      message: unresolved,
      order: srState.code ? { code: srState.code, receiptToken: srState.receiptToken } : undefined,
    });
  });

  // A payment form's own validation (Stripe elements.submit: incomplete card, invalid ZIP) or an incomplete form of an order that exists: show
  // Stripe's message as is; nothing was charged, so there is no order state to recover.
  const onPaymentFieldError$ = $(async (message: string, mountGen?: number) => {
    if (!acceptsMount(paymentInit, mountGen)) return;
    showProcessingModal.value = false;
    isOrderProcessing.value = false;
    if (srState.resume !== 'none') srState.paymentError = message;
    else state.error = message;
  });

  // The payment component failed to LOAD (not a decline): no order-state read, nothing to classify — show the retry that
  // remounts it. The order, its client secret and the selected method stay as they are.
  const onPaymentInitError$ = $(async (errorMessage: string, mountGen?: number) => {
    // The component's QRL may run only after the view was replaced (method switch, retry, resume): reject it here.
    if (!applyPaymentInitError({ view: paymentInit, state, flags: { processingModal: showProcessingModal, orderProcessing: isOrderProcessing } }, mountGen)) return;
    console.warn('[Checkout] payment component failed to initialise:', errorMessage);
  });

  const onPaymentProcessingChange$ = $(async (isProcessing: boolean, mountGen?: number) => {
    // A stale component may not LOCK the current view; releasing a lock is always safe.
    applyPaymentProcessingChange({ view: paymentInit, state, flags: { processingModal: showProcessingModal, orderProcessing: isOrderProcessing } }, isProcessing, mountGen);
  });

  // Intentionally NOT generation-guarded: a settled charge means the order is paid, so the shopper is taken to its
  // confirmation whatever view they are on.
  // NMI charges synchronously (no redirect) — on a settled attempt, navigate
  // straight to confirmation the same way the zero-due 'paid' phase does.
  const onGatewaySuccess$ = $(async () => {
    isOrderProcessing.value = false;
    const rt = srState.receiptToken ? `?rt=${encodeURIComponent(srState.receiptToken)}` : '';
    navigate(`/checkout/confirmation/${encodeURIComponent(srState.code)}${rt}`);
  });

  // The shop has the card payment but does not know yet whether it went through. The confirmation page asks until it does;
  // staying here with the button free would invite a second payment.
  const onGatewayUnresolved$ = $(async (attemptId: string, mountGen?: number) => {
    if (!acceptsMount(paymentInit, mountGen)) return;
    navigate(checkingUrl(srState.code, srState.receiptToken, attemptId));
  });

  // The order exists, so its address and email are the ones it was placed with. To change them the shopper takes the order
  // back (it is cancelled, the bag is kept) and places it again. An order that is paid, or whose payment is in flight, stays.
  const onChangeDetails$ = $(async () => {
    if (srState.phase !== 'paying' || state.loading || isOrderProcessing.value) return;
    state.loading = true;
    state.error = null;
    try {
      if (!(await reopenCart(localCart))) {
        state.error = localCart.changeError || "We couldn't change your order. Please try again.";
        return;
      }
      bumpView(paymentInit);
      await resetOrderState(); // the order goes before the new form comes: that one must not be made for the cancelled order (#712)
    } finally {
      state.loading = false;
    }
  });

  return (
    <>
    {srState.quoteChange && confirmedQuoteHash.value !== srState.quoteChange.quoteHash && (
      <section role="alert" aria-label="Updated checkout quote" class="mx-auto max-w-3xl p-4 border rounded-sm space-y-3">
        <p>Your total changed. Review updated amounts before placing your order.</p>
        <dl class="space-y-1">
          <div class="flex justify-between gap-4"><dt>Discount</dt><dd>{formatCents(srState.quoteChange.quote.discountTotal)}</dd></div>
          <div class="flex justify-between gap-4"><dt>Shipping</dt><dd>{srState.quoteChange.quote.shippingTotal === 0 ? 'Free' : formatCents(srState.quoteChange.quote.shippingTotal)}</dd></div>
          <div class="flex justify-between gap-4"><dt>Tax</dt><dd>{formatCents(srState.quoteChange.quote.taxTotal)}</dd></div>
          <div class="flex justify-between gap-4"><dt>Updated total</dt><dd>{formatCents(srState.quoteChange.quote.grandTotal)}</dd></div>
        </dl>
        <button type="button" class="btn-primary px-4 py-2" onClick$={() => {
          confirmedQuoteHash.value = srState.quoteChange?.quoteHash ?? '';
          state.error = null;
        }}>Confirm updated quote</button>
      </section>
    )}
    <CheckoutPageView
      checkoutState={checkoutState}
      checkoutValidation={checkoutValidation}
      formattedTotal={formattedTotal}
      paymentMessaging={paymentMessaging}
      expressCheckout={expressCheckout}
      expressCountry={appState.shippingAddress?.countryCode || ''}
      expressRedeemPoints={redeemPoints.value}
      onExpressPlaceOrder$={expressPlaceOrder$}
      onExpressError$={onExpressError$}
      hasMixedPreOrder={hasMixedPreOrder}
      isCartEmpty={isCartEmpty}
      isOrderProcessing={isOrderProcessing}
      localCart={localCart}
      gatewayConfirmTrigger={gatewayConfirmTrigger}
      totalConfirmed={totalConfirmed}
      onGatewaySuccess$={onGatewaySuccess$}
      onPaymentError$={onPaymentError$}
      onGatewayUnresolved$={onGatewayUnresolved$}
      onChangeDetails$={onChangeDetails$}
      onPaymentFieldError$={onPaymentFieldError$}
      onPaymentInitError$={onPaymentInitError$}
      onPaymentProcessingChange$={onPaymentProcessingChange$}
      onPlaceOrder$={placeOrder}
      onResumeMethod$={onResumeMethod$}
      onResumeRetry$={onResumeRetry$}
      onStartNewCart$={onStartNewCart$}
      pageLoading={pageLoading}
      noCartCookie={noCartCookie.value}
      serverCart={serverCart}
      entryReadDone={entryReadDone}
      paymentInit={paymentInit}
      paymentMethod={paymentMethod}
      promoExpanded={promoExpanded}
      loyalty={loyaltyView}
      onRedeemToggle$={onRedeemToggle$}
      shippingCents={shippingCents}
      showProcessingModal={showProcessingModal}
      shopConfig={shopConfig}
      srState={srState}
      state={state}
      stripeConfirmTrigger={stripeConfirmTrigger}
      stripePublishableKey={stripePublishableKey}
      ensureOrder$={ensureOrder$}
      chargeTotalCents={chargeTotalCents}
      currency={cartCurrency.value}
    />
    </>

  );
});

export default component$(() => {
  useStyles$(CHECKOUT_STYLES);
  return (
    <CheckoutValidationProvider>
      <CheckoutAddressProvider>
        <CheckoutContent />
      </CheckoutAddressProvider>
    </CheckoutValidationProvider>
  );
});

export { head } from '~/platform/checkout';
