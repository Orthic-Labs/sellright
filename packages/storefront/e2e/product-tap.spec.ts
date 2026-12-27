/** #427: from the tap on a product in the shop to its page. The router's question goes out at the touch and is not asked again, and the picture comes in one size. */
import { test, expect, skipExternal } from './fixtures';
import { uniq, writeSetup } from './support/api';
import { waitForPublishedProduct } from './support/stock';

skipExternal();
const PIXEL = Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64');
test.use({ serviceWorkers: 'block', viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

test('the route answer is there before the router asks, and the picture comes in the size the page shows only', async ({ apiProxyPage: page, api }) => {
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
	await card.dispatchEvent('pointerover');
	await page.waitForTimeout(300);
	expect([...questions, ...data], 'pointing at a product asks nothing').toEqual([]);
	await card.dispatchEvent('pointerdown');
	await expect.poll(() => questions).toEqual([`/products/${slug}/q-route.json`]);
	await expect.poll(() => data.length, 'the touch asks for the page\'s own data too').toBeGreaterThan(2);
	const asked = [...data].sort();
	await card.tap();
	await expect(page.locator('main h1')).toHaveText(/Tapped bead/);
	expect(questions, 'the router takes the answer that is already there').toHaveLength(1);
	expect([...data].sort(), 'and the data that is already there: nothing twice, nothing left out').toEqual(asked);

	await expect.poll(() => page.locator('.sr-mobile-carousel img').first().evaluate((i: HTMLImageElement) => i.complete && i.currentSrc.includes('/assets/'))).toBe(true);
	const shown = await page.locator('.sr-mobile-carousel img').first().evaluate((i: HTMLImageElement) => i.currentSrc);
	const file = new URL(shown).pathname.split('/').pop()!;
	const large = pictures.filter((p) => p.startsWith(file) && !/preset=(thumb|card)\b/.test(p));
	expect([...new Set(large)], 'only the size the page shows').toEqual([file + new URL(shown).search]); // routed requests have no HTTP cache: the same one may come twice
});
