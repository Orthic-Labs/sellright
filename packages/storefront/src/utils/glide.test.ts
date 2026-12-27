import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { glideTo, holdPlace, watchPresses } from './glide';

const HANDS = ['pointerdown', 'touchstart', 'wheel', 'keydown'];
const hands = (type: string) => window.dispatchEvent(new Event(type));
const field = (id: string) => document.getElementById(id) as HTMLInputElement;
let into: ReturnType<typeof vi.fn>, to: ReturnType<typeof vi.fn>, undo: () => void, round = 0;
beforeEach(() => {
	vi.useFakeTimers({ now: 10_000, toFake: ['setTimeout', 'clearTimeout', 'performance'] });
	document.body.innerHTML = '<input id="zip"><input id="next"><section id="pay"></section>';
	into = vi.fn(); to = vi.fn();
	document.getElementById('pay')!.scrollIntoView = into as never;
	vi.stubGlobal('scrollTo', to);
	undo = watchPresses();
	vi.advanceTimersByTime(5000 * ++round); // the clock starts again in every test, and a real one never goes back
});
afterEach(() => { undo(); vi.useRealTimers(); vi.unstubAllGlobals(); });

describe('glideTo', () => {
	it('glides when nobody is in a field (a saved address)', () => {
		glideTo('pay');
		vi.advanceTimersByTime(200);
		expect(into).toHaveBeenCalledOnce();
		vi.advanceTimersByTime(3000);
		hands('pointerdown');
		expect(to).not.toHaveBeenCalled(); // long over
	});
	it('waits while the shopper is in a field, and glides after "Done", even right after typing', () => {
		field('zip').focus();
		glideTo('pay');
		vi.advanceTimersByTime(5000);
		expect(into).not.toHaveBeenCalled();
		hands('keydown');
		field('zip').blur();
		vi.advanceTimersByTime(200);
		expect(into).toHaveBeenCalledOnce();
	});
	it('stays when the shopper goes on to the next field, until that one is left', () => {
		field('zip').focus();
		glideTo('pay');
		field('next').focus();
		vi.advanceTimersByTime(5000);
		expect(into).not.toHaveBeenCalled();
		field('next').blur();
		vi.advanceTimersByTime(200);
		expect(into).toHaveBeenCalledOnce();
	});
	it('never moves the page when a press ends the field', () => {
		field('zip').focus();
		glideTo('pay');
		hands('pointerdown');
		field('zip').blur();
		vi.advanceTimersByTime(5000);
		field('next').focus(); field('next').blur();
		vi.advanceTimersByTime(5000);
		expect(into).not.toHaveBeenCalled();
	});
	it.each(HANDS)('%s on the way stops it at once', (type) => {
		glideTo('pay');
		vi.advanceTimersByTime(200);
		expect(into).toHaveBeenCalledOnce();
		hands(type);
		expect(to).toHaveBeenCalledExactlyOnceWith({ top: window.scrollY, behavior: 'instant' });
	});
	it('is given up when the address is no longer complete', () => {
		glideTo('pay')();
		vi.advanceTimersByTime(5000);
		expect(into).not.toHaveBeenCalled();
	});
});

// jsdom has no layout: the page here is a number of pixels above the form, and where the shopper has scrolled to.
describe('holdPlace', () => {
	let above: HTMLElement, height: number, y: number, resized: () => void, letGo: () => void;
	const begin = (anchoring: boolean, start: number) => {
		height = 100; y = start; resized = () => {};
		vi.stubGlobal('CSS', { supports: () => anchoring });
		vi.stubGlobal('ResizeObserver', class { constructor(f: () => void) { resized = f; } observe() {} disconnect() { resized = () => {}; } });
		vi.stubGlobal('innerHeight', 800);
		Object.defineProperty(window, 'scrollY', { configurable: true, get: () => y });
		to.mockImplementation((o: { top: number }) => { y = o.top; });
		above = document.getElementById('pay')!;
		Object.defineProperty(above, 'offsetHeight', { configurable: true, get: () => height });
		above.getBoundingClientRect = () => ({ top: 200 - y }) as DOMRect; // 200 px down the page
		letGo = holdPlace(above);
	};
	const becomes = (h: number) => { height = h; resized(); };
	afterEach(() => { letGo(); Reflect.deleteProperty(window, 'scrollY'); });

	it('moves the page along when what is above the form grows or shrinks', () => {
		begin(false, 250);
		becomes(140);
		expect(y).toBe(290);
		becomes(80);
		expect(y).toBe(230);
	});
	it('counts from where the shopper was, when the end of a shorter page has already moved up', () => {
		begin(false, 250);
		y = 220; // by the browser, without a scroll event yet
		becomes(40);
		expect(y).toBe(190);
	});
	it('does nothing at the top of the page, or while the shopper reads what is above the form', () => {
		begin(false, 0);
		becomes(140);
		expect(to).not.toHaveBeenCalled();
		letGo();
		begin(false, 20);
		vi.stubGlobal('innerHeight', 400);
		becomes(140);
		expect(to).not.toHaveBeenCalled();
	});
	it('holds what is being pressed, at the top of the page and in every browser, until it is let go (#687)', () => {
		for (const anchoring of [false, true]) {
			begin(anchoring, 0);
			const button = document.createElement('button');
			document.body.append(button);
			button.getBoundingClientRect = () => ({ top: 400 + height - y }) as DOMRect; // below what grows
			button.dispatchEvent(new Event('pointerdown', { bubbles: true }));
			becomes(117);
			expect(y).toBe(17);
			button.dispatchEvent(new Event('pointerup', { bubbles: true }));
			y = 0; window.dispatchEvent(new Event('scroll'));
			becomes(134);
			expect(y).toBe(0);
			letGo();
		}
	});
	it('does not move the page for a press on something that stays where it is', () => {
		begin(false, 0);
		above.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		becomes(140);
		expect(to).not.toHaveBeenCalled();
		window.dispatchEvent(new Event('pointerup'));
	});
	it('leaves it to a browser that does so by itself, and stops when undone', () => {
		begin(true, 250);
		becomes(140);
		expect(to).not.toHaveBeenCalled();
		begin(false, 250);
		letGo();
		becomes(140);
		expect(to).not.toHaveBeenCalled();
	});
});
