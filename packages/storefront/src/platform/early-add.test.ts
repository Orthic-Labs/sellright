// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { LEGACY_CART_KEY } from '~/services/CartService';
import { clearEarlyAdding, earlyAddScriptSource, takeEarlyAdd, tappedSku } from './early-add';
import { buildEarlyReadsPlan, earlyReadsScriptTag, type EarlyReadsContext } from './early-reads';

const STOCK = '/v1/shop/catalog/products/oni/stock', VALUES = '/api/live/product-values/?slug=oni';
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
const settle = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); await new Promise((r) => setTimeout(r)); };
type W = Record<string, unknown>;
const w = window as unknown as W;
let posts: { url: string; body: unknown }[];
let answer: () => Promise<Response>;

/** Every document listener the script adds, so that one test's script does not see the next one's taps. */
let added: [EventTarget, string, EventListener, boolean | undefined][];

function start(over: { stock?: unknown; values?: unknown; v?: string | null; html?: string } = {}) {
	const reads: Record<string, Promise<Response>> = {
		[STOCK]: Promise.resolve(json(over.stock ?? { variants: [{ sku: 'RED-S', inStock: true, backorder: false }, { sku: 'RED-M', inStock: false, backorder: false }, { sku: 'BLUE-S', inStock: true, backorder: true }] })),
		[VALUES]: Promise.resolve(json(over.values ?? { variants: ['RED-S', 'RED-M', 'BLUE-S'].map((sku) => ({ sku, price: 4000, preOrderPrice: null })) })),
	};
	w.__srEarly = { h: '/products/oni/', r: reads };
	document.body.innerHTML = over.html ?? `<main data-live-sku="RED-S RED-M BLUE-S">
		<div><button id="red" data-live-sku="RED-S RED-M">Red</button><button id="blue" data-live-sku="BLUE-S">Blue</button></div>
		<div><button id="s" data-live-sku="RED-S BLUE-S">S</button><button id="m" data-live-sku="RED-M">M</button></div>
		<button id="add" data-early-add="2">Select options</button></main>`;
	window.eval(earlyAddScriptSource({ s: [STOCK], v: over.v === undefined ? VALUES : over.v }));
}
const hold = (...ids: string[]) => ids.forEach((id) => document.getElementById(id)!.setAttribute('data-held', ''));
const add = () => document.getElementById('add')!;
const tap = async () => { add().click(); await settle(); };

beforeEach(() => {
	added = [];
	for (const target of [document, window]) {
		const real = target.addEventListener.bind(target);
		vi.spyOn(target, 'addEventListener').mockImplementation((type: string, fn: unknown, opts?: unknown) => { added.push([target, type, fn as EventListener, opts as boolean]); real(type, fn as EventListener, opts as boolean); });
	}
	posts = [];
	answer = () => Promise.resolve(json({ token: 'tok_new', lines: [{ sku: 'RED-S', quantity: 1, available: true }] }));
	vi.stubGlobal('fetch', vi.fn((url: string, init: RequestInit) => { posts.push({ url, body: JSON.parse(String(init.body)) }); return answer(); }));
	Object.defineProperty(navigator, 'locks', { value: {}, configurable: true });
	localStorage.clear();
	document.cookie = 'sr_cart=; Path=/; Max-Age=0';
	document.cookie = 'countryCode=; Path=/; Max-Age=0';
});
afterEach(() => { for (const [t, type, fn, o] of added) t.removeEventListener(type, fn, o); vi.restoreAllMocks(); vi.unstubAllGlobals(); delete w._qwikEv; delete w.__srEarly; });

