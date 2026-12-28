/** #730: a tap on the bag before its code is there. Pictures below the screen give way to that code and then come after all, unchanged. */
import { test, expect, prepareShopperPage, skipExternal } from './fixtures';
import { uniq } from './support/api';
import { startCachedStore } from './support/cached-store';
import { waitForPublishedProduct } from './support/stock';

skipExternal();
const PIXEL = Buffer.from('R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7', 'base64');
test.use({ serviceWorkers: 'block', viewport: { width: 390, height: 700 }, hasTouch: true, isMobile: true });

test('pictures out of sight wait for the code of a tap and load afterwards', async ({ page, api }) => {
	test.setTimeout(90_000);
	const tag = uniq('pic-').toLowerCase();
	for (let i = 0; i < 6; i++) { // without a picture of their own the cards show the shop's placeholder
		const slug = `${tag}-${i}`;
		const { id } = await api.post<{ id: string }>('/products', { name: `Picture ${i}`, slug, status: 'active' });
		await api.post(`/products/${id}/variants`, { sku: `E2E-${slug}`.toUpperCase(), name: 'One', price: 2500, onHand: 5 });
		await waitForPublishedProduct(slug, true);
	}
	const store = await startCachedStore();
	let code = () => {}, pictures = () => {};
	try {
		await prepareShopperPage(page, store.origin);
		const codeHeld = new Promise<void>((done) => { code = done; }), picturesHeld = new Promise<void>((done) => { pictures = done; });
		await page.route(/\/build\/[^/]+\.js/, async (route) => { await codeHeld; await route.continue().catch(() => {}); });
		await page.route((url) => url.pathname === '/asset_placeholder.webp', async (route) => { await picturesHeld; await route.fulfill({ status: 200, contentType: 'image/gif', body: PIXEL }).catch(() => {}); });
		const errors: string[] = [];
		page.on('pageerror', (e) => errors.push(e.message));
		await page.goto(`${store.origin}/shop/`, { waitUntil: 'commit' });
		const bag = page.getByRole('button', { name: /items in cart/ }).first();
		await expect(page.locator('footer').first()).toBeAttached(); // the whole page is there, its pictures are not
		const look = () => page.evaluate(() => [...document.images].map((i) => {
			const r = i.getBoundingClientRect();
			return { address: [i, ...(i.closest('picture')?.querySelectorAll('source') ?? [])].map((e) => `${e.getAttribute('src')} ${e.getAttribute('srcset')}`).join(), out: r.top >= innerHeight || r.bottom <= 0, stopped: !i.hasAttribute('src') };
		}));
		const before = await look();
		expect(before.filter((i) => i.out).length, 'the page has pictures below the screen').toBeGreaterThan(0);

		await bag.tap();
		const during = await look();
		expect(during.some((i) => i.out && i.stopped)).toBe(true);
		expect(during.some((i) => !i.out && i.stopped), 'what the shopper sees goes on loading').toBe(false);

		code();
		await expect(page.getByRole('dialog').filter({ hasText: /empty/i }).first()).toBeVisible({ timeout: 15_000 });
		await expect.poll(async () => (await look()).some((i) => i.stopped)).toBe(false);
		expect((await look()).map((i) => i.address)).toEqual(before.map((i) => i.address));
		pictures();
		await page.keyboard.press('Escape');
		const last = page.locator('main img').last();
		await last.scrollIntoViewIfNeeded();
		await expect.poll(() => last.evaluate((i: HTMLImageElement) => i.complete && i.naturalWidth > 0)).toBe(true);
		expect(errors).toEqual([]);
	} finally { code(); pictures(); store.stop(); }
});
