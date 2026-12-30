import { test, expect, skipExternal } from './fixtures';
import { PASSWORD, registerAndVerify, signInWithPassword } from './support/account';
import { PRODUCT, readRows, uniq } from './support/api';
import { addToCart, fillShipping, goToCheckout } from './support/flows';

/** Signing in from the window at the checkout: where the shopper typed the parcel should go, it goes. */
skipExternal();

test.describe.serial('signing in at the checkout', () => {
	let email = '';
	const field = (page: import('@playwright/test').Page, name: RegExp) => page.getByLabel(name).first();
	const signInHere = async (page: import('@playwright/test').Page) => {
		await page.getByText('Have an account?').locator('..').getByRole('button').click();
		await page.getByPlaceholder('you@example.com').first().fill(email);
		await page.locator('input[autocomplete="current-password"]').fill(PASSWORD);
		await page.getByRole('dialog').getByRole('button', { name: /^sign in$/i }).click();
		await expect(page.getByRole('dialog')).toHaveCount(0, { timeout: 20_000 });
		await expect(page.getByText(email).or(field(page, /email address/i)).first()).toBeVisible();
		await page.waitForLoadState('networkidle');
		await page.waitForTimeout(1500); // the checkout loads itself again after a sign-in
	};

	test('setup: a customer with a saved address', async ({ apiProxyPage: page }) => {
		email = `${uniq('coin')}@example.net`;
		await registerAndVerify(page, email, { first: 'Sally', last: 'Saved' });
		await signInWithPassword(page, email);
		await page.goto('/account/address-book/add');
		await page.waitForLoadState('networkidle');
		await expect(async () => {
			for (const [id, value] of [['fullName', 'Sally Saved'], ['streetLine1', '1 Saved Road'], ['postalCode', '89501'], ['city', 'Reno'], ['province', 'NV']] as const) await page.locator(`#${id}`).fill(value);
			await page.keyboard.press('Tab');
			await page.waitForTimeout(500);
			await expect(page.locator('#streetLine1')).toHaveValue('1 Saved Road', { timeout: 1_000 });
			await expect(page.locator('#city')).toHaveValue('Reno', { timeout: 1_000 });
		}).toPass({ timeout: 20_000 });
		await page.getByRole('button', { name: /^\s*save/i }).click();
		await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
		await expect(page.getByText('1 Saved Road')).toBeVisible({ timeout: 15_000 });
	});

	for (const [width, height] of [[1280, 800], [393, 852]] as const) {
		test(`a typed address stays after signing in, and the order carries it (${width} px)`, async ({ apiProxyPage: page, api }) => {
			await page.setViewportSize({ width, height });
			await addToCart(page, PRODUCT.mug.slug);
			await goToCheckout(page);
			await fillShipping(page, `${uniq('guest')}@example.net`, { first: 'Terry', last: 'Typed' });
			await field(page, /street address/i).fill('77 Typed Street');
			await page.keyboard.press('Tab');
			await signInHere(page);
			await expect(field(page, /street address/i)).toHaveValue('77 Typed Street');
			await expect(field(page, /^city$/i)).toHaveValue('Austin');
			await expect(field(page, /postal code/i)).toHaveValue('78701');
			await expect(field(page, /^first name$/i)).toHaveValue('Terry');
			await expect(field(page, /^last name$/i)).toHaveValue('Typed');
			const sent = page.waitForRequest((r) => r.url().endsWith('/v1/shop/checkout') && r.method() === 'POST');
			const card = page.locator('.nmi-card-form, [data-testid="nmi-card-form"]').first();
			if (await card.isVisible().catch(() => false)) await page.waitForTimeout(500);
			await page.locator('button:enabled').filter({ hasText: /place order/i }).last().click();
			const address = (await sent).postDataJSON().shippingAddress;
			expect(address).toMatchObject({ fullName: 'Terry Typed', line1: '77 Typed Street', city: 'Austin', postalCode: '78701' });
			expect((await readRows(api, 'SELECT 1 FROM customer WHERE email = $1', [email])).length).toBe(1);
		});
	}

	test('a whole address typed before the email stays too', async ({ apiProxyPage: page }) => {
		await addToCart(page, PRODUCT.mug.slug);
		await goToCheckout(page);
		await expect(async () => {
			for (const [name, value] of [[/street address/i, '77 Typed Street'], [/^city$/i, 'Austin'], [/state \/ province/i, 'TX'], [/postal code/i, '78701']] as const) await field(page, name).fill(value);
			await page.keyboard.press('Tab');
			await page.waitForTimeout(600);
			await expect(field(page, /street address/i)).toHaveValue('77 Typed Street', { timeout: 1_000 });
		}).toPass({ timeout: 20_000 });
		await signInHere(page);
		await expect(field(page, /street address/i)).toHaveValue('77 Typed Street');
		await expect(field(page, /^city$/i)).toHaveValue('Austin');
		await expect(field(page, /^first name$/i)).toHaveValue('Sally');
	});

	test('a half-typed address is not completed from the saved one', async ({ apiProxyPage: page }) => {
		await addToCart(page, PRODUCT.mug.slug);
		await goToCheckout(page);
		await expect(async () => {
			await field(page, /^city$/i).fill('Boston');
			await field(page, /postal code/i).fill('02108');
			await page.keyboard.press('Tab');
			await page.waitForTimeout(600);
			await expect(field(page, /^city$/i)).toHaveValue('Boston', { timeout: 1_000 });
		}).toPass({ timeout: 20_000 });
		await signInHere(page);
		await expect(field(page, /^city$/i)).toHaveValue('Boston');
		await expect(field(page, /postal code/i)).toHaveValue('02108');
		await expect(field(page, /street address/i)).toHaveValue('');
	});

	test('an empty form takes the saved address', async ({ apiProxyPage: page }) => {
		await addToCart(page, PRODUCT.mug.slug);
		await goToCheckout(page);
		await signInHere(page);
		await expect(field(page, /street address/i)).toHaveValue('1 Saved Road', { timeout: 15_000 });
		await expect(field(page, /^first name$/i)).toHaveValue('Sally');
	});
});
