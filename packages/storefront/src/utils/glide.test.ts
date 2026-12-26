import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { glideTo, watchPresses } from './glide';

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
