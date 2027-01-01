// #425 step 3: Qwik's speculative preloader is off (entry.ssr.tsx `preloader: false`); this targeted warm graph replaces it.
// With the preloader on, every dd/rh page fetched 115-271 script bundles (650-980 KB); Damned's previous storefront measured the same
// switch (144 -> 55 script requests, no readiness loss, re-enabling it rejected: damned/docs/PERFORMANCE-2026-09-26/27.md). Like
// that storefront, after window load and an idle slot the browser modulepreloads (low priority, never executed) only the page's own
// closure (home, product). The cart's render path (~45 files; #427: warmed on every page it was most of home's 70 script files and
// put a product page at 92 against the previous storefront's 79) warms on intent: hover, focus or touch on a button labelled cart
// or bag (header cart, add to cart), or a product page's first touch or press (an option pick or a scroll comes before the add).
// It also warms quietly for the two shoppers who are likely to open it: one who has a cart already, after load, and one who has begun to
// scroll. A page that is only looked at loads none of it. The first scroll of a product list also warms the product page's code.
// Not on a page with its own add button (#700): there the tap on it follows the scroll at once, a file is asked for only once, and
// what the scroll asked for quietly would keep the tap waiting behind pictures.
// A touch on a product link asks the router's question for that page (q-route.json: which page is this address?) at once. The router asks
// it only when the page's code is there, and only then for the data: one round trip after the other (#427). The answer holds no stock.
// The same touch asks for the page's own data (its route loaders' files, ~2 KB): the router uses these answers instead of asking after the other one.
// They hold what the server rendered page holds: no live stock, which the page reads itself on every visit.
// Only on the router's own links (it marks them with q:link). A plain link loads the whole page, which uses none of these answers: they only
// shared the line with it (~50 ms on a slow phone, #716).
// That first touch warms the product page's own code too: a tap before window load came before its warm, and cost one more round trip (#617).
// Checkout's code warms on intent: a link to /checkout or an element marked
// data-warm="checkout" (the cart's Checkout button; #427: warming it on every page load cost ~100 script files), and quietly once the wallet
// buttons in an open bag are ready (#759): on a phone the tap on Checkout leaves the page, and a browser without speculation rules (Safari)
// fetched ~100 KB only after it. A product link
// warms the product page's code the same way (shop -> product ran ~6 serial ~0.3 s fetch waves live). Event handlers
// still load on demand. Code only: no stock, price or session read is started here. Save-Data skips the after-load warm only:
// intent is the shopper asking for that code now, so it warms either way. The checkout page warms its own closure after load.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { EARLY_READS_GLOBAL } from './early-reads';
import { GOOGLE_FRAGMENT_GLOBAL } from '~/providers/shop/account/google-redirect';
import { PRODUCT_RULES_TEXT } from '~/utils/prerender';
import { noOutsideScripts } from '~/utils/no-outside-scripts';

interface ManifestSymbol { origin: string; displayName: string; ctxName: string; ctxKind: string }
interface Manifest { symbols: Record<string, ManifestSymbol>; mapping: Record<string, string>; bundles: Record<string, { imports?: string[] }> }

/** The address @stripe/stripe-js/pure loads (it exports no constant; the test compares them): another one would be fetched twice. */
export const STRIPE_JS = 'https://js.stripe.com/endive/stripe.js';

export type WarmGroup = 'login' | 'cart' | 'home' | 'shop' | 'product' | 'checkout';

// useVisibleTask$ counts as render code: the cart drawer's tasks (CartExpress, ExpressCheckout) run as it opens, and a cold
// task file put four serial ~0.75 s fetches on the add-to-cart click (#427, measured live 2026-11-01).
const RENDER_CTX = new Set(['component$', 'useTask$', 'useVisibleTask$', 'useComputed$', 'useStyles$', '$']);
const isRender = (s: ManifestSymbol) => s.ctxKind !== 'eventHandler' && RENDER_CTX.has(s.ctxName);
// brand/configurator: a brand's own configurator view (Rotten's overlay), whose add-to-cart click was a cold ~0.7 s fetch.
const PRODUCT = /^(routes\/products\/|routes\/shop\/\[slug\]\/|brand-slots\/route\.product|platform\/controllers\/(product|stock-read|configurator|cart-preload)|components\/reviews\/|brand\/configurator\/)/;

