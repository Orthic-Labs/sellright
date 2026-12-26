/** Bring a message that has just been set on the page onto the screen (#671): on a phone the place for it can be below the fold, and the
 *  shopper would tap and see nothing happen. Waits for the message to render and for the cart drawer to be gone, which gives focus (and
 *  with it the scroll position) back first. Does nothing when the message is already in full view. */
export function showMessage(id: string): void {
	let frames = 60;
	let settled = 0;
	const look = () => {
		const el = document.getElementById(id);
		if (el && !document.querySelector('[role="dialog"][aria-modal="true"]')) settled++;
		if (settled < 3) {
			if (frames-- > 0) requestAnimationFrame(look);
			return;
		}
		const r = el!.getBoundingClientRect();
		// 96 px: a sticky header above, a sticky add bar below.
		if (r.top < 96 || r.bottom > window.innerHeight - 96) el!.scrollIntoView({ block: 'center' });
	};
	requestAnimationFrame(look);
}
