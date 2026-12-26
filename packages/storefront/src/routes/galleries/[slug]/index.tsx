import { component$ } from '@qwik.dev/core';
import { routeLoader$, type DocumentHeadProps } from '@qwik.dev/router';
import { GalleryPage } from '~/platform/gateway';
import { productPath } from '~/platform/product-path';
import { collectionPageCount, collectionPageParam } from '~/routes/collections/[slug]/pagination';
import { useStoreIdentityLoader } from '~/routes/layout';
import { fetchGallery } from '~/sellright/catalog';
import { generateBreadcrumbSchema } from '~/services/seo-schemas';
import { siteUrl } from '~/theme/theme.config';
import { createSEOHead, withPreset } from '~/utils/seo';

const PAGE_SIZE = 60;
const pageUrl = (slug: string, page = 1) => `/galleries/${encodeURIComponent(slug)}/${page > 1 ? `?page=${page}` : ''}`;

export const useGallery = routeLoader$(async ({ params, query, status }) => {
	const page = collectionPageParam(query.get('page'));
	const gallery = page === null ? null : await fetchGallery(params.slug!, { page, pageSize: PAGE_SIZE });
	// A collection without pictures, in itself or inside, is not a gallery; neither is a page past the end.
	if (!gallery || (!gallery.total && !gallery.children.length) || gallery.page > collectionPageCount(gallery.total, PAGE_SIZE)) {
		status(404);
		return null;
	}
	return gallery;
}, { search: ['page'] });

export default component$(() => {
	const g = useGallery().value;
	return (
		<GalleryPage gallery={g && {
			slug: g.slug, name: g.name, description: g.description, parent: g.parent, children: g.children,
			pictures: g.pictures.map(({ product, ...p }) => (product ? { ...p, product: { name: product.name, href: productPath(product.slug) } } : p)),
			total: g.total, first: (g.page - 1) * PAGE_SIZE + 1, page: g.page, pages: collectionPageCount(g.total, PAGE_SIZE),
		}} />
	);
});

export const head = ({ resolveValue }: DocumentHeadProps) => {
	const g = resolveValue(useGallery);
	const { identity } = resolveValue(useStoreIdentityLoader);
	if (!g) return createSEOHead({ title: 'Gallery not found', description: 'This gallery is unavailable.', noindex: true, identity });
	const cover = g.pictures[0] ?? g.children.find((c) => c.cover)?.cover;
	const url = `${siteUrl}${pageUrl(g.slug, g.page)}`;
	const description = g.seoDescription || g.description || `${g.name}: photographs by ${identity.storeName}.`;
	return createSEOHead({
		title: (g.seoTitle || g.name) + (g.page > 1 ? `, page ${g.page}` : ''), description, identity, canonical: url, ogUrl: url,
		...(cover ? { image: withPreset(cover.path, 'xl') } : {}),
		schemas: [
			generateBreadcrumbSchema([
				{ name: 'Home', url: `${siteUrl}/` }, { name: 'Galleries', url: `${siteUrl}/galleries/` },
				...(g.parent ? [{ name: g.parent.name, url: `${siteUrl}${pageUrl(g.parent.slug)}` }] : []), { name: g.name, url: `${siteUrl}${pageUrl(g.slug)}` },
			]),
			{ '@context': 'https://schema.org', '@type': 'ImageGallery', name: g.name, url, description },
		],
	});
};
