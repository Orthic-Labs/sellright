import { describe, expect, it } from 'vitest';
import { LOADER_LOST_TEXT, deferredLoaderInjections, deferredLoaderScript } from './deferred-loader.server';

// Runs the bootstrap against a fake page and returns the handles a test needs.
function boot(readyState = 'interactive') {
	const added: Record<string, any>[] = [];
	const shown: any[] = [];
	const on: Record<string, ((e?: unknown) => void)[]> = {};
	const timers: [() => void, number][] = [];
	const log: string[] = [];
	const win: Record<string, any> = { _qwikEv: ['e:click'] };
	const add = (t: string, f: (e?: unknown) => void) => (on[t] ||= []).push(f);
	const remove = (t: string, f: (e?: unknown) => void) => { on[t] = (on[t] || []).filter((x) => x !== f); };
	const createElement = () => {
		const node: any = { style: {}, attrs: {}, setAttribute: (k: string, v: string) => { node.attrs[k] = v; }, appendChild: (c: any) => { node.child = c; }, remove: () => shown.splice(shown.indexOf(node), 1) };
		return node;
	};
	const doc = { readyState, createElement, head: { appendChild: (e: Record<string, any>) => added.push(e) }, body: { appendChild: (e: any) => shown.push(e) } };
	class Ev { constructor(public type: string) {} }
	new Function('window', 'document', 'location', 'addEventListener', 'removeEventListener', 'setTimeout', 'Event', deferredLoaderScript('/build/q.js'))(
		win, doc, { href: 'https://shop.test/p/#top' }, add, remove, (f: () => void, ms: number) => timers.push([f, ms]), Ev);
	const fire = (t: string, target?: unknown, submitter?: unknown) => {
		const e = { target, submitter, prevented: false, preventDefault() { this.prevented = true; } };
		[...(on[t] || [])].forEach((f) => f(e));
		return e;
	};
	// A fake element: matches itself in closest(), records what is done to it.
	const el = (name: string, extra: Record<string, unknown> = {}, attrs: Record<string, string> = {}) => {
		const node: any = {
			isConnected: true,
			tagName: 'BUTTON',
			getAttribute: (k: string) => attrs[k] ?? null,
			hasAttribute: (k: string) => k in attrs,
			click: () => log.push(`${name}:click`),
			requestSubmit: (by: any) => log.push(`${name}:submit${by ? `(${by.name})` : ''}`),
			dispatchEvent: (e: Ev) => log.push(`${name}:${e.type}`),
			...extra,
		};
		node.closest = () => node;
		return node;
	};
	const button = (name: string) => el(name, { type: 'button' });
	const form = (name: string) => el(name, {}, { 'preventdefault:submit': '' });
	/** The newest loader script arrives; Qwik starts unless `live` is false. */
	const arrive = (live = true) => { if (live) win._qwikEv = { roots: new Set() }; added[added.length - 1].onload(); };
	/** Runs the waiting timers of that length. */
	const wait = (ms: number) => timers.filter(([, m]) => m === ms).forEach((t) => { timers.splice(timers.indexOf(t), 1); t[0](); });
	return { added, shown, on, timers, log, fire, el, button, form, arrive, wait };
}

