// Brand views PR2 §3-§5, §10: the configurator controller shared by the shop and product views. It owns the selection, the view's one
// live stock read (stock-read.ts), the purchase state and the add. Every action goes through `dispatch` (callbacks.ts): validated
// against this store, applied in call order, a result rebuilt from its fixed schema. A forged or out-of-range call returns `invalid`
// (or `not-eligible` for an add) with no state change and no request.
import { $, untrack, useContext, useStore, useTask$, useVisibleTask$, type ReadonlySignal } from '@qwik.dev/core';
import { isBrowser } from '@qwik.dev/core/build';
import { useLocation } from '@qwik.dev/router';
import { APP_STATE } from '~/constants';
import { addToCartWithOutcome, keepEarlyAdd, showAddedLine, useCart } from '~/contexts/CartContext';
import { loadCountryOnDemand } from '~/utils/addressStorage';
import { usePreloadCartDrawer } from './cart-preload';
import { fetchProductStock, fetchProductStockEarly } from '~/sellright/catalog';
import { track } from '~/sellright/analytics';
import { clearEarlyAdding } from '~/platform/early-add';
import { ADD_RESULT } from '~/platform/gateway/actions';
import type { ActionResult, AddResult } from '~/platform/views';
import { ACTION_RESULTS, dispatch, type DispatchResults } from './callbacks';
import { addResultFrom, effectivePriceOf, enrichmentFor } from './product-model';
import { INVALID, OK, pickLiveSource, changeConsent, changeQuantity, focused, initialFocus, projectConfigurator, selectOption, selectProduct, sourceOf, stateForSku, type ConfiguratorCtl, type ConfiguratorMode, type ConfiguratorView } from './configurator-model';

export type { ConfiguratorCtl, ConfiguratorSource, ConfiguratorView } from './configurator-model';
import { abortStockRead, initialStockCtl, readStock, requestLoad, retryFailed, startNewView } from './stock-read';
import { useBfcacheStockRefresh, useStockTrigger } from '~/platform/stock-triggers';
import { seal } from './project';
import type { BrandProductDetail } from '~/platform/product-detail';
import type { ConfiguratorDetail } from '~/platform/configurator-detail';
import type { HomeSpotlightDetail } from '~/platform/home-spotlight';
import { CART_OPEN_AFTER_ADD_MS } from '~/platform/brand-data';

export const ADD_RESULTS: DispatchResults<AddResult> = {
	busy: { status: 'rejected', reason: 'busy', message: null },
	disposed: { status: 'rejected', reason: 'disposed', message: null },
	error: { status: 'rejected', reason: 'error', message: null },
	schema: ADD_RESULT,
};

// ---------------------------------------------------------------------------------------------------- the hook

/**
 * The configurator for one mounted view. `source` is the loader value (a new value = a new view). `toSource` maps it to the products
 * the view can sell. Returns the projection signal and the bound methods (QRLs a mount wraps with `platformAction`).
 */
export type ConfiguratorLoaderValue = BrandProductDetail | ConfiguratorDetail | HomeSpotlightDetail | null;

/**
 * Reads a loader outside a render (a document-event or bfcache handler). After resume a route loader's value can still be loading in
 * the browser, and reading `.value` then throws the loading promise: unhandled in an event handler, it surfaced as
 * "Uncaught (in promise) Promise" and the automatic stock read never ran. Wait for it and read again (the router's `whenReady`).
 */
export async function whenLoaded<T>(read: () => T): Promise<T> {
	for (;;) {
		try {
			return untrack(read);
		} catch (error) {
			if (!(error instanceof Promise)) throw error;
			await error.catch(() => {});
		}
	}
}

/**
 * `live` (ADR-0001): the mount's browser read of the same loader value with its live prices (platform/live-values.ts useLiveRead). The
 * configurator sells from it once it has landed for the same products (`pickLiveSource`); until then the loader's shell value (prices
 * pending). Absent or empty: the loader value, as before.
 */
