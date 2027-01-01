import { describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { PRODUCT_RULES_TEXT } from '~/utils/prerender';
import { appGroup, appWarmScript, pagePreloads, NO_WEBAUTHN_SCRIPT, productData, signInGroup, STRIPE_JS, warmGroups, warmScript } from './warm-graph.server';

const sym = (origin: string, ctxName = 'component$', ctxKind = 'function', displayName = 'x') => ({ origin, ctxName, ctxKind, displayName });
const manifest = {
	symbols: {
		s1: sym('components/cart/Cart.tsx'),
		s2: sym('components/cart/Cart.tsx', 'onClick$', 'eventHandler'),
		s3: sym('routes/products/[...slug]/ProductPageView.tsx'),
		s4: sym('routes/checkout/index.tsx'),
		s5: sym('node_modules/@qwik.dev/router', 'component$', 'function', 'index.qwik.mjs_Link_component'),
		s6: sym('routes/account/index.tsx'),
		s7: sym('brand-slots/route.home.tsx', 'component$', 'function', 'route.home.tsx_SpotlightIsland_component'),
		s8: sym('brand-slots/route.home.tsx', 'component$', 'function', 'route.home.tsx_route_home_component'),
	},
	mapping: { s1: 'q-cart.js', s2: 'q-cartclick.js', s3: 'q-pdp.js', s4: 'q-co.js', s5: 'q-link.js', s6: 'q-acct.js', s7: 'q-home.js', s8: 'q-homeview.js' },
	bundles: { 'q-cart.js': { imports: ['q-shared.js'] }, 'q-shared.js': { imports: ['q-cart.js'] }, 'q-pdp.js': {}, 'q-co.js': {}, 'q-link.js': {}, 'q-home.js': {}, 'q-homeview.js': {} },
};

describe('warm graph (#425 step 3)', () => {
	it('groups render symbols with their static imports; event handlers and other routes stay out', () => {
		const g = warmGroups(manifest);
		expect(g.cart).toEqual(['/build/q-cart.js', '/build/q-link.js', '/build/q-shared.js']);
		expect(g.product).toEqual(['/build/q-pdp.js']);
		expect(g.home).toEqual(['/build/q-home.js']);
		expect(g.checkout).toEqual(['/build/q-co.js']);
		expect(Object.values(g).flat()).not.toContain('/build/q-cartclick.js');
		expect(Object.values(g).flat()).not.toContain('/build/q-acct.js');
		// #427: a brand home view warms only its *Island parts; the server-rendered rest never runs in the browser.
		expect(Object.values(g).flat()).not.toContain('/build/q-homeview.js');
	});

	it('the shop page does not warm its own styles, which the page from the server has; what it may render later keeps them (#732)', () => {
		const m = {
			symbols: { a: sym('brand-slots/route.shop.tsx', 'useStyles$'), b: sym('brand-slots/route.shop.tsx'), c: sym('brand/Sizes.tsx', 'useStyles$'), d: sym('routes/products/[...slug]/product-styles.ts', 'useStyles$') },
			mapping: { a: 'q-shop-look.js', b: 'q-shop.js', c: 'q-sizes-look.js', d: 'q-pdp-look.js' }, bundles: { 'q-shop-look.js': { imports: ['q-css.js'] } },
		};
		const g = warmGroups(m);
		expect([g.shop, g.product]).toEqual([['/build/q-shop.js', '/build/q-sizes-look.js'], ['/build/q-pdp-look.js']]);
	});

	it('product warms the bag preload\'s own task: the first tap on Add to bag fetched it alone, one more round trip', () => {
		const m = { symbols: { a: sym('platform/controllers/cart-preload.ts', 'useVisibleTask$') }, mapping: { a: 'q-preload.js' }, bundles: { 'q-preload.js': {} } };
		expect(warmGroups(m).product).toEqual(['/build/q-preload.js']);
	});

	it('cart warms everything the drawer renders and runs; product warms its click handlers (#427)', () => {
		const m = {
			symbols: {
				a: sym('components/ui/LazyImage.tsx'),
				b: sym('components/icons/TrashIcon.tsx'),
				c: sym('components/checkout/ExpressCheckout.tsx', 'useVisibleTask$'),
				d: sym('components/cart/CartExpress.tsx', 'useVisibleTask$'),
				e: sym('utils/addressStorage.ts', '$'),
				f: sym('routes/products/[...slug]/ProductPageView.tsx', 'onClick$', 'eventHandler'),
				g: sym('components/checkout/StripeForm.tsx'),
				h: sym('brand/configurator/Configurator.tsx', 'onClick$', 'eventHandler'),
				i: sym('platform/cart.ts', '$', 'function'),
			},
			mapping: { a: 'q-a.js', b: 'q-b.js', c: 'q-c.js', d: 'q-d.js', e: 'q-e.js', f: 'q-f.js', g: 'q-g.js', h: 'q-h.js', i: 'q-i.js' },
			bundles: {},
		};
		const g = warmGroups(m);
		expect(g.cart).toEqual(['/build/q-a.js', '/build/q-b.js', '/build/q-c.js', '/build/q-d.js', '/build/q-e.js', '/build/q-i.js']);
		expect(g.product).toEqual(['/build/q-f.js', '/build/q-h.js']);
		expect(g.cart).not.toContain('/build/q-g.js');
	});

	it('the order summary parts (cart-totals) stay out of the cart group: they live in the checkout bundle (#617)', () => {
		const m = {
			symbols: { a: sym('components/cart/Cart.tsx'), b: sym('components/cart-totals/CartTotals.tsx') },
			mapping: { a: 'q-cart.js', b: 'q-checkout.js' },
			bundles: { 'q-cart.js': {}, 'q-checkout.js': { imports: ['q-payment.js'] }, 'q-payment.js': {} },
		};
		expect(warmGroups(m).cart).toEqual(['/build/q-cart.js']);
	});

	it('shop warms the listing with a brand\'s tiles and their handlers, not a brand\'s content pages; brand cart parts warm with the cart', () => {
		const m = {
			symbols: {
				a: sym('platform/controllers/shop.tsx', 'useVisibleTask$'),
				b: sym('brand-slots/route.shop.tsx'),
				c: sym('brand/tiles.tsx', 'onClick$', 'eventHandler'),
				d: sym('brand/pages/AboutPage.tsx'),
				e: sym('brand-slots/cart.free-shipping-progress.tsx'),
				f: sym('routes/account/index.tsx'),
			},
			mapping: { a: 'q-a.js', b: 'q-b.js', c: 'q-c.js', d: 'q-d.js', e: 'q-e.js', f: 'q-f.js' },
			bundles: {},
		};
		const g = warmGroups(m);
		expect(g.shop).toEqual(['/build/q-a.js', '/build/q-b.js', '/build/q-c.js']);
		expect(g.cart).toEqual(['/build/q-e.js']);
		const s = warmScript(g);
		// After load on a shop page that has such a button, and at a press on a tile's own size button (never on hover or focus).
		expect(s).toContain("else if(p==='/shop/'){if(document.querySelector('button[data-live-sku]'))w('shop',1)}");
		expect(s).toContain("e.type!=='pointerover'&&e.type!=='focusin'&&location.pathname==='/shop/'&&e.target.closest&&e.target.closest('button[data-live-sku]')");
	});

	it('on /shop/, a page whose tiles have an add button warms after load; a plain listing does not (#617)', async () => {
		const run = async (html: string) => {
			document.head.innerHTML = '';
			document.body.innerHTML = html;
			history.replaceState(null, '', '/shop/');
			new Function(warmScript({ login: [], cart: ['/build/c.js'], home: [], shop: ['/build/s.js'], product: [], checkout: [] }))();
			await new Promise((r) => setTimeout(r, 300));
			return [...document.querySelectorAll('link')].map((l) => l.getAttribute('href'));
		};
		expect(await run('<a href="/products/x/">x</a>')).toEqual([]);
		expect(await run('<button data-live-sku="A-S">S</button>')).toEqual(['/build/s.js']);
		document.querySelector('button')!.dispatchEvent(new Event('touchstart', { bubbles: true }));
		// Both runs above listen on this one document, so each file is asked for by both: compare the set.
		expect([...new Set([...document.querySelectorAll('link')].map((l) => l.getAttribute('href')))]).toEqual(['/build/s.js', '/build/c.js']);
	});

	it('the cart warms after load for a shopper who has one and at the first scroll, never for a page only looked at or on the checkout (#427)', async () => {
		const run = async (path: string, cookie: string, scroll: boolean) => {
			document.head.innerHTML = '';
			document.body.innerHTML = '';
			document.cookie = cookie ? 'sr_cart=tok; path=/' : 'sr_cart=; path=/; max-age=0';
			history.replaceState(null, '', path);
			const listening: [string, EventListener][] = [], own = window.addEventListener, add = own.bind(window) as (t: string, f: EventListener) => void;
			window.addEventListener = ((t: string, f: EventListener) => { listening.push([t, f]); add(t, f); }) as typeof own;
			new Function(warmScript({ login: [], cart: ['/build/c.js'], home: [], shop: [], product: [], checkout: [] }))();
			window.addEventListener = own;
			if (scroll) window.dispatchEvent(new Event('scroll'));
			await new Promise((r) => setTimeout(r, 300));
			for (const [t, f] of listening) window.removeEventListener(t, f);
			return document.querySelectorAll('link[href="/build/c.js"]').length;
		};
		expect(await run('/', '', false)).toBe(0);
		expect(await run('/', 'yes', false)).toBe(1);
		expect(await run('/', '', true)).toBe(1);
		expect(await run('/checkout/', 'yes', true)).toBe(0);
	});

	it('a scroll warms nothing on a page with its own add button: the tap asks at normal priority (#700)', async () => {
		const run = async (path: string, body: string) => {
			document.head.innerHTML = '';
			document.body.innerHTML = body;
			document.cookie = 'sr_cart=; path=/; max-age=0';
			history.replaceState(null, '', path);
			const listening: [string, EventListener][] = [], own = window.addEventListener, add = own.bind(window) as (t: string, f: EventListener) => void;
			window.addEventListener = ((t: string, f: EventListener) => { listening.push([t, f]); add(t, f); }) as typeof own;
			new Function(warmScript({ login: [], cart: ['/build/c7.js'], home: [], shop: [], product: ['/build/p7.js'], checkout: [] }))();
			window.addEventListener = own;
			await new Promise((r) => setTimeout(r, 300));
			window.dispatchEvent(new Event('scroll'));
			await new Promise((r) => setTimeout(r, 300));
			for (const [t, f] of listening) window.removeEventListener(t, f);
			const bag = () => [...document.querySelectorAll<HTMLLinkElement>('link[href="/build/c7.js"]')];
			const quiet = bag().length;
			document.querySelector('button')?.dispatchEvent(new Event('pointerdown', { bubbles: true }));
			return [quiet, bag().length, bag().filter((l) => l.fetchPriority === 'low').length];
		};
		expect(await run('/shop/', '<button data-live-sku="A-S">S</button>')).toEqual([0, 1, 0]);
		expect(await run('/shop/shirt/', '<button>Add to bag</button>')).toEqual([0, 1, 0]);
		expect(await run('/shop/', '<a href="/products/bead/">Bead</a>')).toEqual([1, 1, 1]);
	});

	it('a checkout with a bag in a Stripe shop fetches Stripe.js once its own files are in, never beside them (#684)', async () => {
		const run = async (path: string, sj: Promise<boolean> | undefined) => {
			document.head.innerHTML = '';
			history.replaceState(null, '', path);
			(window as unknown as Record<string, unknown>).__srEarly = { h: path, r: {}, sj };
			new Function(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: ['/build/o1.js', '/build/o2.js'] }))();
			await new Promise((r) => setTimeout(r, 300));
			const own = [...document.querySelectorAll('link[rel="modulepreload"]')], stripe = () => document.querySelectorAll(`link[rel="preload"][href="${STRIPE_JS}"]`).length;
			const seen = [stripe()];
			for (const l of own) { l.dispatchEvent(new Event(l === own[0] ? 'load' : 'error')); await new Promise((r) => setTimeout(r, 5)); seen.push(stripe()); }
			delete (window as unknown as Record<string, unknown>).__srEarly;
			return seen;
		};
		expect(await run('/checkout/', Promise.resolve(true))).toEqual([0, 0, 1]);
		expect(await run('/checkout/', Promise.resolve(false))).toEqual([0, 0, 0]); // another gateway
		expect(await run('/checkout/', undefined)).toEqual([0, 0, 0]); // no bag
	});

	it('the tap that adds to the bag asks for Stripe.js, once, and only in a Stripe shop', async () => {
		const run = async (config: unknown, target: string, type = 'click') => {
			document.head.innerHTML = '';
			const root = document.createElement('main'); // outside the page, or the scripts of other tests, still listening on it, would answer too
			root.innerHTML = '<button data-live-sku="A-S">S</button><button id="known" data-warm="cart"><i>M</i></button><button id="other">?</button><p>text</p>';
			const own = vi.spyOn(document, 'addEventListener').mockImplementation(((t: string, f: EventListener) => root.addEventListener(t, f, { capture: true })) as never);
			history.replaceState(null, '', '/shop/');
			const asked = vi.fn(async () => ({ json: async () => { if (config instanceof Error) throw config; return config; } }));
			vi.stubGlobal('fetch', asked);
			new Function(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: [] }))();
			own.mockRestore();
			for (let i = 0; i < 2; i++) root.querySelector(target)?.dispatchEvent(new Event(type, { bubbles: true }));
			await new Promise((r) => setTimeout(r, 10));
			vi.unstubAllGlobals();
			return [asked.mock.calls.length, document.querySelectorAll(`link[rel="preload"][href="${STRIPE_JS}"]`).length];
		};
		const stripe = { stripeConfigured: true, stripePublishableKey: 'pk_test' };
		expect(await run(stripe, 'button')).toEqual([1, 1]);
		expect(await run({ stripeConfigured: false, stripePublishableKey: null }, 'button')).toEqual([1, 0]);
		expect(await run(new Error('offline'), 'button')).toEqual([1, 0]);
		expect(await run(stripe, 'p')).toEqual([0, 0]);
		expect(await run(stripe, '#known i')).toEqual([1, 1]); // the stock is known, the mark stays
		expect(await run(stripe, '#other')).toEqual([0, 0]);
		for (const type of ['pointerover', 'pointerdown', 'touchstart']) expect(await run(stripe, '#known', type)).toEqual([0, 0]); // looking or scrolling is not adding
	});

	it('puts the rule that fetches a product on touch into the page, once, and only where the browser knows such rules (#824)', async () => {
		const run = async (known: boolean) => {
			document.head.innerHTML = '';
			const had = Object.getOwnPropertyDescriptor(HTMLScriptElement, 'supports');
			Object.defineProperty(HTMLScriptElement, 'supports', { configurable: true, value: (type: string) => known && type === 'speculationrules' });
			new Function(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: [] }))();
			await new Promise((r) => setTimeout(r, 5));
			if (had) Object.defineProperty(HTMLScriptElement, 'supports', had); else delete (HTMLScriptElement as { supports?: unknown }).supports;
			return [...document.head.querySelectorAll('script[type="speculationrules"]')].map((e) => e.textContent);
		};
		expect(await run(true)).toEqual([PRODUCT_RULES_TEXT]);
		expect(await run(false)).toEqual([]);
	});

	it('the early Stripe.js address is the one the page loads, or it would come down twice (#684)', () => {
		const loader = readFileSync('node_modules/@stripe/stripe-js/dist/pure.mjs', 'utf8');
		const train = /RELEASE_TRAIN = '([a-z]+)'/.exec(loader)?.[1];
		expect(STRIPE_JS).toBe(`https://js.stripe.com/${train}/stripe.js`);
		expect(loader).toContain('.concat(ORIGIN, "/").concat(RELEASE_TRAIN, "/stripe.js")');
	});

	it('a touch on a product link asks for the route answer once, hovering does not; the first scroll of a list warms the product code (#427)', async () => {
		document.head.innerHTML = '';
		document.body.innerHTML = '<a q:link href="/products/bead/?v=2">Bead</a>';
		document.cookie = 'sr_cart=; path=/; max-age=0';
		history.replaceState(null, '', '/shop/');
		new Function(warmScript({ login: [], cart: ['/build/c2.js'], home: [], shop: [], product: ['/build/p2.js'], checkout: [] }))();
		const links = () => [...document.querySelectorAll('link')].map((l) => l.getAttribute('href')).filter((h) => /2/.test(h!));
		window.dispatchEvent(new Event('scroll'));
		await new Promise((r) => setTimeout(r, 300));
		expect(links()).toEqual(['/build/p2.js', '/build/c2.js']);
		const a = document.querySelector('a')!;
		a.dispatchEvent(new Event('pointerover', { bubbles: true }));
		expect(document.querySelectorAll('link[rel="preload"]').length).toBe(0);
		a.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		const asked = [...document.querySelectorAll<HTMLLinkElement>('link[rel="preload"]')];
		expect([...new Set(asked.map((l) => l.getAttribute('href')))]).toEqual(['/products/bead/q-route.json?v=2']);
		const before = asked.length;
		a.dispatchEvent(new Event('touchstart', { bubbles: true }));
		expect(document.querySelectorAll('link[rel="preload"]').length).toBe(before);
	});

	it('that touch asks for the page\'s own data as well, by the build\'s file names (#427)', () => {
		const m = { symbols: {
			s_Loader2: sym('platform/product.ts', 'routeLoader$'), s_Loader1: sym('platform/product-related.ts', 'routeLoader$'),
			s_Other: sym('routes/layout.tsx', 'routeLoader$'), s_View: sym('platform/product.ts', 'component$'),
		}, mapping: {}, bundles: {} };
		expect(productData(m)).toEqual(['Loader1', 'Loader2']);
		document.head.innerHTML = '';
		document.body.innerHTML = '<a q:link href="/products/ring/?v=2">Ring</a>';
		history.replaceState(null, '', '/shop/');
		document.documentElement.setAttribute('q:manifest-hash', 'abc');
		new Function(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: [] }, productData(m)))();
		document.querySelector('a')!.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		expect([...new Set([...document.querySelectorAll('link[rel="preload"]')].map((l) => l.getAttribute('href')).filter((h) => h!.includes('/ring/')))])
			.toEqual(['/products/ring/q-route.json?v=2', '/products/ring/q-loader-Loader1.abc.json?v=2', '/products/ring/q-loader-Loader2.abc.json?v=2']);
		document.documentElement.removeAttribute('q:manifest-hash');
	});

	it('a touch on a plain link asks nothing: the page it loads takes none of the answers (#716)', () => {
		document.head.innerHTML = '';
		document.body.innerHTML = '<a href="/products/plain/">Plain</a>';
		history.replaceState(null, '', '/shop/');
		document.documentElement.setAttribute('q:manifest-hash', 'abc');
		new Function(warmScript({ login: [], cart: [], home: [], shop: [], product: ['/build/plain.js'], checkout: [] }, ['Loader1']))();
		document.querySelector('a')!.dispatchEvent(new Event('pointerdown', { bubbles: true }));
		expect([...document.querySelectorAll('link')].map((l) => l.getAttribute('href')).filter((h) => /plain/.test(h!))).toEqual(['/build/plain.js']);
		document.documentElement.removeAttribute('q:manifest-hash');
	});

	it('the checkout\'s code comes once the bag\'s wallet buttons are ready, once and quietly, not with Save-Data (#759)', () => {
		const run = (saveData: boolean) => {
			document.head.innerHTML = '';
			const heard: Array<[string, EventListener]> = [];
			const own = document.addEventListener;
			document.addEventListener = ((t: string, f: EventListener) => { heard.push([t, f]); }) as typeof own;
			vi.stubGlobal('navigator', { connection: { saveData } });
			try {
				new Function(warmScript({ login: [], cart: ['/build/c.js'], home: [], shop: [], product: [], checkout: ['/build/co1.js', '/build/co2.js'] }))();
				const links = () => [...document.querySelectorAll('link')].map((l) => l.getAttribute('href'));
				const before = links();
				for (let i = 0; i < 2; i++) heard.filter(([t]) => t === 'sr-warm-checkout').forEach(([, f]) => f(new Event('sr-warm-checkout')));
				return [before, links()];
			} finally { document.addEventListener = own; vi.unstubAllGlobals(); }
		};
		expect(run(false)).toEqual([[], ['/build/co1.js', '/build/co2.js']]);
		expect(run(true)).toEqual([[], []]);
	});

	it('emits a script that only warms after load (no work at parse) and respects Save-Data', () => {
		const s = warmScript(warmGroups(manifest));
		expect(s).toContain("addEventListener('load',after,{once:true})");
		expect(s).toContain('saveData');
		expect(s).toContain("l.rel='modulepreload'");
		// #427: checkout warms on intent only (a /checkout link or data-warm="checkout"), not after every page load.
		expect(s).not.toContain("w('cart',1);w('checkout',1,pay)");
		expect(s).toContain("getAttribute('data-warm')");
		// A product link warms the product closure on intent (hover, focus, touch).
		expect(s).toContain("{w('product');if((e.type==='pointerdown'||e.type==='touchstart')&&a.hasAttribute('q:link'))route(u)}");
		expect(s).toContain("'touchstart'");
		expect(s).toContain("(e.type==='pointerdown'||e.type==='touchstart')");
		// #617: that first touch warms the product page's own code too, before window load has.
		expect(s).toContain(".test(location.pathname)){w('product');w('cart')}");
		expect(s).toContain("/cart|bag/i.test(");
		// Save-Data does not stop intent warming; the checkout page warms its own closure after load.
		expect(s).toContain("function intent(e){if((e.type");
		expect(s).toContain("else if(p.indexOf('/checkout')===0)w('checkout',1,pay)");
		expect(() => new Function(s)).not.toThrow();
	});
});

