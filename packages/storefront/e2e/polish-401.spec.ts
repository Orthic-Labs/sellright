// #401: drawer focus management, a real header cart button, a human add-to-cart failure, phone and coupon input checks.
import { addToCart, goToCheckout } from './support/flows';
import { expect, skipExternal, test } from './fixtures';

const dialog = (page: import('@playwright/test').Page) => page.getByRole('dialog', { name: 'Shopping cart' });

test.describe('#401 polish', () => {
	skipExternal();

	test('drawer: focus moves in on open, Tab stays inside, Escape closes, focus returns to ADD TO CART', async ({ apiProxyPage: page }) => {
		await addToCart(page, 'e2e-shirt');
		await expect(dialog(page)).toBeVisible();
		await expect.poll(() => page.evaluate(() => !!document.activeElement?.closest('[role="dialog"]'))).toBe(true);
		for (let i = 0; i < 25; i++) {
			await page.keyboard.press(i % 5 === 4 ? 'Shift+Tab' : 'Tab');
			expect(await page.evaluate(() => !!document.activeElement?.closest('[role="dialog"]'))).toBe(true);
		}
		// Escape closes from anywhere, and focus goes back to the control that opened the drawer.
		await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
		await page.keyboard.press('Escape');
		await expect(dialog(page)).toHaveCount(0);
		await expect.poll(() => page.evaluate(() => document.activeElement?.textContent?.trim().toLowerCase() ?? '')).toContain('add to cart');
	});

	test('header cart control is a button that opens the drawer from the keyboard', async ({ apiProxyPage: page }) => {
		await page.goto('/products/e2e-mug/');
		const cart = page.locator('header button[aria-label$="items in cart"]');
		await expect(cart).toHaveCount(1);
		await cart.focus();
		await page.keyboard.press('Enter');
		await expect(dialog(page)).toBeVisible();
	});

	test('add-to-cart server failure shows a human message announced as an alert', async ({ apiProxyPage: page }) => {
		await page.goto('/products/e2e-book/');
		await page.waitForLoadState('networkidle');
		await page.route((url) => url.pathname.startsWith('/v1/shop/cart'), async (route) => {
			if (route.request().method() === 'GET') return route.fallback();
			await route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'INTERNAL', message: 'boom' } }) });
		});
		await page.getByRole('button', { name: /^add to cart$/i }).click();
		const alert = page.getByRole('alert').filter({ hasText: "Couldn't add to cart" });
		await expect(alert).toBeVisible();
		await expect(page.getByText(/Request failed with status/i)).toHaveCount(0);
		await expect(dialog(page)).toHaveCount(0); // not hidden behind an empty cart
	});

	for (const from of ['the add button', 'the sticky bar']) {
		test(`phone: after a failed add from ${from} the message is on the screen (#671)`, async ({ apiProxyPage: page }) => {
			await page.setViewportSize({ width: 393, height: 420 });
			await page.goto('/products/e2e-book/');
			await page.waitForLoadState('networkidle');
			await page.route((url) => url.pathname.startsWith('/v1/shop/cart'), (route) => (route.request().method() === 'GET' ? route.fallback()
				: route.fulfill({ status: 500, contentType: 'application/json', body: JSON.stringify({ error: { code: 'INTERNAL', message: 'boom' } }) })));
			if (from === 'the add button') {
				// The button at the very bottom of the screen: the message's place is below it.
				await page.locator('.sr-cta-desktop').evaluate((el) => window.scrollBy(0, el.getBoundingClientRect().bottom - window.innerHeight));
				await page.locator('.sr-cta-desktop').click();
			} else {
				await page.evaluate(() => window.scrollTo(0, 0)); // at the pictures: the add button and the message's place are further down
				await page.locator('.sr-mobile-bar:not(.is-yielding) .sr-cta-btn').click();
			}
			const alert = page.getByRole('alert').filter({ hasText: "Couldn't add to cart" });
			await expect(alert).toBeInViewport({ ratio: 1 });
			// and nothing lies over it
			await expect.poll(() => alert.evaluate((el) => { const r = el.getBoundingClientRect(); return el.contains(document.elementFromPoint(r.left + r.width / 2, r.bottom - 4)); })).toBe(true);
		});
	}

	test('a refused quantity change says why in the drawer; the message is gone once the drawer was closed (#668)', async ({ apiProxyPage: page }) => {
		await addToCart(page, 'e2e-shirt');
		await expect(dialog(page)).toBeVisible();
		let status = 429;
		await page.route((url) => /^\/v1\/shop\/cart\/[^/]+\/lines\/?$/.test(url.pathname), (route) => route.fulfill({
			status, contentType: 'application/json',
			body: JSON.stringify({ error: status === 429 ? { code: 'RATE_LIMITED', message: 'too many attempts — try again in 20s' } : { code: 'INTERNAL', message: 'boom' } }),
		}));
		const line = dialog(page).locator('li', { hasText: 'E2E Shirt' }).first();
		const setQuantity = async (n: number) => {
			await line.locator('[aria-haspopup="listbox"]').click();
			await line.getByRole('option', { name: String(n), exact: true }).click();
		};
		await setQuantity(3);
		await expect(dialog(page).getByRole('alert')).toHaveText('Too many changes in a short time. Please try again in 20 seconds.');
		await expect(line.locator('[aria-haspopup="listbox"]')).toContainText('1'); // the cart is as it was
		status = 500;
		await setQuantity(2);
		await expect(dialog(page).getByRole('alert')).toHaveText("Couldn't change the quantity. Please try again.");
		await page.keyboard.press('Escape');
		await expect(dialog(page)).toHaveCount(0);
		await page.locator('header button[aria-label$="items in cart"]').click();
		await expect(line).toBeVisible();
		await expect(dialog(page).getByRole('alert')).toHaveCount(0);
	});

	test('checkout: letters in the phone are refused with a message; coupon length capped; an unknown code is rejected and not kept', async ({ apiProxyPage: page }) => {
		await addToCart(page, 'e2e-mug');
		await goToCheckout(page);
		const phone = page.locator('#checkout-phone');
		await phone.pressSequentially('abc');
		await expect(page.locator('#checkout-phone-error')).toContainText('Use digits only');
		await expect(phone).toHaveAttribute('aria-invalid', 'true');
		await expect(phone).toHaveValue('');

		await page.getByRole('button', { name: /^add coupon or credit code$/i }).click();
		const input = page.getByPlaceholder(/enter promo code/i);
		await expect(input).toHaveAttribute('maxlength', '64');
		await input.fill('NO-SUCH-CODE-401');
		await page.getByRole('button', { name: /^apply$/i }).click();
		await expect(page.getByText("That code isn't valid.")).toBeVisible();
		await expect(page.getByText('Not applied')).toHaveCount(0);
		await expect(page.getByText('NO-SUCH-CODE-401', { exact: true })).toHaveCount(0);
	});
});
