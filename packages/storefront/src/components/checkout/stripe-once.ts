import type { Stripe } from '@stripe/stripe-js';
import { loadStripe } from '@stripe/stripe-js/pure';

const made = new Map<string, Promise<Stripe | null>>();

/**
 * The page's one Stripe object for an account. `loadStripe` makes a new one on every call, and each brings frames of its own: with one for the
 * wallet buttons, one for the pay-later line and one for the card form, a slow phone waits for all of that three times (#758). A failed load
 * is forgotten, so that the next part, or the next try, asks again.
 */
export function stripeOnce(publishableKey: string): Promise<Stripe | null> {
	const known = made.get(publishableKey);
	if (known) return known;
	const asked: Promise<Stripe | null> = loadStripe(publishableKey).then(
		(stripe) => { if (!stripe) forget(); return stripe; },
		(error: unknown) => { forget(); throw error; },
	);
	const forget = () => { if (made.get(publishableKey) === asked) made.delete(publishableKey); };
	made.set(publishableKey, asked);
	return asked;
}
