/**
 * A shop that is closed to the visitor: not open yet (404) or in maintenance (503). The document is the shell alone, with its own
 * title and body, never stored, and rendering it logs no error. A preview token opens the shop (200).
 *
 * Runs the built storefront against its own stub API, so the shared store is never closed under the other specs. No browser.
 */
import { spawn, type ChildProcess } from 'node:child_process';
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { test, expect } from '@playwright/test';
import { STOREFRONT_DIR } from './support/env.mjs';

const PREVIEW = 'let-me-in';
const PAGES = ['/', '/products/anything/', '/shop/', '/collections/anything/', '/checkout/', '/checkout/confirmation/ABC/', '/blog/', '/blog/anything/', '/galleries/', '/galleries/anything/', '/search/?q=a', '/sign-in/', '/contact/', '/no-such-page/'];
const policy = { label: 'Label', sub: 'Sub' };
const IDENTITY = {
	storeName: 'Stub Shop', legalName: 'Stub Shop', tagline: 'A stub.', supportEmail: 'help@example.test', logoText: 'Stub', logoImageUrl: null, ogImageUrl: '/og.jpg', address: null, social: {},
	colors: { primary: '#000', secondary: '#000', accent: '#000', background: '#fff', surface: '#fff', text: '#000', textMuted: '#000', border: '#000' },
	fonts: { display: 'serif', body: 'serif', mono: 'monospace' }, currency: 'USD', locale: 'en', siteOrigin: 'https://shop.example.test', published: false,
	policies: { shipping: policy, returns: policy, payment: policy },
};

let maintenance = false;
let api: Server;
let store: ChildProcess;
let origin = '';
let log = '';

const listen = (server: Server) => new Promise<number>((done) => server.listen(0, '127.0.0.1', () => done((server.address() as AddressInfo).port)));

/** The publish gate of the engine: every shop route but the config is 404 without the preview token. */
function stubApi(): Server {
	return createServer((req, res) => {
		const path = new URL(req.url ?? '/', 'http://stub').pathname;
		const send = (status: number, body: unknown) => {
			res.writeHead(status, { 'content-type': 'application/json' });
			res.end(JSON.stringify(body));
		};
		const notFound = () => send(404, { error: { code: 'NOT_FOUND', message: 'store not found' } });
		if (path === '/v1/maintenance') return send(200, { maintenance });
		if (path === '/v1/shop/config') return send(200, { maintenance, payments: {} });
		if (!maintenance && req.headers['x-preview-token'] !== PREVIEW) return notFound();
		if (path === '/v1/shop/identity') return send(200, IDENTITY);
		if (path === '/v1/shop/blog' || path === '/v1/shop/catalog/products' || path === '/v1/shop/collections') return send(200, { items: [], total: 0, totalItems: 0 });
		return notFound();
	});
}

test.beforeAll(async () => {
	api = stubApi();
	const apiPort = await listen(api);
	const probe = createServer();
	const port = await listen(probe);
	await new Promise((done) => probe.close(done));
	origin = `http://127.0.0.1:${port}`;
	store = spawn(process.execPath, [process.env.E2E_STORE_SERVER ?? 'server-e2e/entry.express.js'], {
		cwd: STOREFRONT_DIR,
		env: { ...process.env, PORT: String(port), HOST: '127.0.0.1', NODE_ENV: 'production', SELLRIGHT_API_URL: `http://127.0.0.1:${apiPort}`, CATALOG_DIR: '' },
	});
	store.stdout?.on('data', (chunk) => (log += chunk));
	store.stderr?.on('data', (chunk) => (log += chunk));
	await expect.poll(() => fetch(`${origin}/robots.txt`).then(() => true, () => false), { timeout: 30_000 }).toBe(true);
});

test.afterAll(async () => {
	store?.kill();
	await new Promise((done) => api?.close(done));
});

/** Everything the server printed that reports a fault; the access lines of 4xx/5xx answers are not faults. */
const faults = () => log.split('\n').filter((line) => !line.startsWith('[http-error]') && /error|failed/i.test(line));

async function shell(path: string) {
	const res = await fetch(origin + path, { redirect: 'manual' });
	const html = await res.text();
	return { status: res.status, cache: res.headers.get('cache-control') ?? '', title: /<title[^>]*>([^<]*)<\/title>/.exec(html)?.[1], html };
}

function expectShellOnly(html: string, path: string) {
	expect(html.match(/<!DOCTYPE/gi), path).toHaveLength(1);
	expect(html, path).toContain('noindex, nofollow');
	expect(html, `${path} renders no route`).not.toContain('<q:template');
}

test('a shop that is not open yet answers every page with the closed shell', async () => {
	maintenance = false;
	log = '';
	for (const path of PAGES) {
		const page = await shell(path);
		expect(page.status, path).toBe(404);
		expect(page.cache, path).toContain('no-store');
		expect(page.title, path).toBe('Not open yet');
		expect(page.html, path).toContain('This store is not open yet. Please check back soon.');
		expectShellOnly(page.html, path);
	}
	expect(faults()).toEqual([]);
});

test('maintenance answers every page with the back-soon shell', async () => {
	maintenance = true;
	log = '';
	// The stub has no product, collection, post or gallery, and a page that looks one up and finds none answers its own 404.
	for (const path of PAGES.filter((p) => !/anything|galleries/.test(p))) {
		const page = await shell(path);
		expect(page.status, path).toBe(503);
		expect(page.cache, path).toContain('no-store');
		expect(page.title, path).toBe('Back soon');
		expect(page.html, path).toContain('The store is undergoing brief maintenance.');
		expectShellOnly(page.html, path);
	}
	expect(faults()).toEqual([]);
});

test('the preview token opens a shop that is not open yet', async () => {
	maintenance = false;
	log = '';
	for (const path of ['/', '/shop/', '/blog/']) {
		const page = await shell(`${path}?preview_token=${PREVIEW}`);
		expect(page.status, path).toBe(200);
		expect(page.cache, path).toContain('no-store');
		expect(page.title, path).not.toBe('Not open yet');
		expect(page.html, path).not.toContain('This store is not open yet.');
		expect(page.html, path).toContain('id="main-content"');
	}
});
