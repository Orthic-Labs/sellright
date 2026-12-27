// @vitest-environment node
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { expect, it } from 'vitest';

const SRC = fileURLToPath(new URL('..', import.meta.url));

/** Pages live at an address that ends in a slash; one without it answers with a redirect, a round trip more for every tap (#694). */
it('links to our own pages end in a slash', () => {
	const bad: string[] = [];
	for (const f of fs.readdirSync(SRC, { recursive: true, encoding: 'utf8' })) {
		if (!f.endsWith('.tsx') || f.endsWith('.test.tsx') || f.includes('__') || f.startsWith(path.join('platform', 'license'))) continue;
		for (const m of fs.readFileSync(path.join(SRC, f), 'utf8').matchAll(/href=(?:"|\{["'`])(\/[a-z][a-z0-9/-]*[a-z0-9])["'`]/g)) if (m[1] !== '/admin') bad.push(`${f}: ${m[1]}`);
	}
	expect(bad).toEqual([]);
});
