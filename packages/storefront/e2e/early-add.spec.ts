/**
 * #615, #617: a cached product page (SHELL_CACHE=1) on which the shopper picks the options and taps Add to cart before Qwik's loader has
 * arrived. Whatever way the add travels, sent by the page's early script or by the page itself, the cart holds the item exactly once.
 *
 * The other specs' store runs without the page cache, so this one serves the same build itself, with it.
 */
import { spawn, type ChildProcess } from 'node:child_process';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import type { Page } from '@playwright/test';
import { test, expect, prepareShopperPage, skipExternal } from './fixtures';
import { uniq, type AdminApi } from './support/api';
import { SHOP_API_URL, STOREFRONT_DIR } from './support/env.mjs';
import { waitForPublishedProduct } from './support/stock';

skipExternal();
test.use({ serviceWorkers: 'block' });

let origin = '';
let store: ChildProcess;

test.beforeAll(async () => {
	const probe = createServer();
	const port = await new Promise<number>((done) => probe.listen(0, '127.0.0.1', () => done((probe.address() as AddressInfo).port)));
	await new Promise((done) => probe.close(done));
	origin = `http://127.0.0.1:${port}`;
	store = spawn(process.execPath, [process.env.E2E_STORE_SERVER ?? 'server-e2e/entry.express.js'], {
		cwd: STOREFRONT_DIR, stdio: 'ignore',
		env: { ...process.env, PORT: String(port), HOST: '127.0.0.1', NODE_ENV: 'production', SELLRIGHT_API_URL: SHOP_API_URL, CATALOG_DIR: '', SHELL_CACHE: '1' },
	});
	await expect.poll(() => fetch(`${origin}/robots.txt`).then((r) => r.ok, () => false), { timeout: 30_000 }).toBe(true);
});
test.afterAll(() => { store?.kill(); });

/** Three named variants: the first sold out, the others in stock. */
async function product(api: AdminApi) {
	const tag = uniq('early').toLowerCase(), slug = `par-${tag}`;
	const { id } = await api.post<{ id: string }>('/products', { name: `Early ${tag}`, slug, status: 'active' });
	const sku = (n: string) => `E2E-${tag}-${n}`.toUpperCase();
	await api.post(`/products/${id}/variants`, { sku: sku('gone'), name: 'Gone', price: 2500, onHand: 0 });
	await api.post(`/products/${id}/variants`, { sku: sku('here'), name: 'Here', price: 2500, onHand: 5 });
	await api.post(`/products/${id}/variants`, { sku: sku('also'), name: 'Also', price: 2600, onHand: 5 });
	await waitForPublishedProduct(slug, true);
	return { slug, gone: sku('gone'), here: sku('here'), also: sku('also') };
}

/** The page with Qwik's loader held back until `release()`, and every cart write noted. */
async function open(page: Page, slug: string) {
	await prepareShopperPage(page, origin);
	const writes: string[] = [];
	page.on('request', (r) => { const path = new URL(r.url()).pathname; if (path.startsWith('/v1/shop/cart') && r.method() !== 'GET') writes.push(`${r.method()} ${path.replace(/cart\/[^/]+/, 'cart/:token')}`); });
	const html = await (await page.request.get(`${origin}/products/${slug}/`)).text();
	const loader = html.match(/\.src="(\/build\/[^"]+)"/)?.[1];
	expect(loader, 'the page carries the deferred loader').toBeTruthy();
	let release = () => {};
	const held = new Promise<void>((done) => { release = done; });
	await page.route((url) => url.pathname === loader, async (route) => { await held; await route.continue().catch(() => {}); });
	await page.goto(`${origin}/products/${slug}/`, { waitUntil: 'commit' });
	return { writes, release };
}

const lines = async (page: Page) => {
	const token = (await page.context().cookies(origin)).find((c) => c.name === 'sr_cart')?.value;
	if (!token) return null;
	const cart = (await (await fetch(`${SHOP_API_URL}/v1/shop/cart/${token}`)).json()) as { lines: { sku: string; quantity: number }[] };
	return cart.lines.map((l) => [l.sku, l.quantity]);
};
const option = (page: Page, sku: string) => page.locator(`.sr-pdp [data-variant-sku="${sku}"]`).first();
const addButton = (page: Page) => page.locator('.sr-pdp .sr-cta-desktop .sr-cta-btn');

