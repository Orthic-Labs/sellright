import type { Page } from '@playwright/test';
import { test, expect } from './fixtures';
import { CATALOG_DIR, SHOP_API_URL, STORE_URL } from './support/env.mjs';
import { clientIp } from './support/api';
import { apiLog, STOCK_PATTERNS } from './support/api-log';
import { addToCart, fillShipping, goToCheckout, placeOrderButton } from './support/flows';
import { createStockProduct, currentGeneration, setOnHand, waitForNewGeneration, waitForPublishedProduct } from './support/stock';
import { brand } from './support/parity-brands';
import { readFileSync, renameSync, existsSync, rmSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

/**
 * STOCK PARITY SUITE (plan A9) — base brand. Observes API-SIDE requests through the API tap (browser calls, the
 * storefront server's own SSR/JSON-LD calls) and never trusts rendered state alone. Each scenario fails if any cache,
 * TTL, debounce or session guard sits between the shopper and live stock (CLAUDE.md "Stock Architecture (LOCKED)").
 *
 * Needs E2E_API_TAP=1 (support/run-parity.sh sets it). Without the tap every test here is SKIPPED — a skip is reported
 * as missing coverage, never as a pass.
 *
 * NEVER RUN when this file was written: selectors and timings follow existing specs (checkout-flow.spec.ts,
 * support/flows.ts) and the source, but the first run may need adjustment. A failure of a scenario that states a
 * locked rule is a FINDING to report, not a test defect to weaken away (see the A8 open questions in the plan).
 *
 * Implemented here: 1 (same-document + reload), 2, 3a/3b/3c, 4, 5, 6, 8, 10c, 11 (dynamic), 12, 13 (base), 15, 15b (q-loader + probe-form action headers), 17 (dynamic). Static scenarios 9 (publisher
 * source), 10a/b/d, 12 (static), 14, 17 (structural) live in unit suites that run with `pnpm test`:
 *   engine/internal/manifest, packages/storefront/src/services/stock-guards.test.ts.
 * NOT implemented (blocked): 7 (needs an option-group product seed), 16 and 18 (owner decision O1, Rotten product route).
 */
test.skip(!apiLog.enabled, 'stock parity observes API-side requests: needs E2E_API_TAP=1 (api tap). Did not run: missing coverage, not a pass');

const stockCalls = (mark: number) => apiLog.since(mark, STOCK_PATTERNS.productStock, { origin: 'browser' });

// ── page-state helpers ───────────────────────────────────────────────────────────────────────────────────────────
/** Mirrors support/flows.ts addToCart's reading of the PDP: an enabled "Add to cart", or the "Select options" route
 *  through an enabled priced variant button (single-variant products). A disabled shell is not purchasable. */
async function purchasable(page: Page): Promise<boolean> {
	const add = page.getByRole('button', { name: /^add to cart$/i });
	if ((await add.count()) > 0 && (await add.first().isEnabled())) return true;
	const select = await page.getByRole('button', { name: /select options/i }).isVisible().catch(() => false);
	return select && (await page.locator('button:not([disabled])').filter({ hasText: '$' }).count()) > 0;
}
/** Press whatever "Add to cart" the page offers right now; a page that offers none is as good as a refusal. */
async function tryToAdd(page: Page) {
	const add = page.locator('button:not([disabled])').filter({ hasText: /^\s*add to cart\s*$/i, visible: true }).first();
	if ((await add.count()) > 0) await add.click({ timeout: 2_000 }).catch(() => undefined);
}
/** Requests that put something in a cart. */
const cartWrites = async (mark: number) => (await apiLog.since(mark, /^\/v1\/shop\/cart(\/[^/]+\/lines)?(\?|$)/, { origin: 'browser' })).filter((c) => c.method !== 'GET');
const expectPurchasable = (page: Page) => expect.poll(() => purchasable(page), { timeout: 20_000 }).toBe(true);
const expectNotPurchasable = async (page: Page) => {
	await expect.poll(() => purchasable(page), { timeout: 20_000 }).toBe(false);
	await expect(page.locator('body')).toContainText(/sold out|out of stock/i);
};

const markDocument = (page: Page, id: string) => page.evaluate((v) => { (window as unknown as { __parityDoc?: string }).__parityDoc = v; }, id);
const sameDocument = (page: Page) => page.evaluate(() => (window as unknown as { __parityDoc?: string }).__parityDoc);

/** SPA navigation (no document load) to the shop via the header link. */
async function spaToShop(page: Page) {
	await page.locator('a[href^="/shop"]').first().click();
	await page.waitForURL(/\/shop\/?$/);
	// The address changes before the page does: only the shop's own control says it is there, or a quick Back never left the product.
	await expect(page.locator('main input[type="checkbox"]').first()).toBeAttached();
	await page.waitForLoadState('networkidle');
}
/** Back to the product inside the document: the shop's tiles load a page (#820), the router still answers the browser's Back. */
async function spaBackToProduct(page: Page, slug: string) {
	await page.goBack();
	await expect.poll(() => new URL(page.url()).pathname).toMatch(new RegExp(`/products/${slug}/?$`));
	await expect(page.locator('main h1')).toBeVisible();
}

// ── 1. same-document revisit with a change in between ─────────────────────────────────────────────────────────────
test.describe('1. PDP revisit with stock changed in between', () => {
	test('1a same document: SPA away and back (no reload) issues a NEW live stock call and follows the change, both directions', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'rev', 5);
		await page.goto(brand.pdpPath(p.slug));
		await page.waitForLoadState('networkidle');
		await expectPurchasable(page);
		await markDocument(page, 'doc-1');

		for (const [onHand, soldOut] of [[0, true], [5, false]] as const) {
			await spaToShop(page);
			await setOnHand(api, p.sku, onHand);
			const mark = apiLog.mark();
			await spaBackToProduct(page, p.slug);
			await page.waitForLoadState('networkidle');
			expect(await sameDocument(page), 'must still be the first document (no reload happened)').toBe('doc-1');
			await expect.poll(async () => (await stockCalls(mark)).length, { message: `revisit with onHand=${onHand} must issue its own live stock call` }).toBeGreaterThanOrEqual(1);
			if (soldOut) await expectNotPurchasable(page); else await expectPurchasable(page);
		}
	});

	test('1b reload: each full load issues its own live stock call and follows the change, both directions', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'reload', 5);
		for (const [onHand, soldOut] of [[5, false], [0, true], [5, false], [0, true]] as const) {
			await setOnHand(api, p.sku, onHand);
			const mark = apiLog.mark();
			await page.goto(brand.pdpPath(p.slug));
			await page.waitForLoadState('networkidle');
			await expect.poll(async () => (await stockCalls(mark)).length).toBeGreaterThanOrEqual(1);
			if (soldOut) await expectNotPurchasable(page); else await expectPurchasable(page);
		}
	});
});

