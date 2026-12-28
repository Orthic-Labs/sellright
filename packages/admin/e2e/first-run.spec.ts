import { test, expect } from './fixtures';

/**
 * First run and launch readiness, SCREENS ONLY. The e2e installation is claimed and published, so the server answers of
 * an unclaimed or unpublished one are STUBBED in the browser (page.route); the screens are the real build. The same flow
 * against the real engine, with nothing stubbed in the browser, is e2e-first-run/first-run.spec.ts
 * (playwright.first-run.config.ts).
 */
type Pg = import('@playwright/test').Page;
const answer = (page: Pg, url: string, status: number, body: unknown) =>
	page.route(url, (route) => route.fulfill({ status, contentType: 'application/json', body: JSON.stringify(body) }));

test.describe('claiming', () => {
	test.use({ storageState: { cookies: [], origins: [] } });

	test('the claim link survives the first load, and a refusal keeps the form', async ({ page }) => {
		await answer(page, '**/v1/setup/status', 200, { claimed: false });
		await answer(page, '**/v1/setup/claim', 400, { error: { code: 'BAD_REQUEST', message: 'invalid email', param: 'email' } });
		await page.goto('/setup?token=e2e-token');
		await expect(page.getByRole('heading', { name: 'Create your account' })).toBeVisible();
		await expect(page).toHaveURL(/\/setup\?token=e2e-token$/);

		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(page.getByLabel('Your name')).toBeFocused();
		await expect(page.getByLabel('Your name')).toHaveAccessibleDescription('Enter your name.');

		await page.getByLabel('Your name').fill('E2E Owner');
		await page.getByLabel('Email').fill('owner@example.net');
		await page.locator('input[name="new-password"]').fill('first-run-password-1');
		await page.getByLabel('Confirm password').fill('first-run-password-1');
		await page.getByRole('button', { name: 'Create account' }).click();
		await expect(page.getByLabel('Email')).toBeFocused();
		await expect(page.getByLabel('Email')).toHaveAccessibleDescription('Invalid email');
		await expect(page.locator('input[name="new-password"]')).toHaveValue('first-run-password-1');
	});

	test('a server that does not answer is not a sign-in form', async ({ page }) => {
		let up = false;
		await page.route('**/v1/setup/status', (route) => (up ? route.fallback() : route.fulfill({ status: 503, body: 'restarting' })));
		await page.goto('/login');
		await expect(page.getByText('The server is not answering')).toBeVisible();
		await expect(page.getByLabel('Password')).toHaveCount(0);
		up = true;
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
	});

	test('a claimed installation says so at the claim address', async ({ page }) => {
		await page.goto('/setup?token=old');
		await expect(page.getByRole('heading', { name: 'This installation already has an owner' })).toBeVisible();
		await page.getByRole('link', { name: 'Sign in' }).click();
		await expect(page).toHaveURL(/\/login$/);
	});
});

test.describe('getting ready to publish', () => {
	test('the first setup has the window for itself and ends at the dashboard', async ({ page }) => {
		await page.goto('/onboarding');
		await expect(page.getByLabel('Store name')).not.toHaveValue('');
		await expect(page.getByRole('navigation')).toHaveCount(0);
		await page.getByRole('button', { name: 'Create my shop' }).click();
		await expect(page.getByRole('heading', { name: 'Welcome back' })).toBeVisible();
	});

	test('without a storefront the checklist explains it and offers no preview link', async ({ page, api }) => {
		const dashboard = await api.get('/dashboard');
		await answer(page, '**/v1/admin/dashboard', 200, { ...dashboard, store: { ...dashboard.store, published: false } });
		await answer(page, '**/v1/admin/settings/identity', 200, { storefront: { kind: 'none', url: null, reason: 'admin_address' } });
		await page.goto('/');
		await expect(page.getByText('points at this admin')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Create a preview link' })).toHaveCount(0);
	});

	test('a refused publish names what is missing and links to it', async ({ page, api }) => {
		const dashboard = await api.get('/dashboard');
		await answer(page, '**/v1/admin/dashboard', 200, { ...dashboard, store: { ...dashboard.store, published: false } });
		await answer(page, '**/v1/admin/settings/publish', 409, { error: { code: 'READINESS_NOT_MET', message: 'readiness checks not met' }, failing: ['payments'] });
		await page.goto('/');
		const list = page.getByRole('region', { name: 'Your site is not public yet' });
		for (const title of ['Required to publish', 'Recommended', 'For you to check']) await expect(list.getByRole('heading', { name: title })).toBeVisible();
		await list.getByRole('button', { name: 'Publish store' }).click();
		await expect(list.getByRole('alert')).toContainText('Payments');
		await list.getByRole('alert').getByRole('link', { name: 'Open payments' }).click();
		await expect(page).toHaveURL(/\/settings\/payments$/);
	});
});
