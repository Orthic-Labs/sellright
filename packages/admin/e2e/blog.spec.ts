import type { Page } from '@playwright/test';
import { test, expect, gotoStable, row } from './fixtures';

// Writing a post: nothing typed may be lost to an upload, a slow save, another post or a lost answer.
const uniq = (p: string) => `${p} ${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
const body = (page: Page) => page.getByRole('textbox', { name: 'Post body' });
const title = (page: Page) => page.locator('#blog-title');
const slugOf = (t: string) => t.toLowerCase().replaceAll(' ', '-');
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
type Post = { id: string; title: string; bodyHtml: string; publishDate: string | null };

test.describe('blog', () => {
	test('text typed while a picture uploads or a save runs stays', async ({ page, api }) => {
		const name = uniq('Slow');
		await gotoStable(page, '/blog');
		await page.getByRole('button', { name: 'New post' }).click();
		await title(page).fill(name);
		let release = () => {};
		const gate = new Promise<void>((ok) => { release = ok; });
		await page.route('**/v1/admin/assets/uploads', async (route) => { await gate; await route.continue(); });
		await page.locator('input[type=file]').setInputFiles({ name: 'dot.png', mimeType: 'image/png', buffer: PNG });
		await body(page).fill('Typed during the upload');
		release();
		await expect(page.getByAltText('Featured').or(page.locator('p.text-danger'))).toBeVisible();
		await expect(title(page)).toHaveValue(name);
		await expect(body(page)).toHaveText('Typed during the upload');

		let save = () => {};
		const slow = new Promise<void>((ok) => { save = ok; });
		await page.route('**/v1/admin/blog', async (route) => { if (route.request().method() === 'POST') await slow; await route.continue(); });
		await page.getByRole('button', { name: 'Create' }).click();
		await body(page).pressSequentially(' and more');
		save();
		await expect(page.getByRole('button', { name: 'Save', exact: true })).toBeVisible();
		await expect(body(page)).toHaveText('Typed during the upload and more');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		const find = async () => (await api.get<{ items: Post[] }>('/blog')).items.filter((p) => p.title === name);
		await expect.poll(async () => { const [p] = await find(); return p && (await api.get<Post>(`/blog/${p.id}`)).bodyHtml; }).toContain('and more');
		expect(await find()).toHaveLength(1);
		await api.del(`/blog/${(await find())[0]!.id}`);
	});

	test('a create whose answer is lost makes one post, published now', async ({ page, api }) => {
		const name = uniq('Lost');
		await gotoStable(page, '/blog');
		await page.getByRole('button', { name: 'New post' }).click();
		await title(page).fill(name);
		await page.getByRole('button', { name: 'Published', exact: true }).click();
		let sent = 0;
		await page.route('**/v1/admin/blog', async (route) => {
			if (route.request().method() !== 'POST' || ++sent > 2) return route.continue();
			await route.fetch();
			await route.abort();
		});
		await page.getByRole('button', { name: 'Create' }).click();
		await expect(page.getByText(/can't tell whether the post was saved/)).toBeVisible();
		await page.getByRole('button', { name: 'Create' }).click();
		await expect(page.getByRole('button', { name: 'Save', exact: true })).toBeVisible();
		const made = (await api.get<{ items: Post[] }>('/blog')).items.filter((p) => p.title === name);
		expect(made).toHaveLength(1);
		expect(Math.abs(Date.parse(made[0]!.publishDate!) - Date.now())).toBeLessThan(60_000);
		await api.del(`/blog/${made[0]!.id}`);
	});

	test('another post opens only after a question, and a changed post opens with its new text', async ({ page, api }) => {
		const [a, b] = [uniq('First'), uniq('Second')];
		const one = await api.post<{ id: string }>('/blog', { title: a, slug: slugOf(a), body: '<p>First text</p>' });
		const two = await api.post<{ id: string }>('/blog', { title: b, slug: slugOf(b), body: '<p>Second text</p>' });
		await gotoStable(page, '/blog');
		await row(page, a).click();
		await expect(body(page)).toHaveText('First text');
		await body(page).fill('Mine');
		await row(page, b).click();
		await page.getByRole('button', { name: 'Keep editing' }).click();
		await expect(body(page)).toHaveText('Mine');

		// deleting the other post leaves this one open
		await page.getByRole('button', { name: `Delete ${b}` }).click();
		await page.getByRole('alertdialog').getByRole('button', { name: 'Delete' }).click();
		await expect(row(page, b)).toHaveCount(0);
		await expect(body(page)).toHaveText('Mine');

		// somebody else saves; the refused save keeps the text, and opening the post again shows theirs
		await api.patch(`/blog/${one.id}`, { body: '<p>Theirs</p>' });
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(page.getByText(/revision conflict/)).toBeVisible();
		await expect(body(page)).toHaveText('Mine');
		await row(page, a).click();
		await page.getByRole('button', { name: 'Discard and leave' }).click();
		await expect(body(page)).toHaveText('Theirs');
		await api.del(`/blog/${one.id}`);
		expect((await api.raw('GET', `/blog/${two.id}`)).status).toBe(404);
	});
});
