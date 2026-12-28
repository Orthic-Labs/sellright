// #425/#427: the global stylesheet is inline for first paint; its body <link> starts as media="print" (never render-blocking)
// and applies on the first interaction, so a client navigation that drops the inline <style> keeps the page styled. A page stored by the
// edge has only its own rules inline and applies the file once it has loaded (platform/lean-css.server.ts).
import { addToCart, goToCheckout } from './support/flows';
import { expect, prepareShopperPage, skipExternal, test } from './fixtures';
import { startCachedStore } from './support/cached-store';

test.describe('global stylesheet', () => {
	skipExternal();

	test('the body link is non-blocking at load and applies on the first interaction; checkout after a client navigation is styled', async ({ apiProxyPage: page }) => {
		const res = await page.goto('/products/e2e-shirt/');
		const html = (await res?.text()) ?? '';
		expect(html).toMatch(/<link[^>]*rel="stylesheet"[^>]*media="print"[^>]*data-sr-global/);
		expect(html).toMatch(/<style[^>]*data-sr-global/);
		await page.waitForLoadState('networkidle');
		const media = () => page.evaluate(() => document.querySelector<HTMLLinkElement>('link[data-sr-global]')?.media);
		const lean = /<style[^>]*data-sr-global="lean"/.test(html);
		if (!lean) {
			expect(await media()).toBe('print');
			await page.mouse.click(5, 300);
		}
		await expect.poll(media).toBe('all');
		// The copy sits right after the inline style, so the component styles still come later and win as they did before.
		expect(await page.evaluate(() => document.querySelector('style[data-sr-global]')?.nextElementSibling?.matches('link[data-sr-global][media="all"]'))).toBe(true);

		await addToCart(page, 'e2e-shirt');
		await goToCheckout(page);
		// Every global rule still applies after the navigation: the linked sheet is active and the header is laid out by it.
		await expect.poll(() => page.evaluate(() => [...document.styleSheets].some((s) => (s.ownerNode as Element | null)?.hasAttribute?.('data-sr-global') && !s.disabled && s.media.mediaText !== 'print'))).toBe(true);
		const display = await page.evaluate(() => getComputedStyle(document.querySelector('header')!).display);
		expect(display).not.toBe('inline');
	});

	test('a cached page has only its own rules inline and looks the same once the whole file applies', async ({ page }) => {
		test.setTimeout(90_000);
		const store = await startCachedStore();
		try {
			await prepareShopperPage(page, store.origin);
			await page.emulateMedia({ reducedMotion: 'reduce' });
			let release = () => {};
			const held = new Promise<void>((done) => { release = done; });
			await page.route(/\/build\/style-[\w-]+\.css/, async (route) => { await held; await route.continue().catch(() => {}); });
			await page.route(/\/build\/[\w-]+\.js/, (route) => route.abort()); // the page as sent: nothing but the styles may change it
			for (const path of ['/shop/', '/products/e2e-shirt/']) {
				const html = await (await page.request.get(store.origin + path)).text();
				const css = /<style[^>]*data-sr-global="lean"[^>]*>([\s\S]*?)<\/style>/.exec(html)?.[1] ?? '';
				const file = await (await page.request.get(store.origin + /href="(\/build\/style-[^"]+\.css)"/.exec(html)![1])).text();
				expect(css.length, path).toBeGreaterThan(1000);
				expect(css.length, path).toBeLessThan(file.length * 0.75);
			}
			await page.goto(`${store.origin}/products/e2e-shirt/`, { waitUntil: 'domcontentloaded' });
			await page.evaluate(() => document.fonts.ready.then(() => undefined));
			await page.waitForTimeout(1500);
			// Position and look of every element in <main>, from the lean rules alone and then with the whole file.
			const look = () => page.evaluate(() => [...document.querySelectorAll('main, main *')].filter((e) => !/^(SCRIPT|STYLE)$/.test(e.tagName)).map((e) => { const r = e.getBoundingClientRect(), c = getComputedStyle(e); return [e.tagName, e.getAttribute('class'), Math.round(r.x), Math.round(r.y), Math.round(r.width), Math.round(r.height), c.color, c.backgroundColor, c.fontSize, c.lineHeight, c.display, c.padding].join('|'); }));
			const lean = await look();
			expect(await page.evaluate(() => document.querySelectorAll('link[data-sr-global][media="all"]').length)).toBe(0);
			release();
			await expect.poll(() => page.evaluate(() => document.querySelector<HTMLLinkElement>('style[data-sr-global] + link[data-sr-global][media="all"]')?.sheet?.cssRules.length ?? 0)).toBeGreaterThan(0);
			await expect.poll(look).toEqual(lean);
		} finally { store.stop(); }
	});
});
