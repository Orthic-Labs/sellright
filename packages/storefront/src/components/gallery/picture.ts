/** Sizes and addresses of gallery pictures. A preset is the longer edge in pixels; the server sends the next larger one it has. */
import { ASSET_VARIANT_REV } from '~/utils/asset-variants';

const PRESETS = [['thumb', 160], ['card', 400], ['small', 640], ['medium', 1024], ['xl', 1600], ['xxl', 2048]] as const;
type Preset = (typeof PRESETS)[number][0];
export interface Picture { path: string; width: number | null; height: number | null; alt: string | null }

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

export const galleryUrl = (slug: string, page = 1) => `/galleries/${encodeURIComponent(slug)}/${page > 1 ? `?page=${page}` : ''}`;
