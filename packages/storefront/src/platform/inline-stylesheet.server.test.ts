import { mkdtempSync, mkdirSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';
import { describe, expect, it } from 'vitest';
import { clientDistDir, GLOBAL_SHEET_SCRIPT, inlineStylesheetInjections, readBuiltCss } from './inline-stylesheet.server';

const link = (href: string) => ({ tag: 'link', location: 'head' as const, attributes: { rel: 'stylesheet', href } });

describe('inline global stylesheet (#425 step 2)', () => {
	it('replaces the stylesheet link with an inline <style> in the same position', () => {
		const other = { tag: 'link', location: 'head' as const, attributes: { rel: 'modulepreload', href: '/build/q-a.js' } };
		const out = inlineStylesheetInjections([other, link('/build/style-A.css')], () => ':root{--x:1}');
		expect(out[0]).toBe(other);
		expect(out[1]).toEqual({ tag: 'style', location: 'head', attributes: { 'data-sr-global': '', dangerouslySetInnerHTML: ':root{--x:1}' } });
		// #427: the file stays linked at the end of <body> so client navigation keeps the page styled.
		expect(out[2]).toEqual({ tag: 'link', location: 'body', attributes: { rel: 'stylesheet', href: '/build/style-A.css', media: 'print', 'data-sr-global': '' } });
		expect(out).toHaveLength(3);
	});

	describe('the script that applies the whole file', () => {
		const run = (style: string) => {
			document.head.innerHTML = `${style}<style q:style="c"></style>`;
			document.body.innerHTML = '<link : rel="stylesheet" href="/build/style-A.css" media="print" data-sr-global="">';
			new Function(GLOBAL_SHEET_SCRIPT)();
			return () => [...document.querySelectorAll('style,link')].map((e) => e.tagName + (e.getAttribute('media') ? `:${e.getAttribute('media')}` : ''));
		};
		const loaded = () => {
			const l = document.querySelector('link[media="print"]')!;
			Object.defineProperty(l, 'sheet', { value: {}, configurable: true });
			l.dispatchEvent(new Event('load'));
		};

		it('a page with all rules inline: at the first interaction, once, before the component styles', () => {
			const now = run('<style data-sr-global=""></style>');
			loaded();
			expect(now()).toEqual(['STYLE', 'STYLE', 'LINK:print']);
			for (const t of ['touchstart', 'pointerdown', 'keydown']) document.dispatchEvent(new Event(t));
			expect(now()).toEqual(['STYLE', 'LINK:all', 'STYLE', 'LINK:print']);
		});

		it('a lean page: as soon as the file has loaded, once', () => {
			const now = run('<style data-sr-global="lean"></style>');
			loaded();
			document.dispatchEvent(new Event('pointerdown'));
			expect(now()).toEqual(['STYLE', 'LINK:all', 'STYLE', 'LINK:print']);
			expect(document.querySelector('link')!.hasAttribute(':')).toBe(false); // Qwik must not count the copy as its own element
		});

		it('without the inline style: the link itself', () => {
			const now = run('');
			loaded();
			document.dispatchEvent(new Event('pointerdown'));
			expect(now()).toEqual(['STYLE', 'LINK:all']);
		});

		it.each(['', 'lean'])('a tap before the file is there (%s): no second, urgent request; applied when it has loaded', (kind) => {
			const now = run(`<style data-sr-global="${kind}"></style>`);
			Object.defineProperty(document.querySelector('link')!, 'sheet', { value: null, configurable: true });
			for (const t of ['touchstart', 'pointerdown']) document.dispatchEvent(new Event(t));
			expect(now()).toEqual(['STYLE', 'STYLE', 'LINK:print']);
			loaded();
			expect(now()).toEqual(['STYLE', 'LINK:all', 'STYLE', 'LINK:print']);
		});

		it('a page change after such a tap drops the inline style: it is put back in its place until the file is there', async () => {
			const now = run('<style : data-sr-global="lean"></style>');
			Object.defineProperty(document.querySelector('link')!, 'sheet', { value: null, configurable: true });
			document.dispatchEvent(new Event('pointerdown'));
			document.querySelector('style[data-sr-global]')!.remove();
			await Promise.resolve();
			expect([...document.head.children].map((e) => e.hasAttribute('data-sr-global'))).toEqual([true, false]);
			expect(document.querySelector('style[data-sr-global]')!.hasAttribute(':')).toBe(false);
			loaded();
			expect(now()).toEqual(['STYLE', 'LINK:all', 'STYLE', 'LINK:print']);
		});
	});

	it('keeps the link when the file cannot be read', () => {
		const l = link('/build/style-A.css');
		expect(inlineStylesheetInjections([l], () => null)).toEqual([l]);
	});

	it('reads only /build/*.css under the dist dir and escapes a closing style tag', () => {
		const dist = mkdtempSync(join(tmpdir(), 'sr-css-'));
		mkdirSync(join(dist, 'build'));
		writeFileSync(join(dist, 'build/style-A.css'), 'a{content:"</style>"}');
		const read = readBuiltCss(dist);
		expect(read('/build/style-A.css')).toBe('a{content:"<\\/style>"}');
		expect(read('/build/missing.css')).toBeNull();
		expect(read('/../etc/passwd')).toBeNull();
		expect(readBuiltCss(null)('/build/style-A.css')).toBeNull();
	});

	it('maps server[-suffix]/ to dist[-suffix]/', () => {
		expect(clientDistDir(pathToFileURL('/app/server/entry.ssr.js').href)).toBe(resolve('/app/dist'));
		expect(clientDistDir(pathToFileURL('/app/server-demo/assets/x.js').href)).toBe(resolve('/app/dist-demo'));
		expect(clientDistDir(pathToFileURL('/app/other/x.js').href)).toBeNull();
	});
});
