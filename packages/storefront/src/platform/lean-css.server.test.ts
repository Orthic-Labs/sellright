import { describe, expect, it } from 'vitest';
import { leanCss, pageClasses, parseCss, requiredClasses } from './lean-css.server';

const page = (css: string, body: string, state = '') => `<html><head><style>.other{}</style><style : data-sr-global="">${css}</style></head><body>${body}<script type="qwik/state">${state}</script></body></html>`;
const styles = (html: string) => /<style[^>]*data-sr-global[^>]*>([\s\S]*?)<\/style>/.exec(html)![1];

describe('lean global styles (#427)', () => {
	it('reads the classes a selector needs, with escapes, and none from inside brackets', () => {
		expect(requiredClasses('.a.b>.c:hover')).toEqual(['a', 'b', 'c']);
		expect(requiredClasses('.md\\:w-1\\/2')).toEqual(['md:w-1/2']);
		expect(requiredClasses('.\\32xl\\:p-4')).toEqual(['2xl:p-4']);
		expect(requiredClasses('.text-\\[13px\\] a')).toEqual(['text-[13px]']);
		expect(requiredClasses(':is(.dark .a) p:not(.b)[class~=".c"]')).toEqual([]);
	});

	it('keeps element rules, used classes, at-rules and fonts; drops rules for other pages', () => {
		const css = '@layer base,utilities;@font-face{font-family:X;src:url("a;b}.woff2")}@layer base{body{margin:0}}@layer utilities{.p-4{padding:1rem}.p-9{padding:9rem}@media (min-width:40rem){.sm\\:p-2{padding:2px}.sm\\:p-3{padding:3px}}}@keyframes k{0%{opacity:0}to{opacity:1}}@property --x{syntax:"*";inherits:false}.a,.zz{color:red}.zz .a{color:blue}';
		const out = styles(leanCss(page(css, '<p class="p-4 sm:p-2 a">x</p>')));
		expect(out).toBe('@layer base,utilities;@font-face{font-family:X;src:url("a;b}.woff2")}@layer base{body{margin:0}}@layer utilities{.p-4{padding:1rem}@media (min-width:40rem){.sm\\:p-2{padding:2px}}}@keyframes k{0%{opacity:0}to{opacity:1}}@property --x{syntax:"*";inherits:false}.a,.zz{color:red}');
	});

	it('an emptied layer keeps its place in the order', () => {
		expect(styles(leanCss(page('@layer one{.x{top:0}}@layer two{p{top:1px}}', '<p>x</p>')))).toBe('@layer one;@layer two{p{top:1px}}');
	});

	it('counts classes of the serialised state and decoded attributes, not those of the styles', () => {
		const c = pageClasses(page('.no{}', '<p class="a [&amp;>svg]:h-4"></p><i class=\'b c\'></i>', '["open d","\\"e"]'));
		for (const x of ['a', '[&>svg]:h-4', 'b', 'c', 'open', 'd', 'e']) expect(c.has(x), x).toBe(true);
		expect(c.has('no')).toBe(false);
	});

	it('marks the page, changes nothing else, and leaves a page without the global style alone', () => {
		const html = page('.a{top:0}.b{top:1px}', '<p class="a">$& $1</p>');
		expect(leanCss(html)).toBe(html.replace('.b{top:1px}', '').replace('data-sr-global=""', 'data-sr-global="lean"'));
		expect(leanCss('<html><style>.a{}</style></html>')).toBe('<html><style>.a{}</style></html>');
	});

	it('keeps the whole stylesheet when it cannot be read back exactly', () => {
		const html = page('.b{top:1px}@media print{.a{top:0}', '<p class="a">x</p>');
		expect(leanCss(html)).toBe(html);
	});

	it('comments and nested rules survive as part of their rule', () => {
		expect(parseCss('/* } */.a{top:0;&:hover{top:1px}}')).toEqual([{ classes: [['a']], text: '.a{top:0;&:hover{top:1px}}' }]);
	});
});
