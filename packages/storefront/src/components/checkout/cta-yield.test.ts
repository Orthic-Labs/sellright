import { describe, expect, it } from 'vitest';
import { barYields } from './cta-yield';

const row = (top: number, height = 52) => ({ top, bottom: top + height, height });

describe('mobile checkout bar yields to the express row (#532)', () => {
	it('yields on a short phone, where the row sits where the bar is drawn (390x664: row 585-637)', () => {
		expect(barYields(row(585), true, 664)).toBe(true);
	});

	it('yields while any part of the row is on screen, top or bottom edge', () => {
		expect(barYields(row(-51), true, 664)).toBe(true);
		expect(barYields(row(663), true, 664)).toBe(true);
		expect(barYields(row(300), true, 844)).toBe(true);
	});

	it('returns once the row has scrolled away, above or below', () => {
		expect(barYields(row(-52), true, 664)).toBe(false);
		expect(barYields(row(-400), true, 664)).toBe(false);
		expect(barYields(row(664), true, 664)).toBe(false);
	});

	it('a row that is not shown never moves the bar: loading (reserved), no wallet (collapsed), or no row at all', () => {
		expect(barYields(row(585), false, 664)).toBe(false);
		expect(barYields(row(585, 0), true, 664)).toBe(false);
		expect(barYields(null, true, 664)).toBe(false);
	});
});
