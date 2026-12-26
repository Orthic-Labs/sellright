import { test, expect, gotoStable } from './fixtures';
import { uniq } from './support/api';

/** Two people edit the same thing (#647): the second save is refused with the reason, and the first person's change stays. */
const REFUSED = /Someone else changed this after you opened it/;

test.describe('a save does not undo somebody else’s', () => {
	test('shipping method', async ({ page, api }) => {
		const code = uniq('sm');
		const { id } = await api.post<{ id: string }>('/shipping-methods', { code, name: `Method ${code}`, calculator: { flat: 500 } });
		const now = async () => (await api.get<{ items: { id: string; name: string; calculator: { flat: number } }[] }>('/shipping-methods')).items.find((m) => m.id === id)!;
		await gotoStable(page, '/settings/shipping');
		const open = () => page.locator('div').filter({ hasText: code }).getByRole('button', { name: 'Edit' }).last().click();
		await open();
		await api.patch(`/shipping-methods/${id}`, { calculator: { flat: 900 } });
		const drawer = page.getByRole('dialog', { name: 'Edit shipping method' });
		await drawer.getByLabel('Name').fill('Renamed');
		await drawer.getByRole('button', { name: /^save/i }).click();
		await expect(drawer.getByText(REFUSED)).toBeVisible();
		expect(await now()).toMatchObject({ name: `Method ${code}`, calculator: { flat: 900 } });
		// after a reload the same edit goes through
		await page.reload();
		await open();
		await drawer.getByLabel('Name').fill('Renamed');
		await drawer.getByRole('button', { name: /^save/i }).click();
		await expect(drawer).toHaveCount(0);
		expect(await now()).toMatchObject({ name: 'Renamed', calculator: { flat: 900 } });
		await api.del(`/shipping-methods/${id}`);
	});

	test('discount: the message is about the change, not about a taken code', async ({ page, api }) => {
		const code = uniq('D').toUpperCase();
		const { id } = await api.post<{ id: string }>('/discounts', { code, type: 'percentage', value: 10, startsAt: '2026-01-02T03:04:05.678Z' });
		await gotoStable(page, `/discounts/${id}`);
		const value = page.locator('#d-val');
		await expect(value).toHaveValue('10');
		await api.patch(`/discounts/${id}`, { usageLimit: 7 });
		await value.fill('15');
		await page.getByRole('button', { name: /^save/i }).first().click();
		await expect(page.getByText(REFUSED).first()).toBeVisible();
		await expect(page.getByText('A discount with that code already exists')).toHaveCount(0);
		expect(await api.get(`/discounts/${id}`)).toMatchObject({ value: 10, usageLimit: 7 });
		await page.reload();
		await expect(value).toHaveValue('10');
		await value.fill('15');
		await page.getByRole('button', { name: /^save/i }).first().click();
		await expect(page).toHaveURL(/\/discounts$/);
		expect(await api.get(`/discounts/${id}`)).toMatchObject({ value: 15, usageLimit: 7 });
		await api.del(`/discounts/${id}`);
	});

	test('collection: two saves in a row pass, one over a change does not', async ({ page, api }) => {
		const slug = uniq('col');
		const { id } = await api.post<{ id: string }>('/collections', { name: `C ${slug}`, slug });
		await gotoStable(page, `/collections/${id}`);
		const form = page.getByRole('form', { name: 'Collection settings' });
		for (const text of ['One', 'Two']) {
			await form.getByLabel('Description').fill(text);
			await form.getByRole('button', { name: 'Save' }).click();
			await expect.poll(async () => (await api.get<{ description: string }>(`/collections/${id}`)).description).toBe(text);
		}
		await api.patch(`/collections/${id}`, { published: false });
		await form.getByLabel('Description').fill('Three');
		await form.getByRole('button', { name: 'Save' }).click();
		await expect(form.getByText(REFUSED)).toBeVisible();
		expect(await api.get(`/collections/${id}`)).toMatchObject({ description: 'Two', published: false });
		await api.del(`/collections/${id}`);
	});

	test('points program and review settings', async ({ page, api }) => {
		const program = await api.get<{ minRedeemPoints: number }>('/loyalty/settings');
		await gotoStable(page, '/loyalty');
		const save = page.getByRole('button', { name: /^save/i }).first();
		await expect(save).toBeVisible();
		await api.put('/loyalty/settings', { ...program, minRedeemPoints: program.minRedeemPoints + 1 });
		await save.click();
		await expect(page.getByText(REFUSED).first()).toBeVisible();
		expect(await api.get('/loyalty/settings')).toMatchObject({ minRedeemPoints: program.minRedeemPoints + 1 });
		await api.put('/loyalty/settings', program);

		const rules = await api.get<{ requirePurchase: boolean; allowGuests: boolean }>('/reviews-settings');
		await gotoStable(page, '/reviews');
		const buyers = page.getByRole('checkbox', { name: /only buyers can review/i });
		await expect(buyers).toBeVisible();
		await api.put('/reviews-settings', { ...rules, allowGuests: !rules.allowGuests });
		await buyers.click();
		await expect(page.getByText(REFUSED).first()).toBeVisible();
		expect(await api.get('/reviews-settings')).toMatchObject({ requirePurchase: rules.requirePurchase, allowGuests: !rules.allowGuests });
		await api.put('/reviews-settings', rules);
	});
});
