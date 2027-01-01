// DP-5 / DP-6: the shop reveal script and the checkout summary paint script (platform/early-paint.ts), run in jsdom against the markup the
// shell routes send, with the live reads stubbed. What matters: no out-of-stock card is ever un-gated, a failed read paints nothing, the
// Qwik consumer still takes the original early response, and nothing the shell sends depends on the visitor.
import { createHash } from 'node:crypto';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
	buildEarlyReadsPlan,
	earlyPaintScriptSource,
	earlyReadsScriptSource,
	earlyReadsScriptTag,
	CHECKOUT_SUMMARY_URL,
	takeEarlyRead,
	EARLY_READS_GLOBAL,
	SHOP_CONFIG_URL,
	type EarlyReadsContext,
} from './early-reads';
import { buildCsp, executableInlineScripts, inlineScriptHashSources, withScriptHashes } from '~/utils/csp';
import { CHECKOUT_STYLES } from '~/routes/checkout/checkout-styles';

const damned: EarlyReadsContext = {
	productPrefix: 'products', shell: true, brandHome: true, brandShop: false, brandProduct: false,
	homeSpotlightSlug: 'pocket-fixed-blade', detailSlugs: [], shopLiveListing: false,
};
const rotten: EarlyReadsContext = {
	productPrefix: 'shop', shell: true, brandHome: true, brandShop: true, brandProduct: true,
	homeSpotlightSlug: null, detailSlugs: ['shortsleeveshirt'], shopLiveListing: true,
};

type W = Record<string, unknown>;
const store = () => (window as unknown as W)[EARLY_READS_GLOBAL] as { r: Record<string, Promise<Response>> } | undefined;
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });
const clearCookies = () => { for (const c of document.cookie.split(';')) { const n = c.split('=')[0]!.trim(); if (n) document.cookie = `${n}=; Max-Age=0; Path=/`; } };
const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));

beforeEach(() => {
	delete (window as unknown as W)[EARLY_READS_GLOBAL];
	clearCookies();
	localStorage.clear();
	document.body.innerHTML = '';
	document.documentElement.removeAttribute('data-sr-shop-slow');
	window.history.replaceState(null, '', '/');
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	delete (document as unknown as { readyState?: string }).readyState;
});

