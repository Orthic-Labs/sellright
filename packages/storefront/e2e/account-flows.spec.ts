import { readFileSync } from 'node:fs';
import { test, expect, prepareShopperPage, skipExternal } from './fixtures';
import { registerAndVerify, signInWithPassword, startSignIn } from './support/account';
import { API_URL } from './support/env.mjs';
import { SKU, mailTo, paidOrder, readRows, sentEmails, uniq } from './support/api';
import { linkInMail, mock } from './support/mock';

/**
 * Plan 1.3 P2 #19 — the shopper's account, through the real storefront UI: register, verify by the emailed link, sign in
 * (password and magic link read from the SMTP sink), address book, order history, guest order tracking.
 * One fresh customer per describe block; each test starts signed out (fresh browser context).
 */
skipExternal();
test.beforeEach(() => mock.reset());

test('the header account icon opens the sign-in window, and Escape closes it', async ({ apiProxyPage: page }) => {
	const errors: string[] = [];
	page.on('pageerror', (e) => errors.push(e.message));
	await page.setViewportSize({ width: 1280, height: 800 });
	await page.goto('/');
	const welcome = page.getByRole('heading', { name: 'Sign in', exact: true });
	await page.locator('[data-user-menu] svg').first().click();
	await expect(welcome).toBeVisible({ timeout: 15_000 });
	await page.keyboard.press('Escape');
	await expect(welcome).toHaveCount(0);
	expect(errors).toEqual([]);
});

test.describe.serial('#19 account: register, verify, sign in', () => {
	let email = ''; // minted by the first test of each run of this group, so --repeat-each never reuses an address

	test('register -> verification email -> verify link -> password sign-in lands on the account', async ({ apiProxyPage: page, api }) => {
		email = `${uniq('acct')}@example.net`;
		await registerAndVerify(page, email);
		await sentEmails(api, email, 'email_verify');
		expect((await readRows<{ email_verified: boolean }>(api, `SELECT email_verified FROM customer WHERE email = $1`, [email]))[0]!.email_verified).toBe(true);
		await signInWithPassword(page, email);
		await expect(page).toHaveURL(/\/account\/?$/);
		// A full page load (refresh, a bookmark, a link from an email) keeps the session: the server-side guard of /account/*
		// must recognise the API's session cookie, not just the client-side navigation that followed the sign-in.
		await page.goto('/account/orders');
		await expect(page).toHaveURL(/\/account\/orders\/?$/);
		await expect(page.getByRole('heading', { name: /no orders yet/i })).toBeVisible({ timeout: 15_000 });
	});

	test('a wrong password is refused with a message and no session', async ({ apiProxyPage: page }) => {
		await startSignIn(page, email);
		await page.locator('input[autocomplete="current-password"]').fill('not-the-password-1');
		await page.getByRole('button', { name: /^sign in$/i }).click();
		await expect(page.getByRole('alert').or(page.getByText(/that email and password don.t match/i)).first()).toBeVisible({ timeout: 10_000 });
		await expect(page).toHaveURL(/\/sign-in/);
	});

	test('magic link: request from the sign-in page -> link in the SMTP sink -> opening it signs the shopper in, once', async ({ apiProxyPage: page, api, browser }) => {
		await startSignIn(page, email);
		await page.getByTestId('magic-link-request').click();
		await expect(page.getByTestId('magic-link-sent')).toBeVisible({ timeout: 15_000 });

		const mail = await mailTo(email, (m) => !!linkInMail(m, 'token='), 'sign-in link email');
		const link = linkInMail(mail, 'token=')!;
		expect(new URL(link).pathname).toBe('/account/magic-link');
		await sentEmails(api, email, 'magic_link');

		// The link is opened the way a shopper opens the email: in a fresh, signed-out browser. The /account server guard
		// must let it through (no redirect to /sign-in); the page then exchanges the token and lands on /account.
		const fresh = await browser.newContext();
		const shopper = await prepareShopperPage(await fresh.newPage());
		await shopper.goto(link);
		await shopper.waitForURL(/\/account\/?$/, { timeout: 20_000 });
		await fresh.close();

		// The link is single-use: a second visit (fresh browser context, so signed out) is refused.
		const other = await browser.newContext();
		const again = await prepareShopperPage(await other.newPage());
		await again.goto(link);
		await expect(again.getByRole('alert')).toContainText(/invalid, expired, or already used/i, { timeout: 15_000 });
		await other.close();
	});

	test('magic link for an address with no account answers like any other (no existence leak) and sends nothing', async ({ apiProxyPage: page }) => {
		const stranger = `${uniq('nobody')}@example.net`;
		await page.goto('/sign-in');
		const status = await page.evaluate(async (e) => (await fetch('/v1/shop/auth/magic-link/request', { method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ email: e }) })).status, stranger);
		expect(status).toBe(200);
		await page.waitForTimeout(2_500);
		expect((await mock.mails()).filter((m) => m.envelopeTo.includes(stranger))).toHaveLength(0);
	});
});

