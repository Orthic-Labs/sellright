import type { Page } from '@playwright/test';
import { expect, test } from './fixtures';
import { PRODUCT } from './support/api';
import { STRIPE_ENABLED } from './support/env.mjs';
import { addToCart, payButton } from './support/flows';
import { installStripeStub } from './support/stripe-stub';

/** #679: when the address becomes complete the checkout glides to the payment section. It must not do so under the shopper's finger:
 *  a press that starts on a button and ends beside it is lost. */
const fillAddress = async (page: Page) => {
	// The bag opens before it is saved, and leaving the page would lose it.
	await expect.poll(async () => (await page.context().cookies()).some((c) => c.name === 'sr_cart')).toBe(true);
	await page.goto('/checkout/', { waitUntil: 'networkidle' });
	await page.getByLabel(/email address/i).fill('ada@example.net');
	await page.getByLabel(/^first name$/i).first().fill('Ada');
	await page.getByLabel(/^last name$/i).first().fill('Lovelace');
	const phone = page.getByLabel(/phone number/i);
	if (await phone.isVisible().catch(() => false)) await phone.fill('512-555-0111');
	await page.locator('#streetLine1').fill('123 Main St');
	await page.locator('#city').fill('Austin');
	const state = page.locator('#province').first();
	await state.selectOption('TX').catch(() => state.fill('TX'));
	await page.locator('#postalCode').pressSequentially('78701', { delay: 30 });
};
const complete = (page: Page) => expect(page.locator('#checkout-payment-section')).toBeVisible();

for (const [width, height] of [[1280, 800], [393, 852]] as const) {
	test(`a press right after the last address field counts (${width} px)`, async ({ apiProxyPage: page }) => {
		await page.setViewportSize({ width, height });
		await addToCart(page, PRODUCT.mug.slug);
		for (const pause of [0, 200, 300, 400, 600]) {
			await fillAddress(page);
			const toggle = page.getByRole('button', { name: /use different billing address/i });
			await toggle.scrollIntoViewIfNeeded();
			await page.waitForTimeout(pause);
			const box = (await toggle.boundingBox())!;
			await page.mouse.move(box.x + box.width / 2, box.y + box.height / 2);
			await page.mouse.down();
			await page.waitForTimeout(120); // a person's press
			await page.mouse.up();
			await expect(toggle, `pressed ${pause} ms after the last field`).toHaveAttribute('aria-expanded', 'true', { timeout: 3000 });
		}
	});
}

test('the page stays still while the shopper is in a field, and glides to the payment after "Done"', async ({ apiProxyPage: page }) => {
	await page.setViewportSize({ width: 393, height: 852 });
	await addToCart(page, PRODUCT.mug.slug);
	await fillAddress(page);
	await complete(page);
	const top = () => page.locator('#checkout-payment-section').evaluate((el) => Math.round(el.getBoundingClientRect().top));
	await page.waitForTimeout(1500);
	const before = await top();
	expect(before).toBeGreaterThan(200);
	await page.locator('#postalCode').evaluate((el) => (el as HTMLInputElement).blur());
	await expect.poll(top, { timeout: 4000 }).toBeLessThan(before - 100);
});

test('the pay-later line stays when the address becomes complete: it is made once (#682)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	const stub = await installStripeStub(page);
	await addToCart(page, PRODUCT.mug.slug);
	await fillAddress(page);
	await complete(page);
	const line = page.getByTestId('checkout-payment-messaging');
	await expect(line).toHaveCSS('visibility', 'visible', { timeout: 15_000 });
	await page.waitForTimeout(1500); // the shipping quote and the total follow the address
	await expect(line).toHaveCSS('visibility', 'visible');
	expect((await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === 'paymentMethodMessaging')).toHaveLength(1);
});

