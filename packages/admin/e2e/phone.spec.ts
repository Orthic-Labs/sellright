import { test, expect } from './fixtures';
import { createOrder, uniq } from './support/api';

/**
 * Phones, 320 to 430 CSS px wide: the lists an owner works from fit without sideways scroll, every control stays on
 * screen, and the navigation drawer keeps the keyboard. The desktop table is checked at 1280.
 */
type Pg = import('@playwright/test').Page;

/** Everything on the page that is wider than its place: the document, any scroller but the tab strip, any control off screen. */
const sideways = (page: Pg) => page.evaluate(() => {
	const out: string[] = [];
	const width = document.documentElement.clientWidth;
	const name = (el: Element) => `${el.tagName.toLowerCase()}.${el.className}`.slice(0, 60);
	if (document.documentElement.scrollWidth > width + 1) out.push(`page ${document.documentElement.scrollWidth}`);
	for (const el of document.querySelectorAll<HTMLElement>('main, main *')) {
		if (el.closest('[role=tablist]') || !el.offsetParent) continue;
		const style = getComputedStyle(el);
		if (/auto|scroll/.test(style.overflowX) && el.scrollWidth > el.clientWidth + 1) out.push(`${name(el)} scrolls ${el.scrollWidth} in ${el.clientWidth}`);
		if (/^(BUTTON|A|INPUT|SELECT)$/.test(el.tagName) && style.visibility !== 'hidden') {
			const r = el.getBoundingClientRect();
			if (r.width > 0 && (r.left < -1 || r.right > width + 1)) out.push(`${name(el)} at ${Math.round(r.left)}-${Math.round(r.right)}`);
		}
	}
	return out.slice(0, 8);
});

test.describe('phone', () => {
	const u = uniq('ph').toUpperCase();
	const SKU = `E2E-PHONE-${u}`;
	const email = `${u.toLowerCase()}-a-rather-long-address@customers.example.net`;
	let code: string;

	test.beforeAll(async ({ api }) => {
		const { id } = await api.post<{ id: string }>('/products', { name: `E2E Phone ${u}`, status: 'active' });
		await api.post(`/products/${id}/variants`, { sku: SKU, name: `A variant with a long name ${u}`, price: 1000, onHand: 40 });
		code = (await createOrder(api, { email, items: [{ sku: SKU, quantity: 2 }] })).code;
	});

	for (const width of [320, 375, 430]) {
		test(`orders, inventory and payments fit at ${width}`, async ({ page }) => {
			await page.setViewportSize({ width, height: 740 });
			await page.goto(`/orders?tab=all&q=${code}`);
			const order = page.locator(`tr[data-id="${code}"]`);
			await expect(order).toBeVisible();
			expect(await sideways(page), 'orders').toEqual([]);

			// filters, the menu, selection and its actions
			await page.getByRole('button', { name: 'Date', exact: true }).click();
			await expect(page.getByLabel('Date from')).toBeInViewport({ ratio: 1 });
			await page.keyboard.press('Escape');
			await page.getByRole('button', { name: 'More order actions' }).click();
			await expect(page.getByRole('link', { name: 'Import tracking (CSV)' })).toBeInViewport({ ratio: 1 });
			await page.keyboard.press('Escape');
			await page.getByLabel(`Select ${code}`, { exact: true }).check();
			await expect(page.getByRole('button', { name: 'Fulfil', exact: true })).toBeInViewport({ ratio: 1 });
			expect(await sideways(page), 'orders, one selected').toEqual([]);
			await page.getByRole('button', { name: 'Clear', exact: true }).click();

			// the quick view takes the whole width and gives the list back
			await order.locator('[data-col=customer]').click();
			const view = page.getByRole('complementary', { name: 'Order quick view' });
			await expect(view).toBeFocused();
			await expect(view.getByRole('button', { name: 'Fulfil items…' })).toBeVisible();
			expect((await view.boundingBox())!.width).toBeGreaterThan(width - 16); // a scrollbar at most
			expect(await sideways(page), 'quick view').toEqual([]);
			await view.getByRole('button', { name: 'Close quick view' }).click();
			await expect(order).toBeFocused();

			await page.goto('/inventory');
			await page.getByLabel('Search SKU or name').fill(SKU);
			const variant = page.getByRole('row').filter({ hasText: SKU });
			await expect(variant).toHaveCount(1);
			await expect(variant.getByRole('cell').filter({ hasText: 'In stock' })).toBeVisible();
			expect(await sideways(page), 'inventory').toEqual([]);
			await variant.getByLabel(`On hand for ${SKU}`).fill('41');
			await expect(variant.getByRole('button', { name: 'Save stock' })).toBeInViewport({ ratio: 1 });
			await variant.getByLabel(`Select ${SKU}`, { exact: true }).check();
			expect(await sideways(page), 'inventory, one selected').toEqual([]);
			await variant.getByRole('button', { name: `Adjust stock and view history for ${SKU}` }).click();
			await expect(page.getByRole('dialog').getByRole('button', { name: 'Apply' })).toBeInViewport({ ratio: 1 });
			await expect(page.getByRole('dialog').getByLabel('Reason for adjustment')).toBeInViewport({ ratio: 1 });

			await page.goto('/settings/payments');
			await expect(page.getByRole('heading', { name: 'Sezzle' })).toBeVisible();
			expect(await sideways(page), 'payments').toEqual([]);
		});
	}

	test('the desktop keeps the table', async ({ page }) => {
		await page.setViewportSize({ width: 1280, height: 900 });
		for (const [path, column] of [['/orders?tab=all', 'Customer'], ['/inventory', 'On hand']] as const) {
			await page.goto(path);
			await expect(page.getByRole('columnheader', { name: column })).toBeVisible();
			expect(await page.locator('main table').evaluate((t) => [getComputedStyle(t).display, getComputedStyle(t.querySelector('tbody tr')!).display])).toEqual(['table', 'table-row']);
		}
	});

	test('the drawer holds the keyboard and gives it back', async ({ page }) => {
		await page.setViewportSize({ width: 375, height: 740 });
		await page.goto('/orders');
		const menu = page.getByRole('button', { name: 'Open navigation' });
		await menu.click();
		const drawer = page.getByRole('dialog', { name: 'Main navigation' });
		await expect(drawer).toBeVisible();
		for (let i = 0; i < 40; i++) {
			await page.keyboard.press('Tab');
			expect(await drawer.evaluate((d) => d.contains(document.activeElement))).toBe(true);
		}
		await page.keyboard.press('Escape');
		await expect(drawer).toHaveCount(0);
		await expect(menu).toBeFocused();

		await menu.click();
		await drawer.getByRole('link', { name: 'Inventory', exact: true }).click();
		await expect(page).toHaveURL(/\/inventory$/);
		await expect(drawer).toHaveCount(0);

		// a window made wide while it is open is an ordinary page again
		await menu.click();
		await page.setViewportSize({ width: 1280, height: 900 });
		await expect(page.getByRole('dialog')).toHaveCount(0);
		await page.getByLabel('Search SKU or name').click();
		await expect(page.getByLabel('Search SKU or name')).toBeFocused();
	});
});
