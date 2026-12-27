import type { Page } from '@playwright/test';
import { test, expect, skipExternal } from './fixtures';
import { uniq, writeSetup, type AdminApi } from './support/api';
import { SHOP_API_URL, STORE_URL } from './support/env.mjs';

/** Galleries: pictures added to a collection appear under /galleries/, open in a viewer, and are in the sitemap. */
skipExternal();
test.use({ serviceWorkers: 'block' }); // it would fetch pictures past the stub

const PIXEL = Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64');
const stubPictures = (page: Page) => page.route((url) => url.pathname.startsWith('/assets/gal-'), (route) => route.fulfill({ status: 200, contentType: 'image/gif', body: PIXEL }));

/** Two galleries, one in the other; the inner one holds `n` pictures, every fifth of them upright, the first two with a text. */
async function festival(api: AdminApi, n: number) {
	const outer = uniq('festival-'), inner = uniq('day-');
	const a = await api.post<{ id: string }>('/collections', { name: 'Festival', slug: outer, published: true });
	const b = await api.post<{ id: string }>('/collections', { name: 'First day', slug: inner, published: true, parentId: a.id, description: 'From noon to midnight.' });
	await writeSetup(api, `WITH s AS (SELECT store_id FROM collection WHERE id = $1),
		p AS (INSERT INTO asset (store_id, path, width, height, alt)
			SELECT s.store_id, 'gal-' || $2 || '-' || lpad(n::text, 3, '0') || '.webp', CASE WHEN n % 5 = 0 THEN 2000 ELSE 3000 END, CASE WHEN n % 5 = 0 THEN 3000 ELSE 2000 END, CASE WHEN n < 3 THEN 'Dancers ' || n END
			FROM s, generate_series(1, $3::int) n RETURNING id, store_id, path)
		INSERT INTO collection_asset (store_id, collection_id, asset_id, position) SELECT store_id, $1, id, row_number() OVER (ORDER BY path) - 1 FROM p`, [b.id, inner, n]);
	return { outer, inner, innerId: b.id };
}

test('a visitor goes from the menu to a gallery, looks through its pictures and closes them', async ({ apiProxyPage: page, api }) => {
	const { outer, inner } = await festival(api, 62);
	await stubPictures(page);
	await page.goto('/');
	await page.getByRole('navigation').getByRole('link', { name: 'Galleries' }).first().click();
	await page.waitForURL('**/galleries/');
	await page.locator(`a[href="/galleries/${outer}/"]`).click();
	await page.waitForURL(`**/galleries/${outer}/`);
	await expect(page.locator('.sr-gal-count')).toHaveText('62 pictures');
	await page.getByRole('link', { name: /First day/ }).click();
	await page.waitForURL(`**/galleries/${inner}/`);
	await expect(page.getByRole('heading', { level: 1, name: 'First day' })).toBeVisible();
	await expect(page.getByText('From noon to midnight.')).toBeVisible();
	const pictures = page.locator('.sr-gal-grid a');
	await expect(pictures).toHaveCount(60);
	expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);

	const viewer = page.getByRole('dialog', { name: 'First day, pictures' });
	await pictures.first().click();
	await expect(viewer.getByRole('button', { name: 'Close' })).toBeFocused();
	await expect(viewer.getByText('1 of 62')).toBeVisible();
	await page.keyboard.press('ArrowLeft'); // stays at the first
	await page.keyboard.press('ArrowRight');
	await expect(viewer.getByText('2 of 62')).toBeVisible();
	await expect(viewer.getByRole('img', { name: 'Dancers 2' })).toBeVisible();
	await viewer.getByRole('button', { name: 'Next picture' }).click();
	await expect(viewer.getByRole('img', { name: 'First day, picture 3 of 62' })).toBeVisible();
	await page.keyboard.press('Escape');
	await expect(viewer).toHaveCount(0);
	await expect(pictures.first()).toBeFocused();
	await pictures.nth(59).click(); // opens again, at the last of the page
	await expect(viewer.getByText('60 of 62')).toBeVisible();
	await expect(viewer.getByRole('button', { name: 'Next picture' })).toHaveAttribute('aria-disabled', 'true');
	await viewer.getByRole('button', { name: 'Close' }).click();
	await expect(viewer).toHaveCount(0);

	await page.getByRole('link', { name: 'Next' }).click();
	await page.waitForURL('**/?page=2');
	await expect(pictures).toHaveCount(2);
	await pictures.first().click();
	await expect(viewer.getByText('61 of 62')).toBeVisible();
});

