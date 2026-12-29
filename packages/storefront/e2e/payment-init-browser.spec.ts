import type { Page } from '@playwright/test';
import { test, expect, skipExternal } from './fixtures';
import { STRIPE_ENABLED } from './support/env.mjs';
import { PRODUCT, uniq } from './support/api';
import { mock } from './support/mock';
import { addToCart, fillShipping, goToCheckout, payAndConfirm, payButton, placeOrder } from './support/flows';
import { installStripeStub } from './support/stripe-stub';

/**
 * #205 leftovers: the payment component failing to INITIALISE in a real browser, against the real checkout route. Only the
 * third-party script is stubbed (Stripe.js / NMI Collect.js, at the network edge); the retry UI, the remount, the order and
 * the gateway calls are all the product's own.
 *   - Stripe: the Payment Element fires `loaderror` -> the checkout shows the recoverable error, fails closed (no PAY), and
 *     "Try again" remounts the element against the SAME order and PaymentIntent.
 *   - NMI: Collect.js loads but its hosted fields never become available and Collect.js reports its timeout -> same
 *     recoverable state; "Try again" remounts the card form and the shopper can pay.
 * Both desktop and mobile must keep new-order controls absent throughout payment failure and recovery.
 * Stripe needs the Stripe-enabled harness (E2E_STRIPE=1); canonical provider labels select NMI in either harness.
 */
skipExternal();
test.beforeEach(() => mock.reset());

const retryAlert = (page: Page) => page.getByTestId('payment-init-failed');
const expectNoPlaceOrder = async (page: Page) => {
	// The outer desktop/sticky CTAs (new-order controls) stay out of the DOM; the payment section's own button is the PAY control.
	await expect(page.locator('.checkout-cta-inline, .sticky-cta-bar').getByRole('button', { name: /^place order/i, includeHidden: true })).toHaveCount(0);
};
const watchCheckoutPosts = (page: Page) => {
	let count = 0;
	page.on('request', (request) => {
		if (new URL(request.url()).pathname === '/v1/shop/checkout' && request.method() === 'POST') count++;
	});
	return () => count;
};
const selectMethod = async (page: Page, name: 'Stripe' | 'NMI') => {
	const methods = page.getByRole('radiogroup', { name: 'Payment method' });
	// The card tab reads "Credit / Debit Card" (PaymentMethodTab), not the provider name.
	if (await methods.count()) await methods.getByRole('radio', { name: name === 'NMI' ? /credit \/ debit card/i : name, exact: name !== 'NMI' }).click();
};