const GROUPS: Record<WarmGroup, (s: ManifestSymbol, brandHome: boolean) => boolean> = {
	// The login modal (#427: nothing of it on an ordinary page until somebody reaches for a sign-in control).
	login: (s) => /^(components\/auth\/|contexts\/LoginModalContext)/.test(s.origin) && (isRender(s) || s.ctxKind === 'eventHandler'),
	// The cart toggle's own functions (platform/cart.ts useCartToggle, gateway bindAction) were two serial ~0.3 s fetches
	// after the drawer code had warmed on the header cart hover (#427, live 2026-11-01).
	// Everything the drawer renders, not only components/cart: shared ui and icons (image, quantity, trash, check), the
	// express buttons, the cart service and the on-demand country read the add path awaits.
	// Not components/cart-totals: that is the checkout's summary, in the checkout bundle. Naming it fetched 65 KB of checkout code at the first tap.
	// brand-slots/cart.*: a brand's own parts of the drawer.
	cart: (s) =>
		(/^(brand-slots\/cart\.|components\/(cart|cart-contents|free-shipping-progress|ui|icons)\/|components\/checkout\/ExpressCheckout|contexts\/CartContext\.tsx|services\/CartService|utils\/addressStorage\.ts|platform\/cart\.ts|platform\/gateway\/gate\.tsx)/.test(
			s.origin,
		) &&
			isRender(s)) ||
		(s.displayName.endsWith('Link_component') && s.ctxName === 'component$'),
	// A brand home view's live parts are *Island components (#427): only they re-render after load, so only they and their click handlers
	// warm. The core home page (routes/index, components/home) warms only in a build without a brand home view: with one it never renders.
	home: (s, brandHome) =>
		(!brandHome && /^(routes\/index\.tsx|components\/home\/)/.test(s.origin) && isRender(s)) ||
		(/^platform\/controllers\/configurator/.test(s.origin) && isRender(s)) ||
		(/^brand-slots\/route\.home/.test(s.origin) && /(^|_)[A-Z][A-Za-z0-9]*Island_/.test(s.displayName) && (isRender(s) || s.ctxKind === 'eventHandler')),
	// The shop page with adds of its own (a brand's tiles): its controller and view, and their handlers.
	// Not the page's own styles as text (#732): this warms on the shop page only, and the page from the server has them. A part of the page that
	// may first render in the browser keeps its styles here; so does all of the product page, whose pay-later line comes after the option.
	shop: (s) => /^(platform\/controllers\/(shop|stock-read|configurator|cart-preload)|brand-slots\/route\.shop|brand\/(?!pages\/))/.test(s.origin) && !(s.ctxName === 'useStyles$' && s.origin.startsWith('brand-slots/')) && (isRender(s) || s.ctxKind === 'eventHandler'),
	// The product page's click handlers too (option pills, add to cart): the add-to-cart handler was itself a cold fetch.
	product: (s) => PRODUCT.test(s.origin) && (isRender(s) || s.ctxKind === 'eventHandler'),
	checkout: (s) =>
		/^(routes\/checkout\/index\.tsx|components\/(checkout|payment|address-form|billing-address-form|cart-totals|cart-contents)\/|contexts\/Checkout)/.test(s.origin) &&
		isRender(s),
};

/** Every file in `files` and its static imports, sorted. */
function closure(m: Manifest, files: readonly (string | undefined)[], base: string): string[] {
	const seen = new Set<string>();
	const add = (name: string | undefined) => {
		if (!name || seen.has(name)) return;
		seen.add(name);
		for (const dep of m.bundles[name]?.imports ?? []) add(dep);
	};
	files.forEach(add);
	return [...seen].sort().map((n) => base + n);
}

// The sign-in pages' own code (the `signin` group): their symbols, the step they may show and the shell around them.
const SIGN_IN = /^(routes\/sign-in\/(google\/)?index\.tsx|routes\/account\/magic-link\/|components\/auth\/(SignInPanel|SignInError|PasskeyOffer)\.tsx)/;
const SIGN_IN_PATH = /^\/(sign-in|sign-in\/google|login|account\/magic-link)\/?$/;

/** What /sign-in and /account/magic-link fetch to work. Not in the warm script: these go into those two pages' head. */
export function signInGroup(m: Manifest, base = '/build/'): string[] {
	const files = Object.entries(m.symbols)
		.filter(([, s]) => SIGN_IN.test(s.origin) || (s.origin === 'routes/layout.tsx' && isRender(s)))
		.map(([hash]) => m.mapping[hash]);
	return closure(m, files, base);
}