test('pages work without scripts, name themselves to search engines, and end where the pictures end', async ({ browser, api }) => {
	const { outer, inner, innerId } = await festival(api, 3);
	const context = await browser.newContext({ javaScriptEnabled: false });
	const page = await context.newPage();
	await stubPictures(page);
	await page.goto(`${STORE_URL}/galleries/${inner}/`);
	await expect(page.locator('.sr-gal-grid a').first()).toHaveAttribute('href', /^\/assets\/gal-.+\?preset=xxl&format=webp/);
	await expect(page.locator('link[rel=canonical]')).toHaveAttribute('href', new RegExp(`/galleries/${inner}/$`));
	await expect(page.locator('meta[property="og:image"]')).toHaveAttribute('content', /preset=xl/);
	const map = await (await page.request.get(`${STORE_URL}/sitemap-galleries.xml`)).text();
	expect(map).toContain(`/galleries/${inner}/</loc>`);
	expect(map).toContain(`/assets/gal-${inner}-001.webp</image:loc>`);
	const status = async (path: string) => (await page.request.get(STORE_URL + path)).status();
	expect(await status(`/galleries/${inner}/?page=2`)).toBe(404);
	expect(await status(`/galleries/${inner}/?page=x`)).toBe(404);
	expect(await status('/galleries/no-such/')).toBe(404);
	await api.patch(`/collections/${innerId}`, { published: false });
	expect(await status(`/galleries/${inner}/`)).toBe(404);
	expect(await status(`/galleries/${outer}/`)).toBe(404); // nothing left to show in it
	await context.close();
});

test('a site that does not sell shows its galleries at home and has nothing to buy with', async ({ apiProxyPage: page, api }) => {
	const { outer } = await festival(api, 3);
	await stubPictures(page);
	await api.patch('/settings/selling', { selling: false });
	try {
		for (const path of ['/shop/', '/shop/?q=x', '/products/a-shirt/', '/collections/all/', '/search/', '/checkout/']) {
			const answer = await page.request.get(STORE_URL + path, { maxRedirects: 0 });
			expect([answer.status(), answer.headers().location], path).toEqual([302, '/']);
		}
		await page.goto('/shop/');
		await page.waitForURL(`${STORE_URL}/`);
		await expect(page.locator(`a[href="/galleries/${outer}/"]`)).toBeVisible();
		await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1);
		// The gallery the owner puts first opens the page; the others are the wall below it.
		const top = (await api.get<{ items: { id: string; slug: string; parentId: string | null }[] }>('/collections')).items.filter((c) => !c.parentId);
		await api.put('/collections/reorder', { collectionIds: top.sort((a, b) => Number(b.slug === outer) - Number(a.slug === outer)).map((c) => c.id) });
		await expect.poll(async () => { await page.reload(); return page.locator('.sr-home-open a').getAttribute('href'); }, { timeout: 60_000 }).toBe(`/galleries/${outer}/`);
		await expect(page.locator(`.sr-home-wall a[href="/galleries/${outer}/"]`)).toHaveCount(0);
		// Seven in the wall make rows of 2, 3 and 4, the last one filled, and nothing sticks out.
		for (let n = await page.locator('.sr-home-wall li').count(); n < 7; n++) await festival(api, 1);
		await expect.poll(async () => { await page.reload(); return page.locator('.sr-home-wall li').count(); }, { timeout: 60_000 }).toBeGreaterThanOrEqual(7);
		for (const [width, inRow] of [[390, 2], [800, 3], [1440, 4]] as const) {
			await page.setViewportSize({ width, height: 900 });
			const rows = await page.locator('.sr-home-wall li').evaluateAll((all) => Object.values(all.reduce<Record<string, number[]>>((out, li) => {
				const box = li.getBoundingClientRect();
				(out[Math.round(box.top + scrollY)] ??= []).push(box.right);
				return out;
			}, {})));
			expect(rows.slice(0, -1).every((r) => r.length === inRow), `${inRow} in a row at ${width}: ${rows.map((r) => r.length)}`).toBe(true);
			const wide = await page.evaluate(() => document.documentElement.clientWidth);
			expect(rows.every((r) => Math.abs(Math.max(...r) - (wide - 4)) <= 1.5), `rows end at the edge at ${width}`).toBe(true);
			expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBeLessThanOrEqual(0);
		}
		for (const path of ['/', '/blog/', '/contact/', '/no-such-page/']) {
			await page.goto(path);
			await expect(page.getByRole('contentinfo')).toBeVisible();
			await expect(page.locator('a[href^="/shop"], a[href^="/returns"], a[href^="/track-order"], button[title="View cart"], [aria-label="Sign in"]')).toHaveCount(0);
		}
		const refused = await fetch(`${SHOP_API_URL}/v1/shop/cart`, { method: 'POST', headers: { 'content-type': 'application/json', 'x-store-slug': api.slug }, body: '{}' });
		expect([refused.status, (await refused.json()).error.code]).toEqual([403, 'NOT_SELLING']);
	} finally {
		await writeSetup(api, `UPDATE store SET config = config - 'selling' WHERE id = current_setting('app.current_store')::uuid`);
		// A write past the API is not announced to the servers; saving the store's settings is.
		await api.patch('/settings/store', { name: (await api.get<{ name: string }>('/settings/store')).name });
	}
	await expect.poll(async () => (await page.request.get(`${STORE_URL}/shop/`, { maxRedirects: 0 })).status(), { timeout: 60_000 }).toBe(200);
});