// ── 2. repeated shop toggles ──────────────────────────────────────────────────────────────────────────────────────
test('2. repeated "in stock only" toggles each issue their own live catalog call and the list follows (stock changed between)', async ({ apiProxyPage: page, api }) => {
	const p = await createStockProduct(api, 'toggle', 5);
	// The shop document is built from the published manifest (layer 1), and the toggle's live read only overrides
	// products the manifest lists: wait for the publication that carries the new product before loading the shop.
	await waitForPublishedProduct(p.slug, true);
	await page.goto(brand.shopPath);
	await page.waitForLoadState('networkidle');
	const toggle = page.locator('input[type="checkbox"]').first();
	const card = page.locator(`a[href*="${p.slug}"]`);
	await expect(card.first()).toBeVisible();

	// [action, stock BEFORE the toggle, card expected visible after it]. "in stock only" starts ON.
	const steps = [
		{ to: 'off' as const, onHand: 5, visible: true },
		{ to: 'on' as const, onHand: 0, visible: false },
		{ to: 'off' as const, onHand: 5, visible: true },
		{ to: 'on' as const, onHand: 5, visible: true },
	];
	let total = 0;
	for (const [i, s] of steps.entries()) {
		await setOnHand(api, p.sku, s.onHand);
		const mark = apiLog.mark();
		if (s.to === 'off') await toggle.uncheck({ force: true }); else await toggle.check({ force: true });
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.shopCatalog, { origin: 'browser' })).length, { message: `toggle ${i + 1} must issue its own call` }).toBeGreaterThanOrEqual(1);
		total += (await apiLog.since(mark, STOCK_PATTERNS.shopCatalog, { origin: 'browser' })).length;
		await expect(card, `toggle ${i + 1} (${s.to}, onHand ${s.onHand})`).toHaveCount(s.visible ? 1 : 0);
	}
	expect(total).toBeGreaterThanOrEqual(steps.length);
});