for (const [width, height] of [[1280, 800], [393, 852]] as const) {
	test(`the card form loads without being scrolled to, and PLACE ORDER waits for it (${width} px, #682)`, async ({ apiProxyPage: page }) => {
		test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
		await page.setViewportSize({ width, height });
		const stub = await installStripeStub(page);
		await page.addInitScript(() => { (window as unknown as { __STRIPE_READY_MS: number }).__STRIPE_READY_MS = 2500; });
		await addToCart(page, PRODUCT.mug.slug);
		await fillAddress(page);
		// Nothing has scrolled: the shopper is still in the last field.
		await expect.poll(async () => (await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === 'payment').length).toBe(1);
		const button = page.locator('#checkout-payment-section .checkout-cta, .checkout-cta').filter({ hasText: /loading payment form|place order/i }).last();
		await expect(button).toBeDisabled(); // a press now would do nothing, and says so
		await expect(payButton(page)).toBeEnabled({ timeout: 10_000 });
		// The section slides open for half a second: a press aimed at the button before that can land beside it.
		await page.locator('#checkout-payment-section > div.grid').evaluate((el) => Promise.all(el.getAnimations().map((a) => a.finished)));
		const order = page.waitForResponse((r) => r.url().endsWith('/v1/shop/checkout') && r.request().method() === 'POST');
		await payButton(page).click();
		expect((await order).status()).toBe(200);
	});
}

test('the card form does not take the line from the wallet buttons: it starts after them (#682)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	await page.setViewportSize({ width: 393, height: 852 });
	const stub = await installStripeStub(page);
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_WALLETS: { applePay: true }, __STRIPE_WALLETS_MS: 3000 }); });
	const made = async (type: string) => (await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === type).length;
	await addToCart(page, PRODUCT.mug.slug);
	await page.goto('/checkout/');
	await expect.poll(() => made('expressCheckout'), { timeout: 15_000 }).toBe(1);
	await page.waitForTimeout(1500);
	expect(await made('payment'), 'the wallet buttons are still loading').toBe(0);
	await expect(page.getByTestId('checkout-express')).toHaveAttribute('data-express-methods', /applePay/);
	await expect.poll(() => made('payment')).toBe(1); // nothing typed, nothing scrolled
});

test('from the bag the checkout\'s code is here, and the wallet buttons and the pay-later line come before the card form (#761)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	await page.setViewportSize({ width: 393, height: 852 });
	const stub = await installStripeStub(page);
	const made = async (type: string) => (await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === type).length;
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_WALLETS: { applePay: true } }); });
	// A phone does not hover: the test's mouse lies where the bag's Checkout button appears, and hovering it fetches the checkout's code too.
	await page.addInitScript(() => document.addEventListener('pointerover', (e) => { if ((e.target as Element).closest?.('[data-warm]')) e.stopImmediatePropagation(); }, true));
	await addToCart(page, PRODUCT.mug.slug);
	await expect(page.getByTestId('cart-express-buttons')).toHaveAttribute('data-express-methods', /applePay/, { timeout: 15_000 });
	await expect.poll(async () => (await page.context().cookies()).some((c) => c.name === 'sr_cart')).toBe(true);
	// The checkout's own code is on its way already, before any tap (#759).
	const asked = () => page.evaluate(() => performance.getEntriesByType('resource').map((r) => new URL(r.name).pathname).filter((p) => p.startsWith('/build/') && p.endsWith('.js')));
	await page.waitForTimeout(1500);
	const inBag = new Set(await asked());
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_WALLETS_MS: 4000 }); });
	await page.goto('/checkout/');
	const row = page.getByTestId('checkout-express');
	await expect.poll(() => made('paymentMethodMessaging'), { timeout: 15_000 }).toBe(1);
	await expect.poll(() => made('expressCheckout'), { timeout: 15_000 }).toBe(1);
	await page.waitForTimeout(1500);
	await expect(row, 'the buttons are still loading, their place is kept').toHaveAttribute('data-express-reserved', 'true');
	expect(await made('payment'), 'the card form, still locked, leaves the line to them').toBe(0);
	const top = () => page.locator('#checkout-payment-section').evaluate((el) => Math.round(el.getBoundingClientRect().top + window.scrollY));
	const before = await top();
	await expect(row).toHaveAttribute('data-express-methods', /applePay/, { timeout: 15_000 });
	expect(Math.abs(await top() - before), 'the buttons come into their place').toBeLessThan(3);
	await expect.poll(() => made('payment')).toBe(1); // nothing typed, nothing scrolled
	const needed = await asked();
	const late = needed.filter((p) => !inBag.has(p));
	expect(late.length, `${needed.length} files at the checkout, not asked for in the bag: ${late.join(' ')}`).toBeLessThan(needed.length / 5);
});

