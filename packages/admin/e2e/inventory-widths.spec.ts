import { test, expect, gotoStable } from './fixtures';

/** The stock page names every product and shows every control at any width (#646). */
test('inventory shows whole product names and every control, from phone to desktop', async ({ page }) => {
	for (const width of [390, 768, 1024, 1199, 1280, 1440]) {
		await page.setViewportSize({ width, height: 900 });
		await gotoStable(page, '/inventory');
		const row = page.getByRole('row').filter({ hasText: 'E2E-OOS-1' });
		await expect(row).toBeVisible();
		await row.getByRole('spinbutton').fill('7'); // Save appears beside the field
		const cut = await page.evaluate(() => {
			const out: string[] = [];
			const box = document.querySelector('table')!.parentElement!;
			if (box.scrollWidth > box.clientWidth) out.push(`table ${box.scrollWidth} in ${box.clientWidth}`);
			for (const el of document.querySelectorAll<HTMLElement>('tbody .font-medium, tbody button, tbody input[type=number]')) {
				const r = el.getBoundingClientRect(), b = box.getBoundingClientRect();
				if (r.right > b.right + 0.5 || (el.matches('div') && el.scrollWidth > el.clientWidth)) out.push(el.textContent || el.getAttribute('aria-label')!);
			}
			const heads = [...document.querySelectorAll('thead th')].filter((h) => h.getBoundingClientRect().width > 2);
			for (const h of heads) if (h.scrollWidth > h.clientWidth + 1) out.push(`heading ${h.textContent}`);
			return out;
		});
		expect(cut, `${width}px`).toEqual([]);
		if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/inv-${width}.png` });
	}
});
