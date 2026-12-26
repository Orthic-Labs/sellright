import type { Locator, Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { createOrder } from './support/api';

/** Every dialog has the same frame, title and dimmed page, whichever of the admin's three building blocks draws it (#646). */
const look = (page: Page, dialog: Locator) => dialog.evaluate((el) => {
	const card = el.matches('dialog') ? el : el.firstElementChild!;
	const box = card.getBoundingClientRect(), own = getComputedStyle(card), title = getComputedStyle(card.querySelector('h2')!);
	return {
		middle: Math.abs((box.top + box.bottom) / 2 - innerHeight / 2) < 2 && Math.abs((box.left + box.right) / 2 - innerWidth / 2) < 2,
		inside: box.left >= 12 && box.right <= innerWidth - 12 && box.top >= 12 && box.bottom <= innerHeight - 12,
		radius: own.borderTopLeftRadius, shadow: own.boxShadow.replace(/\s+/g, ' '), title: `${title.fontWeight} ${title.fontSize} ${title.fontFamily.split(',')[0]}`,
		dim: el.matches('dialog') ? getComputedStyle(el, '::backdrop').backgroundColor : getComputedStyle(el.previousElementSibling!).backgroundColor,
	};
});

for (const [width, height] of [[1280, 720], [390, 740]] as const) test(`the dialogs look alike at ${width}`, async ({ page, api }) => {
	const { code } = await createOrder(api);
	await page.setViewportSize({ width, height });
	const seen: Record<string, Awaited<ReturnType<typeof look>>> = {};
	const shot = async (name: string) => { if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/dialog-${name}-${width}.png` }); };

	await page.goto('/orders?tab=all');
	await page.getByLabel(`Select ${code}`, { exact: true }).check();
	await page.getByRole('button', { name: /trash/i }).first().click();
	const confirm = page.getByRole('alertdialog');
	await expect(confirm).toBeVisible();
	await page.waitForTimeout(250); // the dimming fades in
	seen.confirm = await look(page, confirm); await shot('confirm');
	await confirm.getByRole('button', { name: 'Cancel' }).click();

	await page.goto('/inventory');
	await page.getByRole('button', { name: /^Adjust/ }).first().click();
	const modal = page.getByRole('dialog', { name: /Adjust stock/ });
	await expect(modal).toBeVisible();
	await page.waitForTimeout(250);
	seen.modal = await look(page, modal); await shot('modal');

	await page.goto(`/orders/${code}`);
	await page.getByRole('button', { name: /^Refund/ }).first().click();
	const native = page.locator('dialog.dlg[open]');
	await expect(native).toBeVisible();
	seen.native = await look(page, native); await shot('native');

	expect(seen.confirm).toMatchObject({ middle: true, inside: true });
	expect(seen.modal).toEqual(seen.confirm);
	expect(seen.native).toEqual(seen.confirm);
});