test('once the details are filled in the card form comes, also while the wallet buttons are still loading (#761)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	await page.setViewportSize({ width: 393, height: 852 });
	const stub = await installStripeStub(page);
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_WALLETS: { applePay: true }, __STRIPE_WALLETS_MS: 60_000 }); });
	const made = async (type: string) => (await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === type).length;
	await addToCart(page, PRODUCT.mug.slug);
	await expect.poll(async () => (await page.context().cookies()).some((c) => c.name === 'sr_cart')).toBe(true);
	await page.goto('/checkout/');
	await expect.poll(() => made('expressCheckout'), { timeout: 15_000 }).toBe(1);
	await page.waitForTimeout(1000);
	expect(await made('payment'), 'nothing filled in yet').toBe(0);
	await fillAddress(page);
	await complete(page);
	await expect.poll(() => made('payment'), { timeout: 5_000 }).toBe(1);
	await expect(page.getByTestId('checkout-express'), 'the buttons are still loading').not.toHaveAttribute('data-express-methods', /applePay/);
});

test('the pay-later line that first appears during a press does not move what is pressed (#687)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	await installStripeStub(page);
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_MESSAGING_MS: 60_000 }); });
	await page.setViewportSize({ width: 1280, height: 800 });
	await addToCart(page, PRODUCT.mug.slug);
	await fillAddress(page);
	await complete(page);
	const line = page.getByTestId('checkout-payment-messaging');
	await expect(line).toBeAttached();
	const button = page.getByRole('button', { name: /use different billing address/i });
	await page.evaluate(() => window.scrollTo(0, 0));
	const top = async () => (await button.boundingBox())!.y;
	// No wallet here: the room that was kept for the buttons goes first. Then the shipping quote and the total settle.
	await expect.poll(() => page.getByTestId('checkout-express').evaluate((el) => (el as HTMLElement).offsetHeight), { timeout: 15_000 }).toBe(0);
	let before = NaN;
	await expect.poll(async () => { const was = before; before = await top(); return before === was; }, { intervals: [1000], timeout: 15_000 }).toBe(true);
	expect(await line.evaluate((el) => (el as HTMLElement).offsetHeight), 'its place is kept').toBe(48);
	const box = (await button.boundingBox())!;
	await page.mouse.move(box.x + 20, box.y + box.height / 2);
	await page.mouse.down();
	await page.evaluate(() => (window as unknown as { __stripeEmitFor: (type: string, event: string) => Promise<unknown> }).__stripeEmitFor('paymentMethodMessaging', 'ready'));
	await expect(line).toHaveCSS('visibility', 'visible');
	await line.evaluate((el) => { (el.firstElementChild as HTMLElement).style.height = '100px'; }); // taller than the place that was kept
	await page.evaluate(() => new Promise((ok) => requestAnimationFrame(() => requestAnimationFrame(ok)))); // what the shopper sees
	expect(Math.abs((await top()) - before)).toBeLessThan(3);
	await page.mouse.up();
	await expect(button).toHaveAttribute('aria-expanded', 'true', { timeout: 3000 });
});

test('another country hides the pay-later line, and back home it is the same one (#687, #836)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	const stub = await installStripeStub(page);
	const errors: string[] = [];
	page.on('pageerror', (e) => errors.push(e.message));
	await addToCart(page, PRODUCT.mug.slug);
	await fillAddress(page);
	const line = page.getByTestId('checkout-payment-messaging');
	await expect(line).toHaveCSS('visibility', 'visible', { timeout: 15_000 });
	const told = async () => (await stub.calls()).filter((c) => c.fn === 'element.update' && c.type === 'paymentMethodMessaging').map((c) => (c.options as { countryCode?: string }).countryCode);
	await page.locator('#countryCode').selectOption('CA'); // a shop in US dollars: Stripe has nothing to offer there
	await expect(line).toBeHidden();
	const before = (await told()).length;
	await page.locator('#countryCode').selectOption('US');
	await expect(line).toHaveCSS('visibility', 'visible');
	await expect.poll(async () => (await told()).length).toBeGreaterThan(before);
	expect([...new Set(await told())], 'never asked for another country').toEqual(['US']);
	expect((await stub.calls()).filter((c) => c.fn === 'elements.create' && c.type === 'paymentMethodMessaging')).toHaveLength(1);
	expect(errors).toEqual([]);
});