// ── 3. cart open, checkout entry, pre-submit ──────────────────────────────────────────────────────────────────────
test.describe('3. cart and checkout stock checks', () => {
	const cartButton = (page: Page) => page.getByRole('button', { name: /\d+ items? in cart/i });
	const droppedNotice = /no longer available|out of stock|sold out|unavailable|removed/i;
	// The open drawer is a full-screen overlay (fixed inset-0) that covers the header cart button, so a shopper closes it
	// through its own "Close cart" backdrop; clicking the header button while it is open never reaches the button.
	const closeCart = async (page: Page) => {
		await page.getByRole('button', { name: /^close cart$/i }).click();
		await expect(page.getByRole('dialog', { name: /shopping cart/i })).toHaveCount(0);
	};

	test('3a cart open: every open issues its own live read and shows the change; sequential opens never coalesce', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'cart', 5);
		await addToCart(page, p.slug); // the drawer is open after adding

		await closeCart(page);
		let mark = apiLog.mark();
		await cartButton(page).click(); // open #1
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { origin: 'browser' })).length).toBeGreaterThanOrEqual(1);

		await closeCart(page);
		await setOnHand(api, p.sku, 0);
		mark = apiLog.mark();
		await cartButton(page).click(); // open #2: a NEW call, not a reuse of #1
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { origin: 'browser' })).length).toBeGreaterThanOrEqual(1);
		await expect.poll(async () =>
			(await page.getByRole('button', { name: /remove item/i }).count()) === 0 || droppedNotice.test(await page.locator('body').innerText()),
		{ message: 'the cart must show the sold-out line as unavailable/removed' }).toBe(true);
	});

	test('3b checkout entry: every entry (SPA click and full load) issues its own live cart read', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'entry', 5);
		await addToCart(page, p.slug);
		let mark = apiLog.mark();
		await goToCheckout(page);
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { origin: 'browser' })).length, { message: 'entry via the cart button' }).toBeGreaterThanOrEqual(1);

		await setOnHand(api, p.sku, 0);
		mark = apiLog.mark();
		await page.goto(brand.checkoutPath);
		await page.waitForLoadState('networkidle');
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { origin: 'browser' })).length, { message: 'second entry after the stock changed' }).toBeGreaterThanOrEqual(1);
		await expect.poll(async () => droppedNotice.test(await page.locator('body').innerText()) || (await placeOrderButton(page).count()) === 0 || !(await placeOrderButton(page).isEnabled().catch(() => true))).toBe(true);
	});

	// A guard that remembers an earlier checkout entry (session storage, a server-side memo) passes 3b's reload but not this:
	// back to the shop inside the same document, then into checkout again from the drawer, which loads the checkout document
	// (#427). The drawer is opened and settled first, so its own cart-open read is outside the isolated window and the only
	// read that can satisfy the assertion after the mark is the checkout-entry read.
	test('3b-ii checkout entered again from the drawer: the second entry issues its own live cart read and shows the change', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'entry2', 5);
		await addToCart(page, p.slug);
		await goToCheckout(page); // entry 1
		// Place Order is aria-disabled here (shipping/customer fields are empty), so it says nothing about stock. The proof is
		// the line itself: this product's own row in the order summary is present and not marked out of stock now ...
		// the cart line is an <li> carrying the product name ("Parity <tag>", unique per test); the name link is not always rendered
		const line = page.locator('li').filter({ hasText: `Parity ${p.slug.replace(/^par-/, '')}` });
		await expect(line, 'entry 1: the product line is in the order summary').toHaveCount(1);
		await expect(line.getByText(/out of stock/i), 'entry 1: the line is available').toHaveCount(0);

		await spaToShop(page); // leave checkout without a document load
		await cartButton(page).click();
		await expect(page.getByRole('dialog', { name: /shopping cart/i })).toBeVisible();
		await page.waitForLoadState('networkidle');
		await setOnHand(api, p.sku, 0); // the drawer still shows the unit; only a live read can see it gone
		const mark = apiLog.mark();
		await page.getByRole('button', { name: /^checkout$/i }).click(); // entry 2
		await page.waitForURL('**/checkout/**');
		await page.waitForLoadState('networkidle');

		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { origin: 'browser' })).length, { message: 'the second entry must issue a NEW live cart read after the mark' }).toBeGreaterThanOrEqual(1);
		// ... and after the second entry it is gone or shows its own "Out of stock": only a fresh live read can cause either.
		await expect.poll(async () => (await line.count()) === 0 || (await line.getByText(/out of stock/i).count()) > 0, { message: `the line for ${p.sku} must be removed or marked out of stock after the second entry` }).toBe(true);
	});

	test('3c-i submit with stock gone is refused by the pre-submit live read: no order POST, the UI says so', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'submit', 1);
		await addToCart(page, p.slug);
		await goToCheckout(page);
		await fillShipping(page, `${p.slug}@e2e.example.net`);
		await setOnHand(api, p.sku, 0); // the last unit sold elsewhere after the shopper reached PLACE ORDER
		const mark = apiLog.mark();
		await placeOrderButton(page).click();
		await expect.poll(async () => (await apiLog.since(mark, STOCK_PATTERNS.cartRead, { method: 'GET', origin: 'browser' })).length, { message: 'PLACE ORDER must start with a live cart read' }).toBeGreaterThanOrEqual(1);
		await expect(page.locator('body')).toContainText(droppedNotice);
		await expect(page).not.toHaveURL(/confirmation/);
		expect(await apiLog.since(mark, STOCK_PATTERNS.checkout, { method: 'POST' }), 'the pre-submit read found the line unavailable: no order may be created').toEqual([]);
	});

	// Server backstop: the stock vanishes AFTER the pre-submit read answered (held open and zeroed in the route), so the
	// order POST is sent and the server's 409 OUT_OF_STOCK still refuses the sale.
	// The held read is fetched from the API itself (the page's /v1 calls are proxied there by apiProxyPage; a plain
	// route.fetch() would ask the storefront origin and get a 404, which the pre-submit check rightly refuses).
	test('3c-ii stock sold between the pre-submit read and the order POST: the server refuses with 409, no order, the UI says so', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'race', 1);
		await addToCart(page, p.slug);
		await goToCheckout(page);
		await fillShipping(page, `${p.slug}@e2e.example.net`);
		await page.waitForLoadState('networkidle');
		let armed = true;
		await page.route((url) => STOCK_PATTERNS.cartRead.test(url.pathname), async (route) => {
			if (!armed || route.request().method() !== 'GET') return route.fallback();
			armed = false;
			const asked = new URL(route.request().url());
			const live = await route.fetch({ url: SHOP_API_URL + asked.pathname + asked.search, headers: { ...route.request().headers(), 'x-real-ip': clientIp(), 'x-e2e-origin': 'browser' } }); // the pre-submit read sees the unit in stock ...
			await setOnHand(api, p.sku, 0); // ... and it sells right after
			await route.fulfill({ response: live });
		});
		const response = page.waitForResponse((r) => r.url().includes('/v1/shop/checkout') && r.request().method() === 'POST');
		await placeOrderButton(page).click();
		expect((await response).status(), 'POST /v1/shop/checkout must refuse an out-of-stock line').toBe(409);
		await expect(page.locator('body')).toContainText(droppedNotice);
		await expect(page).not.toHaveURL(/confirmation/);
	});

	test('3c-iii a live cart read is issued BEFORE the order-creating POST (locked rule, layer 4)', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'presub', 3);
		await addToCart(page, p.slug);
		await goToCheckout(page);
		await fillShipping(page, `${p.slug}@e2e.example.net`);
		await page.waitForLoadState('networkidle');
		const mark = apiLog.mark();
		const response = page.waitForResponse((r) => r.url().includes('/v1/shop/checkout') && r.request().method() === 'POST');
		await placeOrderButton(page).click();
		await response;
		const calls = await apiLog.since(mark);
		const post = calls.find((c) => c.method === 'POST' && STOCK_PATTERNS.checkout.test(c.path));
		expect(post, 'the order POST must be in the log').toBeTruthy();
		expect(calls.some((c) => c.method === 'GET' && STOCK_PATTERNS.cartRead.test(c.path) && c.startedAt < post!.startedAt), 'a live cart read must start before the order POST').toBe(true);
	});
});

