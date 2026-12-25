import { describe, expect, it } from 'vitest';
import { warmGroups, warmScript } from './warm-graph.server';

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

	it('emits a script that only warms after load (no work at parse) and respects Save-Data', () => {
		const s = warmScript(warmGroups(manifest));
		expect(s).toContain("addEventListener('load',after,{once:true})");
		expect(s).toContain('saveData');
		expect(s).toContain("l.rel='modulepreload'");
		// #427: checkout warms on intent only (a /checkout link or data-warm="checkout"), not after every page load.
		expect(s).not.toContain("w('cart',1);w('checkout',1)");
		expect(s).toContain("getAttribute('data-warm')");
		// A product link warms the product closure on intent (hover, focus, touch).
		expect(s).toContain("w('product')}");
		expect(s).toContain("'touchstart'");
		// The cart never warms after load; it warms on intent (cart or bag button, a product page's first touch or press).
		expect(s).not.toContain("w('cart',1)");
		expect(s).toContain("(e.type==='pointerdown'||e.type==='touchstart')");
		// #617: that first touch warms the product page's own code too, before window load has.
		expect(s).toContain(".test(location.pathname)){w('product');w('cart')}");
		expect(s).toContain("/cart|bag/i.test(");
		// Save-Data does not stop intent warming; the checkout page warms its own closure after load.
		expect(s).toContain("function intent(e){if((e.type");
		expect(s).toContain("else if(p.indexOf('/checkout')===0)w('checkout',1)");
		expect(() => new Function(s)).not.toThrow();
	});
});