test.describe.serial('#19 account: address book and order history', () => {
	let email = '';

	test('setup: a verified customer', async ({ apiProxyPage: page }) => {
		email = `${uniq('book')}@example.net`;
		await registerAndVerify(page, email, { first: 'Grace', last: 'Hopper' });
	});

	test('address book: add -> edit -> delete, each reflected by the API', async ({ apiProxyPage: page, api }) => {
		await signInWithPassword(page, email);
		await page.goto('/account/address-book');
		await expect(page.getByText(/no saved addresses yet/i)).toBeVisible({ timeout: 15_000 });

		// Add
		await page.getByRole('button', { name: /new address/i }).click();
		await page.waitForURL('**/account/address-book/add**');
		await fillAddress(page, { street: '1 Compiler Way', city: 'Reno', state: 'NV', zip: '89501' });
		await page.getByRole('button', { name: /^\s*save/i }).click();
		await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
		await expect(page.getByText('1 Compiler Way')).toBeVisible({ timeout: 15_000 });
		const rows = () => readRows<{ id: string; line1: string; city: string; province: string }>(api, `SELECT a.id, a.line1, a.city, a.province FROM address a JOIN customer c ON c.id = a.customer_id WHERE c.email = $1`, [email]);
		expect(await rows()).toMatchObject([{ line1: '1 Compiler Way', city: 'Reno', province: 'NV' }]);

		// Edit
		await page.getByRole('button', { name: /edit/i }).first().click();
		await page.waitForURL(/\/account\/address-book\/[0-9a-f-]{36}/);
		await page.locator('#streetLine1').fill('2 Debugger Drive');
		await page.getByRole('button', { name: /^\s*save/i }).click();
		await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
		await expect(page.getByText('2 Debugger Drive')).toBeVisible({ timeout: 15_000 });
		expect(await rows()).toMatchObject([{ line1: '2 Debugger Drive', city: 'Reno' }]);
		expect(await rows()).toHaveLength(1); // an edit updates in place, it never duplicates

		// The first address became the default one; a second does only when that is asked for, and then it alone (#709).
		const marks = () => readRows<{ line1: string; s: boolean; b: boolean }>(api, `SELECT a.line1, a.is_default_shipping AS s, a.is_default_billing AS b FROM address a JOIN customer c ON c.id = a.customer_id WHERE c.email = $1 ORDER BY a.line1`, [email]);
		expect(await marks()).toEqual([{ line1: '2 Debugger Drive', s: true, b: true }]);
		for (const [street, chosen] of [['3 Gift Street', false], ['4 New Home', true]] as const) {
			await page.goto('/account/address-book/add/');
			await fillAddress(page, { street, city: 'Reno', state: 'NV', zip: '89501' });
			const box = page.getByLabel('Use as my default shipping address');
			await expect(box).not.toBeChecked();
			if (chosen) await box.check();
			await page.getByRole('button', { name: /^\s*save/i }).click();
			await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
			await expect(page.getByText(street)).toBeVisible({ timeout: 15_000 });
		}
		expect(await marks()).toEqual([{ line1: '2 Debugger Drive', s: false, b: true }, { line1: '3 Gift Street', s: false, b: false }, { line1: '4 New Home', s: true, b: false }]);

		// Delete
		for (let left = 2; left >= 0; left--) {
			await page.getByRole('button', { name: /delete/i }).first().click();
			await expect.poll(async () => (await rows()).length).toBe(left);
		}
		await expect(page.getByText(/no saved addresses yet/i)).toBeVisible({ timeout: 15_000 });
		expect(await rows()).toHaveLength(0);
	});

	// Regression for #202. The postal lookup answers asynchronously; when its answer lands while the shopper is already
	// in #province, the form must not write the field (that moved the caret to the end, so the typed NV was appended to
	// the looked-up NV: "NVNV"). The lookup response is held until #province is focused, so the order is deterministic.
	test('address form: a postal lookup that answers while the shopper is in the state field does not double their entry', async ({ apiProxyPage: page }) => {
		await signInWithPassword(page, email);

		let arrived!: () => void;
		const lookupArrived = new Promise<void>((resolve) => { arrived = resolve; });
		let release!: () => void;
		const gate = new Promise<void>((resolve) => { release = resolve; });
		await page.route((url) => url.searchParams.has('qfunc'), async (route) => {
			if (route.request().postData()?.includes('89501')) {
				arrived();
				await gate;
			}
			await route.continue();
		});

		await page.goto('/account/address-book/add');
		await page.locator('#fullName').fill('Grace Hopper');
		await page.locator('#streetLine1').fill('1 Compiler Way');
		await page.locator('#postalCode').fill('89501');
		await page.locator('#city').focus(); // blurs the postal code: the lookup request goes out and is held
		await lookupArrived;

		await page.locator('#province').focus(); // the shopper is in the state field when the answer comes back
		const answered = page.waitForResponse((r) => r.url().includes('qfunc=') && r.request().postData()?.includes('89501') === true);
		release();
		await answered;
		await expect(page.locator('#city')).toHaveValue('Reno'); // the lookup was applied (to the field the shopper is not in)

		await page.locator('#province').pressSequentially('NV');
		await expect(page.locator('#province')).toHaveValue('NV');

		const submitted = page.waitForRequest((r) => r.method() === 'POST' && r.url().endsWith('/v1/shop/account/addresses'));
		await page.getByRole('button', { name: /^\s*save/i }).click();
		expect((await submitted).postDataJSON()).toMatchObject({ city: 'Reno', province: 'NV', postalCode: '89501' });
		await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
	});

	test('Edit and Delete keep the address of the API when the account frame loads its own copy last (#659)', async ({ apiProxyPage: page }) => {
		await signInWithPassword(page, email);
		await page.goto('/account/address-book/add/');
		await fillAddress(page, { street: '3 Race Road', city: 'Reno', state: 'NV', zip: '89501' });
		await page.getByRole('button', { name: /^\s*save/i }).click();
		await page.waitForURL(/\/account\/address-book\/?$/, { timeout: 20_000 });
		await expect(page.getByText('3 Race Road')).toBeVisible({ timeout: 15_000 }); // this page's own reads are over: only the next page's are held below

		// Both the page and the frame around it read the addresses. The frame first asks who is signed in: held until the page has asked, so the
		// first read is the page's. Then both answers are held until both have asked, and the page is answered first.
		const held: Array<() => void> = [];
		await page.route((url) => /\/v1\/shop\/auth\/me\/?$/.test(url.pathname), async (route) => {
			await expect.poll(() => held.length).toBeGreaterThan(0);
			await route.fallback();
		});
		await page.route((url) => /\/v1\/shop\/account\/addresses\/?$/.test(url.pathname), async (route) => {
			if (route.request().method() === 'GET' && held.length < 2) await new Promise<void>((done) => { held.push(done); });
			await route.fallback();
		});
		await page.goto('/account/address-book/');
		await expect.poll(() => held.length, { message: 'the page and the frame both ask' }).toBe(2);
		held[0]!();
		await expect(page.getByText('3 Race Road')).toBeVisible();
		const second = page.waitForResponse((r) => /\/v1\/shop\/account\/addresses\/?$/.test(new URL(r.url()).pathname));
		held[1]!();
		await second;
		await page.waitForTimeout(300); // the frame stores its copy after the answer; nothing on the page shows when

		// A delete the shop refuses says so and keeps the address.
		const deletes: string[] = [];
		await page.route((url) => /\/v1\/shop\/account\/addresses\/.+/.test(url.pathname), (route) => {
			if (route.request().method() !== 'DELETE') return route.fallback();
			deletes.push(new URL(route.request().url()).pathname);
			return route.fulfill({ status: 500, contentType: 'application/json', body: '{"message":"no"}' });
		});
		await page.getByRole('button', { name: /delete/i }).first().click();
		await expect.poll(() => deletes.length).toBe(1);
		expect(deletes[0]).toMatch(/\/addresses\/[0-9a-f-]{36}\/?$/);
		await expect(page.getByRole('alert').filter({ hasText: /could not delete/i })).toBeVisible();
		await expect(page.getByText('3 Race Road')).toBeVisible();

		await page.getByRole('button', { name: /edit/i }).first().click();
		await page.waitForURL(/\/account\/address-book\/[0-9a-f-]{36}/);
		await expect(page.locator('#streetLine1')).toHaveValue(/Race Road|Compiler Way/);
	});
});

