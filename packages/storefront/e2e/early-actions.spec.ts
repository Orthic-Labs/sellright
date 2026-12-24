import { test, expect, type Page } from '@playwright/test';

/**
 * What a visitor does before Qwik's loader runs (platform/deferred-loader.server.ts), in a real browser. The bootstrap script and the
 * loader are the ones the built store serves; the page around them is a small fixture, so every case is exact: the handlers live in
 * chunks that take different times (a wrong order shows), and the loader is made slow, missing, broken or hanging.
 */
type Loader = 'slow' | 'fails once' | 'missing' | 'dropped' | 'throws' | 'hangs';
const HANDLER_MS: Record<string, number> = { size: 400, news: 250, menu: 150, track: 20 };
const EMAIL = 'early@example.test';
const later = (ms: number) => new Promise((r) => setTimeout(r, ms));

const fixture = (bootstrap: string) => `<!doctype html><html q:container="paused" q:base="/early/" q:instance="x"><head><title>Early</title><script>window.handled=[]</script><script>${bootstrap}</script></head><body>
<button type="button" id="size" q-e:click="size.js#h">Size</button> <button type="button" id="menu" q-e:click="menu.js#h">Menu</button>
<form method="post" id="news" preventdefault:submit q-e:submit="news.js#h"><input id="email" name="email"><button id="send">Send</button></form>
<form method="post" id="track" preventdefault:submit q-e:submit="track.js#h"><input id="code" name="code"><button id="go">Go</button></form>
<script>window._qwikEv=["e:click","e:submit"]</script></body></html>`;

async function open(page: Page, loader: Loader) {
	const html = await (await page.request.get('/')).text();
	const bootstrap = [...html.matchAll(/<script[^>]*>([\s\S]*?)<\/script>/g)].map((m) => m[1]!).find((s) => s.includes('requestSubmit'));
	const src = bootstrap?.match(/\.src="(\/build\/[^"]+)"/)?.[1];
	expect(src, 'the store page carries the deferred loader').toBeTruthy();
	const seen = { loads: 0, navigations: [] as string[] };
	page.on('request', (r) => { if (r.isNavigationRequest()) seen.navigations.push(`${r.method()} ${new URL(r.url()).pathname}${new URL(r.url()).search}`); });
	await page.route('**/early/**', async (route) => {
		const name = new URL(route.request().url()).pathname.split('/').pop()!.replace('.js', '');
		if (name === 'page') return route.fulfill({ contentType: 'text/html', body: fixture(bootstrap!) });
		await later(HANDLER_MS[name]!);
		return route.fulfill({ contentType: 'text/javascript', body: `export const h=(e,el)=>{window.handled.push(el.id+(e.type==='submit'?':'+el.elements[0].value:''))}` });
	});
	await page.route((url) => url.pathname === src, async (route) => {
		seen.loads++;
		if (loader === 'missing' || (loader === 'fails once' && seen.loads === 1)) return route.fulfill({ status: 404, body: 'no' });
		if (loader === 'dropped') return route.abort('connectionreset');
		if (loader === 'throws') return route.fulfill({ contentType: 'text/javascript', body: 'throw new Error("broken loader")' });
		await later(loader === 'hangs' ? 11_500 : 1_200);
		return route.continue().catch(() => {});
	});
	await page.goto('/early/page', { waitUntil: 'commit' });
	await page.locator('#go').waitFor();
	return seen;
}

const handled = (page: Page) => page.evaluate(() => (window as unknown as { handled: string[] }).handled);
const click = (id: string) => (page: Page) => page.locator(`#${id}`).click();
const fill = (id: string, value: string) => (page: Page) => page.locator(`#${id}`).fill(value);

const replayed: [string, Loader, ((page: Page) => Promise<void>)[], string[]][] = [
	['two different taps', 'slow', [click('size'), click('menu')], ['size', 'menu']],
	['a submit, then a tap', 'slow', [fill('email', EMAIL), click('send'), click('menu')], [`news:${EMAIL}`, 'menu']],
	['a tap, a submit, a tap', 'slow', [click('size'), fill('email', EMAIL), click('send'), click('menu')], ['size', `news:${EMAIL}`, 'menu']],
	['two forms', 'slow', [fill('email', EMAIL), click('send'), fill('code', '7'), click('go')], [`news:${EMAIL}`, 'track:7']],
	['the same control again after another one', 'slow', [click('menu'), click('size'), click('menu')], ['menu', 'size', 'menu']],
	['a loader that fails once', 'fails once', [fill('email', EMAIL), click('send'), click('menu')], [`news:${EMAIL}`, 'menu']],
];
for (const [name, loader, actions, want] of replayed) {
	test(`early actions replay in order: ${name}`, async ({ page }) => {
		const seen = await open(page, loader);
		for (const act of actions) await act(page);
		expect(await handled(page)).toEqual([]); // still early: nothing has been handled yet
		await expect.poll(() => handled(page)).toEqual(want);
		await page.waitForTimeout(500);
		expect(await handled(page)).toEqual(want); // exactly once
		expect(seen.navigations).toEqual(['GET /early/page']);
		await expect(page.getByRole('alert')).toHaveCount(0);
	});
}

// Deliberate, and separate from the rule above: impatient taps on one control are one action.
test('immediate repeats on the same control count once', async ({ page }) => {
	await open(page, 'slow');
	for (let i = 0; i < 3; i++) await page.locator('#menu').click();
	await expect.poll(() => handled(page)).toEqual(['menu']);
	await page.waitForTimeout(500);
	expect(await handled(page)).toEqual(['menu']);
});

for (const loader of ['missing', 'dropped', 'throws'] as const) {
	test(`a loader that never works (${loader}) says so and keeps what was typed`, async ({ page }) => {
		const seen = await open(page, loader);
		await page.locator('#email').fill(EMAIL);
		await page.locator('#send').click();
		await expect(page.getByRole('alert')).toContainText('did not finish loading');
		await expect(page.getByRole('alert').getByRole('link', { name: 'Reload' })).toBeVisible();
		await page.locator('#send').click(); // still held, never sent by the browser itself
		await expect(page.locator('#email')).toHaveValue(EMAIL);
		await expect(page.getByRole('alert')).toHaveCount(1);
		expect(seen.navigations).toEqual(['GET /early/page']);
		expect(page.url()).not.toContain('?');
	});
}

test('a page nobody has touched says it too: it may show only "Loading"', async ({ page }) => {
	await open(page, 'missing');
	await expect(page.getByRole('alert')).toContainText('did not finish loading');
});

test('a loader that hangs gets the notice, and the actions still run when it arrives', async ({ page }) => {
	await open(page, 'hangs');
	await page.locator('#size').click();
	await page.locator('#menu').click();
	await expect(page.getByRole('alert')).toBeVisible({ timeout: 12_000 });
	await expect.poll(() => handled(page)).toEqual(['size', 'menu']);
	await expect(page.getByRole('alert')).toHaveCount(0);
});
