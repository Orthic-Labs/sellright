import { component$ } from '@qwik.dev/core';
import { routeLoader$, useLocation, type DocumentHeadProps, type RequestHandler } from '@qwik.dev/router';
import { GalleryPage } from '~/platform/gateway';
import { productPath } from '~/platform/product-path';
import { collectionPageCount, collectionPageParam } from '~/routes/collections/[slug]/pagination';
import { useStoreIdentityLoader } from '~/routes/layout';
import { fetchSharedGallery } from '~/sellright/catalog';
import { createSEOHead } from '~/utils/seo';

/** A gallery for those who have its private link (#584). The route is `dynamic` for route-cache-policy.ts, so no cache keeps the page. */
const PAGE_SIZE = 60;

export const onRequest: RequestHandler = ({ headers }) => {
	headers.set('X-Robots-Tag', 'noindex, nofollow, noimageindex');
	headers.set('Referrer-Policy', 'no-referrer');
};

export const useSharedGallery = routeLoader$(async ({ params, query, status }) => {
	const page = collectionPageParam(query.get('page'));
	const gallery = page === null ? null : await fetchSharedGallery(params.key!, { page, pageSize: PAGE_SIZE });
	if (!gallery || gallery.page > collectionPageCount(gallery.total, PAGE_SIZE)) {
		status(404);
		return null;
	}
	return gallery;
}, { search: ['page'] });

export default component$(() => {
	const g = useSharedGallery().value;
	const { params } = useLocation();
	return (
		<GalleryPage byLink gallery={g && {
			slug: g.slug, name: g.name, description: g.description, parent: null, children: [], privateKey: params.key,
			pictures: g.pictures.map(({ product, ...p }) => (product ? { ...p, product: { name: product.name, href: productPath(product.slug) } } : p)),
			total: g.total, first: (g.page - 1) * PAGE_SIZE + 1, page: g.page, pages: collectionPageCount(g.total, PAGE_SIZE),
		}} />
	);
});

export const head = ({ resolveValue }: DocumentHeadProps) => {
	const g = resolveValue(useSharedGallery);
	const { identity } = resolveValue(useStoreIdentityLoader);
	return createSEOHead({ title: g?.name ?? 'Gallery not found', description: 'A private gallery.', noindex: true, identity });
};
