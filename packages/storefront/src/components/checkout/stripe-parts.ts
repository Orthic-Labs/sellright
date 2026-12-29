// Does the browser hold Stripe's files? On a first visit the card form waits for the wallet buttons above it: both need the same large files,
// and loading them side by side made both late (#682). A shopper who comes from the bag has seen wallet buttons there, so the files
// are here; the card form then needs about a second and waiting would only add the time the buttons take. A mark of the tab, with
// its time: after half an hour the browser may have dropped the files. If it has, both load at once, as before #682.
const KEY = 'sr-stripe-parts';
const HOLDS_MS = 30 * 60_000;

/** Wallet buttons are ready in this tab. */
export function markStripeParts(now = Date.now()): void {
	try { sessionStorage.setItem(KEY, String(now)); } catch { /* no storage: the card form waits, as on a first visit */ }
}

export function hasStripeParts(now = Date.now()): boolean {
	try {
		const at = Number(sessionStorage.getItem(KEY));
		return at > 0 && now >= at && now - at < HOLDS_MS;
	} catch { return false; }
}
