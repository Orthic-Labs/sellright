import type { Stripe } from '@stripe/stripe-js';
import { loadStripe } from '@stripe/stripe-js/pure';

const made = new Map<string, Promise<Stripe | null>>();

/**
 * The Stripe object for a part of the page (wallet buttons, pay-later line, card form). `loadStripe` makes a new one on every call, each with
 * frames of its own. `share`: take the page's one object for this account. That is sooner when all parts load at once, at the checkout of a
 * shopper whose details are complete (#803), and later for a guest from the bag, whose card form waits for the wallet buttons: there every part
 * keeps its own. A failed load is forgotten, so that the next part, or the next try, asks again.
 */
export function stripeFor(publishableKey: string, share: boolean): Promise<Stripe | null> {
	if (!share) return loadStripe(publishableKey);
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