// ── 4. no persistent browser state for stock ──────────────────────────────────────────────────────────────────────
test('4. no stock in sessionStorage/localStorage after a PDP visit; reload with and without storage both issue the live call', async ({ apiProxyPage: page, api }) => {
	const p = await createStockProduct(api, 'store', 5);
	let mark = apiLog.mark();
	await page.goto(brand.pdpPath(p.slug));
	await page.waitForLoadState('networkidle');
	await expectPurchasable(page);
	await expect.poll(async () => (await stockCalls(mark)).length).toBeGreaterThanOrEqual(1);

	const dump = await page.evaluate(() => ({ session: Object.entries(sessionStorage), local: Object.entries(localStorage) }));
	for (const [key] of [...dump.session, ...dump.local]) expect(key, 'no storage key may name stock').not.toMatch(/stock|inventory|availab/i);
	expect(JSON.stringify(dump), 'no storage value may carry a stock level').not.toMatch(/stockLevel|inStock|availableQuantity/);

	mark = apiLog.mark();
	await page.reload();
	await page.waitForLoadState('networkidle');
	await expect.poll(async () => (await stockCalls(mark)).length, { message: 'reload with storage intact' }).toBeGreaterThanOrEqual(1);

	await page.evaluate(() => { sessionStorage.clear(); localStorage.clear(); });
	mark = apiLog.mark();
	await page.reload();
	await page.waitForLoadState('networkidle');
	await expect.poll(async () => (await stockCalls(mark)).length, { message: 'reload after clearing storage' }).toBeGreaterThanOrEqual(1);
});

// ── 5. PDP shell ──────────────────────────────────────────────────────────────────────────────────────────────────
test.describe('5. PDP shell', () => {
	// #382: the document paints the published product-level fact, so an in-stock product does not open as "Sold Out" and a sold-out
	// one does. It carries no quantity, and nothing can be added from it: the click takes the live read first (5b, 8).
	test('5a the document (JavaScript disabled) paints the published fact, never a quantity', async ({ browser, api }) => {
		const inStock = await createStockProduct(api, 'shell', 5);
		const soldOut = await createStockProduct(api, 'shellout', 5);
		await setOnHand(api, soldOut.sku, 0);
		await waitForPublishedProduct(soldOut.slug, false);
		const context = await browser.newContext({ javaScriptEnabled: false });
		try {
			const page = await context.newPage();
			await page.goto(`${STORE_URL}${brand.pdpPath(soldOut.slug)}`);
			await expect(page.locator('h1').first()).toBeVisible();
			expect(await purchasable(page)).toBe(false);
			await page.goto(`${STORE_URL}${brand.pdpPath(inStock.slug)}`);
			await expect(page.locator('h1').first()).toBeVisible();
			await expect(page.getByText(/sold out|out of stock/i)).toHaveCount(0);
			expect(await page.content(), 'no stock quantity in the document').not.toMatch(/"(onHand|available|allocated|stockLevel)"\s*:\s*"?[1-9]/);
		} finally {
			await context.close();
		}
	});

	test('5b while the live stock request is pending the page paints but a click adds nothing; the answer then lets it through', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'gate', 5);
		let release!: () => void;
		const gate = new Promise<void>((resolve) => { release = resolve; });
		// Registered after the proxy, so it runs first and hands the request on (fallback) once the test releases it.
		await page.route((url) => STOCK_PATTERNS.productStock.test(url.pathname), async (route) => { await gate; await route.fallback(); });
		const mark = apiLog.mark();
		await page.goto(brand.pdpPath(p.slug), { waitUntil: 'domcontentloaded' });
		await expect(page.locator('h1').first()).toBeVisible();
		await tryToAdd(page);
		await page.waitForTimeout(1_500);
		expect(await cartWrites(mark), 'while the stock call is held nothing may be added').toEqual([]);
		release();
		await expect.poll(async () => { if ((await cartWrites(mark)).length === 0) await tryToAdd(page); return (await cartWrites(mark)).length; }, { timeout: 20_000 }).toBeGreaterThanOrEqual(1);
	});
});

