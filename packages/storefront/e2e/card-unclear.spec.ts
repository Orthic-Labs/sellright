import { test, expect, skipExternal, setCardToken } from './fixtures';
import { eventually, PRODUCT, readRows, uniq } from './support/api';
import { mock } from './support/mock';
import { addToCart, expectDeclined, fillShipping, goToCheckout, payAndConfirm, payButton, placeOrder } from './support/flows';

/** #708: a card payment without a clear answer is never called a refusal, and the details of a placed order cannot be edited unnoticed. */
skipExternal();
test.beforeEach(() => mock.reset());

const checkout = async (page: Parameters<typeof goToCheckout>[0], email: string) => {
	await addToCart(page, PRODUCT.mug.slug);
	await goToCheckout(page);
	await fillShipping(page, email);
};
const sales = async () => (await mock.nmiCalls()).filter((c) => c.type === 'sale');

test('the card gateway does not answer: the page says it is checking, no second payment starts, and the order confirms by itself', async ({ apiProxyPage: page, api }) => {
	await checkout(page, `${uniq('unclear')}@example.net`);
	await setCardToken(page, 'tok_lost');
	const placed = await placeOrder(page);
	await expect(page.getByRole('heading', { name: 'Checking your payment' })).toBeVisible({ timeout: 30_000 });
	await expect(page.getByText(/don.t pay again until you see the result here/i)).toBeVisible();
	await expect(page.getByText(/declined|different card|thank you/i)).toHaveCount(0);

	// The shopper goes back and tries to pay after all: the shop holds the second payment.
	const checking = page.url();
	await page.goto('/checkout/');
	await expect(page.getByRole('heading', { name: 'Finish your order' })).toBeVisible({ timeout: 15_000 });
	await expect(page.locator('.checkout-cta')).toBeEnabled({ timeout: 15_000 });
	await page.locator('.checkout-cta').click();
	await expect(page.getByText(/still checking your earlier payment/i)).toBeVisible({ timeout: 15_000 });
	expect(await sales()).toHaveLength(1);

	await page.goto(checking);
	await expect(page.getByRole('heading', { name: 'Checking your payment' })).toBeVisible({ timeout: 30_000 });
	await mock.nmiFind();
	await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible({ timeout: 20_000 });
	expect((await api.order(placed.code)).state).toBe('Paid');
	expect(await sales()).toHaveLength(1);
});

test('the answer to the browser is lost: the same request is sent again and the card is charged once', async ({ apiProxyPage: page, api }) => {
	await checkout(page, `${uniq('lost')}@example.net`);
	const keys: string[] = [];
	await page.route('**/gateway-payment', async (route) => {
		keys.push(route.request().headers()['idempotency-key']!);
		if (keys.length > 1) return route.fallback();
		await route.fetch(); // the shop got it and charged the card
		await route.abort('connectionreset');
	});
	const placed = await placeOrder(page);
	await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible({ timeout: 30_000 });
	expect(new Set(keys).size).toBe(1);
	expect(await sales()).toHaveLength(1);
	expect((await api.order(placed.code)).payments).toHaveLength(1);
});

test('no answer at all: the page says so, and the next press asks about the same payment', async ({ apiProxyPage: page, api }) => {
	await checkout(page, `${uniq('offline')}@example.net`);
	let away = true;
	await page.route('**/gateway-payment', async (route) => {
		if (!away) return route.fallback();
		await route.fetch();
		await route.abort('internetdisconnected');
	});
	const placed = await placeOrder(page);
	await expect(page.getByText(/couldn.t tell whether your payment went through/i).first()).toBeVisible({ timeout: 30_000 });
	await expect(page.getByText(/different card/i)).toHaveCount(0);
	away = false;
	await payButton(page).click();
	await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible({ timeout: 30_000 });
	expect(await sales()).toHaveLength(1);
	expect((await api.order(placed.code)).state).toBe('Paid');
});

test('after a declined card the details are locked; "Change details" takes the order back and the new one has the new address', async ({ apiProxyPage: page, api }) => {
	await checkout(page, `${uniq('change')}@example.net`);
	await setCardToken(page, 'tok_decline');
	const first = await placeOrder(page);
	await expectDeclined(page);
	await expect(page.getByLabel(/street address/i).first()).toBeDisabled();
	await expect(page.getByLabel(/email address/i)).toBeDisabled();

	await page.getByTestId('checkout-change-details').click();
	await expect(page.getByLabel(/street address/i).first()).toBeEnabled({ timeout: 15_000 });
	await expect(page.getByLabel(/street address/i).first()).toHaveValue('123 Main St');
	await expect(page.getByTestId('checkout-change-details')).toHaveCount(0);
	await eventually(async () => (await api.order(first.code)).state === 'Cancelled', 'the first order to be cancelled');

	await page.getByLabel(/street address/i).first().fill('9 New Road');
	await page.keyboard.press('Tab');
	await setCardToken(page, 'tok_visa');
	await expect(payButton(page)).toBeEnabled({ timeout: 15_000 });
	const second = await placeOrder(page);
	expect(second.code).not.toBe(first.code);
	await payAndConfirm(page, second.code);
	const rows = await readRows<{ a: Record<string, string> }>(api, `SELECT shipping_address AS a FROM "order" WHERE code = $1`, [second.code]);
	expect(JSON.stringify(rows[0]!.a)).toContain('9 New Road');
	expect((await api.order(first.code)).state).toBe('Cancelled');
});

test('the receipt token is not in the address after paying, and a reload still shows the order', async ({ apiProxyPage: page }) => {
	await checkout(page, `${uniq('receipt')}@example.net`);
	const placed = await placeOrder(page);
	await payAndConfirm(page, placed.code);
	expect(new URL(page.url()).searchParams.has('rt')).toBe(false);
	await page.reload();
	await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible({ timeout: 20_000 });
});
