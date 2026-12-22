/** The blog sanitizer over random markup: valid posts, broken nesting, entities, style attributes and known attacks. */
import { closeSync, openSync, writeSync } from 'node:fs';
import { test } from 'vitest';
import { autoExcerpt, computeReadingTime, sanitizeBlogHtml } from '../src/lib/sanitize-html.js';
import { chance, int, pick } from './fuzz-lib.js';

const TAGS = ['p', 'p', 'h2', 'h1', 'div', 'span', 'a', 'a', 'img', 'br', 'hr', 'ul', 'li', 'li', 'table', 'thead', 'tbody', 'tr', 'td', 'th', 'col', 'svg', 'g', 'path', 'lineargradient', 'linearGradient', 'clipPath', 'text', 'title', 'desc', 'use', 'foreignObject', 'math', 'mi', 'script', 'style', 'textarea', 'option', 'xmp', 'iframe', 'noscript', 'noembed', 'noframes', 'plaintext', 'form', 'input', 'select', 'button', 'image', 'animate', 'P', 'SVG', 'x-y', 'bloc\u212Aquote', 'dd', 'dt', 'body', 'html', 'main', 'section', 'scr', 'styled', 'tit', 'nofoo', 'figure', 'wbr'];
const TEXTS = ['Hello', ' ', 'a & b', '&amp;', '&lt;b&gt;', '&nbsp;', '&notit;', '&notin;', '&copy', '&copy=1', '&#60;', '&#x3c', '&#x3C;img', '&#0;', '&#128;', '&#x81;', '&#xD800;', '&#99999999999;', '&#;', '&#x;', '&', '&&amp', '&bogus;', '&semi;', '&NotEqualTilde;', '<', '< b', '>', '"', "'", '日本', '😀', '\n', '\u2028', '\u00a0', '</', '<!', '<?php x ?>', '<!-- c -->', '<!-->', '<!--->', '<!-- a --!> b', '<!--a--', '<![CDATA[x<b>]]>', '<!doctype html>', '<!dx>', '<!-x>', '</ p>', '</>', '<3', 'word '.repeat(60), '\u0000', '</br>', '</p>', '</image>', '</form/x>', ']]>', '-->'];
const CSS = ['color:red', 'color : red ', ' width: 10px;', ';;', '/* c */', 'a:b/*x*/c', 'a:b /*x*/ c', 'a:b,/*x*/c', 'background:url(x)', 'background: url( "a" )', 'background:url(a;b)', 'background:url(a\\)b)', 'x:"a;b"', "x:'", 'a:b !important', 'a:b! important', 'a:b !IMPORTANT ;', 'important', 'a: important', 'a:b c:d', 'filter:progid:X.Y(a=1)', '--v:{a:b}', '--v: x ', '--v:', '*zoom:1', '_h:1', 'a::b', ':a', 'a', '}', '{', 'b{x:y}', '@media x{a:b}', '@import y;', '@', '@x', '(', ')', 'a:(b', 'a:[b]', 'a:b)', 'a\\:b:c', '\\66 oo:1', '\\', 'a:1/2', 'a:é', 'é:1', 'a:calc(1px + (2 * 3))', 'a:(b"c)', 'a:url', 'a:\\é', '\n', 'grid-area:1 / 2', '$a:1', 'a b:c', 'a!:b', 'a"x":b', 'x:a@b'];
const URLS = ['https://a.example/?a=1&b=2', '/x', '//evil.example', '\\\\evil', '#h', 'example.com', 'mailto:a@b.c', 'javascript:alert(1)', ' JaVaScRiPt:x', 'java\nscript:x', 'java<!-- -->script:x', 'data:text/html,x', 'vbscript:x', '\u00a0javascript:x', '&#106;avascript:x', 'tel:1', 'ftp://x', '', ' ', 'HTTPS://X', 'http:/x', 'a:b', 'x\u0001:y', 'file:///x', 'mailto', '<!--x', 'http<!---->s://x'];
const NAMES = ['href', 'href', 'src', 'title', 'alt', 'class', 'id', 'style', 'style', 'style', 'data-x', 'data-', 'dataX', 'onclick', 'viewBox', 'viewbox', 'HREF', 'Style', 'width', 'd', 'fill', 'target', 'rel', 'xlink:href', 'srcset', '1', '__proto__', '=x', '"', 'a<b', 'data-\u2028', 'role', 'gradientUnits', 'attributeName', 'loading', 'span', 'é'];
const css = () => Array.from({ length: int(0, 4) }, () => pick(CSS)).join(pick([';', ';', '; ', '', ' ']));
const attr = () => { const n = pick(NAMES), v = /^style$/i.test(n) ? css() : /^(href|src|xlink:href)$/i.test(n) ? pick(URLS) : pick(['', 'v', ' a  b ', '1 2', '&quot;x&lt;', '&copy1', '&copy=', 'a"b', '`', ...TEXTS]);
  return pick([() => n, () => `${n}="${v.replaceAll('"', '&quot;')}"`, () => `${n}="${v.replaceAll('"', '&#34')}"`, () => `${n}='${v}'`, () => `${n}=${v}`, () => `${n} = "${v}"`])(); };
const open = (t: string) => `<${t}${Array.from({ length: pick([0, 0, 1, 2, 3]) }, () => pick([' ', ' ', '\n', '/', '  ']) + attr()).join('')}${pick(['>', '>', '>', '>', '/>', ' />', ' >', '', ' / >'])}`;
const node = (depth: number): string => pick([() => pick(TEXTS), () => { const t = pick(TAGS); return open(t) + (depth > 0 ? nodes(depth - 1) : '') + pick([`</${t}>`, `</${t}>`, `</${t}>`, '', `</${pick(TAGS)}>`, `</${t.toUpperCase()} x>`, `</${t}/>`]); }, () => open(pick(TAGS))])();
const nodes = (depth: number): string => Array.from({ length: int(0, 4) }, () => node(depth)).join('');

test('html', () => {
  const fd = openSync(process.env.FUZZ_OUT!, 'w'), N = Number(process.env.FUZZ_N ?? 3000);
  for (let n = 0; n < N; n++) {
    const s = pick([() => nodes(4), () => nodes(4), () => `<p style="${css().replaceAll('"', '&quot;')}">x</p>`, () => '<iframe>'.repeat(int(1, 11)) + nodes(2), () => nodes(5).slice(0, int(1, 200)), () => Array.from({ length: int(1, 6) }, () => pick(TEXTS)).join('')])().toWellFormed();
    const out = sanitizeBlogHtml(s); writeSync(fd, JSON.stringify({ in: s, out, excerpt: autoExcerpt(out), minutes: computeReadingTime(out) }) + '\n');
  }
  closeSync(fd); console.log(`rows ${N} html`);
});