// ── 6. server-side requests (JSON-LD) ─────────────────────────────────────────────────────────────────────────────
test('6. every PDP document request issues its own JSON-LD call and availability follows stock — same server process, no restart', async ({ api, request }) => {
	const p = await createStockProduct(api, 'jsonld', 5);
	const availability = (html: string) => /"availability"\s*:\s*"[^"]*\/(InStock|OutOfStock|PreOrder|LimitedAvailability|SoldOut|Discontinued|BackOrder|InStoreOnly|OnlineOnly|PreSale)"/.exec(html)?.[1];
	const mark = apiLog.mark();
	let requests = 0;
	for (const [onHand, expected] of [[5, 'InStock'], [0, 'OutOfStock'], [5, 'InStock'], [0, 'OutOfStock']] as const) {
		await setOnHand(api, p.sku, onHand);
		const res = await request.get(brand.pdpPath(p.slug));
		requests++;
		expect(res.status()).toBe(200);
		expect(availability(await res.text()), `JSON-LD availability after onHand=${onHand}`).toBe(expected);
	}
	const calls = await apiLog.since(mark, STOCK_PATTERNS.jsonLd, { origin: 'server' });
	expect(calls.length, 'each document request must issue its own server-side JSON-LD call').toBeGreaterThanOrEqual(requests);
});

// ── 8. fail closed ────────────────────────────────────────────────────────────────────────────────────────────────
test.describe('8. fail closed: with a broken live stock answer nothing can be added to the cart', () => {
	const modes: Array<{ name: string; handle: (route: import('@playwright/test').Route, path: string) => Promise<void> }> = [
		{ name: '500', handle: (r) => r.fulfill({ status: 500, contentType: 'application/json', body: '{"error":{"code":"BOOM"}}' }) },
		{ name: 'timeout / aborted', handle: (r) => r.abort('timedout') },
		{ name: 'empty body', handle: (r) => r.fulfill({ status: 200, contentType: 'application/json', body: '' }) },
		{
			name: 'variant omitted',
			handle: async (r, path) => {
				const live = await fetch(SHOP_API_URL + path, { headers: { 'x-real-ip': clientIp() } });
				const body = (await live.json()) as { variants?: unknown[] };
				await r.fulfill({ status: 200, contentType: 'application/json', body: JSON.stringify({ ...body, variants: [] }) });
			},
		},
	];
	for (const mode of modes) {
		test(`8 ${mode.name}`, async ({ apiProxyPage: page, api }) => {
			const p = await createStockProduct(api, 'closed', 5); // truly in stock and painted so: only a fail-open bug lets it through
			await page.route((url) => STOCK_PATTERNS.productStock.test(url.pathname), (route) => {
				const u = new URL(route.request().url());
				return mode.handle(route, u.pathname + u.search);
			});
			const mark = apiLog.mark();
			await page.goto(brand.pdpPath(p.slug));
			await page.waitForLoadState('networkidle');
			await tryToAdd(page);
			await page.waitForTimeout(1_500); // let the read the click takes fail too
			expect(await cartWrites(mark), `stock answer "${mode.name}": nothing may be added`).toEqual([]);
			await expect(page.getByRole('button', { name: /items in cart/ })).toHaveText(/^\s*0?\s*$/);
		});
	}
});

// ── 10c. burst: the final manifest equals the final database state (needs the real publisher) ─────────────────────
test('10c after a burst of real stock changes the published manifest equals the final database state', async ({ api }) => {
	test.skip(!CATALOG_DIR, 'needs E2E_CATALOG_DIR (the real publisher): did not run, missing coverage');
	const p = await createStockProduct(api, 'burst', 5);
	for (const onHand of [0, 3, 0, 4, 0, 2, 0]) await setOnHand(api, p.sku, onHand); // final state: sold out
	const live = await api.stock(p.sku);
	expect(live.available).toBe(0);

	const inStockInManifest = (): boolean | undefined => {
		const gen = currentGeneration();
		if (!gen) return undefined;
		const catalog = JSON.parse(readFileSync(join(gen.dir, 'shop-catalog.json'), 'utf8')) as { products: Array<{ slug: string; inStock?: boolean }> };
		return catalog.products.find((x) => x.slug === p.slug)?.inStock;
	};
	await expect.poll(inStockInManifest, { timeout: 30_000, message: 'intermediate generations may be skipped; the last one must show the final state' }).toBe(false);
	await new Promise((r) => setTimeout(r, 2_000));
	expect(inStockInManifest(), 'and it must stay there (no late trailing generation reverts it)').toBe(false);
});

// ── 12. no focus / visibility refresh ─────────────────────────────────────────────────────────────────────────────
test('12. visibilitychange and focus trigger no stock request (PDP and shop)', async ({ apiProxyPage: page, api }) => {
	const p = await createStockProduct(api, 'focus', 5);
	for (const path of [brand.pdpPath(p.slug), brand.shopPath]) {
		await page.goto(path);
		await page.waitForLoadState('networkidle');
		const mark = apiLog.mark();
		await page.evaluate(() => {
			document.dispatchEvent(new Event('visibilitychange'));
			window.dispatchEvent(new Event('focus'));
			window.dispatchEvent(new Event('pageshow'));
		});
		await page.waitForTimeout(1_500);
		const calls = await apiLog.since(mark, undefined, { origin: 'browser' });
		expect(calls.filter((c) => STOCK_PATTERNS.productStock.test(c.path) || STOCK_PATTERNS.shopCatalog.test(c.path) || STOCK_PATTERNS.cartRead.test(c.path)), `${path}: no stock request may follow these events`).toEqual([]);
	}
});

