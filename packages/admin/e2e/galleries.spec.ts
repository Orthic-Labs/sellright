import { deflateSync, crc32 } from 'node:zlib';
import { test, expect, toast } from './fixtures';
import { uniq } from './support/api';

/** A one-colour PNG, so that every picture is another file. */
function png(shade: number, width = 60, height = 40): Buffer {
	const chunk = (type: string, data: Buffer) => {
		const body = Buffer.concat([Buffer.from(type), data]);
		const out = Buffer.alloc(body.length + 8);
		out.writeUInt32BE(data.length, 0); body.copy(out, 4); out.writeUInt32BE(crc32(body), body.length + 4);
		return out;
	};
	const head = Buffer.alloc(13);
	head.writeUInt32BE(width, 0); head.writeUInt32BE(height, 4); head.set([8, 0, 0, 0, 0], 8); // 8-bit grey
	const line = Buffer.concat([Buffer.from([0]), Buffer.alloc(width, shade)]);
	return Buffer.concat([Buffer.from('89504e470d0a1a0a', 'hex'), chunk('IHDR', head), chunk('IDAT', deflateSync(Buffer.concat(Array<Buffer>(height).fill(line)))), chunk('IEND', Buffer.alloc(0))]);
}

test.describe('galleries', () => {
	test('pictures are uploaded together, ordered, removed, and the gallery goes inside another', async ({ page, api }) => {
		const tag = uniq('gal');
		const festival = await api.post<{ id: string }>('/collections', { name: `Festival ${tag}` });
		const { id } = await api.post<{ id: string }>('/collections', { name: `Day ${tag}` });
		const stored = () => api.get<{ items: { assetId: string; width: number }[]; total: number; coverAssetId: string | null }>(`/collections/${id}/assets`);

		// The installation's web server hands out the pictures; this suite runs the API alone.
		await page.route(/\.webp\?preset=/, (r) => r.fulfill({ contentType: 'image/png', body: png(150) }));
		await page.goto(`/collections/${id}`);
		const card = page.getByRole('region', { name: 'Pictures' });
		await expect(card.getByText('No pictures yet.')).toBeVisible();

		// Three pictures and a file that is none: the three stay, the fourth is named.
		await card.getByLabel('Choose pictures to upload').setInputFiles([
			{ name: 'b10.png', mimeType: 'image/png', buffer: png(200) }, { name: 'b2.png', mimeType: 'image/png', buffer: png(120, 80) },
			{ name: 'a1.png', mimeType: 'image/png', buffer: png(40, 100) }, { name: 'notes.png', mimeType: 'image/png', buffer: Buffer.from('not a picture') },
		]);
		await expect(card.getByRole('alert')).toContainText('notes.png was not added');
		await expect(card.getByRole('listitem')).toHaveCount(3);
		await expect(card.getByRole('heading')).toHaveText('Pictures (3)');
		const first = await stored();
		expect(first.items.map((p) => p.width)).toEqual([100, 80, 60]); // a1, b2, b10
		await expect(card.getByRole('listitem').first()).toContainText('Cover');
		await expect(card.getByRole('img', { name: 'Picture 1' })).toHaveAttribute('src', /^\/assets\/.+\.webp\?preset=small$/);

		const act = async (n: number, name: string) => {
			await page.getByRole('button', { name: `Actions for picture ${n}`, exact: true }).click();
			await page.getByRole('menuitem', { name, exact: true }).click();
		};
		await act(3, 'Move to the start');
		await expect.poll(async () => (await stored()).items.map((p) => p.width)).toEqual([60, 100, 80]);
		await expect(card.getByRole('button', { name: 'Add pictures' })).toBeEnabled();
		await act(2, 'Use as cover');
		await expect(card.getByRole('listitem').nth(1)).toContainText('Cover');
		expect((await stored()).coverAssetId).toBe(first.items[0]!.assetId);
		// Removed by mistake: it comes back to its place, as the cover.
		await act(2, 'Remove');
		await expect(card.getByRole('listitem')).toHaveCount(2);
		await page.getByRole('button', { name: 'Undo' }).click();
		await expect.poll(async () => (await stored()).items.map((p) => p.width)).toEqual([60, 100, 80]);
		await expect.poll(async () => (await stored()).coverAssetId).toBe(first.items[0]!.assetId);
		await expect(card.getByRole('button', { name: 'Add pictures' })).toBeEnabled();
		await act(2, 'Remove');
		await expect(card.getByRole('listitem')).toHaveCount(2);
		await expect.poll(async () => (await stored()).coverAssetId).toBeNull();
		await expect(card.getByRole('listitem').first()).toContainText('Cover'); // the first one stands in again

		const settings = page.getByRole('form', { name: 'Collection settings' });
		await expect(settings.getByLabel('Inside').getByRole('option', { name: `Day ${tag}` })).toHaveCount(0); // not inside itself
		await settings.getByLabel('Inside').selectOption(festival.id);
		await settings.getByLabel('Description').fill('Sunday');
		await settings.getByLabel('Visible on the site').uncheck();
		await settings.getByRole('button', { name: 'Save' }).click();
		await expect(toast(page, 'Collection saved')).toBeVisible();
		await page.reload();
		await expect(settings.getByLabel('Inside')).toHaveValue(festival.id);
		await expect(settings.getByLabel('Description')).toHaveValue('Sunday');
		await expect(settings.getByLabel('Visible on the site')).not.toBeChecked();
		await expect(card.getByRole('listitem')).toHaveCount(2);
	});

	test('a picture is put up for sale from its menu, once', async ({ page, api }) => {
		const { id } = await api.post<{ id: string }>('/collections', { name: `Prints ${uniq('p')}`, published: true });
		await page.goto(`/collections/${id}`);
		await page.getByLabel('Choose pictures to upload').setInputFiles({ name: 'dune.png', mimeType: 'image/png', buffer: png(77) });
		await expect(toast(page, 'Picture added')).toBeVisible();
		await page.getByRole('button', { name: 'Actions for picture 1' }).click();
		await page.getByRole('menuitem', { name: 'Sell this picture' }).click();
		await page.waitForURL(/\/products\/[0-9a-f-]{36}$/);
		const product = page.url().split('/').pop()!;
		const made = await api.get<{ name: string; status: string; featuredAssetId: string | null; images: { assetId: string }[] }>(`/products/${product}`);
		expect(made.status).toBe('draft');
		expect(made.name).toMatch(/^Prints .*, picture 1$/);
		expect(made.images.map((i) => i.assetId)).toEqual([made.featuredAssetId]);
		await page.goto(`/collections/${id}`);
		await page.getByRole('button', { name: 'Actions for picture 1' }).click();
		await expect(page.getByRole('menuitem', { name: 'Sell this picture' })).toHaveCount(0);
		await page.getByRole('menuitem', { name: 'Open its product' }).click();
		await page.waitForURL(`**/products/${product}`);
	});

	test('a hidden gallery gets a private link, a new one, and none', async ({ page, api }) => {
		const { id } = await api.post<{ id: string }>('/collections', { name: `Wedding ${uniq('w')}`, published: false });
		const key = async () => (await api.get<{ shareKey?: string }>(`/collections/${id}`)).shareKey;
		await page.route('**/v1/admin/settings/identity', async (r) => { const res = await r.fetch(); await r.fulfill({ response: res, json: { ...(await res.json()), storefront: { kind: 'external', url: 'https://photos.example', reason: null } } }); });
		await page.goto(`/collections/${id}`);
		const card = page.getByRole('region', { name: 'Private link' });
		await card.getByRole('button', { name: 'Make a private link' }).click();
		const link = card.getByLabel('Link for your client');
		await expect(link).toHaveValue(/^https:\/\/photos\.example\/private\/[0-9a-f]{32}\/$/);
		const first = await key();
		await expect(link).toHaveValue(`https://photos.example/private/${first}/`);
		await card.getByRole('button', { name: 'New link' }).click();
		await page.getByRole('button', { name: 'Make a new link' }).click();
		await expect(link).not.toHaveValue(new RegExp(first!));
		expect(await key()).not.toBe(first);
		await card.getByRole('button', { name: 'Remove link' }).click();
		await page.getByRole('alertdialog').getByRole('button', { name: 'Remove link' }).click();
		await expect(card.getByRole('button', { name: 'Make a private link' })).toBeVisible();
		expect(await key()).toBeUndefined();
	});
});
