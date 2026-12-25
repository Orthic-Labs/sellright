/** The built server's files (entry.express.tsx): the small build-time copy, and none of the headers that only a document needs. Checked on the
 *  built server on purpose: the source had the right order while the bundle served every script uncompressed. */
import { request as httpRequest } from 'node:http';
import { test, expect } from './fixtures';
import { STORE_URL } from './support/env.mjs';

/** A raw GET: `fetch` and the browser would undo the encoding. */
const get = (path: string, encoding = 'br') =>
	new Promise<{ status: number; headers: Record<string, string | string[] | undefined>; size: number }>((done, fail) => {
		httpRequest(new URL(path, STORE_URL), { headers: { 'accept-encoding': encoding } }, (r) => {
			let size = 0;
			r.on('data', (c: Buffer) => { size += c.length; }).on('end', () => done({ status: r.statusCode!, headers: r.headers, size }));
		}).on('error', fail).end();
	});

test('every script a page names is sent as its small copy, cacheable for good, without the page policy', async () => {
	const html = await (await fetch(STORE_URL)).text();
	const scripts = [...new Set(html.match(/\/build\/q-[\w-]+\.js/g) ?? [])];
	expect(scripts.length).toBeGreaterThan(5);
	let small = 0;
	for (const path of scripts) {
		const [plain, br, gzip] = await Promise.all([get(path, 'identity'), get(path), get(path, 'gzip')]);
		expect(plain.headers['content-encoding'], path).toBeUndefined();
		for (const r of [plain, br, gzip]) {
			expect(r.status, path).toBe(200);
			expect(r.headers['content-security-policy'], path).toBeUndefined();
			expect(r.headers['x-content-type-options'], path).toBe('nosniff');
			expect(r.headers['cache-control'], path).toContain('immutable');
		}
		if (plain.size < 4096) continue; // the build keeps no copy of the smallest files
		small++;
		expect([br.headers['content-encoding'], gzip.headers['content-encoding']], path).toEqual(['br', 'gzip']);
		expect(br.size, path).toBeLessThan(plain.size / 2);
	}
	expect(small).toBeGreaterThan(1);
});

test('a document, and a path that is no file, keep the policy and are never stored', async () => {
	const page = await get('/shop/');
	expect(page.headers['content-security-policy']).toContain("default-src 'self'");
	for (const path of ['/build/q-nothere.js', '/build/index.html', '/assets/index%2ehtml']) {
		const r = await get(path);
		expect([301, 404], path).toContain(r.status); // a missing script goes on to the router, which adds its slash first
		expect(r.headers['cache-control'], path).toContain('no-store');
	}
	expect((await get('/build/q-nothere.js')).headers['content-security-policy']).toBeTruthy();
});