// ── 12b. the browser's Back shows a kept page again (#834) ─────────────────────────────────────────────────────
test('12b. a shop page restored by the browser (persisted pageshow) shows the stock of now, not of when it was left', async ({ apiProxyPage: page, api }) => {
	const p = await createStockProduct(api, 'restored', 5);
	await page.goto(brand.shopPath);
	await expect(shopCard(page, p.slug).first()).toBeVisible();
	await page.waitForLoadState('networkidle');
	await setOnHand(api, p.sku, 0); // sold out while the shopper looks at a product
	await page.waitForTimeout(1_000);
	await expect(shopCard(page, p.slug).first(), 'the kept page still shows the product as in stock').toBeVisible();
	await page.evaluate(() => window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })));
	await expect(shopCard(page, p.slug), 'in stock only: a sold-out product leaves the list').toHaveCount(0);
});

// ── 13. PDP trigger (base) ────────────────────────────────────────────────────────────────────────────────────────
test('13. base PDP: the live stock request is issued by the browser on its own (idle trigger), never by a user action', async ({ apiProxyPage: page, api }) => {
	const p = await createStockProduct(api, 'trigger', 5);
	const mark = apiLog.mark();
	await page.goto(brand.pdpPath(p.slug));
	// No click, no scroll, no keypress: the request must still arrive (qidle).
	await expect.poll(async () => (await stockCalls(mark)).length, { timeout: 20_000 }).toBeGreaterThanOrEqual(1);
	expect(brand.pdpTrigger).toBe('qidle'); // the brand's declared trigger; other brands: A8 / owner decision O3
});

// ── 11 + 17. every shop document lists LIVE stock (ADR-0001 DP-6, #425): the published files never decide what is in stock ─
const shopListingCalls = (mark: number) => apiLog.since(mark, STOCK_PATTERNS.shopCatalog);
const shopCard = (page: Page, slug: string) => page.locator(`a[href*="${slug}"]`);

/** The storefront server's own live listing reads while it rendered: exactly what decides which products are shown. */
const serverListingCalls = async (mark: number) => (await shopListingCalls(mark)).filter((c) => c.origin === 'server');

test.describe('17. shop document reloads through one server process, publications in between', () => {
	test.skip(!CATALOG_DIR, 'needs E2E_CATALOG_DIR (the real publisher): did not run, missing coverage');

	test('17 every document load makes its own live listing read and shows the stock of that moment, before and after a publication', async ({ page, api }) => {
		const a = await createStockProduct(api, 'shopa', 5);
		const b = await createStockProduct(api, 'shopb', 5);
		let generation = currentGeneration()?.name ?? null;
		const steps = [
			{ sku: a.sku, onHand: 0, expect: [[a.slug, false], [b.slug, true]] },
			{ sku: a.sku, onHand: 4, expect: [[a.slug, true], [b.slug, true]] },
			{ sku: b.sku, onHand: 0, expect: [[a.slug, true], [b.slug, false]] },
			{ sku: b.sku, onHand: 3, expect: [[a.slug, true], [b.slug, true]] },
		] as const;
		for (const [i, step] of steps.entries()) {
			await setOnHand(api, step.sku, step.onHand);
			for (const load of ['at once', 'after the publication'] as const) {
				if (load === 'after the publication') {
					await waitForNewGeneration(generation);
					await new Promise((r) => setTimeout(r, 1_000)); // no trailing generation may land in the next step
					generation = currentGeneration()!.name;
				}
				const mark = Date.now();
				await page.goto(brand.shopPath);
				await page.waitForLoadState('networkidle');
				for (const [slug, visible] of step.expect) {
					await expect(shopCard(page, slug), `step ${i + 1} ${load}: ${slug} must ${visible ? 'be listed' : 'be hidden by "in stock only"'}`).toHaveCount(visible ? 1 : 0);
				}
				expect((await serverListingCalls(mark)).length, `step ${i + 1} ${load}: the document must read the live listing itself (no memo, no published file)`).toBeGreaterThanOrEqual(1);
			}
		}
	});
});