describe('the signin group', () => {
	const sym = (origin: string, ctxName = 'component$', ctxKind = 'function') => ({ origin, displayName: origin, ctxName, ctxKind });
	const manifest = {
		symbols: {
			a: sym('routes/sign-in/index.tsx'), b: sym('routes/sign-in/index.tsx', 'onClick$', 'eventHandler'), c: sym('routes/account/magic-link/index@public.tsx'),
			d: sym('components/auth/PasskeyOffer.tsx'), e: sym('routes/layout.tsx'), f: sym('routes/layout.tsx', 'onClick$', 'eventHandler'), g: sym('routes/index.tsx'), h: sym('routes/sign-in/confirm/index.tsx'),
		},
		mapping: { a: 'a.js', b: 'b.js', c: 'c.js', d: 'd.js', e: 'e.js', f: 'f.js', g: 'g.js', h: 'h.js' },
		bundles: { 'a.js': { imports: ['shared.js'] }, 'shared.js': { imports: ['core.js'] }, 'core.js': {}, 'g.js': { imports: ['home.js'] } },
	};
	const files = ['a.js', 'b.js', 'c.js', 'core.js', 'd.js', 'e.js', 'shared.js'].map((f) => `/build/${f}`);

	it('is exactly the sign-in code, its imports and the shell around it', () => {
		expect(signInGroup(manifest)).toEqual(files);
	});

	it('goes into the head of the two sign-in pages and no other, and not into the warm script', () => {
		for (const path of ['/sign-in', '/sign-in/', '/account/magic-link/']) expect(pagePreloads(path, files), path).toEqual(files);
		for (const path of ['/', '/account', '/account/', '/sign-in/confirm/', '/shop/', '/products/x/', '/sign-inx']) expect(pagePreloads(path, files), path).toEqual([]);
		expect(Object.keys(warmGroups(manifest))).not.toContain('signin');
	});

	it('hides the passkey button before paint only where WebAuthn is missing', () => {
		const add = vi.fn();
		const run = new Function('window', 'document', NO_WEBAUTHN_SCRIPT);
		const document = { documentElement: { classList: { add } } };
		run({ PublicKeyCredential: class {} }, document);
		expect(add).not.toHaveBeenCalled();
		run({}, document);
		expect(add).toHaveBeenCalledWith('sr-no-webauthn');
	});
});

