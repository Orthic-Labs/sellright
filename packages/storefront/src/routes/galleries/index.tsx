import { component$ } from '@qwik.dev/core';
import { routeLoader$, type DocumentHeadProps } from '@qwik.dev/router';
import { GalleryList } from '~/platform/gateway';
import { useStoreIdentityLoader } from '~/routes/layout';
import { fetchGalleries } from '~/sellright/catalog';
import { siteUrl } from '~/theme/theme.config';
import { createSEOHead, withPreset } from '~/utils/seo';

export const useGalleries = routeLoader$(async ({ status }) => {
	const galleries = await fetchGalleries();
	if (!galleries.length) status(404); // a shop without pictures has no such page
	return galleries;
});

export default component$(() => {
	const galleries = useGalleries();
	return <GalleryList galleries={galleries.value} />;
});

export const head = ({ resolveValue }: DocumentHeadProps) => {
	const galleries = resolveValue(useGalleries);
	const { identity } = resolveValue(useStoreIdentityLoader);
	const cover = galleries.find((g) => g.cover)?.cover;
	return createSEOHead({
		title: 'Galleries', description: `Photo galleries by ${identity.storeName}.`, identity, noindex: !galleries.length,
		canonical: `${siteUrl}/galleries/`, ogUrl: `${siteUrl}/galleries/`, ...(cover ? { image: withPreset(cover.path, 'xl') } : {}),
	});
};
