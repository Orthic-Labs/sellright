/**
 * #836: the checkout's form stays where the cached page draws it first, in a store with a points programme: the order's total, its lines and the
 * line "Earn n points" come into places of their own height. (An item with its "Only n left" makes its row taller; the page cannot know that.)
 */
import { test, expect, prepareShopperPage, skipExternal } from './fixtures';
import { startCachedStore, type CachedStore } from './support/cached-store';
import { SHOP_API_URL } from './support/env.mjs';
import { createStockProduct } from './support/stock';

skipExternal();
test.use({ serviceWorkers: 'block', viewport: { width: 412, height: 839 } });

const PROGRAM = { enabled: true, earnRatePerDollar: 1, pointsPerDollarOff: 10, minRedeemPoints: 0, maxRedeemPercentOfSubtotal: null, expiryDays: null, reviewBonusPoints: 0, reviewBonusVerifiedOnly: true, signupBonusPoints: 0, firstOrderBonusPoints: 0, birthdayBonusPoints: 0, productMultipliers: [] };
let store: CachedStore;
test.beforeAll(async ({ api }) => { await api.put('/loyalty/settings', PROGRAM); store = await startCachedStore(); });
test.afterAll(async ({ api }) => { store?.stop(); await api.put('/loyalty/settings', { ...PROGRAM, enabled: false }); });

test('the email field does not move while the page builds up', async ({ page, api }) => {
	const p = await createStockProduct(api, 'places', 50);
	await prepareShopperPage(page, store.origin);
	const cart = (await (await fetch(`${SHOP_API_URL}/v1/shop/cart`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ items: [{ sku: p.sku, quantity: 1 }], shipCountry: 'US' }) })).json()) as { token: string };
	await page.context().addCookies([{ name: 'sr_cart', value: cart.token, url: store.origin }, { name: 'countryCode', value: 'US', url: store.origin }]);
	await page.addInitScript(() => {
		const tops: number[] = ((window as unknown as { tops: number[] }).tops = []);
		const look = () => {
			const r = document.querySelector('#checkout-email')?.getBoundingClientRect();
			if (r?.height && Math.abs((tops.at(-1) ?? -99) - (r.top + scrollY)) > 0.5) tops.push(r.top + scrollY);
			requestAnimationFrame(look);
		};
		requestAnimationFrame(look);
	});
	await page.goto(`${store.origin}/checkout/`);
	await expect(page.getByTestId('loyalty-earn-hint').first()).toBeVisible();
	await page.waitForTimeout(1_500);
	const tops = await page.evaluate(() => (window as unknown as { tops: number[] }).tops);
	expect(Math.max(...tops) - Math.min(...tops), `tops: ${tops.join(', ')}`).toBeLessThanOrEqual(2);
});