it('appGroup: every file of a brand\'s app with its imports, and the WebAssembly; nothing of the shop', () => {
	const m = {
		symbols: { a: sym('brand/vault/VaultApp.tsx'), b: sym('components/cart/Cart.tsx'), c: sym('brand/vault/flow/Unlock.tsx', 'onClick$'), d: sym('platform/controllers/content.tsx', 'useComputed$', 'function', 'content.tsx_BrandContentMount_component_data_useComputed'), e: sym('platform/controllers/content.tsx', 'component$', 'function', 'content.tsx_BrandBlogMount_component') },
		mapping: { a: 'q-app.js', b: 'q-cart.js', c: 'q-app.js', d: 'q-mount.js', e: 'q-blog.js' },
		bundles: { 'q-app.js': { imports: ['q-core.js'] }, 'q-cart.js': {}, 'q-core.js': {}, 'q-loader.js': { origins: ['src/brand/vault/core.ts'], imports: ['q-core.js'] } },
		assets: { 'build/x.wasm': { name: 'x.wasm' }, 'assets/x.wasm': { name: 'x.wasm' }, 'assets/vault.worker-Bd1.js': { name: 'w' }, 'assets/logo-Bd1.js': { name: 'l' }, 'build/x.css': {} },
	} as unknown as Parameters<typeof appGroup>[0];
	expect(appGroup(m, 'src/brand/vault/')).toEqual({ scripts: ['/build/q-app.js', '/build/q-core.js', '/build/q-loader.js', '/build/q-mount.js'], wasm: ['/build/x.wasm'], workers: ['/assets/vault.worker-Bd1.js'] });
	m.bundles['q-loader.js'] = { origins: ['src/brand/vault/core.ts', 'src/brand/vault/start.ts'], imports: ['q-core.js'] } as never;
	expect(appGroup(m, 'src/brand/vault/').start).toBe('/build/q-loader.js');
});

it('appWarmScript: after load, every file of the app once, and nothing with Save-Data', () => {
	const run = (saveData: boolean) => {
		const asked: string[] = [];
		new Function('addEventListener', 'setTimeout', 'navigator', 'fetch', appWarmScript({ scripts: ['/build/a.js'], workers: ['/assets/w.worker-1.js'], wasm: ['/build/x.wasm'] }))((_: string, f: () => void) => f(), (f: () => void) => f(), { connection: { saveData } }, (u: string) => { asked.push(u); return Promise.resolve(); });
		return asked;
	};
	expect(run(false)).toEqual(['/build/a.js', '/assets/w.worker-1.js', '/build/x.wasm']);
	expect(run(true)).toEqual([]);
});
