// #617: "Add to cart" tapped before the page's scripts have loaded. On a slow phone the tap was kept (deferred-loader.server.ts) and
// carried out 3-4 s later. When it is certain what the tap adds, this inline script sends the add itself and shows the server's answer on the
// button; the page's own add, replayed once Qwik is live, TAKES OVER that same request (takeEarlyAdd, CartService.addLine) instead of sending one.
//
// Sent only for the first add of a browser with no cart, account or saved cart: POST /v1/shop/cart creates a cart holding the item, and until the
// page's own code (or, when the visitor leaves first, pagehide) writes the cart cookie, nothing refers to that cart. So whatever goes wrong
// (no answer, another SKU, a cart made in another tab), dropping it and adding the ordinary way can never put the item in twice.
//
// LOCKED stock rules: the SKU has to be in stock, not a backorder, in the live no-store stock read this document started; nothing is stored; the
// server and the page's own live read stay the judges. A pre-order needs the shopper's consent, so it is left to the page:
// the view leaves the marker off a product it knows to have one, and the live values read (shell) is checked as well.
//
// A view opts in with `data-early-add="<number of option groups>"` on its add button while its own stock is unchecked. The SKU is the
// button's own `data-live-sku`, else that of the element around it, narrowed by the options tapped (`data-held`, early-paint.ts): as many as
// the number says. "1" on a button that lists the SKUs of all sizes means: the one held size decides.
//
// What a tap was for is settled when it happens: the button remembers it (`srAdd`), the replayed click carries it (deferred-loader.server.ts) and
// the page adds exactly that (tappedSku), also when another option was tapped afterwards.

const EARLY_READS_GLOBAL = '__srEarly'; // early-reads.ts, which imports this file

export interface EarlyAddParams {
	/** The stock reads of the page (request keys on `__srEarly.r`). */
	s: string[];
	/** The live values read of a shell render, which names pre-orders; null on a render that carried its values. */
	v: string | null;
}

/** What the script leaves on `__srEarly.add`. */
export interface EarlyAdd {
	sku: string;
	quantity: number;
	/** The destination the cart was priced for. */
	country: string;
	/** The created cart, or null when the request failed. Never rejects. */
	p: Promise<{ token?: string } | null>;
	/** The cart's token, once the button has said "added". */
	t?: string;
	/** The visitor left the page after the answer: the cookie names this cart, and it may have changed since. */
	left?: boolean;
}

