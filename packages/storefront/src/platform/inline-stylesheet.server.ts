// #425 step 2: the global stylesheet is inlined into every page again instead of linked as a render-blocking /build/style-*.css.
// bedbed29 made it an external <link>, which on a cold load blocks first paint on a second round trip; Damned's previous storefront
// measured exactly that change and rejected it (damned/docs/PERFORMANCE-2026-09-26.md: FCP 599 -> 1,332 ms; inline-all and a
// critical split were equal for FCP/LCP, 599 vs 605 ms). global.css is still emitted as a hashed file (the build-guards CSS gate
// checks it); this module swaps the manifest's stylesheet injection for a <style> with the file's content, read once per process.
// If a file cannot be read, that injection stays a <link> (the page is still styled, only slower).
import { readFileSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import type { GlobalInjections } from '@qwik.dev/core/optimizer';

/** The client build dir next to the server bundle: server[-x]/... -> dist[-x] (entry.express.tsx resolves it the same way). */
export function clientDistDir(fromUrl: string): string | null {
	let dir = dirname(fileURLToPath(fromUrl));
	for (let i = 0; i < 4; i++) {
		const name = basename(dir);
		if (/^server/.test(name)) return join(dir, '..', name.replace(/^server/, 'dist'));
		dir = dirname(dir);
	}
	return null;
}

const isStylesheet = (i: GlobalInjections) => i.tag === 'link' && i.attributes?.rel === 'stylesheet' && typeof i.attributes.href === 'string';

/** Replaces each stylesheet <link> injection with an inline <style> of the same file, in the same position (same cascade order),
 *  and keeps the file itself as a <link> at the end of <body>. #427: client navigation (cart -> checkout) dropped the inline
 *  <style>, leaving the next page unstyled; the body link (same rules, cached after the first visit) keeps every navigated page
 *  styled. #425: the body link starts as media="print" so it never blocks first paint (Lighthouse counted it as render-blocking,
 *  ~450 ms FCP on mobile); GLOBAL_SHEET_SCRIPT applies it on the first interaction, before any client navigation can happen. */
export function inlineStylesheetInjections(injections: GlobalInjections[], read: (href: string) => string | null): GlobalInjections[] {
	const out: GlobalInjections[] = [];
	const keep: GlobalInjections[] = [];
	for (const i of injections) {
		const css = isStylesheet(i) ? read(i.attributes!.href) : null;
		if (css === null) {
			out.push(i);
			continue;
		}
		out.push({ tag: 'style', location: i.location, attributes: { 'data-sr-global': '', dangerouslySetInnerHTML: css } });
		keep.push({ tag: 'link', location: 'body', attributes: { rel: 'stylesheet', href: i.attributes!.href, media: 'print', 'data-sr-global': '' } });
	}
	return [...out, ...keep];
}

/** Applies the whole stylesheet: a copy of the body link right after the inline <style>, so component styles still come after it (at the
 *  end of <body> it overrode them: at the first tap a page's own widths and line heights changed). A client navigation drops the <style>
 *  and keeps the copy. The copy carries no `:`: Qwik counts the elements marked with it when it resumes the page, and one more breaks that. When: on the first interaction, which every client navigation starts with, because it restyles the page; on a page
 *  with only its own rules inline (platform/lean-css.server.ts) as soon as the file is there, because scripts may add other classes.
 *  A tap before the file is there waits for it: a second link with media="all" asks for it urgently, ahead of the scripts that tap needs
 *  (0.2 s later in the bag on a slow phone). If that tap changes the page first, the dropped <style> is put back until then. */
export const GLOBAL_SHEET_SCRIPT = `(function(){var w,m,d=document,T=['pointerdown','keydown','touchstart'];function a(){var s=d.querySelector('style[data-sr-global]'),l=d.querySelector('link[data-sr-global][media="print"]');if(!l)return;if(!l.sheet){if(!w){w=1;k(s)}return}T.forEach(function(t){d.removeEventListener(t,a,true)});d.removeEventListener('load',o,true);if(m)m.disconnect();if(!s){l.media='all';return}var c=l.cloneNode();c.media='all';c.removeAttribute(':');s.after(c)}function o(e){var t=e.target;if(t.tagName==='LINK'&&t.hasAttribute('data-sr-global')&&(w||d.querySelector('style[data-sr-global="lean"]')))a()}function k(s){if(!s)return;m=new MutationObserver(function(L){L.forEach(function(r){if([].indexOf.call(r.removedNodes,s)>=0){m.disconnect();s.removeAttribute(':');d.head.insertBefore(s,d.head.querySelector('style[q\\\\:style]'))}})});m.observe(s.parentNode,{childList:true})}T.forEach(function(t){d.addEventListener(t,a,{capture:true,passive:true})});d.addEventListener('load',o,true)})()`;

/** `/build/style-x.css` -> its content under `distDir`, or null (missing file, or an href outside /build/). */
export function readBuiltCss(distDir: string | null) {
	return (href: string): string | null => {
		if (!distDir || !/^\/build\/[\w.-]+\.css$/.test(href)) return null;
		try {
			// `</style` cannot occur in valid CSS outside strings; escaping it keeps a stray one from closing the element early.
			return readFileSync(join(distDir, href), 'utf8').replace(/<\/style/gi, '<\\/style');
		} catch {
			return null;
		}
	};
}
