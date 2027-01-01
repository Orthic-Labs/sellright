/** From the tap on a product in the shop to its page: a page load (#820) that asks the router nothing and fetches the picture in the size it shows. */
import { test, expect, skipExternal } from './fixtures';
import { uniq, writeSetup } from './support/api';
import { waitForPublishedProduct } from './support/stock';

skipExternal();
const PIXEL = Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64');
test.use({ serviceWorkers: 'block', viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

test('a tap loads the product\'s page, asks the router nothing, and fetches the picture in the size it shows', async ({ apiProxyPage: page, api }) => {
	const slug = uniq('tap-').toLowerCase();
	const { id } = await api.post<{ id: string }>('/products', { name: 'Tapped bead', slug, status: 'active' });
	await api.post(`/products/${id}/variants`, { sku: `E2E-${slug}`.toUpperCase(), name: 'One', price: 2500, onHand: 5 });
	const assetId = crypto.randomUUID();
	await writeSetup(api, "INSERT INTO asset (id, store_id, path, width, height) SELECT $3::uuid, store_id, $2 || '.png', 1600, 2000 FROM product WHERE id = $1", [id, slug, assetId]);
	await api.post(`/products/${id}/assets`, { assetId });
	await waitForPublishedProduct(slug, true);
	await page.route((url) => url.pathname.startsWith(`/assets/${slug}`), (route) => route.fulfill({ status: 200, contentType: 'image/gif', headers: { 'cache-control': 'public, max-age=600' }, body: PIXEL }));
	await page.goto('/shop/', { waitUntil: 'load' });
	const card = page.locator(`main a[href="/products/${slug}/"]`).first();
	await card.scrollIntoViewIfNeeded();
	await page.waitForTimeout(1500); // the links' code is loaded while they are in view

	const questions: string[] = [], data: string[] = [], pictures: string[] = [];
	page.on('request', (r) => {
		const url = new URL(r.url());
		if (url.pathname.endsWith('/q-route.json')) questions.push(url.pathname);
		if (url.pathname.startsWith(`/products/${slug}/q-loader-`)) data.push(url.pathname);
		if (r.resourceType() === 'image' && url.pathname.includes('/assets/')) pictures.push(url.pathname.split('/').pop() + url.search);
	});
	await page.evaluate(() => { (window as unknown as { before: boolean }).before = true; });
	await card.tap();
	await expect(page.locator('main h1')).toHaveText(/Tapped bead/);
	expect(await page.evaluate(() => (window as unknown as { before?: boolean }).before), 'a new document').toBeUndefined();
	expect([...questions, ...data]).toEqual([]);

	await expect.poll(() => page.locator('.sr-mobile-carousel img').first().evaluate((i: HTMLImageElement) => i.complete && i.currentSrc.includes('/assets/'))).toBe(true);
	const shown = await page.locator('.sr-mobile-carousel img').first().evaluate((i: HTMLImageElement) => i.currentSrc);
	const file = new URL(shown).pathname.split('/').pop()!;
	// On this bare shop the browser reads the early hint before it knows the phone's width and fetches one wide copy beside it (not seen on the live
	// shops, screen densities 1 to 3). What counts here: the size shown is fetched, and the tap itself adds no third one.
	const sizes = new Set(pictures.filter((p) => p.startsWith(file) && !/preset=(thumb|card)\b/.test(p)));
	expect([...sizes]).toContain(file + new URL(shown).search);
	expect(sizes.size).toBeLessThanOrEqual(2);
});
