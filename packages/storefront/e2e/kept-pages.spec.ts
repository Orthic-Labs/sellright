/**
 * #832, #834: a page the browser shows from a copy of its own, made before the tap or kept for the Back button, shows the stock of now.
 *
 * Real browser features, so no request interception (it switches them off): a small front server joins the cached store and the API on one
 * origin and puts the live values into the page as the edge Worker does.
 */
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { chromium, type Browser, type Page } from '@playwright/test';
import { composedHeaders, edgeBlock, edgeMeta, edgeReadKeys, readLive } from '../edge/edge-reads.worker.js';
import { test, expect, skipExternal } from './fixtures';
import { startCachedStore, type CachedStore } from './support/cached-store';
import { SHOP_API_URL } from './support/env.mjs';
import { createStockProduct, setOnHand, waitForPublishedProduct } from './support/stock';

skipExternal();

let store: CachedStore, front: Server, origin = '', browser: Browser;

// eslint-disable-next-line no-empty-pattern
test.beforeAll(async ({}, info) => {
	store = await startCachedStore();
	front = createServer(async (req, res) => {
		try {
			const chunks: Buffer[] = [];
			for await (const c of req) chunks.push(c as Buffer);
			const headers = new Headers();
			for (const [k, v] of Object.entries(req.headers)) if (v && !['host', 'connection', 'accept-encoding', 'content-length'].includes(k)) headers.set(k, String(v));
			if (headers.has('origin')) headers.set('origin', store.origin); // the store sees one origin, as behind a real front
			const path = req.url ?? '/', from = path.startsWith('/v1/') ? SHOP_API_URL : store.origin;
			const up = await fetch(from + path, { method: req.method, headers, body: chunks.length ? Buffer.concat(chunks) : undefined, redirect: 'manual' });
			let body = Buffer.from(await up.arrayBuffer()), out = new Headers(up.headers);
			const keys: string[] = (up.headers.get('x-sr-edge') ?? '').startsWith('cacheable') ? edgeReadKeys(up.headers.get('link')) : [];
			if (up.status === 200 && keys.length && (up.headers.get('content-type') ?? '').includes('text/html')) {
				const request = new Request(origin + path, { headers });
				const got = await Promise.all(keys.map((k) => readLive(origin, k, request)));
				const html = body.toString().replace(/<head[^>]*>/, (m) => m + edgeMeta(keys)).replace(/<\/body>/, () => keys.map((k, i) => edgeBlock(k, got[i])).join('') + '</body>');
				body = Buffer.from(html);
				out = composedHeaders(up.headers, keys, request);
			}
			for (const h of ['content-encoding', 'content-length', 'transfer-encoding', 'connection', 'content-security-policy']) out.delete(h);
			res.writeHead(up.status, Object.fromEntries(out)).end(body);
		} catch (error) {
			res.writeHead(502).end(String(error));
		}
	});
	await new Promise<void>((done) => front.listen(0, '127.0.0.1', done));
	origin = `http://127.0.0.1:${(front.address() as AddressInfo).port}`;
	const launch = info.project.use.launchOptions ?? {};
	// The full browser: Playwright's default, the headless shell, keeps no page for Back.
	browser = await chromium.launch({ ...(launch.executablePath ? {} : { channel: 'chromium' }), ...launch, args: [...(launch.args ?? []), '--enable-features=BackForwardCache'], ignoreDefaultArgs: ['--disable-back-forward-cache'] });
});
test.afterAll(async () => { await browser?.close(); front?.close(); store?.stop(); });

/** The cached shop page keeps a sold-out product in its place and says so. */
const tile = (page: Page, slug: string) => page.locator(`main a[href*="${slug}"]`).first();
const SOLD_OUT = /sold out/i;

test('the shop page fetched early shows a product that sold out before the tap as sold out', async ({ api }) => {
	const p = await createStockProduct(api, 'early-copy', 5);
	await waitForPublishedProduct(p.slug, true);
	const page = await browser.newPage();
	await page.goto(`${origin}/about/`);
	const fetched = page.waitForResponse((r) => new URL(r.url()).pathname === '/shop/', { timeout: 10_000 }).catch(() => null);
	await page.evaluate(() => {
		const s = document.createElement('script');
		s.type = 'speculationrules';
		s.textContent = JSON.stringify({ prefetch: [{ source: 'list', urls: ['/shop/'], eagerness: 'immediate' }] });
		document.head.append(s);
		const a = Object.assign(document.createElement('a'), { href: '/shop/', id: 'to-shop', textContent: 'Shop' });
		document.body.prepend(a);
	});
	await fetched;
	await page.waitForTimeout(2_000);
	await setOnHand(api, p.sku, 0);
	await page.evaluate(() => document.getElementById('to-shop')!.click());
	await page.waitForURL(`${origin}/shop/`);
	await page.waitForLoadState('networkidle');
	const seen = await page.evaluate((slug) => ({
		from: (performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming & { deliveryType?: string }).deliveryType,
		blocks: [...document.querySelectorAll('script[data-sr-edge]')].map((s) => s.textContent ?? '').filter((t) => t.includes(slug)).length,
	}), p.slug);
	expect(seen.from, 'the page came from the early copy').toBe('navigational-prefetch');
	expect(seen.blocks, 'and the copy carries values of its own').toBeGreaterThan(0);
	await expect(tile(page, p.slug)).toContainText(SOLD_OUT);
	await page.close();
});

test('Back to the shop page: a product that sold out meanwhile says so', async ({ api }) => {
	const p = await createStockProduct(api, 'kept-page', 5);
	await waitForPublishedProduct(p.slug, true);
	const page = await browser.newPage();
	await page.goto(`${origin}/shop/`);
	await expect(tile(page, p.slug)).toBeVisible();
	await page.waitForLoadState('networkidle');
	await expect(tile(page, p.slug)).not.toContainText(SOLD_OUT);
	await page.evaluate(() => { (window as unknown as { kept: boolean }).kept = true; });
	await tile(page, p.slug).click();
	await page.waitForURL((u) => u.pathname.includes(p.slug));
	await page.waitForLoadState('networkidle');
	await setOnHand(api, p.sku, 0);
	await page.goBack({ waitUntil: 'commit' });
	await expect.poll(() => page.evaluate(() => (window as unknown as { kept?: boolean }).kept).catch(() => null), { message: 'the browser showed the very same page' }).toBe(true);
	await expect(tile(page, p.slug)).toContainText(SOLD_OUT);
	await page.close();
});
