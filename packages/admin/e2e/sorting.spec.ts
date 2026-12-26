import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { createOrder, uniq, SKU } from './support/api';

/** The lists are put in order by the server, so the order holds for the whole list and not for one page of it (#646). */
const column = (page: Page, name: string) => page.getByRole('columnheader', { name, exact: true });
const shown = (page: Page) => page.getByRole('row').filter({ has: page.getByRole('cell') }).allInnerTexts();

test.describe('sorting', () => {
	test('products by name, price and stock, both ways', async ({ page, api }) => {
		const tag = uniq('Sorted');
		for (const [name, price, onHand] of [['Apron', 2500, 1], ['Bowl', 900, 30], ['Cup', 1700, 9]] as const) {
			const { id } = await api.post<{ id: string }>('/products', { name: `${name} ${tag}`, status: 'draft' });
			await api.post(`/products/${id}/variants`, { sku: `${name}-${tag}`.toUpperCase(), name, price, onHand });
		}
		await page.goto('/products');
		await page.getByPlaceholder('Search products').fill(tag);
		const order = async (want: string) => expect.poll(async () => (await shown(page)).map((r) => r.trim()[0]).join('')).toBe(want);
		await order('ABC');
		await expect(column(page, 'Product')).toHaveAttribute('aria-sort', 'ascending');
		await column(page, 'From').getByRole('button').click();
		await order('BCA');
		await column(page, 'From').getByRole('button').click();
		await order('ACB');
		await expect(column(page, 'From')).toHaveAttribute('aria-sort', 'descending');
		await expect(column(page, 'Product')).not.toHaveAttribute('aria-sort');
		await column(page, 'Stock').getByRole('button').press('Enter');
		await order('ACB');
		if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/sort-products.png` });
	});

	test('orders by total; the order is in the address and survives a reload', async ({ page, api }) => {
		for (const quantity of [2, 1, 3]) await createOrder(api, { items: [{ sku: SKU.tee, quantity }] });
		await page.goto('/orders?tab=all');
		const totals = async () => (await page.locator('table.orders-list tbody tr td.num').allInnerTexts()).map((t) => Number(t.replace(/[^\d.]/g, ''))).filter((n) => !Number.isNaN(n));
		await expect.poll(async () => (await totals()).length).toBeGreaterThan(1);
		await column(page, 'Total').getByRole('button').click();
		await expect(page).toHaveURL(/sort=-total/);
		const falling = (all: number[]) => all.every((n, i) => i === 0 || n <= all[i - 1]!);
		await expect.poll(async () => falling(await totals())).toBe(true);
		await page.reload();
		await expect(column(page, 'Total')).toHaveAttribute('aria-sort', 'descending');
		await column(page, 'Total').getByRole('button').click();
		await expect.poll(async () => falling((await totals()).reverse())).toBe(true);
		if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/sort-orders.png` });
		await column(page, 'Placed').getByRole('button').click();
		await expect(page).not.toHaveURL(/sort=/); // the usual order
	});
});