test.describe.serial('11. the shop lists live stock whatever state the published snapshot is in', () => {
	test.skip(!CATALOG_DIR, 'needs E2E_CATALOG_DIR (the real publisher): did not run, missing coverage');

	/** Run `body` with the current generation's marker replaced; always restore it. */
	async function withMarker(mutate: (marker: Record<string, unknown>) => Record<string, unknown>, body: () => Promise<void>) {
		const gen = currentGeneration()!;
		const file = join(gen.dir, 'marker.json');
		const original = readFileSync(file, 'utf8');
		writeFileSync(file, JSON.stringify(mutate(JSON.parse(original))));
		try { await body(); } finally { writeFileSync(file, original); }
	}
	/** Wait until the published manifest shows `slug` with `inStock`, so no publication is still in flight when a marker is edited. */
	async function waitForManifest(slug: string, inStock: boolean) {
		await expect.poll(() => {
			const gen = currentGeneration();
			if (!gen) return undefined;
			const catalog = JSON.parse(readFileSync(join(gen.dir, 'shop-catalog.json'), 'utf8')) as { products: Array<{ slug: string; inStock?: boolean }> };
			return catalog.products.find((x) => x.slug === slug)?.inStock;
		}, { timeout: 30_000, message: `manifest must show ${slug} inStock=${inStock}` }).toBe(inStock);
		await new Promise((r) => setTimeout(r, 1_000)); // no trailing generation may land mid-test
	}
	async function loadShop(page: Page) {
		const mark = Date.now();
		await page.goto(brand.shopPath);
		await page.waitForLoadState('networkidle');
		return { mark, calls: await serverListingCalls(mark) };
	}

	test('11a an old but intact generation does not stand in for live stock', async ({ page, api }) => {
		const p = await createStockProduct(api, 'old', 5);
		await waitForManifest(p.slug, true);
		await withMarker((m) => ({ ...m, generatedAt: new Date(Date.now() - 6 * 3_600_000).toISOString() }), async () => {
			const { calls } = await loadShop(page);
			expect(calls.length).toBeGreaterThanOrEqual(1);
			await expect(shopCard(page, p.slug)).toHaveCount(1);
		});
	});

	test('11b a foreign tenant marker changes nothing: stock stays live', async ({ page, api }) => {
		const p = await createStockProduct(api, 'foreign', 5);
		await setOnHand(api, p.sku, 0);
		await waitForManifest(p.slug, false);
		await withMarker((m) => ({ ...m, storeSlug: 'another-tenant' }), async () => {
			const { calls } = await loadShop(page);
			expect(calls.length, 'the listing is read live').toBeGreaterThanOrEqual(1);
			await expect(shopCard(page, p.slug), 'live listing: the sold-out product is hidden by "in stock only"').toHaveCount(0);
		});
	});

	test('11c an unsupported marker format or a bad generation name changes nothing either', async ({ page, api }) => {
		const p = await createStockProduct(api, 'badmark', 5);
		await waitForManifest(p.slug, true);
		for (const mutate of [(m: Record<string, unknown>) => ({ ...m, format: 3 }), (m: Record<string, unknown>) => ({ ...m, generation: '00000000-0000-0000-0000-000000000000' })]) {
			await withMarker(mutate, async () => {
				const { calls } = await loadShop(page);
				expect(calls.length).toBeGreaterThanOrEqual(1);
				await expect(shopCard(page, p.slug)).toHaveCount(1); // live stock says 5
			});
		}
	});

	test('11d with no current pointer the shop is still live and never serves an empty or fail-open list', async ({ page, api }) => {
		const p = await createStockProduct(api, 'nocurrent', 5);
		await waitForManifest(p.slug, true);
		const current = join(CATALOG_DIR!, 'current');
		const parked = join(CATALOG_DIR!, 'current.parked');
		renameSync(current, parked);
		try {
			const { calls } = await loadShop(page);
			expect(calls.length).toBeGreaterThanOrEqual(1);
			await expect(shopCard(page, p.slug)).toHaveCount(1);
		} finally {
			if (existsSync(current)) rmSync(parked, { force: true }); else renameSync(parked, current);
		}
	});
});

// ── 15. document cache headers: every document is private, no-store ─────────────────────────────────────────────
test('15 every document is private no-store with no CDN cache header, including non-stock pages and unknown paths', async ({ api, request }) => {
	const p = await createStockProduct(api, 'headers', 5);
	for (const path of ['/', brand.shopPath, brand.pdpPath(p.slug), '/search/', '/contact/', '/definitely-not-a-route/']) {
		const res = await request.get(path);
		const h = res.headers();
		expectPrivateNoStore(path, [h['cache-control'] ?? '']);
		expect(h['cloudflare-cdn-cache-control'], `${path}: no CDN cache header`).toBeUndefined();
		expect(h['cdn-cache-control'], `${path}: no CDN cache header`).toBeUndefined();
		if (res.status() < 400) expect(h['x-cache-policy-version'], path).toBeTruthy();
	}
	const stock = await request.get('/');
	expect(stock.headers()['x-route-class']).toBe('shell'); // ADR-0001 route classes (policy 2026-10-31.1)
});

// ── 15b. client-navigation data requests: private, no-store, one header, no CDN header, no Cache-Tag ─────────
/** Cache-Control values -> directive name (lowercased) -> argument. Names are compared exactly, so `x-private` is not `private`. */
function cacheDirectives(values: string[]): Map<string, string> {
	const out = new Map<string, string>();
	for (const value of values) {
		for (const part of value.split(',')) {
			const [name, ...arg] = part.trim().split('=');
			if (name) out.set(name.trim().toLowerCase(), arg.join('=').trim().replace(/^"|"$/g, ''));
		}
	}
	return out;
}
/** Real `private` and `no-store` directives, and no public, shared or positive freshness lifetime. */
function expectPrivateNoStore(what: string, cacheControl: string[]) {
	const d = cacheDirectives(cacheControl);
	expect(d.has('private'), `${what}: private directive in "${cacheControl.join(' | ')}"`).toBe(true);
	expect(d.has('no-store'), `${what}: no-store directive in "${cacheControl.join(' | ')}"`).toBe(true);
	expect(d.has('public'), `${what}: not public`).toBe(false);
	expect(d.has('s-maxage'), `${what}: no s-maxage`).toBe(false);
	const maxAge = d.get('max-age');
	expect(maxAge === undefined || Number(maxAge) === 0, `${what}: no positive max-age (${maxAge})`).toBe(true);
}
/** One raw Cache-Control line, no CDN/surrogate header, no Cache-Tag (counted from raw header lines, not a joined value). */
function expectNoStoreOnly(what: string, headers: Array<{ name: string; value: string }>) {
	const lines = (name: string) => headers.filter((h) => h.name.toLowerCase() === name).map((h) => h.value);
	expect(lines('cache-control'), `${what}: exactly one Cache-Control`).toHaveLength(1);
	expectPrivateNoStore(what, lines('cache-control'));
	for (const name of ['cdn-cache-control', 'cloudflare-cdn-cache-control', 'surrogate-control', 'expires', 'cache-tag']) expect(lines(name), `${what}: no ${name}`).toEqual([]);
}