test('a portfolio that sells keeps its galleries at home and has a shop beside them', async ({ apiProxyPage: page, api }) => {
	const { outer } = await festival(api, 1);
	await stubPictures(page);
	await api.patch('/settings/selling', { selling: true, portfolio: true });
	try {
		await expect.poll(async () => { await page.goto('/'); return page.locator('.sr-home').count(); }, { timeout: 60_000 }).toBe(1);
		await expect(page.locator(`a[href="/galleries/${outer}/"]`)).toBeVisible();
		await expect(page.locator('button[aria-label$="items in cart"]')).toBeVisible();
		await page.getByRole('link', { name: 'See what is for sale' }).click();
		await page.waitForURL(`${STORE_URL}/shop/`);
	} finally {
		await api.patch('/settings/selling', { selling: true, portfolio: false });
	}
});

test('a picture that is for sale leads to its product', async ({ apiProxyPage: page, api }) => {
	const { inner, innerId } = await festival(api, 2);
	const print = await api.post<{ id: string; slug: string }>('/products', { name: 'Dancers, print', status: 'active' });
	await api.post(`/products/${print.id}/variants`, { sku: uniq('PRINT-'), name: 'A3', price: 9000 });
	await writeSetup(api, 'UPDATE product SET featured_asset_id = (SELECT asset_id FROM collection_asset WHERE collection_id = $2 ORDER BY position LIMIT 1) WHERE id = $1', [print.id, innerId]);
	await stubPictures(page);
	await page.setViewportSize({ width: 390, height: 844 });
	await page.goto(`/galleries/${inner}/`);
	await page.locator('.sr-gal-grid a').first().click();
	const viewer = page.getByRole('dialog', { name: 'First day, pictures' });
	const link = viewer.getByRole('link', { name: 'In the shop: Dancers, print' });
	await expect(link).toBeInViewport({ ratio: 1 });
	expect((await link.boundingBox())!.height).toBeGreaterThanOrEqual(44);
	if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/sale-390.png` });
	await viewer.getByRole('button', { name: 'Next picture' }).click();
	await expect(link).toHaveCount(0);
	await viewer.getByRole('button', { name: 'Previous picture' }).click();
	await link.click();
	await page.waitForURL(`**/products/${print.slug}/`);
	await expect(page.getByRole('heading', { level: 1, name: 'Dancers, print' })).toBeVisible();
	await expect(viewer).toHaveCount(0);
	expect(await page.evaluate(() => document.documentElement.style.overflow)).toBe('');
});

test('a hidden gallery opens by its private link alone, and its address goes nowhere else (#584)', async ({ apiProxyPage: page, api }) => {
	const { inner, innerId } = await festival(api, 62);
	await stubPictures(page);
	await api.patch(`/collections/${innerId}`, { published: false });
	const { shareKey } = await api.post<{ shareKey: string }>(`/collections/${innerId}/link`);
	const url = `/private/${shareKey}/`;
	const answer = await page.goto(url);
	expect(answer!.status()).toBe(200);
	const h = answer!.headers();
	expect(h['cache-control']).toContain('no-store');
	expect(h['x-robots-tag']).toContain('noindex');
	expect(h['referrer-policy']).toBe('no-referrer');
	await expect(page.locator('meta[name=robots]')).toHaveAttribute('content', /noindex/);
	await expect(page.getByRole('heading', { level: 1, name: 'First day' })).toBeVisible();
	await expect(page.getByRole('main').getByRole('link', { name: /Festival|All galleries/ })).toHaveCount(0);
	const pictures = page.locator('.sr-gal-grid a');
	await expect(pictures).toHaveCount(60);
	await pictures.first().click();
	await expect(page.getByRole('dialog').getByText('1 of 62')).toBeVisible();
	await page.keyboard.press('Escape');
	await page.getByRole('link', { name: 'Next' }).click();
	await page.waitForURL(`**${url}?page=2`);
	await expect(pictures).toHaveCount(2);

	const status = async (path: string) => (await page.request.get(STORE_URL + path)).status();
	expect(await status(`/galleries/${inner}/`)).toBe(404);
	expect(await status(`${url}?page=3`)).toBe(404);
	expect(await (await page.request.get(`${STORE_URL}/sitemap-galleries.xml`)).text()).not.toContain(inner);
	const { shareKey: next } = await api.post<{ shareKey: string }>(`/collections/${innerId}/link`);
	expect(await status(url)).toBe(404);
	expect(await status(`/private/${next}/`)).toBe(200);
	await api.del(`/collections/${innerId}/link`);
	expect((await page.goto(`/private/${next}/`))!.status()).toBe(404);
	await expect(page.getByText('This link does not work any more.')).toBeVisible();
});
