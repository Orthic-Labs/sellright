import { test, expect, row, toast } from './fixtures';
import { createOrder, uniq, type AdminApi } from './support/api';
import { readRows } from './support/db';

/** Returns: declining one tells the customer, in the words of staff, unless staff choose not to (#664). */
test.describe('returns', () => {
	const requested = async (api: AdminApi) => {
		const email = `${uniq('ret')}@example.net`;
		const { code } = await createOrder(api, { email });
		const line = (await api.order(code)).lines[0] as { id: string };
		await api.post(`/orders/${code}/returns`, { lines: [{ orderLineId: line.id, quantity: 1 }], reason: 'Too small' });
		return { code, email };
	};
	const mails = (api: AdminApi, email: string) =>
		readRows<{ subject: string; text: string }>(api, "SELECT payload->>'subject' AS subject, payload->>'text' AS text FROM email_outbox WHERE kind = 'return_declined' AND recipient = $1", [email]);

	test('declining a return emails the customer the reason', async ({ page, api }) => {
		const { code, email } = await requested(api);
		await page.goto('/returns');
		await row(page, code).getByRole('button', { name: 'Decline' }).click();
		const dialog = page.getByRole('alertdialog', { name: `Decline the return for ${code}?` });
		await expect(dialog.getByRole('checkbox', { name: 'Email the customer' })).toBeChecked();
		await dialog.getByRole('textbox', { name: /^reason/i }).fill('The shirt shows signs of wear.');
		if (process.env.E2E_SHOTS) await page.screenshot({ path: `${process.env.E2E_SHOTS}/decline.png` });
		await dialog.getByRole('button', { name: 'Decline return' }).click();
		await expect(toast(page, 'Return declined')).toBeVisible();
		await expect(dialog).toHaveCount(0);
		await expect(row(page, code)).toContainText(/rejected/i);
		const sent = await mails(api, email);
		expect(sent).toHaveLength(1);
		expect(sent[0]!.subject).toContain(`Your return request for order ${code}`);
		expect(sent[0]!.text).toContain('The shirt shows signs of wear.');
	});

	test('staff can decline without an email; Escape closes the dialog and declines nothing', async ({ page, api }) => {
		const { code, email } = await requested(api);
		await page.goto('/returns');
		await row(page, code).getByRole('button', { name: 'Decline' }).click();
		await page.keyboard.press('Escape');
		await expect(page.getByRole('alertdialog')).toHaveCount(0);
		await expect(row(page, code)).toContainText(/requested/i);
		await row(page, code).getByRole('button', { name: 'Decline' }).click();
		await page.getByRole('checkbox', { name: 'Email the customer' }).uncheck();
		await page.getByRole('button', { name: 'Decline return' }).click();
		await expect(row(page, code)).toContainText(/rejected/i);
		expect(await mails(api, email)).toHaveLength(0);
	});
});
