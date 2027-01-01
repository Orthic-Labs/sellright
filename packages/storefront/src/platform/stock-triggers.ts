// The ONE module that turns the platform settings into stock-read timing (L1 only: no brand code can import it, and only this file
// reads platform/settings.ts, see settings.wiring.test.ts). It decides WHEN the live reads the locked stock rules prescribe start; it
// never caches a result, never skips a read because of an earlier one, and never changes what missing stock means (out of stock).
//   pdp.stockRefreshTrigger  qidle (default) | qinit (Damned, approved 2026-09-26): the document event of the PDP's automatic read.
//   pdp.bfcacheRefresh       false (default) | true (Damned, O3): a PDP restored from the back/forward cache reads live stock again. A page
//                            with shop tiles always does.
//   shop.stockOnLoad         manifest (default) | live (Rotten, O1): the shop listing makes one live, uncached, fail-closed read per
//                            view on load, as the in-stock toggle does; the toggle stays a live read too.
import { $, useOnDocument, useOnWindow, useSignal, useTask$, type QRL } from '@qwik.dev/core';
import { isBrowser } from '@qwik.dev/core/build';
import { useLocation } from '@qwik.dev/router';
import { platformSettings } from './settings';

export const PDP_STOCK_TRIGGER: 'qinit' | 'qidle' = platformSettings['pdp.stockRefreshTrigger'];
export const PDP_BFCACHE_REFRESH: boolean = platformSettings['pdp.bfcacheRefresh'];
export const SHOP_STOCK_ON_LOAD: 'manifest' | 'live' = platformSettings['shop.stockOnLoad'];

/** The document event that starts a view's automatic live read on a direct load: the PDP's setting, or the shop's qidle. #415: the
 *  read itself already started at document parse (platform/early-reads.ts); `load(true)` takes it over once, or reads live. */
export function useStockTrigger(page: 'pdp' | 'shop', load: QRL<(early?: boolean) => unknown>): void {
	useOnDocument(page === 'pdp' ? PDP_STOCK_TRIGGER : 'qidle', $(() => { load(true); }));
}

/** PDP (base and brand view): `useStockTrigger('pdp', load)`. */
export function usePdpStockTrigger(load: QRL<(early?: boolean) => unknown>): void {
	useStockTrigger('pdp', load);
}

/** A page the browser's Back brings out of its back/forward cache (a persisted `pageshow`) starts one new live read: a page with shop tiles always
 *  (#834: it showed the stock of the moment it was left), a PDP with pdp.bfcacheRefresh. Else no listener at all. */
export function useBfcacheStockRefresh(refresh: QRL<() => unknown>, page: 'pdp' | 'shop' = 'pdp'): void {
	// Build constants and a per-call-site constant: the hook list is the same on every render.
	if (page === 'pdp' && !PDP_BFCACHE_REFRESH) return;
	useOnWindow('pageshow', $((event: Event) => { if ((event as PageTransitionEvent).persisted) refresh(); }));
}

/**
 * Shop: with shop.stockOnLoad = live, one live listing read per view: qidle on a direct load, a browser task at a client-side mount or
 * when the URL changes (an SPA navigation, a query-only one included, is a new view), whichever comes first. `requestedFor` is the view
 * (path + query) that already started its read; it is not a freshness flag (a new view or a reload reads again). The reader keeps one
 * request generation, so a previous view's response can never apply. Manifest (default): no listener, no task.
 */
export function useShopListingOnLoad(read: QRL<(early?: boolean) => unknown>): void {
	if (SHOP_STOCK_ON_LOAD !== 'live') return;
	const location = useLocation();
	const requestedFor = useSignal<string | null>(null);
	const start = $(() => {
		const view = `${location.url.pathname}${location.url.search}`;
		if (requestedFor.value === view) return;
		requestedFor.value = view;
		// #415: the view's one load read; on a direct load it takes the listing read the document started at parse (once).
		read(true);
	});
	useTask$(({ track }) => {
		track(() => location.url.href);
		if (isBrowser) start();
	});
	useOnDocument('qidle', start);
}
