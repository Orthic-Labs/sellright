import { component$ } from '@qwik.dev/core';
import { Link, useLocation, routeLoader$, type DocumentHead, type DocumentHeadValue, type RequestHandler } from '@qwik.dev/router';
import { createSEOHead } from '~/utils/seo';
import { useStoreIdentityLoader } from '~/routes/layout';
import { DECLARED_CONTENT } from '~/platform/brand-data';
import { matchDeclaredPath } from '~/platform/content-routes';
import { contentHead } from '~/platform/head-resolve';
import { BrandContentMount } from '~/platform/controllers/content';
import { hasContentViewFor } from '~/platform/content-view';
import { useContentReviewSummary } from '~/platform/content-review-summary';
import { sells } from '~/utils/selling';
import { PRODUCT_PREFIX } from '~/platform/product-path';

export { useContentReviewSummary } from '~/platform/content-review-summary';

export const onGet: RequestHandler = async ({ status, url }) => {
	// Declared content paths (src/brand/routes.json) are real pages: no 404 status. Without a declaration nothing changes.
	if (hasContentViewFor(url.pathname) && matchDeclaredPath(DECLARED_CONTENT, url.pathname)) return;
	// Return proper 404 status for catchall routes (prevents Google soft 404s)
	// Skip for legacy redirect paths — they throw redirect() before reaching here
	if (!url.pathname.startsWith('/order-status') && !url.pathname.startsWith('/checkout/order-received')) {
		status(404);
	}
};

// Handle legacy redirects before showing 404
export const useLegacyRedirects = routeLoader$(({ url, redirect }) => {
        // WooCommerce order-received links (old order emails and bookmarks, /checkout/order-received/<id>/?key=...): the old
        // order id is not a SellRight order code, so send the shopper to order tracking instead of a 404.
        if (url.pathname.startsWith('/checkout/order-received')) {
                throw redirect(301, '/track-order');
        }

        // Handle legacy /order-status emails
        if (url.pathname.startsWith('/order-status')) {
                const orderCode = url.searchParams.get('orderCode');
                if (orderCode) {
                        throw redirect(301, `/track-order?orderCode=${encodeURIComponent(orderCode)}`);
                }
                throw redirect(301, '/track-order');
        }

        // Handle legacy modal query parameters from the homepage
        if (url.pathname === '/' && url.searchParams.get('trackOrder') === 'true') {
                const orderCode = url.searchParams.get('orderCode');
                const email = url.searchParams.get('email');
                
                if (orderCode && email) {
                        throw redirect(301, `/track-order?orderCode=${encodeURIComponent(orderCode)}&email=${encodeURIComponent(email)}`);
                } else if (orderCode) {
                        throw redirect(301, `/track-order?orderCode=${encodeURIComponent(orderCode)}`);
                }
                throw redirect(301, '/track-order');
        }
}, {
        // Qwik Router 2.0.0-rc: loaders only see allow-listed search params.
        search: ['orderCode', 'trackOrder', 'email'],
});

// Today's 404 head, byte for byte.
const NOT_FOUND_HEAD = createSEOHead({
	title: '404 - Page Not Found',
	description: 'The page you are looking for could not be found.',
	noindex: true,
});

// A declared content path takes its declaration's head (never the 404 title or noindex); every other path keeps NOT_FOUND_HEAD.
export const head: DocumentHead = ({ resolveValue, url }) => {
	const declared = hasContentViewFor(url.pathname) ? matchDeclaredPath(DECLARED_CONTENT, url.pathname) : null;
	if (!declared) return NOT_FOUND_HEAD as DocumentHeadValue;
	return contentHead(declared, resolveValue(useStoreIdentityLoader).identity) as DocumentHeadValue;
};

export default component$(() => {
	const selling = sells(useStoreIdentityLoader().value.identity);
        useLegacyRedirects();
        const reviewSummary = useContentReviewSummary();
        const location = useLocation();
        const currentPath = location.url.pathname;

	// A declared content path renders `route.content` instead of the 404 page (one component either way: the 404 markup is untouched).
	if (hasContentViewFor(currentPath) && matchDeclaredPath(DECLARED_CONTENT, currentPath)) return <BrandContentMount reviewSummary={reviewSummary.value} />;

	return notFoundMarkup(currentPath, selling);
});

/**
 * Today's 404 page markup as a plain function (no component boundary, so the rendered bytes are what this route always rendered),
 * loader-free, so the single-segment `[key]` route can render it without exporting this route's loader.
 */
export function notFoundMarkup(currentPath: string, selling = true) {
	return (
		<div data-testid="not-found" class="min-h-screen bg-[var(--color-page)] flex flex-col justify-center py-12 sm:px-6 lg:px-8">
			<div class="mt-8 sm:mx-auto sm:w-full sm:max-w-md">
				<div class="bg-white py-8 px-4 shadow-sm sm:rounded-lg sm:px-10">
					{/* 404 Icon */}
					<div class="mx-auto flex items-center justify-center h-12 w-12 rounded-full bg-red-100 mb-4">
						<svg class="h-6 w-6 text-red-600" fill="none" viewBox="0 0 24 24" stroke="currentColor">
							<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 9v2m0 4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z" />
						</svg>
					</div>

					{/* Error Content */}
					<div class="text-center">
						<h1 class="text-2xl font-bold text-gray-900 mb-2">
							Page Not Found
						</h1>
						
						<p class="text-sm text-gray-500 mb-6">
							Sorry, we couldn't find the page you're looking for.
						</p>

						{currentPath.startsWith(`/${PRODUCT_PREFIX}/`) && (
							<p class="text-xs text-gray-400 mb-6">
								The product you're looking for may have been moved or is no longer available.
							</p>
						)}

						{/* Action Buttons */}
						<div class="space-y-3">
							<Link
								href="/"
								class="w-full flex justify-center py-2 px-4 border border-transparent rounded-md shadow-xs text-sm font-medium text-white bg-black hover:bg-gray-800 focus:outline-hidden focus:ring-2 focus:ring-offset-2 focus:ring-black"
							>
								Return to Home
							</Link>
							
							{selling && (
								<Link
									href="/shop/"
									class="w-full flex justify-center py-2 px-4 border border-gray-300 rounded-md shadow-xs text-sm font-medium text-gray-700 bg-white hover:bg-gray-50 focus:outline-hidden focus:ring-2 focus:ring-offset-2 focus:ring-black"
								>
									Browse Products
								</Link>
							)}
						</div>

						{/* Path Information for debugging */}
						{import.meta.env.DEV && (
							<div class="mt-6 text-xs text-gray-400">
								Path: {currentPath}
							</div>
						)}
					</div>
				</div>
			</div>
		</div>
	);
}