describe('#425 deferred Qwik loader', () => {
	it('adds the loader module only after window load, an interaction or 4 s', () => {
		const page = boot();
		expect(page.added).toEqual([]);
		expect(page.timers.map(([, ms]) => ms)).toEqual([4000]);
		page.fire('load');
		expect(page.added.map((e) => [e.type, e.src])).toEqual([['module', '/build/q.js']]);
	});

	it('adds it once even if every trigger fires', () => {
		const page = boot();
		['pointerdown', 'keydown', 'touchstart', 'load'].forEach((t) => page.fire(t));
		page.wait(4000);
		expect(page.added).toHaveLength(1);
	});

	it('clicks an early-tapped button once, whatever its type, and stops listening', () => {
		for (const button of [{ type: 'button' }, { type: 'submit', form: null }]) {
			const page = boot();
			page.fire('click', page.el('menu', button));
			page.fire('load');
			page.arrive();
			expect(page.log).toEqual(['menu:click']);
			expect([page.on.click, page.on.submit, page.on.input, page.on.change]).toEqual([[], [], [], []]);
			expect(page.shown).toEqual([]);
		}
	});

	it('a replayed tap carries what it was for at that moment (#617)', () => {
		const page = boot();
		const seen: unknown[] = [];
		const add: any = page.button('add'), size = page.button('size');
		add.click = () => { const e = page.fire('click', add) as { srAdd?: unknown }; seen.push(e.srAdd); };
		add.srAdd = null; page.fire('click', add);
		page.fire('click', size);
		add.srAdd = 'RED-S'; page.fire('click', add); page.fire('click', add);
		page.fire('click', size);
		add.srAdd = undefined; page.fire('click', add);
		page.fire('load');
		page.arrive();
		expect(seen).toEqual([null, 'RED-S', undefined]);
		expect(page.on.click).toEqual([]);
	});

	it('keeps every distinct action, in the order it happened', () => {
		const page = boot();
		const size = page.button('size'), news = page.form('news'), email = page.el('email'), menu = page.button('menu'), track = page.form('track');
		page.fire('click', size);
		page.fire('input', email);
		page.fire('change', email);
		page.fire('submit', news, page.el('send', { name: 'send' }));
		page.fire('click', menu);
		page.fire('submit', track);
		page.fire('click', size);
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual(['size:click', 'email:input', 'email:change', 'news:submit(send)', 'menu:click', 'track:submit', 'size:click']);
	});

	it('replays a submit before the tap that followed it', () => {
		const page = boot();
		page.fire('submit', page.form('news'));
		page.fire('click', page.button('menu'));
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual(['news:submit', 'menu:click']);
	});

	it('counts immediate repeats on the same control once, and only those', () => {
		const page = boot();
		const menu = page.button('menu'), filter = page.button('filter'), news = page.form('news');
		[menu, menu, menu, filter, menu].forEach((b) => page.fire('click', b));
		expect(page.fire('submit', news).prevented).toBe(true);
		expect(page.fire('submit', news).prevented).toBe(true);
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual(['menu:click', 'filter:click', 'menu:click', 'news:submit']);
	});

	it('leaves a form’s submit button and a real link to the browser; holds an href="#" link', () => {
		const page = boot();
		expect(page.fire('click', page.el('send', { type: 'submit', form: {} })).prevented).toBe(false);
		expect(page.fire('click', page.el('shop', { tagName: 'A' }, { href: '/shop/' })).prevented).toBe(false);
		expect(page.fire('click', page.el('forgot', { tagName: 'A' }, { href: '#' })).prevented).toBe(true);
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual(['forgot:click']);
	});

	it('leaves a form without preventdefault:submit alone', () => {
		const page = boot();
		expect(page.fire('submit', page.el('search', {}, { action: '/search/' })).prevented).toBe(false);
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual([]);
	});

	it('skips an element that has left the page, not what came after it', () => {
		const page = boot();
		const gone = page.button('gone');
		page.fire('click', gone);
		page.fire('click', page.button('menu'));
		gone.isConnected = false;
		page.fire('load');
		page.arrive();
		expect(page.log).toEqual(['menu:click']);
	});

	it('waits for the parser before replaying, and keeps forms held until then', () => {
		const page = boot('loading');
		page.fire('pointerdown');
		page.arrive();
		expect(page.fire('submit', page.form('signin')).prevented).toBe(true);
		page.fire('DOMContentLoaded');
		expect(page.log).toEqual(['signin:submit']);
	});

	it('tries a failed or broken loader again under a new address, then replays', () => {
		const page = boot();
		page.fire('submit', page.form('signin'));
		page.fire('load');
		page.added[0].onerror();
		page.wait(1000);
		page.arrive(false); // loaded, but Qwik did not start
		expect(page.log).toEqual([]);
		page.wait(2000);
		expect(page.added.map((e) => e.src)).toEqual(['/build/q.js', '/build/q.js?retry=1', '/build/q.js?retry=2']);
		page.arrive();
		expect(page.log).toEqual(['signin:submit']);
		expect(page.shown).toEqual([]);
	});

	it('says so when the loader never comes, and still holds the form', () => {
		const page = boot();
		page.fire('load');
		page.added[0].onerror();
		page.wait(1000);
		page.added[1].onerror();
		page.wait(2000);
		page.added[2].onerror();
		expect(page.added).toHaveLength(3);
		expect(page.shown).toHaveLength(1); // at once: the page may have nothing to tap yet
		expect(page.fire('submit', page.form('news')).prevented).toBe(true);
		page.fire('click', page.button('menu'));
		expect(page.shown).toHaveLength(1);
		expect([page.shown[0].attrs.role, page.shown[0].textContent.trim(), page.shown[0].child.href]).toEqual(['alert', LOADER_LOST_TEXT, 'https://shop.test/p/']);
		expect(page.log).toEqual([]);
	});

	it('shows the notice for a loader that hangs, and takes it back when the loader arrives after all', () => {
		const page = boot();
		page.fire('click', page.button('menu'));
		page.fire('pointerdown');
		page.wait(10000);
		expect(page.shown).toHaveLength(1);
		page.arrive();
		expect(page.shown).toEqual([]);
		expect(page.log).toEqual(['menu:click']);
	});

	it('emits only the bootstrap (no preload), carrying the nonce only when there is one', () => {
		const tags = deferredLoaderInjections('/build/q-l.js', 'N1');
		expect(tags.map((t) => t.tag)).toEqual(['script']);
		expect(tags[0].attributes?.nonce).toBe('N1');
		expect(deferredLoaderInjections('/build/q-l.js', undefined)[0].attributes).not.toHaveProperty('nonce');
	});
});
