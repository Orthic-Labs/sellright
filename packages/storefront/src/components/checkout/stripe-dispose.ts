interface Destroyable {
	on(event: 'ready' | 'loaderror', handler: () => void): unknown;
	destroy(): void;
}

/**
 * How to let go of a Stripe element that reports `ready` and `loaderror`, as the card form and the wallet buttons do. Call it right after
 * `create()`; the result goes into the cleanup. An element that is destroyed while it still loads throws "This Element has already been
 * destroyed", uncaught, when its loading fails afterwards (#687): Stripe destroys it itself then. So it is destroyed only once it is ready;
 * until then its place in the page goes, and after a failure nothing is left to do.
 */
export function stripeDisposer(element: Destroyable): (place?: Element | null) => void {
	let state: 'loading' | 'ready' | 'over' = 'loading', gone = false;
	const destroy = () => { state = 'over'; try { element.destroy(); } catch { /* already destroyed */ } };
	element.on('ready', () => { if (state === 'loading') state = 'ready'; if (gone && state === 'ready') destroy(); });
	element.on('loaderror', () => { state = 'over'; });
	return (place) => {
		if (gone) return;
		gone = true;
		if (state === 'ready') destroy();
		else place?.replaceChildren();
	};
}
