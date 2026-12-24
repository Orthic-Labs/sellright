// pnpm-workspace.yaml forces css-select and css-what past svgo's ranges; this proves svgo's selector matching still works.
import assert from 'node:assert/strict';
import { realpathSync } from 'node:fs';
import { createRequire } from 'node:module';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath, pathToFileURL } from 'node:url';

// svgo is not a direct dependency: load the copy @qwik.dev/router uses.
const router = realpathSync(path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'node_modules', '@qwik.dev', 'router'));
const require = createRequire(path.join(router, 'package.json'));

const SVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 10">
<style>.a{fill:#111111} rect[data-k="v"]{stroke:#222222} circle:first-of-type{opacity:.5} g>:not(.a):last-child{stroke-width:3}</style>
<g><rect class="a" width="5" height="5"/><rect data-k="v" x="10" width="5" height="5"/><circle cx="25" cy="5" r="4"/><ellipse cx="35" cy="5" rx="3" ry="2"/></g>
</svg>`;

for (const [kind, load] of [
	['import', () => import(pathToFileURL(path.join(path.dirname(require.resolve('svgo')), '..', 'lib', 'svgo-node.js')).href)],
	['require', () => require('svgo')],
]) {
	test(`svgo (${kind}) inlines class, attribute and pseudo selectors`, async () => {
		const { optimize } = await load();
		const out = optimize(SVG, { plugins: [{ name: 'inlineStyles', params: { onlyMatchedOnce: false } }] }).data;
		const tag = (name, i = 0) => out.match(new RegExp(`<${name}\\b[^>]*>`, 'g'))[i];
		assert.match(tag('rect'), /style="fill:#111(111)?"/);
		assert.match(tag('rect', 1), /style="stroke:#222(222)?"/);
		assert.match(tag('circle'), /style="opacity:\.5"/);
		assert.match(tag('ellipse'), /style="stroke-width:3"/);
		assert.doesNotMatch(out, /<style/);
	});
}

test('svgo default preset runs on a styled SVG', async () => {
	const { optimize } = require('svgo');
	const out = optimize(SVG).data;
	for (const value of ['#111', '#222', 'opacity', 'stroke-width']) assert.ok(out.includes(value), `${value} lost: ${out}`);
});