/** The files to modulepreload in this page's head: the sign-in group on its two pages, nothing anywhere else. */
export const pagePreloads = (path: string, signIn: readonly string[]): readonly string[] => (isSignInPage(path) ? signIn : []);

/** In the head of /sign-in: a browser without WebAuthn never shows the passkey button, so nothing moves. */
export const NO_WEBAUTHN_SCRIPT = "window.PublicKeyCredential||document.documentElement.classList.add('sr-no-webauthn')";
/** In the head of /sign-in/google/: the token leaves the address bar before anything else runs (google-redirect.ts). */
export const GOOGLE_RETURN_SCRIPT = `location.hash&&(window.${GOOGLE_FRAGMENT_GLOBAL}=location.hash,history.replaceState(history.state,'',location.pathname+location.search))`;
export const isSignInPage = (path: string): boolean => SIGN_IN_PATH.test(path);

/** `start`: the file with the folder's own start.ts, which the page runs as soon as it is there, not only once the page around it is awake. */
/** `workers`: a worker's own file is asked for only once the app runs, one more round trip before it can answer. */
export interface AppFiles { scripts: string[]; wasm: string[]; workers: string[]; start?: string }
/**
 * A brand's own app on one of its pages (routes.json content[].preload names its folder): all of the app's files and its WebAssembly, for
 * the page's head. Found one after another they cost a phone far away a round trip each.
 */
