import { test, expect, field, gotoStable } from './fixtures';
import { AdminApi, uniq } from './support/api';
import { ADMIN_URL } from './support/env.mjs';
import { inviteTokenFor } from './support/mailbox';

/** Menus answer to the keyboard, and the navigation offers staff only pages that open for them (#646). */
test.describe('menus', () => {
	test('arrows, Home and End move through a menu; Escape closes it and gives the focus back', async ({ page }) => {
		await gotoStable(page, '/');
		{
			const name = 'Account menu';
			const button = page.getByRole('button', { name, exact: true });
			await button.focus();
			await page.keyboard.press('Enter');
			const items = page.getByRole('menu').getByRole('menuitem');
			await expect(items.first()).toBeFocused();
			await page.keyboard.press('ArrowDown');
			await expect(items.nth(1)).toBeFocused();
			await page.keyboard.press('ArrowUp');
			await expect(items.first()).toBeFocused();
			await page.keyboard.press('End');
			await expect(items.first()).not.toBeFocused();
			await page.keyboard.press('ArrowDown'); // round to the start
			await expect(items.first()).toBeFocused();
			await page.keyboard.press('Escape');
			await expect(page.getByRole('menu')).toHaveCount(0);
			await expect(button).toBeFocused();
		}
	});

	test('the appearance is found from three places, applies at once and follows the person to another browser', async ({ page, browser }) => {
		const refused: string[] = [];
		page.on('console', (m) => { if (/Content Security Policy/.test(m.text())) refused.push(m.text()); });
		await gotoStable(page, '/');
		const panel = page.getByRole('dialog', { name: 'Appearance' });
		await page.getByRole('button', { name: 'Appearance', exact: true }).click();
		await expect(panel).toBeVisible();
		await page.keyboard.press('Escape');
		await expect(panel).toHaveCount(0);
		await page.getByRole('button', { name: 'Account menu' }).click();
		await page.getByRole('menuitem', { name: 'Appearance' }).click();
		await expect(panel).toBeVisible();
		await page.keyboard.press('Escape');
		await page.keyboard.press('Control+k');
		await page.getByLabel('Command palette search').fill('dark mode');
		await page.keyboard.press('Enter');
		await expect(panel).toBeVisible();
		const saved = page.waitForResponse((r) => r.url().endsWith('/preferences/admin.look') && r.request().method() === 'PUT');
		await panel.getByRole('group', { name: 'Light or dark' }).getByRole('button', { name: 'Dark' }).click();
		await panel.getByRole('button', { name: 'Violet' }).click();
		const html = page.locator('html');
		await expect(html).toHaveClass(/dark/);
		expect((await saved).status()).toBe(200);
		// Another browser: the same person, nothing kept locally.
		const context = await browser.newContext({ baseURL: ADMIN_URL, storageState: { cookies: await page.context().cookies(), origins: [] } });
		const other = await context.newPage();
		await other.goto('/');
		await expect(other.locator('html')).toHaveClass(/dark/);
		await expect(other.locator('html')).toHaveAttribute('style', /--accent/);
		await context.close();
		// And here it is there before the app has started.
		await page.route(/admin-static.*\.js/, (r) => r.abort());
		await page.goto('/', { waitUntil: 'commit' });
		await expect(html).toHaveClass(/dark/);
		await expect(html).toHaveAttribute('style', /--accent/);
		await page.unroute(/admin-static.*\.js/);
		await page.goto('/');
		await page.getByRole('button', { name: 'Appearance', exact: true }).click();
		const reset = page.waitForResponse((r) => r.url().endsWith('/preferences/admin.look') && r.request().method() === 'PUT');
		await panel.getByRole('button', { name: 'Back to standard' }).click();
		await reset;
		expect(refused).toEqual([]);
	});

	test('a discount’s menu too', async ({ page, api }) => {
		const { id } = await api.post<{ id: string }>('/discounts', { code: uniq('M').toUpperCase(), type: 'fixed', value: 100 });
		await gotoStable(page, '/discounts');
		await page.locator('table [aria-haspopup="menu"]').first().press('Enter');
		await expect(page.getByRole('menuitem', { name: 'Edit' })).toBeFocused();
		await page.keyboard.press('ArrowDown');
		await expect(page.getByRole('menuitem', { name: 'Duplicate' })).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(page.getByRole('menu')).toHaveCount(0);
		await api.del(`/discounts/${id}`);
	});

	test('a page is called what its menu entry is called', async ({ page }) => {
		await gotoStable(page, '/');
		const shut = page.locator('nav button[aria-expanded="false"]');
		await expect(shut.first()).toBeVisible(); // the menu is drawn once the session is known
		while (await shut.count()) await shut.first().click();
		const links = await page.locator('nav a[href]').evaluateAll((all) => all.map((a) => [a.getAttribute('href')!, a.textContent!.replace(/\d+$/, '').trim()]));
		expect(links.length).toBeGreaterThan(25);
		for (const [to, name] of links) {
			if (name === 'Home') continue; // greets instead
			await page.locator(`nav a[href="${to}"]`).click();
			await expect(page.getByRole('heading', { level: 1, name, exact: true }), to).toBeVisible();
		}
	});

	test('the quick search opens although it was asked for before it had loaded', async ({ page }) => {
		let load = () => {};
		const held = new Promise<void>((resolve) => { load = resolve; });
		await page.route(/CommandPalette[^/]*\.js/, async (route) => { await held; await route.continue(); });
		await page.goto('/orders', { waitUntil: 'commit' });
		await expect(page.locator('nav a[href="/orders"]')).toBeVisible();
		await page.keyboard.press('Control+k');
		await expect(page.getByLabel('Command palette search')).toHaveCount(0);
		load();
		await expect(page.getByLabel('Command palette search')).toBeFocused();
		await page.keyboard.press('Escape');
		await expect(page.getByLabel('Command palette search')).toHaveCount(0);
	});

	test('staff see Account Credit once it is granted, and no page that only owners and managers may change', async ({ browser, api }) => {
		const email = `${uniq('menu')}@example.net`, password = 'menus-e2e-password-1';
		await api.post('/staff/invites', { email, role: 'staff' });
		const accepted = await fetch(`${new URL(ADMIN_URL).origin}/v1/admin/staff/accept`, { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ token: await inviteTokenFor(email), password }) });
		expect(accepted.status).toBe(200);
		const context = await browser.newContext({ baseURL: ADMIN_URL, storageState: { cookies: [], origins: [] } });
		const page = await context.newPage();
		await page.goto('/login');
		await field(page, 'Email').fill(email);
		await field(page, 'Password').fill(password);
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		const link = (to: string) => page.locator(`nav a[href="${to}"]`);
		const openGroups = async () => { const shut = page.locator('nav button[aria-expanded="false"]'); while (await shut.count()) await shut.first().click(); };
		await expect(link('/orders')).toHaveCount(1);
		await openGroups();
		await expect(link('/gift-cards')).toHaveCount(1);
		await expect(link('/tax-zones')).toHaveCount(1);
		for (const to of ['/account-credit', '/staff', '/webhooks', '/settings/payments', '/settings/email', '/settings/storage', '/settings/cloudflare']) await expect(link(to), to).toHaveCount(0);
		const me = await AdminApi.login(email, password);
		expect((await me.raw('GET', '/account-credit')).status).toBe(403);
		// The quick search follows the same rule.
		await page.keyboard.press('Control+k');
		await page.getByLabel('Command palette search').fill('go to');
		await expect(page.getByText('Go to Taxes')).toBeVisible();
		await expect(page.getByText('Go to Webhooks')).toHaveCount(0);
		await page.keyboard.press('Escape');
		const member = (await api.get<{ items: { adminUserId: string; email: string }[] }>('/staff')).items.find((m) => m.email === email)!;
		await api.put(`/staff/${member.adminUserId}/permissions`, { permissions: { account_credit: true } });
		await page.reload();
		await expect(link('/orders')).toHaveCount(1);
		await openGroups();
		await expect(link('/account-credit')).toHaveCount(1);
		await link('/account-credit').click();
		await expect(page.getByText(/lacks the/)).toHaveCount(0);
		await context.close();
	});
});
