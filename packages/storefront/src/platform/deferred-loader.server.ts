// #425: Qwik's loader is added by a tiny inline script, not by the framework's own tag (`qwikLoader: 'never'`).
// It is added after window load (or on the first interaction, or after 4 s): the loader fetches the ~40 KB core chunk as soon as it
// runs, and on a slow phone that download competed with the main image (measured on a live store build, Lighthouse mobile, devtools
// throttle, p50 LCP: home 1.54 -> 1.18 s, shop 1.08 -> 0.98 s, product 1.24 -> 1.09 s). head-order.ts holds Qwik's own core
// preload for the same reason. Cost: price and stock paint 0.2-0.3 s later on the same profile; the parse-time live reads
// (early-reads.ts) still start at document parse.
// Until the loader has run nothing handles events, so the script keeps what the visitor does, in order, and replays it once the
// loader is live: taps on a button or an href="#" link, text typed or autofilled (forms keep values from input events), and
// submits of a `preventdefault:submit` form, whose handler has to see them first. A real link or a form with its own action is left
// to the browser. Qwik's loader runs the handlers of successive events one after the other, so the replay keeps their order too.
//  - Immediate repeats of the same action on the same control count once: somebody who taps a menu three times because nothing
//    happens wants it open. The same control again after something else is a new action.
//  - A tap that says which item it was for (`srAdd` on the button, platform/early-add.ts) keeps that: the replayed event carries it.
//  - A loader that fails, or loads and does not start, is tried twice more. After that, or when it is still missing after 10 s, a
//    notice with a reload link appears, whether or not anything was tried: a page can be all "Loading…" until the loader runs. If a
//    slow loader does arrive, the notice goes away and the replay runs.
import type { GlobalInjections } from '@qwik.dev/core/optimizer';

/** What the notice says when the page's script does not arrive. */
export const LOADER_LOST_TEXT = 'This page did not finish loading, so buttons and forms do not work yet.';

/** The bootstrap that adds `<script type="module" src>` and replays what happened before it ran. Exported for tests. */
export function deferredLoaderScript(src: string): string {
	return `(()=>{var started=0,tries=0,box,held=[],D=document;` +
		`function add(kind,el,by){var z=held[held.length-1];if(!(z&&z[0]===kind&&z[1]===el&&z[2]===by))held.push([kind,el,by])}` +
		// Buttons that are not submitting a form, and href="#" links.
		`function click(e){var t=e.target,b=t&&t.closest&&t.closest('button,[role=button],a[href="#"]');if(!b||b.form&&b.type==='submit')return;` +
		`if(b.tagName==='A'){if(b.getAttribute('href')!=='#')return;e.preventDefault()}add('click',b,b.srAdd)}` +
		`function input(e){add('input',e.target)}` +
		`function submit(e){var t=e.target;if(t&&t.hasAttribute&&t.hasAttribute('preventdefault:submit')){e.preventDefault();add('submit',t,e.submitter)}}` +
		`var on=[['click',click],['input',input],['change',input],['submit',submit]];on.forEach(function(x){addEventListener(x[0],x[1],true)});` +
		`function notice(){if(box||!D.body)return;box=D.createElement('div');box.setAttribute('role','alert');` +
		`box.style.cssText='position:fixed;left:0;right:0;bottom:0;z-index:2147483647;padding:14px 16px;background:#111;color:#fff;font:16px/1.4 system-ui,sans-serif;text-align:center';` +
		`box.textContent=${JSON.stringify(LOADER_LOST_TEXT + ' ')};var a=D.createElement('a');a.href=location.href.split('#')[0];a.textContent='Reload';a.style.cssText='color:#fff;text-decoration:underline';` +
		`box.appendChild(a);D.body.appendChild(box)}` +
		`function replay(){if(box){box.remove();box=0}on.forEach(function(x){removeEventListener(x[0],x[1],true)});` +
		`held.forEach(function(x){var t=x[1],by=x[2];if(!t.isConnected)return;if(x[0]==='click'){var f=function(e){e.srAdd=by};addEventListener('click',f,true);t.click();removeEventListener('click',f,true)}` +
		`else if(x[0]==='submit')t.requestSubmit(by&&by.isConnected?by:null);` +
		`else{t.dispatchEvent(new Event('input',{bubbles:true}));t.dispatchEvent(new Event('change',{bubbles:true}))}});held=[]}` +
		`function again(){if(++tries<3)setTimeout(load,tries*1000);else notice()}` +
		// A retry needs its own address: a browser may remember that a module failed.
		`function load(){var n=D.createElement('script');n.type='module';n.src=${JSON.stringify(src)}+(tries?'?retry='+tries:'');n.onerror=again;` +
		// Live only when Qwik's loader has replaced the page's event list. It reads that list at the end of <body>: wait for the parser.
		`n.onload=function(){if(!(window._qwikEv&&window._qwikEv.roots))return again();if(D.readyState==='loading')addEventListener('DOMContentLoaded',replay);else replay()};D.head.appendChild(n)}` +
		`function go(){if(started)return;started=1;load();setTimeout(function(){if(!(window._qwikEv&&window._qwikEv.roots))notice()},10000)}` +
		`['pointerdown','keydown','touchstart'].forEach(function(t){addEventListener(t,go,{capture:true,passive:true,once:true})});` +
		`addEventListener('load',go);setTimeout(go,4000)})()`;
}

/** The head injections for one render: the deferred bootstrap (with this render's nonce, if any). */
export function deferredLoaderInjections(src: string, nonce: string | undefined): GlobalInjections[] {
	const n: Record<string, string> = nonce ? { nonce } : {};
	return [{ tag: 'script', location: 'head', attributes: { ...n, dangerouslySetInnerHTML: deferredLoaderScript(src) } }];
}
