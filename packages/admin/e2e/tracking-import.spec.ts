import { test, expect, row } from './fixtures';
import { createOrder, createPendingOrder, uniq, SKU } from './support/api';

/**
 * CSV Upload (Fulfilment): choose a file -> Dry Run (nothing written) -> Execute Import -> Shipped fulfillments with the
 * carrier inferred; rows that cannot be imported are reported, never silently dropped.
 */
test.describe('tracking import', () => {
	type Pg = import('@playwright/test').Page;
	async function choose(page: Pg, name: string, lines: string[]) {
		await page.getByLabel('Choose CSV File').setInputFiles({ name, mimeType: 'text/csv', buffer: Buffer.from(lines.join('\n') + '\n') });
		await expect(page.getByText(`${name}  (${lines.length - 1} data rows)`)).toBeVisible();
	}
	const result = (page: Pg, title: string) => page.locator('[aria-live="polite"]').filter({ hasText: title });
	async function execute(page: Pg) {
		await page.getByRole('button', { name: 'Execute Import' }).click();
		const ask = page.getByRole('alertdialog', { name: 'Confirm Import' });
		await expect(ask).toContainText('send customer emails');
		await ask.getByRole('button', { name: 'Confirm Execute' }).click();
	}

	test('the dry run judges every row and writes nothing; the import ships only the good ones and reports the rest', async ({ page, api }) => {
		const tag = uniq('ti');
		const ups = (await createOrder(api, { email: `${tag}-1@example.net` })).code;
		const usps = (await createOrder(api, { email: `${tag}-2@example.net` })).code;
		const unpaid = (await createPendingOrder(api, { email: `${tag}-3@example.net` })).code;
		const before = await api.stock(SKU.tee);

		await page.goto('/orders/import-tracking');
		const file = `${tag}.csv`;
		await choose(page, file, [
			'order,tracking,carrier',
			`${ups},1Z999AA10123456784,`,       // carrier inferred -> UPS
			`${usps},9400111899223817200000,`, // carrier inferred -> USPS
			'SRNOSUCHORD,1Z999AA10123456785,UPS',
			`${unpaid},1Z999AA10123456786,UPS`,
			'SRNOTRACKING,,',
		]);
		await page.getByRole('button', { name: 'Dry Run' }).click();
		const preview = result(page, 'Dry Run Preview');
		await expect(preview).toContainText(/Success:\s*2/);
		await expect(preview).toContainText(/Skipped:\s*2/);
		await expect(preview).toContainText(/Errors:\s*1/);
		await expect(row(page, ups)).toContainText('Would ship with UPS: 1Z999AA10123456784');
		await expect(row(page, usps)).toContainText('Would ship with USPS: 9400111899223817200000');
		await expect(row(page, unpaid)).toContainText('not paid yet');
		await expect(row(page, 'SRNOSUCHORD')).toContainText('Order not found');
		await expect(row(page, 'SRNOTRACKING')).toContainText('No tracking number');
		expect((await api.order(ups)).fulfillmentStatus).toBe('unfulfilled');
		expect((await api.stock(SKU.tee)).onHand).toBe(before.onHand);

		await execute(page);
		const done = result(page, 'Import Results');
		await expect(done).toContainText(/Success:\s*2/);
		await expect(done).toContainText(/Emails sent:\s*2/);
		await expect(row(page, ups)).toContainText('Shipped with UPS: 1Z999AA10123456784');

		const upsOrder = await api.order(ups);
		expect(upsOrder.fulfillmentStatus).toBe('fulfilled');
		expect(upsOrder.fulfillments[0]).toMatchObject({ state: 'Shipped', trackingCode: '1Z999AA10123456784', carrier: 'UPS' });
		expect((await api.order(usps)).fulfillments[0]).toMatchObject({ state: 'Shipped', trackingCode: '9400111899223817200000', carrier: 'USPS' });
		expect((await api.order(unpaid)).fulfillments).toHaveLength(0);
		// live stock: two shipped units leave on-hand, no cache involved
		expect((await api.stock(SKU.tee)).onHand).toBe(before.onHand - 2);
		await expect(page.getByRole('region', { name: 'Recent imports' })).toContainText(file);
	});

	test('a shipment already on the order is skipped, so the same file twice ships once', async ({ page, api }) => {
		const tag = uniq('tf');
		const fresh = (await createOrder(api, { email: `${tag}-a@example.net` })).code;
		const lines = ['order,tracking,carrier', `${fresh},771234567890,FedEx`];

		await page.goto('/orders/import-tracking');
		await choose(page, `${tag}.csv`, lines);
		await execute(page);
		await expect(row(page, fresh)).toContainText('Shipped with FedEx: 771234567890');
		const after = await api.stock(SKU.tee);

		await choose(page, `${tag}-again.csv`, lines);
		await execute(page);
		await expect(result(page, 'Import Results')).toContainText(/Success:\s*0/);
		await expect(row(page, fresh)).toContainText('Already Shipped');
		expect((await api.order(fresh)).fulfillments).toHaveLength(1);
		expect((await api.stock(SKU.tee)).onHand).toBe(after.onHand);
	});
});
