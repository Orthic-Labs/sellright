import { whenActivated } from '~/utils/prerender';
import { component$, useSignal, useVisibleTask$, type Signal } from '@qwik.dev/core';
// S5: `pure` defers Stripe.js until loadStripe() runs (only when messaging options exist); the package root injects it
// on import, which loaded it on every checkout/PDP even with no Stripe gateway configured.
import { loadStripe } from '@stripe/stripe-js/pure';
import type { StripePaymentMethodMessagingElement } from '@stripe/stripe-js';
import { hasStripeParts } from './stripe-parts';
import { expectsMessaging, MESSAGING_HEIGHT, type PaymentMessagingOptions } from './payment-messaging';

const LATEST_START_MS = 5000;

/**
 * Pay-over-time messaging at the top of checkout: the card gateway's Payment Method Messaging Element. It names only the
 * installment methods enabled on the store's gateway account (the same ones its payment form offers), so nothing here
 * is hard-coded per brand. Client-only (Stripe.js is imperative); stays hidden until the element is ready and while
 * `options` is null (see payment-messaging.ts). Informational only: a load failure (Stripe.js or the element never
 * becoming ready) keeps it hidden and never blocks checkout. Also mounted on product pages (platform/widgets/PayLaterMessaging).
 */
export const CheckoutPaymentMessaging = component$<{ options: PaymentMessagingOptions | null; testId?: string; marginBottom?: string; /** Keep the line's place free until it is there, so that nothing below it moves (#687). */ reserve?: boolean; /** With Stripe's files here (stripe-parts.ts) only the phone's work counts, and what this says is ready goes first. */ after?: Signal<boolean> }>((props) => {
	const hostRef = useSignal<HTMLElement>();
	const ready = useSignal(false);
	const elementRef = useSignal<unknown>(null);
	const none = useSignal(false); // Stripe has nothing to say here, or did not load: the place is given up

	// What the element is made for: the gateway account. `options` is a new object after every change of the address or the total, and
	// that must not make it again: the line would go away and come back, and move the form under the shopper's finger (#682). Nor may the
	// country: a new element loads its frames again.
	const mounted = useSignal<PaymentMessagingOptions | null>(null);
	const mayStart = useSignal(!props.after);
	useVisibleTask$(({ track, cleanup }) => {
		if (mayStart.value) return;
		if (track(() => props.after?.value) || !hasStripeParts()) { mayStart.value = true; return; }
		const late = setTimeout(() => { mayStart.value = true; }, LATEST_START_MS); // another payment method, or a form that does not load
		cleanup(() => clearTimeout(late));
	}, { strategy: 'document-ready' });
	useVisibleTask$(({ track }) => {
		const o = track(() => props.options);
		if (!track(() => mayStart.value)) return;
		if (o && mounted.value?.publishableKey !== o.publishableKey) mounted.value = { ...o };
	}, { strategy: 'document-ready' });

	useVisibleTask$(async ({ track, cleanup }) => {
		const account = track(() => mounted.value);
		const host = track(() => hostRef.value);
		if (!account || !host) return;
		let disposed = false;
		let element: StripePaymentMethodMessagingElement | null = null;
		let look: ReturnType<typeof setTimeout> | undefined;
		let seen: IntersectionObserver | undefined;
		none.value = false;
		cleanup(() => {
			disposed = true;
			clearTimeout(look);
			seen?.disconnect();
			try { element?.destroy(); } catch { /* already destroyed */ }
			elementRef.value = null;
			ready.value = false;
		});
		try {
			await whenActivated(); // #425: no Stripe.js in a prerendered checkout until it is shown
			if (disposed) return;
			const stripe = await loadStripe(account.publishableKey);
			if (disposed) return;
			if (!stripe) { none.value = true; return; }
			element = stripe.elements().create('paymentMethodMessaging', { amount: account.amount, currency: account.currency, countryCode: account.countryCode });
			element.on('ready', () => {
				if (disposed) return;
				ready.value = true;
				// Its text comes in steps after that, and off the screen only once it is scrolled to. One that stays empty in view keeps no
				// place; one out of view is not judged yet, or the form below would move for nothing (#711).
				seen = new IntersectionObserver((entries) => {
					clearTimeout(look);
					if (entries[entries.length - 1]?.isIntersecting) look = setTimeout(() => { none.value = host.offsetHeight < 24; }, 2000);
				});
				seen.observe(host);
			});
			element.mount(host);
			elementRef.value = element as unknown;
		} catch (e) {
			console.warn('[Checkout] payment messaging failed to load:', e);
			if (!disposed) none.value = true;
		}
	// document-ready, not the default intersection trigger: the wrapper is display:none until the element is ready (or its place is kept), and a
	// display:none element never intersects, so a visible-triggered task would never mount it.
	}, { strategy: 'document-ready' });

	// Follow the charged total (shipping quote, coupons, server order total) and the shopper's country (#400: never left to the IP's
	// country) without remounting.
	useVisibleTask$(({ track }) => {
		const amount = track(() => props.options?.amount ?? 0);
		const currency = track(() => props.options?.currency);
		const countryCode = track(() => props.options?.countryCode);
		const element = track(() => elementRef.value) as StripePaymentMethodMessagingElement | null;
		if (!element || !currency || amount <= 0) return;
		try {
			element.update({ amount, currency, countryCode });
		} catch { // Stripe destroyed it after a load error, and has no event for that: no line rather than an old amount
			elementRef.value = null;
			ready.value = false;
			none.value = true;
		}
	}, { strategy: 'document-ready' });

	const shown = !!props.options && ready.value;
	const kept = !!props.reserve && !none.value && expectsMessaging(props.options);
	return (
		<div class="checkout-payment-messaging" data-testid={props.testId ?? 'checkout-payment-messaging'} style={{ display: shown || kept ? 'block' : 'none', visibility: shown ? 'visible' : 'hidden', minHeight: kept ? MESSAGING_HEIGHT : '0', marginBottom: props.marginBottom ?? '16px' }}>
			<div ref={hostRef} />
		</div>
	);
});