test.describe('#19 order history and guest tracking', () => {
	test('a signed-in customer sees their paid order in the history and opens its detail', async ({ apiProxyPage: page, api }) => {
		const email = `${uniq('hist')}@example.net`;
		await registerAndVerify(page, email, { first: 'Edsger', last: 'Dijkstra' });
		const placed = await paidOrder({ email, items: [{ sku: SKU.mug, quantity: 2 }] }); // checkout email = the verified account email
		await signInWithPassword(page, email);
		await page.goto('/account/orders');
		const row = page.getByRole('link', { name: new RegExp(`Order #${placed.code}`) });
		await expect(row).toBeVisible({ timeout: 15_000 });
		// The total sits beside the link in the same order card, not inside the link; whole-dollar totals print without cents.
		await expect(row.locator('xpath=ancestor::*[contains(@class, "sm:p-6")][1]')).toContainText(`$${placed.grandTotal / 100}`);
		await row.click();
		await page.waitForURL(`**/account/orders/${placed.code}**`);
		await expect(page.getByText('E2E Mug').first()).toBeVisible({ timeout: 15_000 });
		await expect(page.getByText(/Qty: 2/)).toBeVisible();
		await expect(page.getByText(/^Paid with /)).toBeVisible(); // never the gateway's name or its state
		// The bare /orders/{code} link that order emails carry leads a signed-in customer to this very page.
		await page.goto(`/orders/${placed.code}`);
		await page.waitForURL(`**/account/orders/${placed.code}**`, { timeout: 20_000 });
		expect((await api.order(placed.code)).state).toBe('Paid');
	});

	test.describe('product photos', () => {
		// The service worker fetches pictures itself, past page.route: without it the photo below really reaches the page.
		test.use({ serviceWorkers: 'block' });
		test('their own orders show the product photo, and the loading bars are gone once the order is there (#654)', async ({ apiProxyPage: page }) => {
			await page.setViewportSize({ width: 390, height: 844 });
			const email = `${uniq('photo')}@example.net`;
			await registerAndVerify(page, email);
			const placed = await paidOrder({ email, items: [{ sku: SKU.mug, quantity: 1 }] });
			await signInWithPassword(page, email);
			// The test products have no photo: give the lines the stored path the API sends for one, and serve it where the shop keeps its pictures.
			const stored = 'e2e/2026-12/mug.webp';
			const photo = readFileSync('public/asset_placeholder.webp');
			await page.route(/\/v1\/shop\/account\/orders(\/|\?|$)/, async (route) => {
				const url = new URL(route.request().url());
				const response = await route.fetch({ url: `${API_URL}${url.pathname}${url.search}` });
				const body = (await response.text()).replaceAll('"image":null', `"image":"${stored}"`);
				await route.fulfill({ response, body });
			});
			await page.route((url) => url.pathname.includes('mug.webp'), (route) =>
				new URL(route.request().url()).pathname.startsWith('/assets/') ? route.fulfill({ contentType: 'image/webp', body: photo }) : route.fulfill({ status: 404 }));
			const shown = () => page.locator('main img[src*="mug.webp"]').evaluateAll((all) => all.map((i) => (i as HTMLImageElement).naturalWidth));

			await page.goto('/account/orders');
			await expect(page.getByRole('link', { name: new RegExp(`Order #${placed.code}`) })).toBeVisible({ timeout: 15_000 });
			await expect.poll(async () => (await shown()).some((w) => w > 0), { message: 'photo in the order list' }).toBe(true);

			await page.goto(`/account/orders/${placed.code}`);
			await expect(page.getByText(/Qty: 1/)).toBeVisible({ timeout: 15_000 });
			await expect.poll(async () => (await shown()).some((w) => w > 0), { message: 'photo on the order page' }).toBe(true);
			await expect(page.locator('main .animate-pulse')).toHaveCount(0);
		});
	});

	test('another customer cannot open that order from their own account', async ({ apiProxyPage: page }) => {
		const owner = `${uniq('own')}@example.net`;
		const intruder = `${uniq('intr')}@example.net`;
		const placed = await paidOrder({ email: owner, items: [{ sku: SKU.book, quantity: 1 }] });
		await registerAndVerify(page, intruder);
		await signInWithPassword(page, intruder);
		await page.goto(`/account/orders/${placed.code}`);
		await expect(page.getByText(/order not found/i)).toBeVisible({ timeout: 15_000 });
	});

	test('guest tracking needs the order number AND the checkout email; a wrong email learns nothing', async ({ apiProxyPage: page, api }) => {
		const email = `${uniq('track')}@example.net`;
		// A product with options: its variant has a name of its own, and the order line carries both.
		const sku = `E2E-TRACK-${uniq('v')}`;
		const { id } = await api.post<{ id: string }>('/products', { name: 'E2E Camp Shirt', slug: sku.toLowerCase(), status: 'active' });
		await api.post(`/products/${id}/variants`, { sku, name: 'Medium - Cloud white', price: 2500, onHand: 5 });
		const placed = await paidOrder({ email, items: [{ sku, quantity: 1 }] });
		await api.post(`/orders/${placed.code}/fulfillments`, { lines: [{ orderLineId: ((await api.order(placed.code)).lines[0] as { id: string }).id, quantity: 1 }], trackingCode: 'TRACK-E2E-1', carrier: 'UPS', notifyCustomer: false });

		await page.goto('/track-order');
		await page.waitForLoadState('networkidle');
		const track = async (code: string, who: string) => {
			await expect(async () => {
				await page.locator('#orderCode').fill(code);
				await page.locator('#email').fill(who);
				await expect(page.locator('#email')).toHaveValue(who, { timeout: 1_000 });
			}).toPass({ timeout: 15_000 });
			await page.getByRole('button', { name: /^track order$/i }).click();
		};

		// Wrong email: the same "not found" as a made-up order, nothing about the order is revealed.
		await track(placed.code, `wrong-${email}`);
		await expect(page.getByText(/unable to track order/i)).toBeVisible({ timeout: 15_000 });
		await expect(page.getByText(`Order #${placed.code}`)).toHaveCount(0);

		// Right email (case-insensitive): status, the line by product and variant (#657), and the tracking number.
		await track(placed.code, email.toUpperCase());
		await expect(page.getByText(`Order #${placed.code}`)).toBeVisible({ timeout: 15_000 });
		await expect(page.getByRole('heading', { name: 'E2E Camp Shirt · Medium · Cloud white' })).toBeVisible();
		await expect(page.getByText(/CK-E2E-1/).first()).toBeVisible(); // the tracking number is shown masked to its tail
	});
});

async function fillAddress(page: import('@playwright/test').Page, a: { street: string; city: string; state: string; zip: string }) {
	await expect(async () => {
		await page.locator('#fullName').fill('Grace Hopper');
		await page.locator('#streetLine1').fill(a.street);
		await page.locator('#postalCode').fill(a.zip);
		await page.locator('#city').fill(a.city);
		await page.locator('#province').fill(a.state);
		await page.keyboard.press('Tab');
		await page.waitForTimeout(500);
		await expect(page.locator('#streetLine1')).toHaveValue(a.street, { timeout: 1_000 });
		await expect(page.locator('#city')).toHaveValue(a.city, { timeout: 1_000 });
	}).toPass({ timeout: 20_000 });
}
