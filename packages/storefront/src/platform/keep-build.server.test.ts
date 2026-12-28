import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { keepBuild } from './keep-build.server';

const DAY = 86_400_000;
let root: string, kept: string;
const build = (name: string, files: Record<string, string>) => {
	const dir = join(root, name);
	for (const [f, text] of Object.entries(files)) { mkdirSync(join(dir, f, '..'), { recursive: true }); writeFileSync(join(dir, f), text); }
	return dir;
};
const skip = (p: string) => p.endsWith('.html');
const list = () => readdirSync(kept, { recursive: true }).map(String).filter((f) => f.includes('.js') && !f.startsWith('.')).sort();

describe('page files that outlive an update (#734)', () => {
	beforeEach(() => { root = mkdtempSync(join(tmpdir(), 'kept-')); kept = join(root, 'kept'); });
	afterEach(() => rmSync(root, { recursive: true, force: true }));

	it('keeps the files of the build before, small copies too, and never a document', async () => {
		await keepBuild(build('one', { 'q-a.js': 'a', 'q-a.js.br': 'br', 'sub/q-s.js': 's', 'index.html': 'page' }), kept, skip);
		expect(await keepBuild(build('two', { 'q-b.js': 'b' }), kept, skip)).toEqual({ kept: 3, removed: 0 });
		expect(list()).toEqual(['q-a.js', 'q-a.js.br', 'q-b.js', join('sub', 'q-s.js')]);
		expect(existsSync(join(kept, 'index.html'))).toBe(false);
		expect(readFileSync(join(kept, 'q-a.js'), 'utf8')).toBe('a');
	});

	it('counts the days from the update, also for a build that ran for months, and removes them after it', async () => {
		const one = build('one', { 'q-a.js': 'a' }), two = build('two', { 'q-b.js': 'b' }), t = Date.now() + 100 * DAY;
		await keepBuild(one, kept, skip);
		expect(await keepBuild(two, kept, skip, 8, t)).toEqual({ kept: 1, removed: 0 });
		expect(await keepBuild(two, kept, skip, 8, t + 7 * DAY)).toEqual({ kept: 1, removed: 0 });
		expect(await keepBuild(two, kept, skip, 8, t + 9 * DAY)).toEqual({ kept: 0, removed: 1 });
		expect(list()).toEqual(['q-b.js']);
	});

	it('goes on after a broken list, and says so when the folder cannot be written', async () => {
		await keepBuild(build('one', { 'q-a.js': 'a' }), kept, skip);
		writeFileSync(join(kept, '.build.json'), '{');
		expect(await keepBuild(build('two', { 'q-b.js': 'b' }), kept, skip)).toEqual({ kept: 1, removed: 0 });
		await expect(keepBuild(join(root, 'two'), join(root, 'two', 'q-b.js', 'x'), skip)).rejects.toThrow();
	});
});
