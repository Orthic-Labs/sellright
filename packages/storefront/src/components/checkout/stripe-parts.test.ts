import { afterEach, describe, expect, it, vi } from 'vitest';
import { hasStripeParts, markStripeParts } from './stripe-parts';

const storage = () => {
	const kept = new Map<string, string>();
	return { getItem: (k: string) => kept.get(k) ?? null, setItem: (k: string, v: string) => void kept.set(k, v) };
};
afterEach(() => vi.unstubAllGlobals());

describe('are Stripe\'s files here?', () => {
	it('not before wallet buttons were ready in this tab, and for half an hour after', () => {
		vi.stubGlobal('sessionStorage', storage());
		expect(hasStripeParts()).toBe(false);
		markStripeParts(1_000_000);
		expect(hasStripeParts(1_000_000)).toBe(true);
		expect(hasStripeParts(1_000_000 + 29 * 60_000)).toBe(true);
		expect(hasStripeParts(1_000_000 + 30 * 60_000)).toBe(false);
		expect(hasStripeParts(999_999), 'a clock set back').toBe(false);
	});
	it('no when the browser refuses storage or holds something else', () => {
		vi.stubGlobal('sessionStorage', { getItem: () => { throw new Error('refused'); }, setItem: () => { throw new Error('refused'); } });
		expect(() => markStripeParts()).not.toThrow();
		expect(hasStripeParts()).toBe(false);
		vi.stubGlobal('sessionStorage', { getItem: () => 'x' });
		expect(hasStripeParts()).toBe(false);
	});
});