const BODY =
	"(function(w,d,P){try{var S=w." + EARLY_READS_GLOBAL + ",ok=Object.create(null),pre=P.v?null:Object.create(null);if(!S||!S.r)return;" +
	"function each(u,f){var p=S.r[u];if(p)p.then(function(r){return r.ok?r.clone().json():null;}).then(function(j){if(j)f(j);}).catch(function(){});}" +
	"P.s.forEach(function(u){each(u,function(j){(j.variants||[]).forEach(function(v){ok[v.sku]=v.inStock===true&&v.backorder!==true;});});});" +
	"if(P.v)each(P.v,function(j){var D=j.detail,l=j.variants||D&&D.product&&D.product.variants||D&&D.length&&[].concat.apply([],D.map(function(x){return x.variants||[];}));if(!l)return;pre=Object.create(null);l.forEach(function(v){pre[v.sku]=v.isPreOrder===true||v.preOrderPrice>0||v.preOrderPriceCents>0;});});" +
	"function live(){return w._qwikEv&&w._qwikEv.roots;}" +
	"function skus(b,n){var own=b.hasAttribute('data-live-sku'),e=own?b:b.closest('[data-live-sku]');if(!e)return null;var l=e.getAttribute('data-live-sku').split(' ');if(!n)return l;" +
	"var h=(own?d:e).querySelectorAll('button[data-held][data-live-sku]');if(h.length!==n)return null;" +
	"for(var i=0;i<n;i++){var k=h[i].getAttribute('data-live-sku').split(' ');l=l.filter(function(x){return k.indexOf(x)>=0;});}return l;}" +
	"function send(sku){var L=w.localStorage,co='US',m;if(S.add||!w.navigator.locks||/(?:^|;\\s*)(?:sr_cart|authToken|(?:__Host-)?sr_cust_csrf|sr_legacy_cart)=[^;\\s]/.test(d.cookie))return null;" +
	"if(L.getItem('vendure_local_cart')!==null||L.getItem('sr_cart_intent')!==null)return null;" +
	"var c=JSON.parse(L.getItem('sr_country_pref')||'null');if(c&&/^[A-Z]{2}$/.test(c.countryCode))co=c.countryCode;else if(m=/(?:^|;\\s*)countryCode=([A-Za-z]{2})(?:;|$)/.exec(d.cookie))co=m[1].toUpperCase();" +
	"var a=S.add={sku:sku,quantity:1,country:co};a.p=w.fetch('/v1/shop/cart',{method:'POST',credentials:'include',cache:'no-store',headers:{'content-type':'application/json'}," +
	"body:JSON.stringify({items:[{sku:sku,quantity:1}],shipCountry:co})}).then(function(r){return r.ok?r.json():null;}).catch(function(){return null;});return a;}" +
	// On window, in the first script of the page: before the deferred loader's own listener, which keeps the tap with its `srAdd`.
	// T: the option groups tapped so far. Fewer than the button needs: the choice was incomplete, whatever is chosen later (null).
	// More than it asks for (a size on a page whose button names one SKU), or H: a control that names no SKU was used (a brand's colour swatch that
	// is a plain button, a quantity step, a select). Either may change what the button's SKU should be, and the page has not redrawn it yet:
	// nothing is sent, and the page decides, in the order of the taps.
	"var T=[],H=0;w.addEventListener('click',function(e){try{var t=e.target,b=t&&t.closest&&t.closest('button,[role=button],a[href=\"#\"],input,select,textarea,label');if(!b||live())return;" +
	"if(!b.hasAttribute('data-early-add')){if(!b.hasAttribute('data-live-sku'))H=1;else if(T.indexOf(b.parentNode)<0)T.push(b.parentNode);return;}" +
	"var n=+b.getAttribute('data-early-add');if(H||T.length>n){b.srAdd=void 0;return;}var l=skus(b,n);b.srAdd=T.length<n?null:void 0;if(!l||l.length!==1)return;b.srAdd=l[0];b.setAttribute('data-adding','1');" +
	"if(!ok[l[0]]||!pre||pre[l[0]])return;var a=send(l[0]);if(!a)return;a.p.then(function(j){" +
	"var x=j&&j.token&&(j.lines||[]).filter(function(v){return v.sku===l[0]&&v.available===true;})[0];if(!x)return;" +
	"a.t=j.token;if(b.hasAttribute('data-adding'))b.setAttribute('data-adding','done');});}catch(x){}},true);" +
	"w.addEventListener('change',function(){if(!live())H=1;},true);" +
	// Left before the page took the add over: it was shown as added, so the next page has to find it.
	"w.addEventListener('pagehide',function(){var a=S.add;if(a&&a.t&&!/(?:^|;\\s*)sr_cart=[^;]/.test(d.cookie)){a.left=true;" +
	"d.cookie='sr_cart='+encodeURIComponent(a.t)+'; Path=/; Max-Age=2592000; SameSite=Lax'+(location.protocol==='https:'?'; Secure':'');}});" +
	"}catch(e){}})(window,document,";

export const earlyAddScriptSource = (p: EarlyAddParams): string =>
	`${BODY}${JSON.stringify(p).replace(/</g, '\\u003c').replace(/>/g, '\\u003e')});`;

/** This document's early add, once. Whoever takes it either adopts its cart or drops it; nobody else can. */
export function takeEarlyAdd(): EarlyAdd | null {
	if (typeof window === 'undefined') return null;
	const store = (window as unknown as Record<string, { add?: EarlyAdd } | undefined>)[EARLY_READS_GLOBAL];
	const add = store?.add;
	if (!store || !add) return null;
	delete store.add;
	return add;
}

/** What an add button's click was for: the SKU a tap kept from before Qwik named, `null` when its choice was incomplete at that moment, and
 *  `undefined` when only the page can tell (an ordinary click, or a tap whose options were not checked yet). */
export const tappedSku = (e: Event | undefined): string | null | undefined => (e as { srAdd?: string | null } | undefined)?.srAdd;

/** The page's own handler answers from here: the marks the script left on the add buttons go away. */
export function clearEarlyAdding(): void {
	for (const el of document.querySelectorAll('[data-adding]')) el.removeAttribute('data-adding');
}
