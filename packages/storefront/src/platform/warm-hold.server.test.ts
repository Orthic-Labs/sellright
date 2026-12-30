import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { warmScript } from './warm-graph.server';

// Its own file: the script listens on the document for good, and those of other tests would take part here.
describe('a tap whose code is on its way comes before pictures out of sight (#730)', () => {
	const listening: [string, EventListener][] = [];
	const at = (sel: string, top: number, complete: boolean) => {
		const i = document.querySelector<HTMLImageElement>(sel)!;
		i.getBoundingClientRect = () => ({ top, bottom: top + 100, left: 0, right: 100 }) as DOMRect;
		Object.defineProperty(i, 'complete', { value: complete, configurable: true });
	};
	const body = '<button aria-label="0 items in cart"></button><button id="other"></button><img id="seen" src="/seen.png"><img id="done" src="/done.png">' +
		'<picture><source srcset="/a.avif 320w"><img id="below" srcset="/a.png 320w" src="/a.png"></picture><img id="gone" src="/gone.png">';
	const held = () => [...document.querySelectorAll('img,source')].filter((e) => !e.hasAttribute('src') && !e.hasAttribute('srcset')).map((e) => e.id || e.tagName);
	const tap = (sel: string) => { for (const t of ['pointerdown', 'touchstart']) document.querySelector(sel)!.dispatchEvent(new Event(t, { bubbles: true })); };
	const arrive = () => document.querySelectorAll('link').forEach((l) => l.dispatchEvent(new Event('load')));

	beforeEach(() => {
		vi.useFakeTimers();
		document.head.innerHTML = '';
		document.body.innerHTML = body;
		at('#seen', 50, false);
		at('#done', 5000, true);
		at('#below', 5000, false);
		at('#gone', -500, false);
		const own = document.addEventListener;
		document.addEventListener = ((t: string, f: EventListener, o: AddEventListenerOptions) => { listening.push([t, f]); own.call(document, t, f, o); }) as typeof own;
		new Function(warmScript({ login: [], cart: ['/build/c1.js', '/build/c2.js'], home: [], shop: [], product: [], checkout: [] }))();
		document.addEventListener = own;
	});
	afterEach(() => {
		for (const [t, f] of listening.splice(0)) document.removeEventListener(t, f, true);
		vi.useRealTimers();
	});

	it('they stop at the tap and start again, unchanged, once all of its code is there', () => {
		const before = document.body.innerHTML;
		tap('[aria-label]');
		expect(held()).toEqual(['SOURCE', 'below', 'gone']);
		document.querySelector('link')!.dispatchEvent(new Event('load'));
		expect(held()).toHaveLength(3);
		arrive();
		expect(held()).toEqual([]);
		expect(document.body.innerHTML.replace(/ (src|srcset)="[^"]*"/g, '')).toBe(before.replace(/ (src|srcset)="[^"]*"/g, ''));
		expect(document.querySelector('#below')!.getAttribute('srcset')).toBe('/a.png 320w');
		expect(document.querySelector('source')!.getAttribute('srcset')).toBe('/a.avif 320w');
	});

	it('a file that fails frees them too, a scroll does at once, and nothing holds them longer than 3 s', () => {
		tap('[aria-label]');
		window.dispatchEvent(new Event('scroll'));
		expect(held()).toEqual([]);
		tap('[aria-label]');
		expect(held()).toHaveLength(3);
		vi.advanceTimersByTime(3000);
		expect(held()).toEqual([]);
		tap('[aria-label]');
		document.querySelectorAll('link').forEach((l) => l.dispatchEvent(new Event('error')));
		expect(held()).toEqual([]);
	});

	it('a tap that needs no code, or whose code is there, stops nothing', () => {
		tap('#other');
		expect(held()).toEqual([]);
		tap('[aria-label]');
		arrive();
		tap('[aria-label]');
		expect(held()).toEqual([]);
	});

	it('a picture the page changed meanwhile keeps its new address', () => {
		tap('[aria-label]');
		document.querySelector('#below')!.setAttribute('src', '/new.png');
		arrive();
		expect(document.querySelector('#below')!.getAttribute('src')).toBe('/new.png');
	});
});
