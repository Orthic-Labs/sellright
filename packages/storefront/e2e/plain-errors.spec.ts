/** What a shopper reads when an order or a new password is refused: a plain sentence, never the raw error (#650). */
import { test, expect } from './fixtures';

const SHOT = process.env.PLAIN_ERRORS_SHOTS;

test('an unknown order is not found; a lost connection is not called that', async ({ apiProxyPage: page }) => {
	await page.goto('/checkout/confirmation/NO-SUCH-ORDER/');
	await expect(page.getByRole('heading', { name: 'Order not found' })).toBeVisible();
	await expect(page.locator('body')).not.toContainText('ApiError');
	await expect(page.getByRole('link', { name: 'Find my order' })).toHaveAttribute('href', /\/track-order\//);
	if (SHOT) await page.screenshot({ path: `${SHOT}-order.png` });

	await page.route('**/v1/shop/orders/**', (route) => route.abort());
	await page.reload();
	await expect(page.getByRole('heading', { name: 'We could not load your order' })).toBeVisible({ timeout: 20_000 });
	await expect(page.locator('body')).toContainText('do not pay again');
	if (SHOT) await page.screenshot({ path: `${SHOT}-lost.png` });
});

test('a password that is too short is no problem of the account; a refused link is named as one', async ({ apiProxyPage: page }) => {
	await page.goto('/password-reset/?token=no-such-token');
	const reset = page.getByRole('button', { name: 'Reset password' });
	await page.locator('main input[type=password], input[type=password]').first().fill('short');
	await reset.click();
	await expect(page.getByText('Password must be at least')).toBeVisible();
	await expect(page.getByText('Your password was not changed')).toHaveCount(0);
	if (SHOT) await page.screenshot({ path: `${SHOT}-short.png` });
	await page.locator('main input[type=password], input[type=password]').first().fill('a long enough password');
	await reset.click();
	await expect(page.getByText('Your password was not changed')).toBeVisible();
	await expect(page.locator('body')).not.toContainText('status 400');
	await expect(page.getByRole('link', { name: 'Ask for a new link' })).toHaveAttribute('href', /\/forgot-password\//);
	if (SHOT) await page.screenshot({ path: `${SHOT}-link.png` });
});
