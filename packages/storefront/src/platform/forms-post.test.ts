import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

const src = join(__dirname, '..');

/** The opening tag that starts at `from`, up to its first `>` outside braces and quotes. */
function openingTag(text: string, from: number): string {
	let depth = 0;
	let quote = '';
	for (let i = from; i < text.length; i++) {
		const c = text[i];
		if (quote) { if (c === quote) quote = ''; }
		else if (c === '"' || c === "'") quote = c;
		else if (c === '{') depth++;
		else if (c === '}') depth--;
		else if (c === '>' && depth === 0) return text.slice(from, i + 1);
	}
	return text.slice(from);
}

describe('forms without a script', () => {
	it('every form names its method or its address: the default would put the typed fields in the address bar', () => {
		const forms: string[] = [];
		const open: string[] = [];
		for (const file of readdirSync(src, { recursive: true, encoding: 'utf8' }).filter((f) => f.endsWith('.tsx') && !f.endsWith('.test.tsx'))) {
			const text = readFileSync(join(src, file), 'utf8').replace(/\/\*[\s\S]*?\*\/|^\s*\/\/.*$/gm, '');
			for (const m of text.matchAll(/<form\b/g)) {
				const tag = openingTag(text, m.index);
				forms.push(file);
				if (!/\smethod="post"|\saction=/.test(tag)) open.push(`${file}: ${tag.slice(0, 80)}`);
			}
		}
		expect(forms.length).toBeGreaterThan(10);
		expect(open).toEqual([]);
	});
});