describe('plan: which render gets a paint script', () => {
	it('shell /checkout/ and the shell grid of /shop/ (#601: prices); dynamic, excluded and license renders get none', () => {
		expect(buildEarlyReadsPlan('/shop/', damned).paint).toEqual({ kind: 'shop-prices', k: '/api/live/shop-catalog/', rg: 0 });
		expect(buildEarlyReadsPlan('/shop/', { ...damned, shopPriceRange: true }).paint).toMatchObject({ rg: 1 });
		expect(buildEarlyReadsPlan('/shop/', { ...damned, license: true }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/checkout/', damned).paint).toMatchObject({ kind: 'checkout' });
		expect(buildEarlyReadsPlan('/shop/', { ...damned, shell: false }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/checkout/', { ...damned, shell: false }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/shop/', rotten).paint).toEqual({ kind: 'brand-shop-prices', k: '/api/live/shop-configurator/' });
		expect(buildEarlyReadsPlan('/shop/', { ...rotten, shell: false }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/shop/oni/', rotten).paint).toEqual({ kind: 'brand-shop-prices', k: '/api/live/product-live/?slug=oni' });
		expect(buildEarlyReadsPlan('/shop/oni/', { ...rotten, shell: false }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/checkout/', { ...damned, license: true }).paint).toBeUndefined();
		expect(buildEarlyReadsPlan('/products/oni/', damned).paint).toEqual({ kind: 'product-price', k: '/api/live/product-values/?slug=oni' });
		for (const p of ['/', '/blog/', '/shop/oni/']) expect(buildEarlyReadsPlan(p, damned).paint, p).toBeUndefined();
	});
	it('the tag carries the reads script and then the paint script; a plan without paint has one script', () => {
		const plan = buildEarlyReadsPlan('/checkout/', damned);
		expect(executableInlineScripts(earlyReadsScriptTag(plan))).toEqual([earlyReadsScriptSource(plan), earlyPaintScriptSource(plan)]);
		expect(executableInlineScripts(earlyReadsScriptTag(buildEarlyReadsPlan('/', damned)))).toHaveLength(1);
	});
	it('a shell render allows both scripts by sha256; a nonce render nonces both (CSP)', () => {
		const sha = (t: string) => createHash('sha256').update(t, 'utf8').digest('base64');
		for (const path of ['/checkout/', '/shop/']) {
			const plan = buildEarlyReadsPlan(path, damned);
			const csp = withScriptHashes(buildCsp({ nonce: undefined }), inlineScriptHashSources(earlyReadsScriptTag(plan), sha));
			for (const src of [earlyReadsScriptSource(plan), earlyPaintScriptSource(plan)!]) expect(csp, path).toContain(`'sha256-${sha(src)}'`);
			const scriptSrc = csp.split('; ').find((d) => d.startsWith('script-src '))!;
			expect(scriptSrc, path).not.toMatch(/unsafe-inline|nonce-/);
			expect(earlyReadsScriptTag(plan, 'abc').match(/<script nonce="abc">/g), path).toHaveLength(2);
		}
	});
	it('the paint scripts carry no price, stock value or visitor value (the shell is identical for every visitor) and are safe inside <script>', () => {
		for (const path of ['/checkout/', '/shop/']) {
			const src = earlyPaintScriptSource(buildEarlyReadsPlan(path, damned))!;
			expect(src).not.toContain('</script');
			expect(src).not.toMatch(/[$€£₹]\s?\d/); // edge-conformance's currency scan
			expect(src).not.toMatch(/"(?:price|priceWithTax|minPrice|maxPrice|salePrice|unitPrice|stockLevel)"\s*:/);
			expect(src).not.toMatch(/"inStock"\s*:\s*true/);
			expect(src).not.toMatch(/sessionStorage|localStorage\.setItem|document\.cookie\s*=/); // LOCKED: nothing stock-like is stored
		}
	});
});

// ---------------------------------------------------------------------------------------------------- shop prices

describe('#601 shop prices: before hydration, in an attribute', () => {
	const KEY = '/api/live/shop-catalog/';
	const card = (slug: string) => `<div data-slug="${slug}"><div data-price-pending=""><div aria-hidden="true" style="visibility: hidden">    </div></div></div>`;
	const grid = (...slugs: string[]) => { document.body.innerHTML = `<div data-listing-pending="">${slugs.map(card).join('')}</div>`; };
	const shown = () => Object.fromEntries([...document.querySelectorAll('[data-slug]')].map((c) => [c.getAttribute('data-slug'), c.querySelector('[data-p]')?.getAttribute('data-p') ?? null]));
	const products = [
		{ slug: 'plain', minPrice: 2500, maxPrice: 4000, inStock: true, pricingVariant: null },
		{ slug: 'cents', minPrice: 1, maxPrice: 1, inStock: false, pricingVariant: { price: 123450, salePrice: null, preOrderPrice: null, isPreOrder: false } },
		{ slug: 'sale', minPrice: 2500, maxPrice: 2500, inStock: true, pricingVariant: { price: 2500, salePrice: 2000, preOrderPrice: null, isPreOrder: false } },
		{ slug: 'pre', minPrice: 2500, maxPrice: 2500, inStock: true, pricingVariant: { price: 2500, salePrice: null, preOrderPrice: 2000, isPreOrder: true } },
		{ slug: 'none', minPrice: null, maxPrice: null, inStock: false, pricingVariant: null },
	];
	const run = (res: Promise<Response>, over: Partial<EarlyReadsContext> = {}) => {
		window.history.replaceState(null, '', '/shop/');
		(window as unknown as W)[EARLY_READS_GLOBAL] = { h: '/shop/', r: { [KEY]: res } };
		window.eval(earlyPaintScriptSource(buildEarlyReadsPlan('/shop/', { ...damned, ...over }))!);
	};

	it('shows plain prices as the card will, leaves sale, pre-order and unpriced cards alone, and changes no text', async () => {
		grid('plain', 'cents', 'sale', 'pre', 'none', 'unknown');
		const text = document.body.textContent;
		run(Promise.resolve(json({ products })));
		await tick();
		expect(shown()).toEqual({ plain: '$25', cents: '$1,234.50', sale: null, pre: null, none: null, unknown: null });
		expect(document.body.textContent).toBe(text);
		expect(document.body.innerHTML).not.toMatch(/stock/i);
	});
	it('cards parsed after the answer are filled as they arrive, without waiting for the end of the document', async () => {
		Object.defineProperty(document, 'readyState', { configurable: true, value: 'loading' });
		run(Promise.resolve(json({ products })));
		await tick();
		grid('plain');
		await tick();
		expect(shown()).toEqual({ plain: '$25' });
		document.dispatchEvent(new Event('DOMContentLoaded'));
		grid('plain');
		await tick();
		expect(shown()).toEqual({ plain: null }); // the page is complete: it no longer watches
	});
	it('a range shop shows the range, also for cards that are only there at the end of the document', async () => {
		run(Promise.resolve(json({ products })), { shopPriceRange: true });
		await tick();
		grid('plain', 'cents');
		document.dispatchEvent(new Event('DOMContentLoaded'));
		expect(shown()).toEqual({ plain: '$25 - $40', cents: '$1,234.50' });
	});
	it('the page still takes the original answer; a failed read shows nothing', async () => {
		grid('plain');
		run(Promise.resolve(json({ products })));
		await tick();
		expect(((await (await takeEarlyRead(KEY)!).json()) as { products: unknown[] }).products).toHaveLength(5);
		grid('plain');
		run(Promise.resolve(json({}, 500)));
		run(Promise.reject(new Error('offline')));
		await tick();
		expect(shown()).toEqual({ plain: null });
	});
	it('does nothing outside the pending grid: a card the framework has filled keeps its price', async () => {
		document.body.innerHTML = card('plain');
		run(Promise.resolve(json({ products })));
		await tick();
		expect(shown()).toEqual({ plain: null });
	});
});

// ---------------------------------------------------------------------------------------------------- checkout

const TOKEN = 'tok-1';
const line = (over: Record<string, unknown> = {}) => ({ sku: 'S1', name: 'Oni - Large', productName: 'Oni', productSlug: 'oni', quantity: 2, lineSubtotal: 9000, available: true, availableQuantity: null, image: 'a/oni.jpg', ...over });
/** The /api/live/checkout-summary/ answer. */
const sum = (c: unknown, status = 200) => json({ cart: c }, status);
const cart = (over: Record<string, unknown> = {}) => ({ token: TOKEN, status: 'active', pricingIntent: 'checkout', currency: 'USD', subtotal: 9000, discountTotal: 0, shippingTotal: 500, grandTotal: 9500, quoteHash: 'qh', coupons: [], lines: [line()], ...over });

/** The shell checkout's three empty paint hosts, each before its Qwik skeleton, as CheckoutOrderSummary renders them. */
const checkoutHtml = '<span data-sr-host="total"></span><span data-sr-skel=""></span><div data-sr-host="lines"></div><div data-sr-skel=""></div><div data-sr-host="totals"></div><div data-sr-skel=""></div>';
const host = (n: string) => document.querySelector(`[data-sr-host="${n}"]`)!;
const hostText = (n: string) => host(n).shadowRoot!.lastElementChild!.textContent;
const painted = (n: string) => host(n).hasAttribute('data-painted');

async function startCheckout(answer: () => Promise<Response>, setup: () => void = () => {}, ctx: EarlyReadsContext = damned) {
	delete (window as unknown as W)[EARLY_READS_GLOBAL];
	document.body.innerHTML = checkoutHtml;
	document.cookie = `sr_cart=${TOKEN}; Path=/`;
	setup();
	window.history.replaceState(null, '', '/checkout/');
	vi.stubGlobal('fetch', vi.fn((u: string) => (u === CHECKOUT_SUMMARY_URL ? answer() : u.startsWith('/v1/shop/cart/') ? Promise.resolve(json(cart())) : Promise.resolve(json({})))));
	const plan = buildEarlyReadsPlan('/checkout/', { ...ctx, assetDomain: 'damned.test', assetRev: 3 });
	new Function(earlyReadsScriptSource(plan))();
	new Function(earlyPaintScriptSource(plan)!)();
	await tick();
}

describe('DP-5 checkout summary paint: before hydration, into shadow-DOM hosts', () => {
	it('paints the lines, the totals and the order total from the live cart read', async () => {
		await startCheckout(() => Promise.resolve(sum(cart())));
		for (const h of ['total', 'lines', 'totals']) expect(painted(h), h).toBe(true);
		expect(hostText('total')).toBe('$95.00');
		const lines = host('lines').shadowRoot!;
		expect(lines.querySelectorAll('li')).toHaveLength(1);
		expect(lines.querySelector('h3')!.textContent).toBe('Oni');
		expect(lines.querySelector('.v')!.textContent).toBe('Oni / Large'); // = CartContents: normalizeOptionSeparators(line.name)
		expect(lines.querySelector('.q')!.textContent).toBe('Qty 2');
		expect(lines.querySelector('.p')!.textContent).toBe('$90');
		const img = lines.querySelector('img')!;
		expect(img.getAttribute('loading')).toBe('eager');
		expect(img.getAttribute('fetchpriority')).toBe('high');
		expect(lines.querySelector('source[type="image/avif"]')!.getAttribute('srcset')).toBe('/assets/a/oni.jpg?preset=thumb&format=avif&q=75&r=3 160w, /assets/a/oni.jpg?preset=card&format=avif&q=75&r=3 320w');
		expect([...host('totals').shadowRoot!.querySelectorAll('.t')].map((r) => r.textContent)).toEqual(['Subtotal$90', 'Shipping$5', 'Total$95']);
	});
	it('#836: the points line, as the loaded summary shows it; none while the cart earns nothing', async () => {
		await startCheckout(() => Promise.resolve(sum(cart({ pointsToEarn: 1115 } as never))));
		expect(host('totals').shadowRoot!.querySelector('.pt')!.textContent).toBe('Earn 1,115 points with this order (signed-in customers)');
		await startCheckout(() => Promise.resolve(sum(cart())));
		expect(host('totals').shadowRoot!.querySelector('.pt')).toBeNull();
	});
	it('#446: a backorder line paints its ship label (fallback without one) and the order sentence once; no backorder paints neither', async () => {
		await startCheckout(() => Promise.resolve(sum(cart({ lines: [line({ backorder: true, shipLabel: 'Ships in 3 weeks' }), line({ sku: 'S2', backorder: true, shipLabel: null }), line({ sku: 'S3' })] }))));
		const lines = host('lines').shadowRoot!;
		expect([...lines.querySelectorAll('.bo')].map((n) => n.textContent)).toEqual(['Ships in 3 weeks', 'Ships later']);
		expect([...lines.querySelectorAll('.n')].map((n) => n.textContent)).toEqual(['Your whole order ships together when these items arrive.']);
	});
	it('#446: a backorder label is text, never markup', async () => {
		await startCheckout(() => Promise.resolve(sum(cart({ lines: [line({ backorder: true, shipLabel: '<img src=x onerror=1>' })] }))));
		const lines = host('lines').shadowRoot!;
		expect(lines.querySelector('.bo img')).toBeNull();
		expect(lines.querySelector('.bo')!.textContent).toBe('<img src=x onerror=1>');
	});
	it('#446: without backorder lines the painted summary has no notice', async () => {
		await startCheckout(() => Promise.resolve(sum(cart())));
		const lines = host('lines').shadowRoot!;
		expect(lines.querySelector('.bo')).toBeNull();
		expect(lines.querySelector('.n')).toBeNull();
	});
	it('a painted host hides the Qwik skeleton beside it (CSS), and an unpainted host is hidden', () => {
		expect(CHECKOUT_STYLES).toContain('[data-sr-host]:not([data-painted]){display:none}');
		expect(CHECKOUT_STYLES).toContain('[data-sr-host][data-painted]+[data-sr-skel]{display:none}');
	});
	it('the hosts stay empty light DOM: Qwik never has a node here to diff or wipe', async () => {
		await startCheckout(() => Promise.resolve(sum(cart())));
		for (const h of ['total', 'lines', 'totals']) expect(host(h).childNodes).toHaveLength(0);
	});
	it('free shipping reads "Free", an unquoted cart "Calculated at next step", and a discount gets its row', async () => {
		await startCheckout(() => Promise.resolve(sum(cart({ shippingTotal: 0, grandTotal: 9000 }))));
		expect(hostText('totals')).toContain('ShippingFree');
		await startCheckout(() => Promise.resolve(sum(cart({ quoteHash: '', shippingTotal: 0, grandTotal: 0, discountTotal: 1000 }))));
		expect(hostText('totals')).toContain('Calculated at next step');
		expect(hostText('totals')).toContain('Discount-$10');
		expect(hostText('totals')).toContain('Total$80'); // subtotal - discount, the arithmetic CartTotals does without a quote
	});
	it('a cart the script cannot mirror exactly is left to Qwik: coupon, pre-order, unavailable, unknown availability, converted, wrong intent, empty', async () => {
		const cases: Record<string, unknown> = {
			coupon: cart({ coupons: [{ code: 'X', applied: true, appliedAmount: 100 }] }),
			preorder: cart({ lines: [line({ isPreOrder: true })] }),
			unavailable: cart({ lines: [line({ available: false })] }),
			'unknown availability': cart({ lines: [line({ available: undefined })] }),
			converted: cart({ status: 'converted' }),
			'preview intent': cart({ pricingIntent: 'preview' }),
			empty: cart({ lines: [] }),
		};
		for (const [name, body] of Object.entries(cases)) {
			await startCheckout(() => Promise.resolve(sum(body)));
			for (const h of ['total', 'lines', 'totals']) expect(painted(h), `${name} ${h}`).toBe(false);
		}
	});
	it('a failed or late cart read paints nothing: the Qwik skeleton and entry read are exactly as before', async () => {
		for (const answer of [() => Promise.resolve(json({ error: 'x' }, 500)), () => Promise.resolve(sum(null)), () => Promise.reject(new TypeError('offline')), () => new Promise<Response>(() => {})]) {
			await startCheckout(answer);
			expect(painted('lines')).toBe(false);
		}
	});
	it('nothing is painted before the read lands: the browser keeps no line items, and sr_cart_count counts units, not lines, so it never sizes rows', async () => {
		await startCheckout(() => new Promise<Response>(() => {}), () => localStorage.setItem('sr_cart_count', JSON.stringify({ token: TOKEN, count: 3 })));
		for (const h of ['total', 'lines', 'totals']) expect(painted(h), h).toBe(false);
	});
	it('no cart cookie: the summary read still starts (it matches the preload) but no cart read, nothing painted', async () => {
		document.body.innerHTML = checkoutHtml;
		clearCookies();
		window.history.replaceState(null, '', '/checkout/');
		const fetchMock = vi.fn((u: string) => Promise.resolve(u === CHECKOUT_SUMMARY_URL ? sum(cart()) : json({})));
		vi.stubGlobal('fetch', fetchMock);
		const plan = buildEarlyReadsPlan('/checkout/', damned);
		new Function(earlyReadsScriptSource(plan))();
		new Function(earlyPaintScriptSource(plan)!)();
		await tick(10);
		expect(fetchMock.mock.calls.map((c) => c[0])).toContain(CHECKOUT_SUMMARY_URL);
		expect(fetchMock.mock.calls.some((c) => String(c[0]).startsWith('/v1/shop/cart/'))).toBe(false);
		expect(painted('lines')).toBe(false); // an answer for a visitor the page would not read a cart for is never painted
	});
	it('cart text is escaped: a product name is data, never markup', async () => {
		await startCheckout(() => Promise.resolve(sum(cart({ lines: [line({ productName: '<img src=x onerror=1>"', name: 'v' })] }))));
		const lines = host('lines').shadowRoot!;
		expect(lines.querySelector('h3')!.textContent).toBe('<img src=x onerror=1>"');
		expect(lines.querySelectorAll('img')).toHaveLength(1); // only the thumbnail
	});
	it('the Qwik cart boot still takes its own early cart read (single use); the summary read is the painter\'s alone', async () => {
		await startCheckout(() => Promise.resolve(sum(cart())));
		const key = Object.keys(store()!.r).find((k) => k.startsWith('/v1/shop/cart/'))!;
		expect(Object.keys(store()!.r)).toContain(SHOP_CONFIG_URL);
		expect(((await (await takeEarlyRead(key)!).json()) as { token: string }).token).toBe(TOKEN);
	});
});

// ------------------------------------------------------------------------------------- a brand's own shop page

describe("a brand's own shop page: prices before hydration, by data-price-key", () => {
	const KEY = '/api/live/shop-configurator/';
	const variant = (color: string, size: string, priceCents: number, more = {}) => ({ options: [{ group: 'color', value: color }, { group: 'size', value: size }], priceCents, salePriceCents: null, isPreOrder: false, ...more });
	const detail = [
		{ key: 'short', currencyCode: 'USD', variants: [variant('red', 's', 7500), variant('red', 'l', 7950), variant('blue', 's', 8000), variant('pink', 's', 7600, { salePriceCents: 7550 })] },
		{ key: 'long', currencyCode: 'EUR', variants: [variant('red', 's', 8050), variant('blue', 's', 9000, { isPreOrder: true })] },
	];
	const keys = ['short|color=red', 'short|color=blue', 'short|color=pink', 'long', 'long|color=red', 'long|color=blue', 'long|color=green'];
	const page = () => { document.body.innerHTML = keys.map((k) => `<span data-price-pending="" data-price-key="${k}"><span aria-hidden="true">   </span></span>`).join(''); };
	const shown = () => Object.fromEntries([...document.querySelectorAll('[data-price-key]')].map((e) => [e.getAttribute('data-price-key'), e.firstElementChild!.getAttribute('data-p')]));
	const run = (res: Promise<Response>) => {
		window.history.replaceState(null, '', '/shop/');
		(window as unknown as W)[EARLY_READS_GLOBAL] = { h: '/shop/', r: { [KEY]: res } };
		window.eval(earlyPaintScriptSource(buildEarlyReadsPlan('/shop/', rotten))!);
	};
	it('the lowest price behind a key; a sale or pre-order behind it leaves it to Qwik; no text changes', async () => {
		page();
		const text = document.body.textContent;
		run(Promise.resolve(json({ detail })));
		await tick();
		expect(shown()).toEqual({ 'short|color=red': '$75', 'short|color=blue': '$80', 'short|color=pink': null, long: null, 'long|color=red': '\u20ac80.50', 'long|color=blue': null, 'long|color=green': null });
		expect(document.body.textContent).toBe(text);
	});
	it("a brand's own product page: from its live product read, one product instead of a list", async () => {
		page();
		window.history.replaceState(null, '', '/shop/oni/');
		(window as unknown as W)[EARLY_READS_GLOBAL] = { h: '/shop/oni/', r: { '/api/live/product-live/?slug=oni': Promise.resolve(json({ detail: { state: 'found', product: detail[0], siblings: [{ key: 'long' }] }, offers: [] })) } };
		window.eval(earlyPaintScriptSource(buildEarlyReadsPlan('/shop/oni/', rotten))!);
		await tick();
		expect(shown()).toMatchObject({ 'short|color=red': '$75', 'short|color=blue': '$80', 'short|color=pink': null, 'long|color=red': null });
	});
	it('the page still takes the original answer; a failed or empty read shows nothing', async () => {
		page();
		const res = Promise.resolve(json({ detail }));
		run(res);
		await tick();
		expect((await res).bodyUsed).toBe(false);
		for (const bad of [json({}, 503), json({}), json(null)]) { page(); run(Promise.resolve(bad)); await tick(); expect(Object.values(shown()).every((v) => v === null)).toBe(true); }
	});
});

// --------------------------------------------------------------------------------------------------- live availability (#615)

describe('#615 availability: marked from the live answer before hydration', () => {
	const CAT = '/api/live/shop-catalog/', STOCK = '/v1/shop/catalog/products/oni/stock';
	const marks = () => [...document.querySelectorAll('[data-live-sku],[data-slug]')].map((e) => e.getAttribute('data-s'));
	const load = (path: string, reads: Record<string, Promise<Response>>, ctx: EarlyReadsContext = damned) => {
		window.history.replaceState(null, '', path);
		(window as unknown as W)[EARLY_READS_GLOBAL] = { h: path, r: reads };
		for (const src of executableInlineScripts(earlyReadsScriptTag(buildEarlyReadsPlan(path, ctx))).slice(1)) window.eval(src);
	};
	const options = (...skus: string[]) => { document.body.innerHTML = skus.map((s) => `<button data-live-sku="${s}" aria-disabled="true">x</button>`).join(''); };
	const answer = { variants: [{ sku: 'A', inStock: true }, { sku: 'B', inStock: false }, { sku: 'C', inStock: false }] };

	it('plan: a cached product page and a brand shop page get it; no other page, dynamic render or license flow does', () => {
		expect(buildEarlyReadsPlan('/products/oni/', damned).stock).toEqual([STOCK]);
		expect(buildEarlyReadsPlan('/shop/', rotten).stock!.length).toBeGreaterThan(0);
		for (const p of ['/', '/shop/', '/checkout/', '/blog/']) expect(buildEarlyReadsPlan(p, damned).stock, p).toBeUndefined();
		expect(buildEarlyReadsPlan('/products/oni/', { ...damned, shell: false }).stock).toBeUndefined();
		// a brand's own view: also when the page is not cached (a choice in the address); its script carries the render's nonce
		const dynamic = buildEarlyReadsPlan('/shop/', { ...rotten, shell: false });
		expect(dynamic.stock).toEqual(buildEarlyReadsPlan('/shop/', rotten).stock);
		expect(dynamic.paint).toBeUndefined();
		expect(earlyReadsScriptTag(dynamic, 'abc').match(/<script nonce="abc">/g)).toHaveLength(3);
		expect(buildEarlyReadsPlan('/products/oni/', { ...damned, brandProduct: true, shell: false }).stock).toEqual([STOCK]);
		expect(buildEarlyReadsPlan('/products/oni/', { ...damned, license: true }).stock).toBeUndefined();
	});
	it('product page: in when any SKU is in stock, out when all are sold out, nothing for a SKU the answer does not name', async () => {
		options('A', 'B', 'B C', 'B A', 'X', 'B X', 'X A');
		const res = Promise.resolve(json(answer));
		load('/products/oni/', { [STOCK]: res });
		await tick();
		expect(marks()).toEqual(['in', 'out', 'out', 'in', null, null, 'in']);
		expect([...document.querySelectorAll('button')].map((b) => b.hasAttribute('aria-disabled'))).toEqual([false, true, true, false, true, true, false]);
		expect((await res).bodyUsed).toBe(false); // Qwik still takes the original
	});
	it('a failed, malformed or rejected read marks nothing', async () => {
		for (const bad of [Promise.resolve(json(answer, 503)), Promise.resolve(json({})), Promise.resolve(json({ variants: [{ sku: 'A' }] })), null]) {
			options('A', 'B');
			load('/products/oni/', { [STOCK]: bad ?? Promise.reject(new Error('offline')) });
			await tick();
			expect(marks()).toEqual([null, null]);
		}
	});
	it('options parsed after the answer are marked as they arrive; once the page is complete it stops watching', async () => {
		Object.defineProperty(document, 'readyState', { configurable: true, value: 'loading' });
		load('/products/oni/', { [STOCK]: Promise.resolve(json(answer)) });
		await tick();
		options('A', 'B');
		await tick();
		expect(marks()).toEqual(['in', 'out']);
		document.dispatchEvent(new Event('DOMContentLoaded'));
		options('A');
		await tick();
		expect(marks()).toEqual([null]);
	});
	it('a tap on an option marked in shows at once, one per group; a sold-out or unmarked one does not', async () => {
		document.body.innerHTML = ['A B X', 'A A'].map((g) => `<div>${g.split(' ').map((s) => `<button data-live-sku="${s}"><b>x</b></button>`).join('')}</div>`).join('');
		load('/products/oni/', { [STOCK]: Promise.resolve(json(answer)) });
		await tick();
		const all = [...document.querySelectorAll('button')];
		const held = () => all.map((b) => b.hasAttribute('data-held'));
		for (const b of all.slice(0, 4)) b.querySelector('b')!.click();
		expect(held()).toEqual([true, false, false, true, false]);
		all[4]!.click();
		expect(held()).toEqual([true, false, false, false, true]);
	});
	it('product page price: the lowest live price with the page\'s currency and prefix; a sale, pre-order or unpriced variant leaves it to Qwik', async () => {
		const PRICE = '/api/live/product-values/?slug=oni';
		const page = () => { document.body.innerHTML = '<div data-price-pending="" data-price-key="product" data-price-currency="EUR"><i>From</i><span aria-hidden="true">  </span></div><span data-price-pending="" data-price-key="product" data-price-prefix="From "><span aria-hidden="true"> </span></span>'; };
		const shown = () => [...document.querySelectorAll('[aria-hidden]')].map((e) => e.getAttribute('data-p'));
		const v = (price: number | null, more = {}) => ({ sku: 'A', price, salePrice: null, preOrderPrice: null, ...more });
		for (const [variants, want] of [
			[[v(8000), v(7550)], ['\u20ac75.50', 'From $75.50']], [[v(4000)], ['\u20ac40', 'From $40']],
			[[v(8000), v(7550, { salePrice: 7000 })], [null, null]], [[v(8000, { preOrderPrice: 7000 })], [null, null]], [[v(8000), v(null)], [null, null]], [[], [null, null]],
		] as const) {
			page();
			load('/products/oni/', { [PRICE]: Promise.resolve(json({ variants })) });
			await tick();
			expect(shown()).toEqual(want);
		}
	});
	it('shop grid: only a card the live answer says is sold out is marked', async () => {
		document.body.innerHTML = `<div data-listing-pending="">${['in', 'gone', 'unsaid'].map((s) => `<div data-slug="${s}"></div>`).join('')}</div>`;
		load('/shop/', { [CAT]: Promise.resolve(json({ products: [{ slug: 'in', minPrice: 1, inStock: true }, { slug: 'gone', minPrice: 1, inStock: false }, { slug: 'unsaid', minPrice: 1 }] })) });
		await tick();
		expect(marks()).toEqual([null, 'out', null]);
	});
	it('the script stores nothing and is the same for every visitor', () => {
		const [, ...scripts] = executableInlineScripts(earlyReadsScriptTag(buildEarlyReadsPlan('/products/oni/', damned)));
		expect(scripts).toHaveLength(3);
		const add = scripts[2]!; // #617: looks for an existing cart in the browser; stores nothing but, on leaving, the cart's own cookie
		expect(add).not.toMatch(/sessionStorage|setItem/);
		for (const src of scripts) {
			if (src !== add) expect(src).not.toMatch(/sessionStorage|localStorage|document\.cookie/);
			expect(src).not.toContain('</script');
		}
	});
});