test('without a wallet the room for the buttons goes, also when the quote comes last (#687)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	const stub = await installStripeStub(page);
	let quoted = 0;
	await page.route(/\/express[-/]quote/, async (route) => { await new Promise((ok) => setTimeout(ok, 5000)); await route.fallback(); quoted++; });
	await addToCart(page, PRODUCT.mug.slug);
	await expect.poll(async () => (await page.context().cookies()).some((c) => c.name === 'sr_cart')).toBe(true);
	await page.goto('/checkout/');
	await expect.poll(async () => (await stub.calls()).some((c) => c.fn === 'elements.create' && c.type === 'expressCheckout'), { timeout: 15_000 }).toBe(true);
	await expect.poll(() => quoted, { timeout: 15_000 }).toBeGreaterThan(0);
	await page.waitForTimeout(1000);
	expect(await page.getByTestId('checkout-express').evaluate((el) => (el as HTMLElement).offsetHeight)).toBe(0);
});

test('the pay-later line comes into its place and moves nothing (#687)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	await installStripeStub(page);
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_MESSAGING_MS: 60_000 }); });
	await addToCart(page, PRODUCT.mug.slug);
	await fillAddress(page);
	const line = page.getByTestId('checkout-payment-messaging');
	const height = () => line.evaluate((el) => (el as HTMLElement).offsetHeight);
	await expect.poll(height, { timeout: 15_000 }).toBe(48);
	await expect(line).toHaveCSS('visibility', 'hidden');
	await line.evaluate((el) => { (el.firstElementChild as HTMLElement).style.height = '40px'; });
	await page.evaluate(() => (window as unknown as { __stripeEmitFor: (type: string, event: string) => Promise<unknown> }).__stripeEmitFor('paymentMethodMessaging', 'ready'));
	await expect(line).toHaveCSS('visibility', 'visible');
	expect(await height()).toBe(48);
	await page.waitForTimeout(2500);
	expect(await height(), 'and it stays').toBe(48);
	await page.locator('#countryCode').selectOption('CA'); // dollars of another country: no line there, and no place for one (#836)
	await expect.poll(height).toBe(0);
});

test('phone: frames that are still small above the screen do not move the form (#711)', async ({ apiProxyPage: page }) => {
	test.skip(!STRIPE_ENABLED, 'needs E2E_STRIPE=1 (Stripe seeded as the checkout card method): did not run, missing coverage');
	const stub = await installStripeStub(page);
	await page.setViewportSize({ width: 390, height: 844 });
	// Off the screen Stripe's frames stay a few px high until they are scrolled to.
	await page.addInitScript(() => { Object.assign(window, { __STRIPE_WALLETS: { applePay: true }, __STRIPE_FRAME_PX: { expressCheckout: '8px', paymentMethodMessaging: '9px' } }); });
	await addToCart(page, PRODUCT.mug.slug);
	await page.goto('/checkout/');
	const row = page.getByTestId('checkout-express');
	const line = page.getByTestId('checkout-payment-messaging');
	await page.locator('#checkout-payment-section').evaluate((el) => el.scrollIntoView({ block: 'end' }));
	await expect.poll(async () => (await stub.calls()).filter((c) => c.fn === 'mount').length, { timeout: 15_000 }).toBeGreaterThan(1);
	const height = (el: typeof row) => el.evaluate((e) => (e as HTMLElement).offsetHeight);
	await expect(row).toHaveAttribute('data-express-methods', /applePay/, { timeout: 15_000 });
	expect((await line.boundingBox())!.y, 'above the screen').toBeLessThan(-48);
	await page.waitForTimeout(3000);
	expect(await height(row)).toBe(96);
	expect(await height(line)).toBe(48);
	await expect(row.getByText('Or continue below')).toHaveCSS('visibility', 'hidden');
	await row.locator('[data-stripe-stub-frame]').evaluate((el) => { (el as HTMLElement).style.height = '44px'; });
	await expect(row.getByText('Or continue below')).toHaveCSS('visibility', 'visible');
	expect(Math.abs(await height(row) - 96)).toBeLessThan(4);
	// Seen and still empty: there is nothing to say, the line gives up its place.
	await line.evaluate((el) => el.scrollIntoView({ block: 'center' }));
	await expect.poll(() => height(line), { timeout: 6000 }).toBeLessThan(24);
});