export function useConfigurator(loader: ReadonlySignal<ConfiguratorLoaderValue>, mode: ConfiguratorMode, live?: { value: ConfiguratorLoaderValue | null }) {
	const appState = useContext(APP_STATE);
	const cart = useCart();
	const location = useLocation();
	// The initial focus only (untracked): read in the render body these would subscribe the mount to the live read (#427).
	const start = untrack(() => initialFocus(sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), location.url.searchParams));
	const ctl = useStore<ConfiguratorCtl>({
		disposed: false,
		admitted: [],
		...initialStockCtl(),
		productKey: start.productKey,
		selected: start.selected,
		quantity: 1,
		consent: false,
		adding: false,
		last: null,
	});

	/** The view's automatic read (direct load: qidle; SPA navigation: the task below). One per view, whichever fires first. */
	// #415: `early` (the document trigger only): the view's read takes the stock reads this document started at parse, once each.
	const load = $(async (early?: boolean) => {
		const source = await whenLoaded(() => sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode));
		const started = requestLoad(ctl, source.products.map((p) => p.slug), early === true ? fetchProductStockEarly : fetchProductStock);
		if (started && mode === 'product') {
			const p = source.products[0];
			const v = p?.variants[0];
			if (p && v) track({ name: 'view_item', sku: v.sku, productName: p.name, price: effectivePriceOf(v), currency: p.currencyCode });
		}
	});

	// A new loader value in the browser is a new view (same component, SPA navigation). At a client-side mount this is the first run.
	useTask$(({ track: tracked }) => {
		const value = tracked(() => loader.value);
		const href = tracked(() => location.url.href);
		// The view's identity is its query (a query-only navigation such as ?style=short → ?style=long is a new view even though the loader
		// does not re-run) and its products, not the loader object: resuming the page re-delivers the same loader value and must not count
		// as a new view (that would start a second read).
		const url = new URL(href);
		// The path is not in the key: a path change always brings new products (a new loader value), and keying on both would count one
		// navigation twice when the location and the loader update in separate rounds.
		const key = `${url.search}|${sourceOf(value, mode).products.map((p) => p.slug).join(',')}`;
		if (ctl.viewKey !== null && ctl.viewKey !== key) {
			startNewView(ctl);
			const focus = initialFocus(sourceOf(value, mode), url.searchParams);
			ctl.productKey = focus.productKey;
			ctl.selected = focus.selected;
			ctl.quantity = 1;
			ctl.consent = false;
			ctl.last = null;
		}
		ctl.viewKey = key;
		if (isBrowser) load();
	});
	// The automatic read's document event: the PDP follows pdp.stockRefreshTrigger, the shop and the home spotlight stay on qidle.
	useStockTrigger(mode === 'product' ? 'pdp' : 'shop', load);
	// pdp.bfcacheRefresh: a restored page reads its products again (same view, same selection; a live read like any other).
	const reread = $(async () => { void readStock(ctl, (await whenLoaded(() => sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode))).products.map((p) => p.slug), fetchProductStock); });
	useBfcacheStockRefresh(reread, mode === 'product' ? 'pdp' : 'shop');
	// #425: at idle, the cart drawer's code and the visitor country, ahead of the Add to cart tap.
	usePreloadCartDrawer();
	// Only the unmount cleanup: registered when the browser is idle, not eagerly at load (QWIK-TASK-AUDIT #1).
	useVisibleTask$(({ cleanup }) => cleanup(() => { ctl.disposed = true; abortStockRead(ctl); }), { strategy: 'document-idle' });

	/** The projection for this render (the mount calls it in its render body: a computed read inside another computed lost its
	 *  captures in the production build, Qwik 2 rc). It reads the store, the loader and the cart mirror, so a change re-renders. */
	const project = (): ConfiguratorView => seal(projectConfigurator(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), cart.cart.lines)) as ConfiguratorView;

	const onProductSelect$ = $((key: string) => dispatch<ActionResult>(ctl, null, ACTION_RESULTS, () => selectProduct(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), key)));
	const onOptionSelect$ = $((group: string, value: string | null) => dispatch<ActionResult>(ctl, null, ACTION_RESULTS, () => selectOption(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), group, value)));
	const onQuantityChange$ = $((quantity: number) => dispatch<ActionResult>(ctl, null, ACTION_RESULTS, () => changeQuantity(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), cart.cart.lines, quantity)));
	const onConsentChange$ = $((accepted: boolean) => dispatch<ActionResult>(ctl, null, ACTION_RESULTS, () => changeConsent(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode), cart.cart.lines, accepted)));
	const onRetryStock$ = $(() =>
		dispatch<ActionResult>(ctl, 'stock', ACTION_RESULTS, () => {
			const model = focused(ctl, sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode));
			if (!model || ctl.stock[model.slug]?.status !== 'error') return INVALID;
			void retryFailed(ctl, fetchProductStock);
			return OK;
		}),
	);
	// `tapped` (#617, views.ts onAddToCart$): the SKU a tap kept from before Qwik was for, or null for a tap that adds nothing.
	const onAddToCart$ = $((tapped?: string | null) =>
		dispatch<AddResult>(ctl, 'add', ADD_RESULTS, async () => {
			const source = sourceOf(pickLiveSource(loader.value, live?.value ?? null, mode), mode);
			const state = tapped === undefined ? ctl : tapped === null ? null : stateForSku(ctl, source, tapped);
			const model = state && focused(state, source);
			const now = projectConfigurator(state ?? ctl, source, cart.cart.lines);
			const variant = model ? model.variants.find((v) => v.sku === now.selection.variantSku) ?? null : null;
			const quantity = now.selection.quantity;
			clearEarlyAdding();
			if (!model || !variant || !now.purchase.eligible || !Number.isInteger(quantity) || quantity < 1 || quantity > now.purchase.maxQuantity) {
				const rejected: AddResult = { status: 'rejected', reason: 'not-eligible', message: null };
				ctl.last = rejected;
				if (tapped !== undefined) await keepEarlyAdd(cart);
				return rejected;
			}
			// #427 local first: the line shows and the drawer opens on the click; the server write runs behind it. `eligible`
			// already came from this page's live stock read. The add's own response then replaces the line (server price,
			// availability); a failed add drops it again (the mirror never had it) and the drawer closes, so that the
			// view's own message (the result) is not hidden behind an empty cart (#668).
			const enrichment = enrichmentFor(model, variant);
			showAddedLine(cart, variant.sku, quantity, model.name, effectivePriceOf(variant), enrichment);
			// routes.json cart.openAfterAddMs: the brand's own "Added" confirmation shows first.
			let opening: ReturnType<typeof setTimeout> | undefined;
			if (CART_OPEN_AFTER_ADD_MS > 0) opening = setTimeout(() => { appState.showCart = true; }, CART_OPEN_AFTER_ADD_MS);
			else appState.showCart = true;
			ctl.adding = true;
			let result: AddResult;
			try {
				result = addResultFrom(await addToCartWithOutcome(cart, variant.sku, quantity, enrichment), variant.sku, quantity);
			} finally {
				ctl.adding = false;
			}
			ctl.last = result;
			if (result.status === 'added' || result.status === 'added-unavailable') {
				loadCountryOnDemand(appState);
				announce(`${model.name} added to cart`);
				track({ name: 'add_to_cart', sku: variant.sku, productName: model.name, price: effectivePriceOf(variant), currency: model.currencyCode, quantity });
			} else {
				clearTimeout(opening);
				appState.showCart = false;
			}
			return result;
		}),
	);

	return { ctl, project, onProductSelect$, onOptionSelect$, onQuantityChange$, onConsentChange$, onRetryStock$, onAddToCart$ };
}

/** A polite live-region message (as the base PDP posts on add). */
function announce(text: string): void {
	if (typeof document === 'undefined') return;
	const el = document.createElement('div');
	el.setAttribute('role', 'status');
	el.setAttribute('aria-live', 'polite');
	el.className = 'sr-only';
	el.textContent = text;
	document.body.appendChild(el);
	setTimeout(() => el.remove(), 3000);
}

