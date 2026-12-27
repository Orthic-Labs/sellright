import { test, expect, skipExternal } from './fixtures';
import { shopCheckout, shopGatewayPayment, uniq } from './support/api';
import { mock } from './support/mock';

/** #689: the confirmation page of an order nobody has paid never says that the order is confirmed. */
skipExternal();
test.beforeEach(() => mock.reset());

const page689 = (o: { code: string; receiptToken: string }, extra = '') => `/checkout/confirmation/${o.code}/?rt=${encodeURIComponent(o.receiptToken)}${extra}`;

test('a refused Stripe return says at once that the payment was not completed', async ({ apiProxyPage: page }) => {
	const order = await shopCheckout({ email: `${uniq('refused')}@example.net` });
	await page.goto(page689(order, '&payment_intent=pi_e2e&redirect_status=failed'));
	await expect(page.getByRole('heading', { name: 'Payment not completed' })).toBeVisible({ timeout: 5_000 });
	await expect(page.getByText(/thank you|is confirmed/i)).toHaveCount(0);
	await expect(page.getByRole('link', { name: 'Try again' })).toHaveAttribute('href', /\/checkout\/?$/);
});

test('an unpaid order opened again without parameters is not confirmed either', async ({ apiProxyPage: page }) => {
	const open = await shopCheckout({ email: `${uniq('open')}@example.net` });
	await page.goto(page689(open));
	await expect(page.getByRole('heading', { name: 'Waiting for payment' })).toBeVisible({ timeout: 25_000 });
	await expect(page.getByText(/thank you|is confirmed/i)).toHaveCount(0);

	const declined = await shopCheckout({ email: `${uniq('declined')}@example.net` });
	await shopGatewayPayment(declined.code, declined.receiptToken, { method: 'nmi', token: 'tok_decline' });
	await page.goto(page689(declined));
	await expect(page.getByRole('heading', { name: 'Payment not completed' })).toBeVisible({ timeout: 25_000 });
	await expect(page.getByText(/thank you|is confirmed/i)).toHaveCount(0);
});

test('an approved Stripe return waits for the payment and then confirms by itself', async ({ apiProxyPage: page }) => {
	const order = await shopCheckout({ email: `${uniq('later')}@example.net` });
	await page.goto(page689(order, '&payment_intent=pi_e2e&redirect_status=succeeded'));
	await expect(page.getByRole('heading', { name: 'Payment processing' })).toBeVisible({ timeout: 25_000 });
	const paid = await shopGatewayPayment(order.code, order.receiptToken, { method: 'nmi', token: 'tok_visa' });
	expect(paid.body.state).toBe('Paid');
	await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible({ timeout: 15_000 });
});
