// #425: Qwik's loader is added by a tiny inline script, not by the framework's own tag (`qwikLoader: 'never'`).
// It is added after window load (or on the first interaction, or after 4 s): the loader fetches the ~40 KB core chunk as soon as it
// runs, and on a slow phone that download competed with the main image (measured on a live store build, Lighthouse mobile, devtools
// throttle, p50 LCP: home 1.54 -> 1.18 s, shop 1.08 -> 0.98 s, product 1.24 -> 1.09 s). head-order.ts holds Qwik's own core
// preload for the same reason. Cost: price and stock paint 0.2-0.3 s later on the same profile; the parse-time live reads
// (early-reads.ts) still start at document parse.
// Until the loader has run nothing handles events, so the script holds them and replays them once it has: a tap on a button or an
// href="#" link, text typed or autofilled (forms keep values from input events), and a submit of a `preventdefault:submit` form,
// whose handler has to see it first. A real link or a form with its own action is left to the browser. If the loader never arrives,
// those forms stay blocked.
import type { GlobalInjections } from '@qwik.dev/core/optimizer';

/** The bootstrap that adds `<script type="module" src>` once and replays what happened before it ran. Exported for tests. */
export function deferredLoaderScript(src: string): string {
	return `(()=>{var d=0,q,f,u,m=[];` +
		// Buttons that are not submitting a form, and href="#" links.
		`function c(e){var t=e.target,b=t&&t.closest&&t.closest('button,[role=button],a[href="#"]');if(!b||b.form&&b.type==='submit')return;` +
		`if(b.tagName==='A'){if(b.getAttribute('href')!=='#')return;e.preventDefault()}q=b}` +
		`function i(e){if(m.indexOf(e.target)<0)m.push(e.target)}` +
		`function s(e){var t=e.target;if(t&&t.hasAttribute&&t.hasAttribute('preventdefault:submit')){e.preventDefault();f=t;u=e.submitter}}` +
		`var l=[['click',c],['input',i],['change',i],['submit',s]];l.forEach(function(x){addEventListener(x[0],x[1],true)});` +
		// Replay: field values first, so the handler behind the tap or submit reads them.
		`function done(){l.forEach(function(x){removeEventListener(x[0],x[1],true)});` +
		`m.forEach(function(t){if(t.isConnected){t.dispatchEvent(new Event('input',{bubbles:true}));t.dispatchEvent(new Event('change',{bubbles:true}))}});` +
		`if(q&&q.isConnected)q.click();if(f&&f.isConnected)f.requestSubmit(u&&u.isConnected?u:null)}` +
		`function go(){if(d)return;d=1;var n=document.createElement('script');n.type='module';n.src=${JSON.stringify(src)};` +
		// The loader reads the page's event list, printed at the end of <body>: wait for the parser if it is still going.
		`n.onload=function(){if(document.readyState==='loading')addEventListener('DOMContentLoaded',done);else done()};document.head.appendChild(n)}` +
		`['pointerdown','keydown','touchstart'].forEach(function(t){addEventListener(t,go,{capture:true,passive:true,once:true})});` +
		`addEventListener('load',go);setTimeout(go,4000)})()`;
}

/** The head injections for one render: the deferred bootstrap (with this render's nonce, if any). */
export function deferredLoaderInjections(src: string, nonce: string | undefined): GlobalInjections[] {
	const n: Record<string, string> = nonce ? { nonce } : {};
	return [{ tag: 'script', location: 'head', attributes: { ...n, dangerouslySetInnerHTML: deferredLoaderScript(src) } }];
}
