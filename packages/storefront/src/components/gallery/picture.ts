/** Sizes and addresses of gallery pictures. A preset is the longer edge in pixels; the server sends the next larger one it has. */
import { ASSET_VARIANT_REV } from '~/utils/asset-variants';

const PRESETS = [['thumb', 160], ['card', 400], ['small', 640], ['medium', 1024], ['xl', 1600], ['xxl', 2048]] as const;
type Preset = (typeof PRESETS)[number][0];
export interface Picture { path: string; width: number | null; height: number | null; alt: string | null; product?: { name: string; href: string } }

/** Width by height; 3:2 for a picture whose size is not known. Capped, so that a panorama leaves the others in its row some room. */
export const ratio = (p: Picture) => (p.width && p.height ? Math.min(Math.max(p.width / p.height, 0.4), 3) : 1.5);
export const pictureUrl = (path: string, preset: Preset) => `${path}?preset=${preset}&format=webp&r=${ASSET_VARIANT_REV}`;

/** The widths a picture comes in, up to its own. */
export function pictureSrcset(p: Picture, largest: Preset): string {
	const real = p.width && p.height ? p.width / p.height : 1.5;
	const out: string[] = [];
	for (const [preset, edge] of PRESETS) {
		out.push(`${pictureUrl(p.path, preset)} ${Math.round(edge * Math.min(real, 1))}w`);
		if (preset === largest || (p.width && p.height && Math.max(p.width, p.height) <= edge)) break;
	}
	return out.join(', ');
}

/** The page of a gallery's private link (#584). Its address is the key to it: it goes to no other site, no tag and no search engine. */
export const privateUrl = (key: string, page = 1) => `/private/${encodeURIComponent(key)}/${page > 1 ? `?page=${page}` : ''}`;

export const galleryUrl = (slug: string, page = 1) => `/galleries/${encodeURIComponent(slug)}/${page > 1 ? `?page=${page}` : ''}`;

/** How wide the `i`th of `n` pictures of the home page's wall is drawn: a row holds 2, 3 or 4, and what is left for the last one shares
 *  its width. A row is 150vw / its number high, so a landscape picture is drawn wider than its tile and cropped. Phones have pixels to
 *  spare: there the tile counts. */
export function wallSizes(p: Picture, i: number, n: number): string {
	const tile = (inRow: number) => 100 / (i >= n - (n % inRow) ? n % inRow : inRow);
	const drawn = (inRow: number) => Math.ceil(Math.max(tile(inRow), (150 / inRow) * ratio(p)));
	return `(max-width: 699px) ${Math.ceil(tile(2))}vw, (max-width: 1099px) ${drawn(3)}vw, ${drawn(4)}vw`;
}
