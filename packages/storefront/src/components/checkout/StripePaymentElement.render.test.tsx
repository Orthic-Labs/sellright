// A payment form that failed to load is Stripe's to take down: it destroys the element right after `loaderror`, and throws "This Element has
// already been destroyed" as an uncaught page error if the page did so first (#613). The page never touches the element again either: update()
// throws the same. Leaving the page can report the failure more than once.
import { $, component$, useSignal } from '@qwik.dev/core';
import { domRender, trigger, waitForDrain } from '@qwik.dev/core/testing';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { StripePaymentElement } from './StripePaymentElement';

const h = vi.hoisted(() => ({ on: {} as Record<string, (e: unknown) => void>, destroyed: 0, updates: 0, thrown: [] as string[] }));
vi.mock('@stripe/stripe-js/pure', () => {
	const live = () => { if (h.destroyed) { h.thrown.push('destroyed'); throw new Error('This Element has already been destroyed. Please create a new one.'); } };
	const element = {
		on: (name: string, f: (e: unknown) => void) => { const before = h.on[name]; h.on[name] = (e) => { before?.(e); f(e); }; },
		mount: () => {},
		update: () => { live(); h.updates++; },
		destroy: () => { live(); h.destroyed++; },
	};
	return { loadStripe: async () => ({ elements: () => ({ create: () => element, update: () => {} }) }) };
});

const Host = component$(() => {
	const country = useSignal('US');
	const typed = useSignal(0);
	const shown = useSignal(true);
	const confirm = useSignal(0);
	const failures = useSignal(0);
	const usable = useSignal('no');
	return (
		<main>
			<button id="country" onClick$={() => { country.value = 'CA'; }} />
			<button id="type" onClick$={() => { typed.value++; }} />
			<button id="leave" onClick$={() => { shown.value = false; }} />
			<output>{failures.value}</output>
			<i>{usable.value}</i>
			{shown.value && <StripePaymentElement publishableKey="pk_test" clientSecret="" amount={1000} currency="usd" returnUrl="/" confirmTrigger={confirm}
				billingDefaults={typed.value >= 0 ? { billingDetails: { address: { country: country.value } } } : undefined} onError$={$(() => { failures.value++; })} onReadyChange$={$((v: boolean) => { usable.value = v ? 'yes' : 'no'; })} />}
		</main>
	);
});

/** What Stripe does when the form cannot load (traced in WebKit and Chromium): tells the page, then destroys the element itself. */
const failToLoad = () => {
	h.on.loaderror!({ error: { message: 'x' } });
	if (h.destroyed) throw new Error('This Element has already been destroyed. Please create a new one.');
	h.destroyed++;
};

describe('StripePaymentElement after a failed load', () => {
	beforeEach(() => { h.on = {}; h.destroyed = 0; h.updates = 0; h.thrown = []; });
	const mount = async () => {
		const { container, document } = await domRender(<Host />);
		const settle = () => waitForDrain(container as unknown as Parameters<typeof waitForDrain>[0]);
		await settle();
		await trigger(document.body, '[q-e\\:qvisible]', 'qvisible'); // the test page has no viewport: run the visible tasks
		await vi.waitFor(() => expect(h.on.loaderror).toBeTypeOf('function'));
		await settle();
		const click = async (id: string) => { await trigger(document.body, `#${id}`, 'click'); await settle(); };
		return { settle, document, click };
	};
	it('a working form follows the address and is destroyed once on leaving', async () => {
		const { click } = await mount();
		h.on.ready!({});
		const before = h.updates;
		await click('country');
		expect(h.updates).toBe(before + 1);
		await click('leave');
		expect([h.destroyed, h.thrown]).toEqual([1, []]);
	});
	it('is told about an address once, not on every keystroke that leaves it as it was (#751)', async () => {
		const { click } = await mount();
		h.on.ready!({});
		expect(h.updates).toBe(0); // it was made with this address
		for (let i = 0; i < 3; i++) await click('type');
		expect(h.updates).toBe(0);
		await click('country');
		await click('type');
		expect(h.updates).toBe(1);
	});
	it('left while it still loads, it is not destroyed, and a failure after that throws nothing (#687)', async () => {
		const { click, document } = await mount();
		await click('leave');
		expect([h.destroyed, h.thrown]).toEqual([0, []]);
		expect(failToLoad).not.toThrow();
		expect(document.querySelector('output')!.textContent).toBe('0'); // nobody is told about a form that is gone
	});
	it('the failure reported twice: left to Stripe to take down, told once', async () => {
		const { settle, document } = await mount();
		expect(failToLoad).not.toThrow();
		expect(() => h.on.loaderror!({ error: { message: 'x' } })).not.toThrow();
		await settle();
		expect([h.destroyed, h.thrown, document.querySelector('output')!.textContent]).toEqual([1, [], '1']);
	});
	it('says when it can take a press, and when no longer (#682)', async () => {
		const { settle, document } = await mount();
		const usable = () => document.querySelector('i')!.textContent;
		expect(usable()).toBe('no');
		h.on.ready!({});
		await settle();
		expect(usable()).toBe('yes');
		failToLoad();
		await settle();
		expect(usable()).toBe('no');
	});
	it('a later address change, then leaving: the dead form is not touched', async () => {
		const { settle, click } = await mount();
		failToLoad();
		await settle();
		const before = h.updates;
		await click('country');
		await click('leave');
		expect([h.destroyed, h.thrown, h.updates]).toEqual([1, [], before]);
	});
});
