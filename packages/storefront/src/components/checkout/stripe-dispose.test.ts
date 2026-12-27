import { describe, expect, it, vi } from 'vitest';
import { stripeDisposer } from './stripe-dispose';

/** Like Stripe's own: a load error destroys the element, and throws, uncaught, when that was done already. */
function element() {
	const on: Record<string, (() => void)[]> = { ready: [], loaderror: [] };
	let destroyed = false;
	const destroy = vi.fn(() => { if (destroyed) throw new Error('This Element has already been destroyed.'); destroyed = true; });
	return { on: (e: 'ready' | 'loaderror', f: () => void) => on[e]!.push(f), destroy, ready: () => on.ready!.forEach((f) => f()), fail: () => { on.loaderror!.forEach((f) => f()); destroy(); } };
}
const place = () => ({ replaceChildren: vi.fn() }) as unknown as Element & { replaceChildren: ReturnType<typeof vi.fn> };

describe('letting go of a Stripe element (#687)', () => {
	it('destroys one that is ready, once', () => {
		const e = element(), p = place(), dispose = stripeDisposer(e);
		e.ready(); dispose(p); dispose(p); e.ready();
		expect(e.destroy).toHaveBeenCalledTimes(1);
		expect(p.replaceChildren).not.toHaveBeenCalled();
	});
	it('takes away the place of one that still loads, and destroys it when it is ready after all', () => {
		const e = element(), p = place(), dispose = stripeDisposer(e);
		dispose(p);
		expect(p.replaceChildren).toHaveBeenCalledTimes(1);
		expect(e.destroy).not.toHaveBeenCalled();
		e.ready();
		expect(e.destroy).toHaveBeenCalledTimes(1);
	});
	it('throws nothing when the loading fails after it was let go, or before', () => {
		const late = element(); stripeDisposer(late)(place());
		expect(late.fail).not.toThrow();
		const early = element(), dispose = stripeDisposer(early); early.fail();
		expect(() => dispose(place())).not.toThrow();
		expect(early.destroy).toHaveBeenCalledTimes(1); // Stripe's own
	});
});
