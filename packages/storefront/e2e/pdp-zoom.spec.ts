/** Product image zoom by keyboard, on the desktop gallery and the phone carousel. */
import { test, expect } from './fixtures';

for (const width of [320, 390, 1280]) {
	test(`the zoom opens, holds and returns focus at ${width}px`, async ({ apiProxyPage: page }) => {
		await page.setViewportSize({ width, height: 800 });
		await page.goto('/products/e2e-shirt/');
		await page.waitForLoadState('networkidle');
		const trigger = page.getByRole('button', { name: /^Enlarge product image/ }).filter({ visible: true }).first();
		const dialog = page.getByRole('dialog', { name: 'E2E Shirt images, enlarged' });
		const close = dialog.getByRole('button', { name: 'Close' });

		for (const key of ['Enter', ' ']) {
			await trigger.focus();
			await page.keyboard.press(key);
			await expect(dialog).toBeVisible();
			await expect(close).toBeFocused();
			for (const step of ['Tab', 'Tab', 'Shift+Tab', 'Shift+Tab']) {
				await page.keyboard.press(step);
				expect(await dialog.evaluate((el) => el.contains(document.activeElement)), `${step} stays in the dialog`).toBe(true);
			}
			await page.keyboard.press('Escape');
			await expect(dialog).toBeHidden();
			await expect(trigger).toBeFocused();
		}

		await trigger.click();
		await close.click();
		await expect(dialog).toBeHidden();
		await expect(trigger).toBeFocused();
	});
}
