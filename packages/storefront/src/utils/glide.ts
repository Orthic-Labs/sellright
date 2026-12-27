/** Smooth scrolling that the page starts by itself. It must never move what the shopper is about to press (#679): a press whose target
 *  moves away before the release is a click on neither element. So it waits until the shopper has left the field without pressing or
 *  going on to anything ("Done" on a phone's keyboard), and it stops at the first press, key or wheel. */
const HANDS = ['pointerdown', 'touchstart', 'wheel', 'keydown'] as const;
const QUIET_MS = 1000;
const LEFT_MS = 120;
let pressedAt = -Infinity;
let gliding = false;

/** Notes presses and scrolling, so that a glide does not start right after one. Typing does not count: "Done" comes right after it.
 *  Returns the undo. */
export function watchPresses(): () => void {
	const note = () => { pressedAt = performance.now(); };
	const presses = HANDS.filter((e) => e !== 'keydown');
	for (const e of presses) window.addEventListener(e, note, { capture: true, passive: true });
	return () => { for (const e of presses) window.removeEventListener(e, note, { capture: true }); };
}

const busy = () => !!document.activeElement && document.activeElement !== document.body;

/** Glides to the element once the shopper is idle, at most once. Returns the undo. */
export function glideTo(id: string): () => void {
	let timer: ReturnType<typeof setTimeout> | undefined;
	let moving = false; // this one
	const end = () => {
		if (moving) gliding = false;
		clearTimeout(timer);
		window.removeEventListener('focusout', left);
		window.removeEventListener('scrollend', end);
		for (const e of HANDS) window.removeEventListener(e, stop, { capture: true });
	};
	const stop = () => {
		if (!moving) return;
		end();
		window.scrollTo({ top: window.scrollY, behavior: 'instant' });
	};
	const go = () => {
		if (performance.now() - pressedAt < QUIET_MS) return end();
		if (busy()) return; // went on to another field with the keyboard: leaving that one asks again
		moving = gliding = true;
		window.removeEventListener('focusout', left);
		window.addEventListener('scrollend', end);
		timer = setTimeout(end, 2000);
		document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' });
	};
	const left = () => { clearTimeout(timer); timer = setTimeout(go, LEFT_MS); };
	window.addEventListener('focusout', left);
	for (const e of HANDS) window.addEventListener(e, stop, { capture: true, passive: true });
	if (!busy()) left();
	return end;
}

/** Keeps the form where it is when something above it changes height late, like a wallet button or a pay-later line (#682). Browsers
 *  do so by themselves, except WebKit, and that is every iPhone. No browser does at the top of the page: there, what is being pressed
 *  is held (#687). Returns the undo. */
export function holdPlace(above: HTMLElement): () => void {
	if (typeof ResizeObserver === 'undefined') return () => {};
	const anchors = CSS.supports('overflow-anchor', 'auto');
	let height = above.offsetHeight;
	// Where the shopper was before the change: a page that becomes shorter may already have moved up at its end.
	let y = window.scrollY;
	let pressed: { el: Element; top: number } | null = null;
	const scrolled = () => { y = window.scrollY; };
	const down = (e: Event) => { pressed = e.target instanceof Element ? { el: e.target, top: e.target.getBoundingClientRect().top } : null; };
	const up = () => { pressed = null; };
	const sizes = new ResizeObserver(() => {
		const change = above.offsetHeight - height;
		const bottom = above.getBoundingClientRect().top + window.scrollY - y + height;
		height = above.offsetHeight;
		if (!change) return;
		if (pressed) {
			const moved = pressed.el.getBoundingClientRect().top - pressed.top;
			if (Math.abs(moved) > 2) window.scrollTo({ top: window.scrollY + moved, behavior: 'instant' });
			return scrolled();
		}
		// At the top of the page, or while reading what is above the form, nothing needs holding.
		if (anchors || y <= 0 || gliding || bottom > window.innerHeight / 2) return;
		window.scrollTo({ top: y + change, behavior: 'instant' });
		scrolled();
	});
	const on = { capture: true, passive: true };
	window.addEventListener('scroll', scrolled, { passive: true });
	window.addEventListener('pointerdown', down, on);
	for (const e of ['pointerup', 'pointercancel']) window.addEventListener(e, up, on);
	sizes.observe(above);
	return () => {
		sizes.disconnect();
		window.removeEventListener('scroll', scrolled);
		window.removeEventListener('pointerdown', down, on);
		for (const e of ['pointerup', 'pointercancel']) window.removeEventListener(e, up, on);
	};
}