test('a first add before the scripts: sent at once, taken over by the page, in the cart once', async ({ page, api }) => {
	const p = await product(api);
	const { writes, release } = await open(page, p.slug);
	await expect(option(page, p.gone)).toHaveAttribute('data-s', 'out');
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await option(page, p.here).click();
	await addButton(page).click();
	await expect(addButton(page)).toHaveAttribute('data-adding', 'done');
	expect(writes).toEqual(['POST /v1/shop/cart']);
	release();
	await expect(page.getByRole('dialog', { name: 'Shopping cart' })).toBeVisible();
	await expect.poll(() => lines(page)).toEqual([[p.here, 1]]);
	expect(writes).toEqual(['POST /v1/shop/cart']);
	await expect(page.locator('[data-adding]')).toHaveCount(0);
});

test('an early add to a cart that exists already is kept and carried out by the page, once', async ({ page, api }) => {
	const p = await product(api);
	const cart = (await (await fetch(`${SHOP_API_URL}/v1/shop/cart`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ items: [{ sku: p.here, quantity: 1 }] }) })).json()) as { token: string };
	await page.context().addCookies([{ name: 'sr_cart', value: cart.token, url: origin }]);
	const { writes, release } = await open(page, p.slug);
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await option(page, p.here).click();
	await addButton(page).click();
	await expect(addButton(page)).toHaveAttribute('data-adding', '1');
	expect(writes).toEqual([]);
	release();
	await expect.poll(() => lines(page)).toEqual([[p.here, 2]]);
	expect(writes).toEqual(['PATCH /v1/shop/cart/:token/lines']);
});

test('leaving after "added", before the scripts: the next page has the item', async ({ page, api }) => {
	const p = await product(api);
	const { writes } = await open(page, p.slug);
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await option(page, p.here).click();
	await addButton(page).click();
	await expect(addButton(page)).toHaveAttribute('data-adding', 'done');
	await page.goto(`${origin}/contact/`, { waitUntil: 'commit' });
	await expect.poll(() => lines(page)).toEqual([[p.here, 1]]);
	expect(writes).toEqual(['POST /v1/shop/cart']);
});

for (const withCart of [false, true]) test(`another option tapped after the add does not change what was added${withCart ? ' (cart exists)' : ''}`, async ({ page, api }) => {
	const p = await product(api);
	if (withCart) {
		const cart = (await (await fetch(`${SHOP_API_URL}/v1/shop/cart`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ items: [{ sku: p.also, quantity: 1 }] }) })).json()) as { token: string };
		await page.context().addCookies([{ name: 'sr_cart', value: cart.token, url: origin }]);
	}
	const { writes, release } = await open(page, p.slug);
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await option(page, p.here).click();
	await addButton(page).click();
	await option(page, p.also).click();
	release();
	await expect.poll(async () => (await lines(page))?.sort()).toEqual(withCart ? [[p.also, 1], [p.here, 1]] : [[p.here, 1]]);
	await expect(page.locator('[data-adding], [data-held]')).toHaveCount(0);
	expect(writes).toHaveLength(1);
});

test('add tapped before a choice, then the choice, then add again: one item', async ({ page, api }) => {
	const p = await product(api);
	const { writes, release } = await open(page, p.slug);
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await addButton(page).click();
	await option(page, p.here).click();
	await addButton(page).click();
	release();
	await expect(page.getByRole('dialog', { name: 'Shopping cart' })).toBeVisible();
	await expect(page.locator('[data-adding], [data-held]')).toHaveCount(0);
	await expect.poll(() => lines(page)).toEqual([[p.here, 1]]);
	expect(writes).toEqual(['POST /v1/shop/cart']);
});

test('a control that names no item, used first: nothing is sent early, and the page adds the choice once', async ({ page, api }) => {
	const p = await product(api);
	const { writes, release } = await open(page, p.slug);
	await expect(option(page, p.here)).toHaveAttribute('data-s', 'in');
	await page.evaluate(() => { const b = document.createElement('button'); b.type = 'button'; document.body.append(b); b.click(); b.remove(); });
	await option(page, p.here).click();
	await addButton(page).click();
	await page.waitForTimeout(500);
	expect(writes).toEqual([]);
	release();
	await expect(page.getByRole('dialog', { name: 'Shopping cart' })).toBeVisible();
	await expect.poll(() => lines(page)).toEqual([[p.here, 1]]);
	expect(writes).toEqual(['POST /v1/shop/cart']);
});
