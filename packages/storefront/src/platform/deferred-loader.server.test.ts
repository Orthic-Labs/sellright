import { describe, expect, it } from 'vitest';
import { deferredLoaderInjections, deferredLoaderScript } from './deferred-loader.server';

// Runs the bootstrap against a fake page and returns the handles a test needs.
function boot(readyState = 'interactive') {
	const added: Record<string, any>[] = [];
	const on: Record<string, ((e?: unknown) => void)[]> = {};
	const timers: [() => void, number][] = [];
	const log: string[] = [];
	const add = (t: string, f: (e?: unknown) => void) => (on[t] ||= []).push(f);
	const remove = (t: string, f: (e?: unknown) => void) => { on[t] = (on[t] || []).filter((x) => x !== f); };
	const doc = { readyState, createElement: () => ({}) as Record<string, any>, head: { appendChild: (e: Record<string, any>) => added.push(e) } };
	class Ev { constructor(public type: string) {} }
	new Function('document', 'addEventListener', 'removeEventListener', 'setTimeout', 'Event', deferredLoaderScript('/build/q.js'))(doc, add, remove, (f: () => void, ms: number) => timers.push([f, ms]), Ev);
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
			requestSubmit: () => log.push(`${name}:submit`),
			dispatchEvent: (e: Ev) => log.push(`${name}:${e.type}`),
			...extra,
		};
		node.closest = () => node;
		return node;
	};
	return { added, on, timers, log, fire, el };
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
		page.timers[0][0]();
		expect(page.added).toHaveLength(1);
	});

	it('clicks an early-tapped button once, whatever its type, and stops listening', () => {
		for (const button of [{ type: 'button' }, { type: 'submit', form: null }]) {
			const page = boot();
			page.fire('click', page.el('menu', button));
			page.fire('load');
			page.added[0].onload();
			expect(page.log).toEqual(['menu:click']);
			expect([page.on.click, page.on.submit, page.on.input, page.on.change]).toEqual([[], [], [], []]);
		}
	});

	it('leaves a form’s submit button and a real link to the browser; holds an href="#" link', () => {
		const page = boot();
		expect(page.fire('click', page.el('send', { type: 'submit', form: {} })).prevented).toBe(false);
		expect(page.fire('click', page.el('shop', { tagName: 'A' }, { href: '/shop/' })).prevented).toBe(false);
		expect(page.fire('click', page.el('forgot', { tagName: 'A' }, { href: '#' })).prevented).toBe(true);
		page.fire('load');
		page.added[0].onload();
		expect(page.log).toEqual(['forgot:click']);
	});

	it('stops a native submit, then sends it once with the typed values replayed first', () => {
		const page = boot();
		const form = page.el('signin', {}, { 'preventdefault:submit': '' });
		const password = page.el('password');
		page.fire('input', password);
		page.fire('change', password);
		expect(page.fire('submit', form).prevented).toBe(true);
		expect(page.fire('submit', form).prevented).toBe(true);
		page.fire('load');
		page.added[0].onload();
		expect(page.log).toEqual(['password:input', 'password:change', 'signin:submit']);
	});

	it('leaves a form without preventdefault:submit alone', () => {
		const page = boot();
		expect(page.fire('submit', page.el('search', {}, { action: '/search/' })).prevented).toBe(false);
		page.fire('load');
		page.added[0].onload();
		expect(page.log).toEqual([]);
	});

	it('waits for the parser before replaying, and keeps forms blocked until then', () => {
		const page = boot('loading');
		page.fire('pointerdown');
		page.added[0].onload();
		expect(page.fire('submit', page.el('signin', {}, { 'preventdefault:submit': '' })).prevented).toBe(true);
		page.fire('DOMContentLoaded');
		expect(page.log).toEqual(['signin:submit']);
	});

	it('emits only the bootstrap (no preload), carrying the nonce only when there is one', () => {
		const tags = deferredLoaderInjections('/build/q-l.js', 'N1');
		expect(tags.map((t) => t.tag)).toEqual(['script']);
		expect(tags[0].attributes?.nonce).toBe('N1');
		expect(deferredLoaderInjections('/build/q-l.js', undefined)[0].attributes).not.toHaveProperty('nonce');
	});
});