export function appGroup(m: Manifest & { assets?: Record<string, unknown> }, folder: string, base = '/build/'): AppFiles {
	const own = folder.replace(/^src\//, '');
	const files = Object.entries(m.symbols).filter(([, s]) => s.origin.startsWith(own) || (s.origin === 'platform/controllers/content.tsx' && /Brand(Content|Home)Mount/.test(s.displayName))).map(([hash]) => m.mapping[hash]); // and the mount every such page goes through
	const loaded = Object.entries(m.bundles).filter(([, b]) => (b as { origins?: string[] }).origins?.some((o) => o.replace(/^src\//, '').startsWith(own))).map(([name]) => name);
	const start = Object.entries(m.bundles).find(([, b]) => (b as { origins?: string[] }).origins?.includes(`src/${own}start.ts`))?.[0];
	return { scripts: closure(m, [...files, ...loaded], base), ...(start && { start: base + start }), wasm: Object.keys(m.assets ?? {}).filter((f) => f.startsWith('build/') && f.endsWith('.wasm')).map((f) => `/${f}`), workers: Object.keys(m.assets ?? {}).filter((f) => /^assets\/[\w.-]*worker-[\w-]+\.js$/.test(f)).map((f) => `/${f}`) };
}
/**
 * On the sign-in pages: the app the person is about to open, once this page has loaded and the line is free. Every file by its final
 * address into the browser's own cache; nothing of it runs here. Save-Data asks for nothing.
 */
export const appWarmScript = (app: AppFiles): string =>
	`addEventListener('load',function(){setTimeout(function(){if(navigator.connection&&navigator.connection.saveData)return;${JSON.stringify([...app.scripts, ...app.workers, ...app.wasm])}.forEach(function(u){fetch(u,{priority:'low'}).catch(function(){})})},300)},{once:true})`;
export function loadAppGroup(distDir: string | null, folder: string | undefined): AppFiles {
	if (!distDir || !folder) return { scripts: [], wasm: [], workers: [] };
	try {
		return appGroup(JSON.parse(readFileSync(join(distDir, 'q-manifest.json'), 'utf8')) as Manifest, folder);
	} catch {
		return { scripts: [], wasm: [], workers: [] };
	}
}

/** The sign-in group of this build, from <distDir>/q-manifest.json, or none. */
export function loadSignInGroup(distDir: string | null): string[] {
	if (!distDir) return [];
	try {
		return signInGroup(JSON.parse(readFileSync(join(distDir, 'q-manifest.json'), 'utf8')) as Manifest);
	} catch {
		return [];
	}
}

/** Per group, the hashed /build/ files of the matching symbols plus their static imports. */
export function warmGroups(m: Manifest, base = '/build/'): Record<WarmGroup, string[]> {
	const out = {} as Record<WarmGroup, string[]>;
	const brandHome = Object.values(m.symbols).some((s) => s.origin.startsWith('brand-slots/route.home'));
	for (const g of Object.keys(GROUPS) as WarmGroup[]) {
		out[g] = closure(m, Object.entries(m.symbols).filter(([, sym]) => GROUPS[g](sym, brandHome)).map(([hash]) => m.mapping[hash]), base);
	}
	return out;
}

/** The product page's own data (its route loaders), by the id in the file name the router asks for. */
export function productData(m: Manifest): string[] {
	return Object.entries(m.symbols).filter(([, s]) => s.ctxName === 'routeLoader$' && /^platform\/product(-detail|-related)?\.ts$/.test(s.origin)).map(([hash]) => hash.replace(/^s_/, '')).sort();
}

/** The inline warm script. Home: `/`; product: /products/<slug>/ or /shop/<slug>/ (Rotten's PDP route). The shop page only when its tiles
 *  add to the cart themselves (a button with data-live-sku); other listings would load code they never run. Save-Data warms nothing. */
export function warmScript(groups: Record<WarmGroup, string[]>, data: string[] = []): string {
	return `(()=>{var g=${JSON.stringify(groups)},q=${JSON.stringify(data)},d={},c=0,P;function w(k,low,then){if(d[k])return;d[k]=1;var a=g[k]||[],n=a.length,one=function(){if(!--n&&then)then();if(!--c)back()};c+=n;for(var i=0;i<a.length;i++){var l=document.createElement('link');l.rel='modulepreload';l.href=a[i];if(low)l.fetchPriority='low';l.onload=l.onerror=one;document.head.appendChild(l)}}` +
		// #684: Stripe.js (330 KB, its own host) right after the checkout's own files, not after they have also run. Only with a bag and a Stripe
		// shop (early-reads.ts sets `sj`), never beside our own files: two hosts share the phone's line without any order.
		// Without outside script there is no Stripe.js to ask for.
		(noOutsideScripts() ? `function pay(){}` : `function pay(){var s=window.${EARLY_READS_GLOBAL};if(s&&s.sj)s.sj.then(function(y){if(!y||location.pathname!=='/checkout/')return;var l=document.createElement('link');l.rel='preload';l.as='script';l.href='${STRIPE_JS}';document.head.appendChild(l)})}`) +
		// The bag's wallet buttons need Stripe.js too, and asked for it seconds after the tap that opened the bag. That tap asks for it now: the
		// same file, only sooner, so a visitor who adds nothing pays nothing. A shop with another gateway is told apart by its own config.
		(noOutsideScripts() ? `function card(){}` : `function card(){if(d.card)return;d.card=1;fetch('/v1/shop/config').then(function(r){return r.json()}).then(function(j){if(!j.stripeConfigured||!j.stripePublishableKey||document.querySelector('script[src^="https://js.stripe.com"]'))return;var l=document.createElement('link');l.rel='preload';l.as='script';l.href='${STRIPE_JS}';document.head.appendChild(l)}).catch(function(){})}`) +
		`function sd(){return!!(navigator.connection&&navigator.connection.saveData)}` +
		`function bag(){if(!sd()&&location.pathname.indexOf('/checkout')!==0)w('cart',1)}` +
		`function after(){var f=function(){if(sd())return;var p=location.pathname;if(p==='/')w('home',1);else if(p.indexOf('/checkout')===0)w('checkout',1,pay);else if(p==='/shop/'){if(document.querySelector('button[data-live-sku]'))w('shop',1)}else if(/^\\/(products|shop)\\/[^/]+\\/?$/.test(p))w('product',1);if(/(^|; )sr_cart=/.test(document.cookie))bag()};'requestIdleCallback'in window?requestIdleCallback(f,{timeout:2000}):setTimeout(f,200)}` +
		`document.readyState==='complete'?after():addEventListener('load',after,{once:true});` +
		// A product's page is fetched as the finger comes down on a plain link to it (utils/prerender.ts PRODUCT_RULES_TEXT). Browsers without
		// Speculation Rules do nothing.
		`(function(){var r=function(){try{if(!HTMLScriptElement.supports||!HTMLScriptElement.supports('speculationrules'))return;var s=document.createElement('script');s.type='speculationrules';s.textContent=${JSON.stringify(PRODUCT_RULES_TEXT)};document.head.appendChild(s)}catch(e){}};document.readyState==='complete'?r():addEventListener('load',r,{once:true})})();` +
		`addEventListener('scroll',function(){var f=function(){var p=location.pathname;if(sd()||document.querySelector('button[data-live-sku]')||/^\\/(products|shop)\\/[^/]+\\/?$/.test(p))return;if(/^\\/(shop|collections)\\//.test(p))w('product',1);bag()};'requestIdleCallback'in window?requestIdleCallback(f,{timeout:2000}):setTimeout(f,200)},{once:true,passive:true});` +
		`function ask(h){if(d[h])return;d[h]=1;var l=document.createElement('link');l.rel='preload';l.as='fetch';l.crossOrigin='anonymous';l.href=h;document.head.appendChild(l)}` +
		`function route(u){if(u.pathname===location.pathname)return;var p=u.pathname.replace(/\\/?$/,'/'),c=document.querySelector('[q\\\\:manifest-hash]'),v=c&&c.getAttribute('q:manifest-hash');ask(p+'q-route.json'+u.search);if(v&&!sd())q.forEach(function(i){ask(p+'q-loader-'+i+'.'+v+'.json'+u.search)})}` +
		`function intent(e){if((e.type==='pointerdown'||e.type==='touchstart')&&/^\\/(products|shop)\\/[^/]+\\/?$/.test(location.pathname)){w('product');w('cart')}if(e.type!=='pointerover'&&e.type!=='focusin'&&location.pathname==='/shop/'&&e.target.closest&&e.target.closest('button[data-live-sku]')){w('shop');w('cart')}var t=e.target,b=t&&t.closest?t.closest('button'):null;if(b&&/sign ?in|log ?in/i.test((b.getAttribute('aria-label')||'')+' '+b.textContent))w('login');if(b&&/cart|bag/i.test((b.getAttribute('aria-label')||'')+' '+b.textContent))w('cart');var a=t&&t.closest?t.closest('a[href],[data-warm]'):null;if(!a)return;var k=a.getAttribute('data-warm');if(k){w(k);return}try{var u=new URL(a.href,location.href);if(u.origin!==location.origin)return;if(u.pathname.indexOf('/checkout')===0)w('checkout');else if(/^\\/(products|shop)\\/[^/]+\\/?$/.test(u.pathname)){w('product');if((e.type==='pointerdown'||e.type==='touchstart')&&a.hasAttribute('q:link'))route(u)}}catch(x){}}` +
		`document.addEventListener('sr-warm-checkout',function(){if(!sd())w('checkout',1)});` +
		`['pointerover','focusin','pointerdown','touchstart'].forEach(function(t){document.addEventListener(t,intent,{capture:true,passive:true})});` +
		// A click, not a touch: a scroll that starts on the button adds nothing. `data-live-sku` goes once the stock is known; a brand marks its add
		// buttons with data-warm="cart" to be heard after that too.
		`document.addEventListener('click',function(e){if(e.target.closest&&e.target.closest('button[data-warm="cart"],button[data-live-sku]'))card()},{capture:true,passive:true});` +
		// #730: a tap whose code is still on its way: pictures out of sight stop loading until it is there (3 s at most, or a scroll). On a slow
		// phone the 15 pictures of a shop page took more of the line than the code. A stopped picture starts again from its own address.
		`function hold(){if(!c||P)return;P=[];[].forEach.call(document.images,function(i){if(i.complete)return;var r=i.getBoundingClientRect();if(r.bottom>0&&r.top<innerHeight&&r.right>0&&r.left<innerWidth)return;var u=i.parentNode;[i].concat(u&&u.tagName==='PICTURE'?[].slice.call(u.querySelectorAll('source')):[]).forEach(function(e){['srcset','src'].forEach(function(n){var v=e.getAttribute(n);if(v!==null){P.push([e,n,v]);e.removeAttribute(n)}})})});setTimeout(back,3000);addEventListener('scroll',back,{once:true,passive:true})}` +
		`function back(){var l=P;if(!l)return;P=0;l.forEach(function(x){if(!x[0].hasAttribute(x[1]))x[0].setAttribute(x[1],x[2])})}` +
		`['pointerdown','touchstart'].forEach(function(t){document.addEventListener(t,hold,{capture:true,passive:true})})})()`;
}

/** The script for this build, from <distDir>/q-manifest.json (the runtime manifest strips symbol origins), or null. */
export function loadWarmScript(distDir: string | null): string | null {
	if (!distDir) return null;
	try {
		const manifest = JSON.parse(readFileSync(join(distDir, 'q-manifest.json'), 'utf8')) as Manifest;
		return warmScript(warmGroups(manifest), productData(manifest));
	} catch {
		return null;
	}
}
