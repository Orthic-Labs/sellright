import { beforeEach, describe, expect, it, vi } from 'vitest';

const h = vi.hoisted(() => ({ calls: [] as string[], next: [] as (() => Promise<unknown>)[] }));
vi.mock('@stripe/stripe-js/pure', () => ({ loadStripe: (key: string) => { h.calls.push(key); return (h.next.shift() ?? (async () => ({ key })))(); } }));

describe('stripeFor', () => {
	let stripeOnce: (key: string) => Promise<unknown>, stripeFor: typeof import('./stripe-once').stripeFor;
	beforeEach(async () => { h.calls = []; h.next = []; vi.resetModules(); ({ stripeFor } = await import('./stripe-once')); stripeOnce = (key) => stripeFor(key, true); });

	it('gives every part of the page the same object, also while the first is still loading', async () => {
		const [a, b] = await Promise.all([stripeOnce('pk_1'), stripeOnce('pk_1')]);
		expect(a).toBe(b);
		expect(await stripeOnce('pk_1')).toBe(a);
		expect(h.calls).toEqual(['pk_1']);
	});
	it('gives a part its own object when it does not share, beside a shared one', async () => {
		const shared = await stripeOnce('pk_1');
		const own = [await stripeFor('pk_1', false), await stripeFor('pk_1', false)];
		expect(new Set([shared, ...own]).size).toBe(3);
		expect(await stripeOnce('pk_1')).toBe(shared);
	});
	it('keeps two accounts apart', async () => {
		expect(await stripeOnce('pk_1')).not.toBe(await stripeOnce('pk_2'));
		expect(h.calls).toEqual(['pk_1', 'pk_2']);
	});
	it('asks again after a load that failed or gave nothing', async () => {
		h.next = [() => Promise.reject(new Error('offline')), async () => null];
		await expect(stripeOnce('pk_1')).rejects.toThrow('offline');
		expect(await stripeOnce('pk_1')).toBeNull();
		expect(await stripeOnce('pk_1')).toEqual({ key: 'pk_1' });
	});
});
