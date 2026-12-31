import { component$, noSerialize, useContext, useSignal, useStore, useComputed$, $, useTask$, useVisibleTask$, type NoSerialize } from '@qwik.dev/core';
import { useLocation, useNavigate } from '@qwik.dev/router';
import { APP_STATE } from '~/constants';
import { isCheckoutPage } from '~/utils/route-helpers';
import CartContents from '../cart-contents/CartContents';
import { EligibleShippingMethods } from '~/types';
import { formatPrice } from '~/utils';
import { isBrowser } from '@qwik.dev/core/build';
import { useCart, retireSettledCart, reopenCart, awaitCartWrites } from '~/contexts/CartContext';
import { isCartSaved } from '~/contexts/cart-saved';
import { armedCheckoutKey, syncCheckoutPrerender } from '~/utils/prerender';
import { CartService } from '~/services/CartService';
import { cartBannerFor, type ConvertedLookupState } from './cart-banners';
import { CountryPreferenceService } from '~/services/CountryPreferenceService';
import { isLineAvailable } from '~/sellright/types/cart';
import { fetchCartShipping } from './cart-shipping';
import { drawerTotal } from './cart-total';
import { trustStripFor } from '~/utils/backorder';
import { CartExpress } from './CartExpress';
import { policySentence } from '~/theme/theme.config';
import { useStoreIdentityLoader } from '~/routes/layout';
import { BRAND_COPY, CART_TRUST_STRIP_WRAP } from '~/platform/brand-data';