test.describe('15b. client navigation data requests', () => {
	test('15b-0 Cache-Control checks match exact directive names, not substrings', () => {
		expect(() => expectPrivateNoStore('x', ['x-private, x-no-store'])).toThrow();
		expect(() => expectPrivateNoStore('x', ['private, x-no-store'])).toThrow();
		expect(() => expectPrivateNoStore('x', ['private, no-store, max-age=60'])).toThrow();
		expect(() => expectPrivateNoStore('x', ['no-store, private, s-maxage=0'])).toThrow();
		expect(() => expectPrivateNoStore('x', [''])).toThrow();
		expectPrivateNoStore('x', ['Private, No-Store, max-age=0']);
	});

	test('15b-1 every q-loader request the browser really makes (a PDP, the shop, back to the PDP, no reload) is private no-store', async ({ apiProxyPage: page, api }) => {
		const p = await createStockProduct(api, 'loaderhdr', 5);
		await waitForPublishedProduct(p.slug, true);
		// Capture BEFORE the first navigation and keep it attached to the end of the test: the header's shop Link prefetches
		// loader data on the homepage, and the router may reuse that response. URLs are taken from the responses the browser
		// triggers; none is built here. The PDP's own loader is identified by the PDP route path.
		const pdpPrefix = brand.pdpPath(p.slug);
		const loaderUnder = (url: string, prefix: string) => {
			const { pathname } = new URL(url);
			return pathname.startsWith(prefix) && /\/q-loader-[^/]*\.json$/.test(pathname);
		};
		const checks: Array<Promise<string | null>> = []; // each resolves to a failure message, or null: no unhandled rejection
		const seen = { shop: [] as string[], pdp: [] as string[] };
		const inflight = new Set<string>();
		page.on('request', (r) => {
			if (loaderUnder(r.url(), '/')) inflight.add(r.url());
		});
		const settle = (r: { url(): string }) => void inflight.delete(r.url());
		page.on('requestfailed', settle);
		page.on('requestfinished', settle);
		page.on('response', (r) => {
			if (loaderUnder(r.url(), pdpPrefix)) seen.pdp.push(r.url());
			else if (loaderUnder(r.url(), brand.shopPath)) seen.shop.push(r.url());
			else return; // other loaders (home, header data) are outside this scenario
			checks.push(
				r.headersArray().then(
					(headers) => {
						try {
							expect(r.status(), r.url()).toBe(200);
							expectNoStoreOnly(r.url(), headers);
							return null;
						} catch (e) {
							return String(e instanceof Error ? e.message : e);
						}
					},
					(e) => `${r.url()}: headers unreadable: ${String(e)}`
				)
			);
		});
		await page.goto(brand.pdpPath(p.slug));
		await page.waitForLoadState('networkidle');
		await markDocument(page, 'doc-loader');
		await spaToShop(page);
		await spaBackToProduct(page, p.slug);
		expect(await sameDocument(page), 'must be client-side navigation, not a reload').toBe('doc-loader');
		// Qwik updates history before loading the destination: the URL change and networkidle prove nothing about the PDP loader.
		await expect.poll(() => seen.shop.length, { message: 'shop loader response must be observed' }).toBeGreaterThanOrEqual(1);
		await expect.poll(() => seen.pdp.length, { message: `PDP loader response under ${pdpPrefix} must be observed (none: the router stopped using loader data URLs, or the capture is wrong)`, timeout: 20_000 }).toBeGreaterThanOrEqual(1);
		await expectPurchasable(page); // destination rendered from that data
		await page.waitForLoadState('networkidle');
		// drain to a quiet boundary: no loader request in flight and no check still being added
		let drained = 0;
		await expect
			.poll(async () => {
				const batch = checks.slice(drained);
				drained += batch.length;
				await Promise.all(batch);
				return inflight.size === 0 && drained === checks.length;
			}, { message: 'loader requests must all complete' })
			.toBe(true);
		// every response observed up to here (the listeners stay attached), not a snapshot taken mid-flight
		expect((await Promise.all(checks)).filter((m) => m !== null)).toEqual([]);
	});

	test('15b-2 a routeAction$ POST the browser really makes (probe form) is private no-store', async ({ apiProxyPage: page }) => {
		// Same real form platform-reexport.spec.ts submits. The probe answers 404 unless the storefront server runs with
		// E2E_PLATFORM_PROBE=1; support/run-parity.sh sets it for runner and server. No skip: a disabled probe fails here.
		await page.goto('/__platform-reexport-probe/');
		await expect(page.getByTestId('probe-loader'), 'probe disabled: run with E2E_PLATFORM_PROBE=1 (support/run-parity.sh does)').toHaveText('probe-loader-value');
		await expect(page.getByTestId('probe-resumed')).toHaveText('yes', { timeout: 20_000 });
		await page.getByTestId('probe-word').fill('hello');
		const actionResponse = page.waitForResponse((r) => r.request().method() === 'POST' && r.url().includes('/__platform-reexport-probe/'));
		await page.getByTestId('probe-submit').click();
		const res = await actionResponse;
		expect(res.status()).toBe(200);
		expectNoStoreOnly(res.url(), await res.headersArray());
		await expect(page.getByTestId('probe-result')).toHaveText('hello');
	});
});
