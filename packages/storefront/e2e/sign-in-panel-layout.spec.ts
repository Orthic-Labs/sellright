import { test, expect } from './fixtures';

/**
 * Nothing on the sign-in screen moves once it is painted: the Turnstile box and Google's button arrive late, into places
 * that are already their size. Both are stand-ins here, answering slowly. The widget's place needs a build with
 * VITE_TURNSTILE_SITE_KEY and the button's E2E_GOOGLE_CLIENT_ID; without either there is nothing to hold.
 */
const TURNSTILE = `window.turnstile = {
	render(el, o) { setTimeout(() => { const d = document.createElement('div'); d.style.cssText = 'width:300px;height:65px'; el.appendChild(d); o.callback('test-token'); }, 700); return 'w'; },
	reset() {}, remove() {},
};
window.onTurnstileLoad?.();`;
// Google's library draws its button and, for a moment, a second box of the same height under it.
const GOOGLE = `window.google = { accounts: { id: {
	initialize() {},
	renderButton(c) {
		const box = () => { const d = document.createElement('div'); d.style.cssText = 'width:100%;height:40px'; d.textContent = 'G'; return d; };
		const wrap = document.createElement('div'); wrap.append(box()); c.append(wrap);
		const second = box(); wrap.append(second); setTimeout(() => second.remove(), 900);
	},
} } };`;

for (const width of [393, 1280]) {
	for (const where of ['page', 'modal'] as const) {
		test(`the sign-in ${where} holds still at ${width}px`, async ({ apiProxyPage: page }) => {
			const late = (ms: number, body: string) => async (route: import('@playwright/test').Route) => {
				await new Promise((r) => setTimeout(r, ms));
				await route.fulfill({ contentType: 'text/javascript', body });
			};
			await page.route('https://challenges.cloudflare.com/**', late(2500, TURNSTILE));
			await page.route('https://accounts.google.com/gsi/client**', late(3000, GOOGLE));
			// Every control and text of the panel, in every frame, by where it was first painted.
			await page.addInitScript(() => {
				const first = new Map<Element, number[]>();
				const moves: string[] = [];
				(window as unknown as { __moves: string[] }).__moves = moves;
				const look = () => {
					const card = document.querySelector('h1.font-heading')?.parentElement?.parentElement?.parentElement;
					for (const el of card?.querySelectorAll('h1, label, input, button, p, [id$="turnstile-container"], [id$="google-signin-button"]') ?? []) {
						const r = el.getBoundingClientRect();
						if (!r.height || el.closest('[aria-hidden="true"]')) continue;
						const now = [Math.round(r.left), Math.round(r.top + window.scrollY), Math.round(r.height)];
						const was = first.get(el);
						if (!was) first.set(el, now);
						else if (now.some((v, i) => Math.abs(v - was[i]!) > 1)) {
							moves.push(`${el.tagName} ${el.id} ${el.textContent?.trim().slice(0, 30)}: ${was} -> ${now}`);
							first.set(el, now);
						}
					}
					requestAnimationFrame(look);
				};
				requestAnimationFrame(look);
			});
			await page.setViewportSize({ width, height: 900 });
			if (where === 'page') await page.goto('/sign-in/', { waitUntil: 'commit' });
			else {
				await page.goto('/about/');
				if (width < 768) {
					await page.getByRole('button', { name: 'Open menu' }).click();
					await page.getByRole('button', { name: 'Sign In', exact: true }).click();
				} else await page.locator('[data-user-menu] svg').first().click();
			}
			await expect(page.getByRole('heading', { name: 'Sign in', exact: true })).toBeVisible();
			await page.waitForTimeout(6000);
			const drawn = (selector: string) => page.locator(`${selector} div`).count();
			test.info().annotations.push({ type: 'held', description: `google=${await drawn('[data-testid="google-signin-button"]')} turnstile=${await drawn('[id$="turnstile-container"]')}` });
			expect(await page.evaluate(() => (window as unknown as { __moves: string[] }).__moves)).toEqual([]);
		});
	}
}
