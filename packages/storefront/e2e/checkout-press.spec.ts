import type { Page } from '@playwright/test';
import { expect, test } from './fixtures';
import { PRODUCT } from './support/api';
import { addToCart } from './support/flows';

/** #679: when the address becomes complete the checkout glides to the payment section. It must not do so under the shopper's finger:
 *  a press that starts on a button and ends beside it is lost. */
const fillAddress = async (page: Page) => {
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