describe('#617: the first add, sent before Qwik has loaded', () => {
	it('sends the one SKU the tapped options name, once, and shows the answer; no cookie yet', async () => {
		start(); await settle(); hold('red', 's');
		add().click();
		expect(add().getAttribute('data-adding')).toBe('1');
		await settle();
		expect(posts).toEqual([{ url: '/v1/shop/cart', body: { items: [{ sku: 'RED-S', quantity: 1 }], shipCountry: 'US' } }]);
		expect(add().getAttribute('data-adding')).toBe('done');
		expect(document.cookie).not.toContain('sr_cart');
		await tap();
		expect(posts).toHaveLength(1);
		const taken = takeEarlyAdd()!;
		expect(taken).toMatchObject({ sku: 'RED-S', quantity: 1, country: 'US' });
		expect(await taken.p).toMatchObject({ token: 'tok_new' });
		expect(takeEarlyAdd()).toBeNull();
		clearEarlyAdding();
		expect(add().hasAttribute('data-adding')).toBe(false);
	});

	it('says nothing and sends nothing while a choice is missing or impossible', async () => {
		start(); await settle();
		await tap(); hold('red'); await tap();
		expect(add().hasAttribute('data-adding')).toBe(false);
		document.getElementById('red')!.removeAttribute('data-held'); hold('blue', 'm'); await tap(); // no such variant
		expect(add().hasAttribute('data-adding')).toBe(false);
		expect(posts).toEqual([]);
	});

	it.each([
		['sold out', {}, ['red', 'm']],
		['a backorder', {}, ['blue', 's']],
		['a pre-order', { values: { variants: [{ sku: 'RED-S', preOrderPrice: 3000 }] } }, ['red', 's']],
		['a failed stock read', { stock: { error: 'x' } }, ['red', 's']],
		['a failed values read', { values: { error: 'x' } }, ['red', 's']],
	])('leaves %s to the page', async (_name, over, held) => {
		start(over); await settle(); hold(...held); await tap();
		expect(posts).toEqual([]);
		expect(takeEarlyAdd()).toBeNull();
	});

	it.each([
		['a cart', () => { document.cookie = 'sr_cart=tok_old; Path=/'; }],
		['a __Host- session', () => vi.spyOn(document, 'cookie', 'get').mockReturnValue('__Host-sr_cust_csrf=abc')],
		['a saved cart', () => localStorage.setItem(LEGACY_CART_KEY, '{}')],
		['a cart with codes', () => localStorage.setItem('sr_cart_intent', '{}')],
		['no Web Locks', () => Object.defineProperty(navigator, 'locks', { value: undefined, configurable: true })],
		['Qwik already live', () => { w._qwikEv = { roots: new Set() }; }],
	])('leaves the add to the page with %s', async (_name, given) => {
		given(); start(); await settle(); hold('red', 's'); await tap();
		expect(posts).toEqual([]);
	});

	it('a refused or failed request says "adding" on, for the page to answer', async () => {
		for (const bad of [() => Promise.resolve(json({}, 409)), () => Promise.reject(new Error('offline')), () => Promise.resolve(json({ token: 't', lines: [{ sku: 'RED-S', available: false }] }))]) {
			answer = bad; start(); await settle(); hold('red', 's'); await tap();
			expect(add().getAttribute('data-adding')).toBe('1');
			await expect(takeEarlyAdd()!.p).resolves.toSatisfy((x: unknown) => x === null || typeof x === 'object');
			for (const [t, type, fn, o] of added.splice(0)) t.removeEventListener(type, fn, o);
		}
	});

	it("a brand's own button: its own SKU, the stored country, no values read on a render that knew them", async () => {
		localStorage.setItem('sr_country_pref', JSON.stringify({ countryCode: 'DE', source: 'explicit' }));
		start({ v: null, html: '<button id="add" data-early-add="0" data-live-sku="RED-S">Add</button>' }); await settle(); await tap();
		expect(posts[0]!.body).toEqual({ items: [{ sku: 'RED-S', quantity: 1 }], shipCountry: 'DE' });
	});

	it("a brand's shop page: pre-orders come from its products' live values", async () => {
		const html = '<button id="add" data-early-add="0" data-live-sku="RED-S">Add</button>';
		start({ html, values: { detail: [{ variants: [{ sku: 'BLUE-S' }] }, { variants: [{ sku: 'RED-S', isPreOrder: true }] }] } }); await settle(); await tap();
		expect(posts).toEqual([]);
		for (const [t, type, fn, o] of added.splice(0)) t.removeEventListener(type, fn, o);
		start({ html, values: { detail: [{ variants: [{ sku: 'RED-S', isPreOrder: false }] }] } }); await settle(); await tap();
		expect(posts).toHaveLength(1);
	});

	it('leaving after "added" keeps the cart until the page has taken the add over', async () => {
		start(); await settle(); hold('red', 's'); await tap();
		const add = (w.__srEarly as { add?: unknown }).add;
		expect(takeEarlyAdd()).toBe(add);
		window.dispatchEvent(new Event('pagehide'));
		expect(document.cookie).not.toContain('sr_cart');
		(w.__srEarly as { add?: unknown }).add = add;
		w._qwikEv = { roots: new Set() };
		window.dispatchEvent(new Event('pagehide'));
		expect(document.cookie).toContain('sr_cart=tok_new');
		expect(takeEarlyAdd()!.left).toBe(true);
	});

	it('the button remembers what its tap was for: the SKU, an incomplete choice, or not known', async () => {
		const at = () => tappedSku(add() as unknown as Event);
		start(); await settle();
		await tap(); expect(at()).toBeNull();
		document.getElementById('red')!.click();
		await tap(); expect(at()).toBeNull();
		document.getElementById('s')!.click(); // tapped, but its stock was not known yet: not held
		await tap(); expect(at()).toBeUndefined();
		hold('red', 's');
		await tap(); expect(at()).toBe('RED-S');
		expect(tappedSku(undefined)).toBeUndefined();
	});

	it("a brand's button that lists the SKUs of all sizes takes the one of the held size", async () => {
		start({ html: '<div><button id="s" data-live-sku="RED-S">S</button><button id="m" data-live-sku="RED-M">M</button></div><button id="add" data-early-add="1" data-live-sku="RED-S RED-M">Add</button>' });
		await settle(); await tap(); expect(posts).toEqual([]);
		hold('s'); await tap();
		expect(posts.map((p) => p.body)).toEqual([{ items: [{ sku: 'RED-S', quantity: 1 }], shipCountry: 'US' }]);
	});

	it.each([['1', 'RED-S RED-M', 's'], ['0', 'RED-S', null]])('a swatch without SKUs tapped first: the button (%s) still names the old colour, so the page decides', async (n, skus, size) => {
		start({ html: `<div><button id="blue" class="swatch">Blue</button></div><div><button id="s" data-live-sku="RED-S">S</button></div><button id="add" data-early-add="${n}" data-live-sku="${skus}">Add</button>` });
		await settle(); document.getElementById('blue')!.click();
		if (size) { document.getElementById(size)!.click(); hold(size); }
		await tap();
		expect(posts).toEqual([]);
		expect(tappedSku(add() as unknown as Event)).toBeUndefined();
		expect(add().hasAttribute('data-adding')).toBe(false);
	});

	it('an option tapped on a page whose button names one SKU, or a select changed: the page decides', async () => {
		const html = '<div><button id="m" data-live-sku="RED-M">M</button></div><select id="q"><option>1</option></select><button id="add" data-early-add="0" data-live-sku="RED-S">Add</button>';
		for (const other of [() => document.getElementById('m')!.click(), () => document.getElementById('q')!.dispatchEvent(new Event('change', { bubbles: true }))]) {
			for (const [t, type, fn, o] of added.splice(0)) t.removeEventListener(type, fn, o);
			start({ html }); await settle(); other(); await tap();
			expect(posts).toEqual([]);
			expect(tappedSku(add() as unknown as Event)).toBeUndefined();
		}
	});

	it('is planned for the renders with stock marks, with the values read of a cached product page', () => {
		const ctx = { productPrefix: 'products', shell: true, brandHome: false, brandShop: false, brandProduct: false, homeSpotlightSlug: null, detailSlugs: [], shopLiveListing: false } as EarlyReadsContext;
		expect(buildEarlyReadsPlan('/products/oni/', ctx).add).toEqual({ s: [STOCK], v: VALUES });
		expect(buildEarlyReadsPlan('/products/oni/', { ...ctx, shell: false }).add).toBeUndefined();
		expect(buildEarlyReadsPlan('/products/oni/', { ...ctx, brandProduct: true }).add).toEqual({ s: [STOCK], v: '/api/live/product-live/?slug=oni' });
		expect(buildEarlyReadsPlan('/products/oni/', { ...ctx, brandProduct: true, shell: false }).add).toEqual({ s: [STOCK], v: null });
		expect(buildEarlyReadsPlan('/checkout/', ctx).add).toBeUndefined();
		expect(buildEarlyReadsPlan('/shop/', ctx).add).toBeUndefined();
		expect(buildEarlyReadsPlan('/shop/', { ...ctx, brandShop: true, detailSlugs: ['oni'] }).add).toEqual({ s: [STOCK], v: '/api/live/shop-configurator/' });
		expect(earlyReadsScriptTag(buildEarlyReadsPlan('/products/oni/', ctx))).toContain('data-early-add');
	});
});
