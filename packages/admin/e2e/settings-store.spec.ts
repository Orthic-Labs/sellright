import { test, expect, field, toast } from './fixtures';

/**
 * Store profile: the storefront URL (config.storefrontUrl) is settable from Settings > Store. Payment return links
 * and email links are built from it, and nothing else on the admin surface writes it.
 */
test.describe('store settings: storefront URL', () => {
	test('saves a normalised https URL, rejects a non-https one, and can clear it', async ({ page, api }) => {
		await page.goto('/settings');
		await page.getByRole('button', { name: 'Edit profile' }).click();

		await field(page, 'Storefront URL').fill('http://shop.example.com');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(toast(page, 'Could not save store profile')).toBeVisible();
		expect((await api.get('/settings/store')).storefrontUrl).toBeNull();

		await field(page, 'Storefront URL').fill('https://shop.example.com/');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(page.getByText('https://shop.example.com', { exact: true })).toBeVisible();
		expect((await api.get('/settings/store')).storefrontUrl).toBe('https://shop.example.com');

		await page.getByRole('button', { name: 'Edit profile' }).click();
		await field(page, 'Storefront URL').fill('');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(page.getByText('Not set')).toBeVisible();
		expect((await api.get('/settings/store')).storefrontUrl).toBeNull();
	});

	test('each section has an address: links, reload and Back work, and the older addresses lead on', async ({ page }) => {
		const sections = page.getByRole('navigation', { name: 'Settings sections' });
		const current = sections.locator('[aria-current=page]');
		await page.goto('/settings');
		await expect(current).toHaveText(/Store profile/);
		await sections.getByRole('link', { name: 'Shipping', exact: true }).click();
		await expect(page).toHaveURL(/\/settings\/shipping$/);
		await expect(page.getByRole('heading', { name: 'Shipping methods' })).toBeVisible();
		await page.reload();
		await expect(current).toHaveText(/Shipping/);
		await page.goBack();
		await expect(current).toHaveText(/Store profile/);

		for (const [old, now, heading] of [['/settings/taxes', '/tax-zones', 'Taxes'], ['/settings/team', '/staff', 'Staff'], ['/settings/payments', '/settings/payments', 'Payments']] as const) {
			await page.goto(old);
			await expect(page).toHaveURL(new RegExp(`${now}$`));
			await expect(page.getByRole('heading', { name: heading, level: 1 })).toBeVisible();
		}
	});
});
