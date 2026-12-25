import { describe, expect, it } from 'vitest';
import { pictureSrcset, ratio, wallSizes } from './picture';

const of = (width: number | null, height: number | null) => ({ path: '/assets/a.webp', width, height, alt: null });
const widths = (s: string) => s.split(', ').map((x) => x.split(' ')[1]);

describe('gallery pictures', () => {
	it('offers real widths, for upright pictures the shorter edge', () => {
		expect(widths(pictureSrcset(of(6000, 4000), 'medium'))).toEqual(['160w', '400w', '640w', '1024w']);
		expect(widths(pictureSrcset(of(4000, 6000), 'medium'))).toEqual(['107w', '267w', '427w', '683w']);
		expect(pictureSrcset(of(6000, 4000), 'xxl')).toContain('/assets/a.webp?preset=xxl&format=webp&r=');
	});
	it('stops at the size of the picture itself', () => {
		expect(widths(pictureSrcset(of(500, 300), 'xxl'))).toEqual(['160w', '400w', '640w']);
	});
	it('has a shape for unknown sizes and panoramas', () => {
		expect([ratio(of(null, null)), ratio(of(9000, 1000)), ratio(of(1200, 800))]).toEqual([1.5, 3, 1.5]);
	});
	it('is asked for as wide as the wall draws it', () => {
		const upright = of(1200, 1800), wide = of(1800, 1200);
		expect(wallSizes(upright, 0, 5)).toBe('(max-width: 699px) 50vw, (max-width: 1099px) 34vw, 25vw');
		expect(wallSizes(wide, 0, 5)).toBe('(max-width: 699px) 50vw, (max-width: 1099px) 75vw, 57vw'); // cropped to its tile
		expect(wallSizes(upright, 4, 5)).toBe('(max-width: 699px) 100vw, (max-width: 1099px) 50vw, 100vw'); // alone in a row of 2 and of 4
	});
});