for (const [viewportName, viewport] of [
	['desktop', { width: 1280, height: 900 }],
	['mobile', { width: 390, height: 844 }],
] as const) {
	test.describe(viewportName, () => {
		test.use({ viewport });

		test.describe('Stripe Elements loaderror', () => {
			test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');

			test('loaderror shows a recoverable error with no PAY; Try again remounts on the same order and intent and PAY then confirms', async ({ apiProxyPage: page }) => {
				const checkoutPosts = watchCheckoutPosts(page);
				const pageErrors: string[] = [];
				page.on('pageerror', (e) => pageErrors.push(e.message));
				const stub = await installStripeStub(page);
				await page.addInitScript(() => { (window as unknown as { __STRIPE_LOADERROR: string }).__STRIPE_LOADERROR = 'Stripe could not load the payment form'; });

				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				await fillShipping(page, `${uniq('loaderr')}@example.net`, undefined, { cardReady: false });
				await selectMethod(page, 'Stripe');

				// The Payment Element mounts once the details are valid, before any order exists (#403), and fails to load.
				await expect(retryAlert(page)).toBeVisible({ timeout: 15_000 });
				await expect(retryAlert(page)).toContainText(/couldn.t load/i);
				// Fail closed: nothing to pay with, nothing was confirmed, no order was created.
				await expect(payButton(page)).toHaveCount(0);
				await expectNoPlaceOrder(page);
				expect(checkoutPosts(), 'init failure creates no order').toBe(0);
				const before = await stub.calls();
				expect(before.filter((c) => c.fn === 'confirmPayment')).toEqual([]);
				expect(before.filter((c) => c.fn === 'elements.create' && c.type === 'payment')).toHaveLength(1);
				// Every Payment Element mount: open accordion with radios, no wallets (they are express buttons), fixed order.
				expect(before.find((c) => c.fn === 'elements.create' && c.type === 'payment')?.options).toMatchObject({
					layout: { type: 'accordion', defaultCollapsed: false, radios: 'always', spacedAccordionItems: false },
					wallets: { applePay: 'never', googlePay: 'never' },
					paymentMethodOrder: ['card', 'affirm', 'klarna', 'afterpay_clearpay', 'cashapp', 'link', 'crypto'],
				});

				// The shopper's network recovers; retry remounts the element (a fresh create) and the form becomes payable.
				await page.evaluate(() => { delete (window as unknown as { __STRIPE_LOADERROR?: string }).__STRIPE_LOADERROR; });
				await retryAlert(page).getByRole('button', { name: /try again/i }).click();
				await expect(retryAlert(page)).toHaveCount(0);
				await expect(payButton(page)).toBeVisible();
				await expectNoPlaceOrder(page);
				expect(checkoutPosts(), 'retry creates no order').toBe(0);
				expect(pageErrors, 'the failed form is not destroyed a second time (#613)').toEqual([]);
				await expect(page.getByText(/loading secure payment/i)).toHaveCount(0);
				expect((await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === 'payment')).toHaveLength(2);

				// PLACE ORDER creates the order, mints its PaymentIntent and confirms it through the remounted Elements, once.
				const placed = await placeOrder(page);
				await expect.poll(async () => (await stub.calls()).filter((c) => c.fn === 'confirmPayment')).toHaveLength(1);
				const intents = (await mock.stripeIntents()).filter((i) => i.metadata.orderCode === placed.code);
				expect(intents).toHaveLength(1);
				const calls = await stub.calls();
				expect(calls.filter((c) => c.fn === 'confirmPayment')).toEqual([expect.objectContaining({ hasElements: true, clientSecret: intents[0]!.client_secret })]);
				await expect.poll(async () => (await mock.stripeIntents()).find((i) => i.id === intents[0]!.id)?.status).toBe('succeeded');
				expect(checkoutPosts(), 'one order for the whole flow').toBe(1);
				stub.assertReached();
			});

			test('after a declined card another card pays: same order, same intent (#652)', async ({ apiProxyPage: page }) => {
				const checkoutPosts = watchCheckoutPosts(page);
				const stub = await installStripeStub(page);
				const outcome = (value: string) => page.evaluate((v) => { (window as unknown as { __STRIPE_OUTCOME: string }).__STRIPE_OUTCOME = v; }, value);
				const confirms = async () => (await stub.calls()).filter((c) => c.fn === 'confirmPayment');
				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				await fillShipping(page, `${uniq('retry')}@example.net`, undefined, { cardReady: false });
				await selectMethod(page, 'Stripe');
				await expect(payButton(page)).toBeEnabled();

				await outcome('declined');
				const placed = await placeOrder(page);
				await expect(page.getByText(/try a different card/i).first()).toBeVisible();
				await expect(payButton(page), 'the button is given back').toBeEnabled();

				await payButton(page).click(); // declined once more: the second press is a real attempt too
				await expect.poll(async () => (await confirms()).length).toBe(2);
				await expect(payButton(page)).toBeEnabled();

				await outcome('succeeded');
				await payButton(page).click();
				await expect.poll(async () => (await confirms()).length).toBe(3);
				const intents = (await mock.stripeIntents()).filter((i) => i.metadata.orderCode === placed.code);
				expect(intents).toHaveLength(1);
				expect((await confirms()).map((c) => c.clientSecret)).toEqual(Array(3).fill(intents[0]!.client_secret));
				await expect.poll(async () => (await mock.stripeIntents()).find((i) => i.id === intents[0]!.id)?.status).toBe('succeeded');
				expect(checkoutPosts(), 'one order for all three presses').toBe(1);
			});

			test('"Change details" after a declined card: the new form is not made for the cancelled order, and the new order pays (#712)', async ({ apiProxyPage: page, api }) => {
				const stub = await installStripeStub(page);
				const outcome = (value: string) => page.evaluate((v) => { (window as unknown as { __STRIPE_OUTCOME: string }).__STRIPE_OUTCOME = v; }, value);
				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				await fillShipping(page, `${uniq('change')}@example.net`, undefined, { cardReady: false });
				await selectMethod(page, 'Stripe');
				await expect(payButton(page)).toBeEnabled();
				await outcome('declined');
				const first = await placeOrder(page);
				await expect(page.getByText(/try a different card/i).first()).toBeVisible();

				const before = (await stub.calls()).length;
				await page.getByTestId('checkout-change-details').click();
				await expect(page.getByTestId('checkout-change-details')).toHaveCount(0, { timeout: 15_000 });
				await expect(payButton(page)).toBeEnabled({ timeout: 15_000 });
				await expect(retryAlert(page)).toHaveCount(0);
				const after = (await stub.calls()).slice(before);
				expect(after.filter((c) => c.fn === 'elements.create' && c.type === 'payment'), 'one new form').toHaveLength(1);
				expect(after.filter((c) => c.fn === 'elements' && (c.opts as { clientSecret?: string } | null)?.clientSecret), "none for the cancelled order's intent").toEqual([]);

				await page.getByLabel(/street address/i).first().fill('9 New Road');
				await outcome('succeeded');
				const second = await placeOrder(page);
				expect(second.code).not.toBe(first.code);
				await expect.poll(async () => (await mock.stripeIntents()).find((i) => i.metadata.orderCode === second.code)?.status).toBe('succeeded');
				expect((await api.order(first.code)).state).toBe('Cancelled');
			});

			test('"Finish your order": the form knows the shopper, and says what is wrong with a field (#691)', async ({ apiProxyPage: page }) => {
				const stub = await installStripeStub(page);
				const outcome = (value: string) => page.evaluate((v) => { (window as unknown as { __STRIPE_OUTCOME: string }).__STRIPE_OUTCOME = v; }, value);
				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				const email = `${uniq('finish')}@example.net`;
				await fillShipping(page, email, undefined, { cardReady: false });
				await selectMethod(page, 'Stripe');
				await expect(payButton(page)).toBeEnabled();
				await outcome('declined');
				const placed = await placeOrder(page);
				await expect(page.getByText(/try a different card/i).first()).toBeVisible();

				await page.goto('/checkout/');
				await expect(page.getByRole('heading', { name: 'Finish your order' })).toBeVisible({ timeout: 15_000 });
				await expect.poll(async () => (await stub.calls()).filter((c) => (c.fn === 'elements.create' || c.fn === 'element.update') && c.type === 'payment').at(-1)?.options).toMatchObject({
					defaultValues: { billingDetails: { email, name: expect.any(String), address: { country: 'US', postal_code: '78701', line1: '123 Main St' } } },
				});
				const pay = page.getByTestId('checkout-resume').getByRole('button', { name: /^pay\b/i });
				await outcome('incomplete');
				await pay.click();
				await expect(page.getByText('Your ZIP code is invalid.')).toBeVisible();
				await expect(page.getByText(/try a different card/i)).toHaveCount(0);
				await outcome('succeeded');
				await pay.click();
				await expect.poll(async () => (await mock.stripeIntents()).find((i) => i.metadata.orderCode === placed.code)?.status).toBe('succeeded');
			});

			test('the card form is given the ZIP the shopper typed, from the address the card is billed to (#633)', async ({ apiProxyPage: page }) => {
				const stub = await installStripeStub(page);
				// Every billing address the form was given, at its creation and after, in order.
				const given = async () => (await stub.calls())
					.filter((c) => (c.fn === 'elements.create' || c.fn === 'element.update') && c.type === 'payment')
					.map((c) => (c.options as { defaultValues?: { billingDetails?: { address?: Record<string, string> } } } | null)?.defaultValues?.billingDetails?.address)
					.filter((x) => x !== undefined);
				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				await fillShipping(page, `${uniq('zip')}@example.net`, undefined, { cardReady: false });
				await selectMethod(page, 'Stripe');
				await expect(payButton(page)).toBeVisible();
				await expect.poll(async () => (await given()).at(-1)).toMatchObject({ country: 'US', postal_code: '78701', line1: '123 Main St' });
				// #691: and who pays, so that Klarna and others do not ask again.
				const form = (await stub.calls()).filter((c) => c.type === 'payment' && String(c.fn).startsWith('element'));
				expect(form.at(-1)!.options).toMatchObject({ defaultValues: { billingDetails: { email: expect.stringContaining('@example.net'), name: expect.any(String), phone: expect.any(String) } } });
				expect(form.find((c) => c.fn === 'elements.create')!.options).toMatchObject({ wallets: { link: 'never' } });

				// Another billing address: its country at once, its ZIP once it is complete; closed again, the shipping address counts.
				const toggle = page.getByRole('button', { name: /use different billing address/i });
				await toggle.click();
				await expect.poll(async () => (await given()).at(-1)).toEqual({ country: 'US' });
				await page.locator('#billingFirstName').fill('Ada');
				await page.locator('#billingLastName').fill('Lovelace');
				await page.locator('#billingStreetLine1').fill('1 Market St');
				await page.locator('#billingCity').fill('San Francisco');
				await page.locator('#billingProvince').fill('CA');
				// With its last digit, not when the page's 200 ms timer has judged the address: a quick shopper is in the card field by then (#756).
				await page.evaluate(() => {
					const w = window as unknown as { __stripeCalls: Array<{ type?: string }>; __givenSoon?: string };
					document.getElementById('billingPostalCode')!.addEventListener('input', (e) => {
						if ((e.target as HTMLInputElement).value === '94107') setTimeout(() => { w.__givenSoon = JSON.stringify(w.__stripeCalls.filter((c) => c.type === 'payment').at(-1)); }, 150);
					});
				});
				await page.locator('#billingPostalCode').pressSequentially('94107');
				await expect.poll(() => page.evaluate(() => (window as unknown as { __givenSoon?: string }).__givenSoon)).toContain('"postal_code":"94107"');
				// And no ZIP that was still being typed.
				expect((await given()).map((x) => x!.postal_code).filter((z) => z && !['78701', '94107'].includes(z))).toEqual([]);
				await page.keyboard.press('Tab');
				await expect.poll(async () => (await given()).at(-1)).toMatchObject({ country: 'US', postal_code: '94107', line1: '1 Market St' });
				await toggle.click();
				await expect.poll(async () => (await given()).at(-1)).toMatchObject({ country: 'US', postal_code: '78701' });
				stub.assertReached();
			});
		});

		test.describe('NMI Collect.js init timeout', () => {
			// Stands in for hosted Collect.js. configure() #1: the hosted fields never become available (fieldsAvailableCallback is
			// never called) and, like the real library, it later calls `timeoutCallback`, 10s later on the page's clock.
			// configure() #2 (the product's retry reconfigures the loaded library): healthy.
			const COLLECT_JS = `
		window.__collect = { configures: 0 };
		window.CollectJS = {
			_cfg: null,
			configure(cfg) {
				this._cfg = cfg;
				const n = ++window.__collect.configures;
				if (n === 1) setTimeout(() => cfg.timeoutCallback && cfg.timeoutCallback(), 10000);
				else setTimeout(() => cfg.fieldsAvailableCallback && cfg.fieldsAvailableCallback(), 0);
			},
			startPaymentRequest() { const cfg = this._cfg; setTimeout(() => cfg.callback({ token: 'tok_visa' }), 0); },
		};`;
			const configures = (page: Page) => page.evaluate(() => (window as unknown as { __collect?: { configures: number } }).__collect?.configures ?? 0);

			test('fields never initialise -> timeout shows the recoverable error with no PAY; Try again reconfigures it and the card then pays', async ({ apiProxyPage: page, api }) => {
				const checkoutPosts = watchCheckoutPosts(page);
				await page.route('https://sandbox.nmi.com/token/Collect.js', (route) =>
					route.fulfill({ status: 200, contentType: 'application/javascript', body: COLLECT_JS }));
				await page.clock.install();

				await addToCart(page, PRODUCT.mug.slug);
				await goToCheckout(page);
				await fillShipping(page, `${uniq('nmito')}@example.net`, undefined, { cardReady: false });
				await selectMethod(page, 'NMI');

				// The card form mounts once the details are valid, before any order exists (#403): Collect.js loaded and was
				// configured, but it never reported the fields: still waiting, no error yet.
				await expect.poll(() => configures(page)).toBe(1);
				await expect(retryAlert(page)).toHaveCount(0);

				// The vendor timeout elapses (deterministic: the page clock, no sleeping).
				await page.clock.fastForward(11_000);
				await expect(retryAlert(page)).toBeVisible();
				await expect(retryAlert(page)).toContainText(/couldn.t load/i);
				await expect(payButton(page)).toHaveCount(0);
				await expectNoPlaceOrder(page);
				expect(checkoutPosts(), 'init failure creates no order').toBe(0);
				expect((await mock.nmiCalls()).filter((c) => c.type === 'sale')).toHaveLength(0);

				// Retry remounts the card form, which configures Collect.js again; this time the fields become available.
				await retryAlert(page).getByRole('button', { name: /try again/i }).click();
				await expect(retryAlert(page)).toHaveCount(0);
				await expect(payButton(page)).toBeVisible();
				await expectNoPlaceOrder(page);
				expect(checkoutPosts(), 'retry creates no order').toBe(0);
				await expect.poll(() => configures(page)).toBe(2);

				const placed = await placeOrder(page);
				await payAndConfirm(page, placed.code);
				await expect(page.getByRole('heading', { name: /thank you/i })).toBeVisible();
				const order = await api.order(placed.code);
				expect(order.state).toBe('Paid');
				expect(checkoutPosts(), 'payment confirms without creating another order').toBe(1);
				expect(order.payments).toHaveLength(1);
				expect(order.payments[0]).toMatchObject({ method: 'nmi', amount: placed.grandTotal, state: 'captured' });
			});
		});
	});
}