export default component$(() => {
	// WS-C: runtime store identity (policies/trust-bar copy), per-request.
	const identity = useStoreIdentityLoader().value.identity;
	const location = useLocation();
	const navigate = useNavigate();
	const appState = useContext(APP_STATE);
	const cartState = useCart();
	const isInEditableUrl = !isCheckoutPage(location.url.toString());
	const totalQuantity = useComputed$(() => cartState.cart.lines.reduce((a, l) => a + l.quantity, 0));

	const isNavigatingToCheckout = useSignal(false);
	const countryCodeSignal = useSignal(appState.shippingAddress.countryCode);
	const panelRef = useSignal<Element>();

	// #401 dialog focus: on open, remember what opened the drawer (the header cart button, ADD TO CART) and move focus into the
	// panel; on close, return focus there. The drawer renders after this task, possibly much later (an async shipping or cart
	// lookup can hold the render): poll each frame while the drawer stays open, no frame budget; a close or unmount cancels it.
	const opener = useSignal<NoSerialize<Element> | null>(null);
	// A visible task (document-ready): it must run in the browser on every open, including the first one an ADD TO CART
	// triggers before this component was ever resumed (a useTask$ there never ran, so focus stayed on the PDP).
	useVisibleTask$(({ track, cleanup }) => {
		const open = track(() => appState.showCart);
		if (!open || typeof document === 'undefined') return;
		const active = document.activeElement;
		opener.value = active && active !== document.body ? noSerialize(active) : null;
		let cancelled = false;
		let frame = 0;
		// #401: while open the drawer is modal for the keyboard wherever focus is: Escape closes it (it only worked with focus
		// already inside), and Tab / Shift+Tab wrap inside the panel instead of walking the page behind it. A native listener:
		// the wrap must preventDefault synchronously, which a Qwik handler (async) cannot.
		const onKey = (e: KeyboardEvent) => {
			if (e.key === 'Escape') { appState.showCart = false; return; }
			if (e.key !== 'Tab') return;
			const panel = panelRef.value as HTMLElement | undefined;
			if (!panel) return;
			const focusables = [...panel.querySelectorAll<HTMLElement>('a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])')]
				.filter((el) => el.offsetParent !== null);
			if (!focusables.length) { e.preventDefault(); panel.focus(); return; }
			const first = focusables[0]!, last = focusables[focusables.length - 1]!;
			const active = document.activeElement;
			if (!panel.contains(active)) { e.preventDefault(); (e.shiftKey ? last : first).focus(); return; }
			if (e.shiftKey && (active === first || active === panel)) { e.preventDefault(); last.focus(); }
			else if (!e.shiftKey && active === last) { e.preventDefault(); first.focus(); }
		};
		document.addEventListener('keydown', onKey);
		cleanup(() => {
			cancelled = true;
			cancelAnimationFrame(frame);
			document.removeEventListener('keydown', onKey);
			// Closing (not a re-run while open): give focus back to the control that opened the drawer, if it is still there.
			if (!appState.showCart) {
				cartState.changeError = null;
				const back = opener.value as HTMLElement | null;
				opener.value = null;
				if (back?.isConnected) requestAnimationFrame(() => back.focus());
			}
		});
		const focusPanel = () => {
			if (cancelled) return;
			const panel = panelRef.value as HTMLElement | undefined;
			if (panel) panel.focus();
			else frame = requestAnimationFrame(focusPanel);
		};
		frame = requestAnimationFrame(focusPanel);
	}, { strategy: 'document-ready' });

	// #425: the checkout prerender. While the drawer is open and the cart exists on the server, is not being changed and holds lines, the
	// browser may prerender /checkout/ (Speculation Rules) so the Checkout tap activates a page that is already built. The key is
	// everything the prerendered page would show of this cart; any change (an add, a quantity, a coupon, the destination, a failed write)
	// makes the key differ or null, which discards the stale prerender (utils/prerender.ts), and a closed drawer drops it. Nothing from
	// the prerendered page is trusted: its live cart read runs at activation (a prerendered document does no API work until shown).
	useVisibleTask$(({ track }) => {
		const open = track(() => appState.showCart);
		const loading = track(() => cartState.isLoading);
		const pending = track(() => cartState.pendingAdds ?? 0);
		const token = track(() => cartState.cart.token);
		const status = track(() => cartState.cart.status);
		// What /checkout/ shows of this cart: the lines, their quantities and the coupons. NOT the revision, the shipping quote, the
		// destination or a confirmation that matches the optimistic lines: those do not change the page, and re-arming on them discarded
		// the prerender before the tap could use it.
		const lines = track(() => cartState.cart.lines.map((l) => l.sku + ':' + l.quantity).join(','));
		const coupons = track(() => (cartState.cart.couponCodes ?? []).join(','));
		const eligible = open && isInEditableUrl && status === 'active' && lines !== '' && !!token && token === CartService.token();
		if (!eligible) {
			syncCheckoutPrerender(null);
			return;
		}
		const key = [token, lines, coupons].join('|');
		if (!loading && pending === 0) syncCheckoutPrerender(key); // armed only when the cart write queue is idle
		else if (armedCheckoutKey() !== null && armedCheckoutKey() !== key) syncCheckoutPrerender(null); // a change under way: the armed page is stale
	}, { strategy: 'document-idle' });

	// #425: the express wallets are not part of the drawer's first render. CartExpress and ExpressCheckout are their own bundle (checkout
	// provider, Stripe.js): mounted once the drawer is open and the server has the bag, in a slot with the same box (the wrapper's margin), so the Checkout
	// control is usable as soon as Cart and CartContents are loaded and nothing moves when the wallets arrive.
	const showExpress = useSignal(false);
	useVisibleTask$(({ track, cleanup }) => {
		const open = track(() => appState.showCart);
		// Not before the server has the bag: the wallets show its quote. A fixed 1.2 s stood here, most of it for nothing (#811); it is now the
		// longest wait, for a bag whose add is still on its way.
		const saved = track(() => isCartSaved(cartState));
		if (!open) {
			showExpress.value = false;
			return;
		}
		if (showExpress.value) return; // a later change of the bag never takes the row away
		if (saved) {
			showExpress.value = true;
			return;
		}
		const timer = setTimeout(() => { showExpress.value = true; }, 1200);
		cleanup(() => clearTimeout(timer));
	}, { strategy: 'document-ready' });

	const dropdownState = useStore({
		pendingCountryCode: '',
		debounceTimer: null as number | null,
		DEBOUNCE_DELAY: 500
	});

	// #427: no task in this component awaits the network. An awaiting useTask$ holds the component's render, so the drawer
	// stayed shut until the country list, converted-cart lookup and shipping quote returned (1.1 s live after ADD TO CART).
	// Each read now starts here and writes its signal when it lands; the drawer renders at once.
	// T20: Restore country + load country list — useTask$ (runs once)
	useTask$(() => {
		if (!appState.shippingAddress.countryCode) {
			const stored = CountryPreferenceService.getCountry();
			appState.shippingAddress.countryCode = stored;
			countryCodeSignal.value = stored;
		} else {
			countryCodeSignal.value = appState.shippingAddress.countryCode;
		}
		if (!appState.availableCountries || appState.availableCountries.length === 0) {
			// #427: loaded on demand; a static import put CountryService and its countries.json (~14 KB raw) in every page's shared chunk.
			void import('~/services/CountryService').then(({ CountryService }) => CountryService.getAvailableCountries()).then((countries) => {
				appState.availableCountries = countries as any[];
			});
		}
	});

	// A converted cart is an order waiting to be paid (or finished): ask the server which, each time the drawer opens on
	// one. Read-only; a failed lookup just keeps "Continue checkout" and offers no escape.
	const convertedLookup = useSignal<ConvertedLookupState>(null);
	useTask$(({ track, cleanup }) => {
		const open = track(() => appState.showCart);
		const status = track(() => cartState.cart.status);
		const token = isBrowser ? CartService.token() : null;
		if (!open || status !== 'converted' || !token) {
			convertedLookup.value = null;
			return;
		}
		let cancelled = false;
		cleanup(() => { cancelled = true; });
		convertedLookup.value = 'loading';
		void CartService.lookupConvertedCheckout(token).then((result) => {
			if (!cancelled) convertedLookup.value = result;
		});
	});
	const banner = cartBannerFor(cartState.cart.status, convertedLookup.value);
	// A converted cart gets its own footer (continue / edit / start new) instead of the checkout footer.
	const convertedFooter = banner.continueCheckout || banner.editCart || banner.startNewCart;
	const reopening = useSignal(false);

	// T20: out-of-stock straight from the lines (fail closed: only an explicit available === true counts).
	const isOutOfStock = useComputed$(() => cartState.cart.lines.some((line) => !isLineAvailable(line)));

	// T20: Sync country code signal via useTask$
	useTask$(({ track }) => {
		const countryCode = track(() => appState.shippingAddress.countryCode);
		if (countryCode && countryCode !== countryCodeSignal.value) {
			countryCodeSignal.value = countryCode;
		}
	});

	// Shipping calculation state
	const shippingState = useStore<{
		selectedMethod: EligibleShippingMethods | null;
		methods: EligibleShippingMethods[];
		isLoading: boolean;
		error: string | null;
		lastCheckedCountry: string;
		/** Inputs of the last successful quote while the drawer is open ('' = none). */
		quoteKey: string;
	}>({
		selectedMethod: null,
		methods: [],
		isLoading: false,
		error: null,
		lastCheckedCountry: '',
		quoteKey: '',
	});

	// Reactive shipping calculation — drives shippingState on every track change.
	// Previously this was useResource$ which has beta.32 quirks where sync-body resources
	// skip re-runs after first resolution. Plain useTask$ is reliable.
	useTask$(({ track, cleanup }) => {
		const countryCode = track(() => appState.shippingAddress.countryCode);
		const cartVisible = track(() => appState.showCart);
		// The quote is the server's, from the cart's own items and coupons; re-quote whenever either changes.
		const items = track(() => cartState.cart.lines.map((l) => ({ sku: l.sku, quantity: l.quantity })));
		const couponCodes = track(() => [...(cartState.cart.couponCodes ?? [])]);

		if (!cartVisible || !countryCode || items.length === 0) {
			shippingState.methods = [];
			shippingState.selectedMethod = null;
			shippingState.quoteKey = '';
			return;
		}
		// The cart-open live read replaces the lines array with the same items, which re-ran this quote. Quote again only
		// when the destination, items, coupons or totals changed while the drawer stayed open (#362); each open quotes afresh.
		// Totals are part of the key: a live read that repriced the same items can move the free-shipping tier.
		const quoteKey = JSON.stringify([countryCode, items, couponCodes, cartState.cart.subtotal, cartState.cart.discountTotal]);
		if (quoteKey === shippingState.quoteKey) return;

		let cancelled = false;
		cleanup(() => { cancelled = true; });
		void fetchCartShipping(countryCode, items, couponCodes).then(({ method: selectedShippingMethod, freeShipping, failed }) => {
			if (cancelled) return;
			// A failed quote is not remembered: the next cart change (or reopen) asks again.
			shippingState.quoteKey = failed ? '' : quoteKey;
			appState.freeShipping = freeShipping;

			shippingState.methods = selectedShippingMethod ? [selectedShippingMethod] : [];
			shippingState.selectedMethod = selectedShippingMethod;
			shippingState.lastCheckedCountry = countryCode;
			shippingState.error = null;
		});
	});

	const calculationState = useStore({
		isCalculating: false,
		lastCalculationTime: 0,
		MIN_CALCULATION_INTERVAL: 200,
	});

	const calculateShipping = $(async (countryCode: string) => {
		if (!countryCode || cartState.cart.lines.length === 0) return;

		const now = Date.now();
		if (calculationState.isCalculating || (now - calculationState.lastCalculationTime < calculationState.MIN_CALCULATION_INTERVAL)) return;

		calculationState.isCalculating = true;
		calculationState.lastCalculationTime = now;
		shippingState.isLoading = true;
		shippingState.error = null;

		try {
			const { method: selectedShippingMethod, freeShipping } = await fetchCartShipping(
				countryCode,
				cartState.cart.lines.map((l) => ({ sku: l.sku, quantity: l.quantity })),
				cartState.cart.couponCodes ?? [],
			);
			appState.freeShipping = freeShipping;

			shippingState.methods = selectedShippingMethod ? [selectedShippingMethod] : [];
			shippingState.selectedMethod = selectedShippingMethod;
			shippingState.lastCheckedCountry = countryCode;
		} catch (error: any) {
			console.error('Failed to apply shipping calculation:', error);
			shippingState.error = error.message || 'Failed to calculate shipping';
			shippingState.methods = [];
			shippingState.selectedMethod = null;
		} finally {
			shippingState.isLoading = false;
			calculationState.isCalculating = false;
		}
	});

	const handleCountryChange = $(async (countryCode: string) => {
		dropdownState.pendingCountryCode = countryCode;

		if (dropdownState.debounceTimer !== null) {
			window.clearTimeout(dropdownState.debounceTimer);
		}

		dropdownState.debounceTimer = window.setTimeout(async () => {
			const finalCountryCode = dropdownState.pendingCountryCode;

			if (finalCountryCode && finalCountryCode !== appState.shippingAddress.countryCode) {
				appState.shippingAddress.countryCode = finalCountryCode;
				countryCodeSignal.value = finalCountryCode;
				shippingState.lastCheckedCountry = '';

				const { saveUserSelectedCountry } = await import('~/utils/addressStorage');
				saveUserSelectedCountry(finalCountryCode);

				const country = appState.availableCountries.find(c => c.code === finalCountryCode);
				if (country) {
					appState.shippingAddress.country = country.name;
				}

				if (cartState.cart.lines.length > 0) {
					calculateShipping(finalCountryCode);
				}
			}

			dropdownState.debounceTimer = null;
		}, dropdownState.DEBOUNCE_DELAY);
	});

	// Ready = at least one line, shipping method + country chosen, and in stock. Mirrors the old disabled conditions.
	// #427: the drawer's shipping quote is information, not a gate: checkout quotes shipping itself, so Checkout does not wait for it.
	const cartCheckoutReady = cartState.cart.lines.length > 0 && !!appState.shippingAddress.countryCode && !isOutOfStock.value;

	return (
		<div>
			{appState.showCart && (
				<div class="fixed inset-0 z-[9999] flex">

					<div
						class="absolute inset-0 bg-black/30 backdrop-blur-[2px]"
						role="button"
						aria-label="Close cart"
						tabIndex={0}
						onClick$={() => (appState.showCart = false)}
						onKeyDown$={(e) => { if (e.key === 'Enter' || e.key === ' ') appState.showCart = false; }}
					/>

					<div
						ref={panelRef}
						role="dialog"
						aria-modal="true"
						aria-label="Shopping cart"
						class="relative ml-auto h-full w-[85vw] sm:w-[35vw] sm:max-w-[620px] flex flex-col bg-[var(--color-parchment)] shadow-[-6px_0_32px_rgba(0,0,0,0.14)]"
						tabIndex={-1}
					>

						{/* L8: Trust strip — one truncated line on narrow screens, or (routes.json cart.trustStrip "wrap") each item wraps inside its
						    own column, as rottenhand.com does; items stay on one row with their separators, and the strip never overflows. */}
						<div class={`relative flex items-center justify-center gap-3 pl-4 pr-11 py-2 border-b border-[#E5E0D8] bg-[#F5F2EE] shrink-0 overflow-hidden ${CART_TRUST_STRIP_WRAP ? '' : 'whitespace-nowrap'}`}>
							{/* A visible close control (the backdrop and Escape also close the drawer). */}
							<button
								type="button"
								class="sr-cart-close absolute right-0 top-1/2 -translate-y-1/2 w-11 h-11 flex items-center justify-center text-[#6b6b68] hover:text-[var(--color-ink)] cursor-pointer"
								aria-label="Close"
								onClick$={() => (appState.showCart = false)}
							>
								<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.75" stroke-linecap="round" aria-hidden="true"><path d="M18 6 6 18" /><path d="m6 6 12 12" /></svg>
							</button>
							{trustStripFor(BRAND_COPY.cart?.trust ?? [identity.policies.shipping, identity.policies.returns, identity.policies.payment].map(policySentence), cartState.cart.lines).map((text, i) => (
								<div key={i} style="display: contents">
									{i > 0 && <span class="w-px h-2.5 bg-[#DDD8D0] shrink-0" />}
									<span class={`text-[10px] tracking-[0.06em] text-[#6B6459] ${CART_TRUST_STRIP_WRAP ? 'min-w-0 [overflow-wrap:anywhere]' : 'truncate'}`}>{text}</span>
								</div>
							))}
						</div>

						<div class="flex-1 overflow-y-auto overscroll-contain px-5 py-1 min-h-0">

							{cartState.notice && (
								<div class="my-2 px-3 py-1.5 bg-[#FBEFE3] flex items-start justify-between gap-2">
									<span class="text-[11px] text-[#8a6d4a]">{cartState.notice}</span>
									<button
										onClick$={() => (cartState.notice = null)}
										aria-label="Dismiss"
										class="text-[11px] text-[#8a6d4a] underline shrink-0 cursor-pointer bg-transparent border-0"
									>
										Dismiss
									</button>
								</div>
							)}

							{/* #668: a refused change jumped back without a word. */}
							{cartState.changeError && cartState.hasLoadedOnce && (
								<div class="my-2 px-3 py-2 bg-[#FBEFE3] text-[13px] leading-snug text-[#7a3b1d]" role="alert">{cartState.changeError}</div>
							)}

							{cartState.isRefreshingStock && (
								<div class="my-2 px-3 py-1.5 bg-[#F0EBE3] flex items-center gap-2">
									<svg class="animate-spin h-3 w-3 text-[#8a6d4a] shrink-0" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24">
										<circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
										<path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
									</svg>
									<span class="text-[11px] text-[#8a6d4a]">Verifying availability...</span>
								</div>
							)}

							{banner.message && (
								<div class="my-2 px-3 py-1.5 bg-[#F0EBE3]" role="status">
									<span class="text-[11px] text-[#8a6d4a]">{banner.message}</span>
								</div>
							)}

							{!cartState.hasLoadedOnce ? (
								<div class="flex items-center justify-center min-h-[280px] text-[12px] text-[#6B6459]" role="status">
									{cartState.lastError ?? 'Loading your cart…'}
								</div>
							) : totalQuantity.value > 0 ? (
								<CartContents />
							) : convertedFooter ? null : (
								<div class="flex flex-col items-center justify-center h-full min-h-[280px] text-center px-4">
									<svg class="w-10 h-10 text-[#C9C3BA] mb-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
										<path stroke-linecap="round" stroke-linejoin="round" stroke-width="1" d="M16 11V7a4 4 0 00-8 0v4M5 9h14l1 12H4L5 9z"/>
									</svg>
									<p class="font-heading text-[12px] tracking-[0.14em] uppercase text-[#1A1A1A] mb-1.5">{BRAND_COPY.cart?.emptyTitle ?? 'Your cart is empty'}</p>
									<p class="text-[12px] text-[#6B6459] mb-6 leading-relaxed">{BRAND_COPY.cart?.emptyBody ?? "Browse our collection to find something you'll love."}</p>
									<button
										class="px-8 py-2.5 bg-[#1A1A1A] text-white text-[11px] tracking-[0.18em] uppercase hover:bg-[#8a6d4a] transition-colors duration-300 cursor-pointer"
										onClick$={async () => {
											appState.showCart = false;
											await navigate('/shop/');
										}}
									>
										Shop Now
									</button>
								</div>
							)}
						</div>

						{/* Compact sticky footer */}
						{convertedFooter && (
							<div class="border-t border-[#E5E0D8] bg-[#F0EBE3] px-5 pt-3 pb-4 shrink-0">
								{banner.continueCheckout && (
									<button
										onClick$={$(async () => {
											appState.showCart = false;
											await navigate('/checkout/');
										})}
										class="btn-ready w-full py-3 mb-1.5 bg-[#141210] text-[#FDFAF6] text-[11px] tracking-[0.2em] uppercase font-medium
										       hover:opacity-90 active:opacity-85 transition-opacity duration-300 cursor-pointer"
									>
										Continue checkout
									</button>
								)}
								{banner.editCart && (
									<button
										disabled={reopening.value}
										onClick$={$(async () => {
											reopening.value = true;
											try {
												await reopenCart(cartState);
											} finally {
												reopening.value = false;
											}
										})}
										class="w-full py-2 mb-1.5 border border-[#141210] bg-transparent text-[#141210] text-[11px] tracking-[0.2em] uppercase cursor-pointer disabled:opacity-50"
									>
										{reopening.value ? 'Opening your cart…' : 'Edit cart'}
									</button>
								)}
								{banner.startNewCart && (
									<button
										onClick$={$(async () => {
											await retireSettledCart(cartState);
										})}
										class="w-full py-2 mb-1.5 border border-[#141210] bg-transparent text-[#141210] text-[11px] tracking-[0.2em] uppercase cursor-pointer"
									>
										Start a new cart
									</button>
								)}
								<button
									onClick$={() => (appState.showCart = false)}
									class="w-full text-center text-[11px] tracking-[0.08em] text-[#6B6459] hover:text-[#1A1A1A] transition-colors py-1 cursor-pointer uppercase bg-transparent border-0"
								>
									Continue Shopping
								</button>
							</div>
						)}
						{!convertedFooter && totalQuantity.value > 0 && isInEditableUrl && (
							<div class="border-t border-[#E5E0D8] bg-[#F0EBE3] px-5 pt-3 pb-4 shrink-0">

								{/* M4: Removed dynamic key to prevent re-mount on country change; M8: Added aria-label for accessibility */}
								<div class="relative mb-2">
									<select
										id="country-selector"
										class="w-full appearance-none bg-white border border-[#DDD8D0] px-3 py-1.5 pr-7 text-[12px] text-[#1A1A1A] focus:outline-none focus:border-[#8a6d4a] transition-colors cursor-pointer"
										onChange$={(_, el) => handleCountryChange(el.value)}
										value={countryCodeSignal.value}
										aria-label="Country"
									>
										<option value="">Shipping destination...</option>
										{appState.availableCountries.map((country) => (
											<option
												key={country.code}
												value={country.code}
												selected={country.code === countryCodeSignal.value}
											>
												{country.name}
											</option>
										))}
									</select>
									<div class="pointer-events-none absolute inset-y-0 right-2.5 flex items-center">
										<svg width="10" height="10" viewBox="0 0 10 10" fill="none">
											<path d="M1.5 3.5l3.5 3 3.5-3" stroke="#9A9288" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round"/>
										</svg>
									</div>
								</div>

								<div class="space-y-1 mb-2">
									<div class="flex justify-between items-baseline">
										<span class="text-[11px] tracking-[0.05em] text-[#6B6459] uppercase">Subtotal</span>
										{/* #425: while an add is still being written the server has not priced the cart: no subtotal (the line above
										    shows the page's own price), never the stale one. */}
										<span class="text-[13px] font-medium text-[#1A1A1A] tabular-nums">
											{(cartState.pendingAdds ?? 0) > 0 ? '—' : formatPrice(cartState.cart.subtotal, cartState.cart.currency)}
										</span>
									</div>

									{/* Shipping calculation result */}
									<div class="flex justify-between items-baseline">
										<span class="text-[11px] tracking-[0.05em] text-[#6B6459] uppercase">Shipping</span>
										{shippingState.selectedMethod ? (
											<span class="text-[13px] font-medium tabular-nums">
												{shippingState.selectedMethod.priceWithTax === 0
													? <span class="text-[#8a6d4a]">Free</span>
													: <span class="text-[#1A1A1A]">{formatPrice(shippingState.selectedMethod.priceWithTax, cartState.cart.currency)}</span>
												}
											</span>
										) : (
											<span class="text-[11px] text-[#C9C3BA]">
												{countryCodeSignal.value ? 'Not available' : '\u2014'}
											</span>
										)}
									</div>

									{/* Total with shipping: the server quote's grand total when the cart carries one, else an estimate (M-L2). */}
									{shippingState.selectedMethod && (cartState.pendingAdds ?? 0) === 0 && (() => {
										const total = drawerTotal(cartState.cart, shippingState.selectedMethod.priceWithTax);
										return (
											<div class="flex justify-between items-baseline pt-1.5 border-t border-[#E5E0D8]">
												<span class="text-[11px] tracking-[0.05em] text-[#1A1A1A] uppercase font-semibold">{total.label}</span>
												<span class="text-[15px] font-semibold text-[#1A1A1A] tabular-nums">
													{formatPrice(total.cents, cartState.cart.currency)}
												</span>
											</div>
										);
									})()}
								</div>

								{/* Express wallets above CHECKOUT: the shopper's own cart, server-quoted (components/cart/CartExpress.tsx). */}
								{showExpress.value ? <CartExpress /> : <div class="sr-cart-express mb-2" />}

								<button
									onClick$={$(async () => {
										if (isNavigatingToCheckout.value) return;
										isNavigatingToCheckout.value = true;

										try {
											if (cartState.cart.lines.length === 0) {
												console.error('No items in cart');
												return;
											}

											// #427: a full document load, not a client navigation. The client route change waited on four
											// loader round trips to the origin (two of them return nothing on a client fetch) and then the
											// checkout's own reads (~2 s live); the document carries the order summary from its server cart
											// read (TTFB ~0.36 s). The checkout quotes shipping itself, so the drawer's quote is not awaited.
											// #425: the drawer shows the added line (and this control is live) before the server has the cart.
											// Leave only once every write has finished and the server cart exists with the lines shown: a tap
											// during the add waits for it, and a failed add (its line is rolled back) stays here. The tap
											// then activates the prerendered checkout when one was armed (utils/prerender.ts) or loads it.
											if (!(await awaitCartWrites(cartState))) return;
											window.location.assign('/checkout/');
										} catch (error) {
											console.error('Error navigating to checkout:', error);
											appState.showCart = true;
										} finally {
											isNavigatingToCheckout.value = false;
										}
									})}
									data-warm="checkout"
									disabled={isNavigatingToCheckout.value || !cartCheckoutReady}
									aria-disabled={cartCheckoutReady ? 'false' : 'true'}
									class="btn-ready w-full py-3 mb-1.5 bg-[#141210] text-[#FDFAF6] text-[11px] tracking-[0.2em] uppercase font-medium
									       hover:opacity-90 active:opacity-85
									       transition-opacity duration-300 cursor-pointer
									       flex items-center justify-center gap-2"
								>
									{isNavigatingToCheckout.value ? (
										<>
											<svg class="animate-spin h-3.5 w-3.5" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24">
												<circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
												<path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
											</svg>
											Processing...
										</>
									) : !appState.shippingAddress.countryCode ? (
										'Select a country to continue'
									) : (
										'Checkout'
									)}
								</button>

								<button
									onClick$={() => (appState.showCart = false)}
									class="w-full text-center text-[11px] tracking-[0.08em] text-[#6B6459] hover:text-[#1A1A1A] transition-colors py-1 cursor-pointer uppercase bg-transparent border-0"
								>
									Continue Shopping
								</button>
							</div>
						)}
					</div>
				</div>
			)}
		</div>
	);
});
