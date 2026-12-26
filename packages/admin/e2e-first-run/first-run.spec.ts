/**
 * First run against the real engine: unclaimed and unpublished to published, in one browser, with nothing stubbed in the
 * browser. Payment providers, mail server and shop page are local stand-ins outside the installation (fakes.mjs). The steps
 * are one story and run in order.
 */
import { spawn, spawnSync, type ChildProcess } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { test, expect, type BrowserContext, type Locator, type Page, type Response } from '@playwright/test';
import { ADMIN_DIR, ADMIN_URL, API_URL, ENGINE_ENV, FAKES_URL, KEYS, MAILBOX_FILE, MASTER_KEY, SHOP_URL, STORE_SLUG, databases } from './env.mjs';

const OWNER = { name: 'First Owner', email: 'owner@firstrun.example.net', password: 'first-run-password-1' };
const STORE_NAME = 'First Run Shop';
const binary = resolve(process.env.SELLRIGHT_ENGINE ?? `${ADMIN_DIR}/../../engine/bin/sellright-engine`);

let engine: ChildProcess | undefined;
let context: BrowserContext;
let page: Page;
let token = '';
/** Every API answer the browser received, to show at the end that no saved key came back in one. */
const answers: string[] = [];
const reading: Promise<unknown>[] = [];

const answering = () => fetch(`${API_URL}/v1/readyz`).then((r) => r.ok, () => false);

async function startEngine(...args: string[]) {
	expect(await answering(), `something already answers on ${API_URL}`).toBe(false);
	engine = spawn(process.execPath, [`${ADMIN_DIR}/e2e-first-run/engine.mjs`, ...args], { stdio: 'inherit' });
	await expect.poll(async () => { if (engine!.exitCode !== null) throw new Error('the engine ended'); return answering(); }, { timeout: 90_000 }).toBe(true);
}

async function stopEngine() {
	const running = engine;
	engine = undefined;
	if (!running || running.exitCode !== null) return;
	const gone = new Promise((done) => running.once('exit', done));
	running.kill('SIGTERM');
	await gone;
	await expect.poll(answering).toBe(false);
}

/** `sellright-engine setup-link`, as the server's operator runs it. stdout is the token and nothing else. */
const setupLink = () => spawnSync(binary, ['setup-link'], { env: { PATH: process.env.PATH ?? '', NODE_ENV: 'test', ...ENGINE_ENV, DATABASE_URL: databases().appUrl }, encoding: 'utf8' });

function watch(p: Page) {
	// The body of a request that a page load cut off never arrives, and never fails either: it is waited for briefly.
	const late = () => new Promise<void>((done) => setTimeout(done, 2_000));
	p.on('response', (r) => { if (r.url().includes('/v1/')) reading.push(Promise.race([r.text().then((t) => void answers.push(t), () => undefined), late()])); });
}

/** The answer of the next request to `path` with `method`. */
const next = (method: string, path: string, p: Page = page): Promise<Response> =>
	p.waitForResponse((r) => r.request().method() === method && new URL(r.url()).pathname === path);

/** A read of the admin API with the browser's own session, beside what the screen shows. */
async function read<T>(path: string): Promise<T> {
	const res = await page.request.get(`/v1/admin${path}`, { headers: { 'x-store-slug': STORE_SLUG } });
	expect(res.status(), path).toBe(200);
	return res.json() as Promise<T>;
}

interface Line { ok: boolean; detail: string; detail: string; requirement: string; blocksPublish: boolean }
type Readiness = Record<'payments' | 'email' | 'recoveryKit', Line>;
type Keys = Record<string, Record<string, { configured: boolean; last4: string | null }>>;

const LABELS = { payments: 'Payments', email: 'Email', recoveryKit: 'Recovery kit' } as const;
const checklist = () => page.getByRole('region', { name: 'Setup checklist' });
const line = (label: string) => checklist().getByRole('listitem').filter({ has: page.getByText(label, { exact: true }) });

/** The screen and the engine's readiness answer say the same about every required check. */
async function screenAgrees(): Promise<Readiness> {
	const ready = await read<Readiness>('/system/checklist');
	const required = Object.values(ready).filter((l) => l.requirement === 'required');
	expect(required).toHaveLength(3);
	await expect(checklist()).toContainText(`${required.filter((l) => l.ok).length} of 3 required checks done`);
	for (const key of Object.keys(LABELS) as (keyof typeof LABELS)[]) await expect(line(LABELS[key])).toContainText(ready[key].detail.slice(1));
	return ready;
}

const card = (provider: string) => page.locator('section.card').filter({ has: page.getByRole('heading', { name: provider, exact: true }) });
const keyRow = (provider: string, label: string) => card(provider).locator('.setrow').filter({ has: page.getByText(label, { exact: true }) });
const connection = (provider: string) => card(provider).locator('.setrow').filter({ hasText: 'Connection' });
const saved = async (provider: string, field: string) => (await read<Keys>('/payments/settings'))[provider]![field]!;
const providerCalls = async () => ((await (await fetch(`${FAKES_URL}/calls`)).json()) as { calls: { host: string; ok: boolean }[] }).calls;

async function openKey(provider: string, label: string): Promise<Locator> {
	await keyRow(provider, label).getByRole('button', { name: /^(Add key|Replace)$/ }).click();
	return page.getByRole('dialog');
}

test.describe.serial('first run', () => {
	test.beforeAll(async ({ browser }) => {
		test.setTimeout(150_000);
		await startEngine();
		context = await browser.newContext({ baseURL: ADMIN_URL, acceptDownloads: true });
		page = await context.newPage();
		watch(page);
	});
	test.afterAll(async () => {
		await context?.close();
		await stopEngine();
	});

	test('1. the claim link from setup-link claims the installation once', async ({ browser }) => {
		const link = setupLink();
		expect(link.status, link.stderr).toBe(0);
		token = link.stdout.trim();
		expect(token).toMatch(/^\S{20,}$/);

		await page.goto(`/setup?token=${token}`);
		await expect(page.getByRole('heading', { name: 'Claim your installation' })).toBeVisible();
		await expect(page).toHaveURL(`${ADMIN_URL}/setup?token=${token}`);

		// A second visitor has the form open before anyone claims; it is used further down.
		const other = await browser.newContext({ baseURL: ADMIN_URL });
		const late = await other.newPage();
		await late.goto(`/setup?token=${token}`);
		const fill = async (p: Page, email: string) => {
			await p.getByLabel('Your name').fill(OWNER.name);
			await p.getByLabel('Email').fill(email);
			await p.locator('input[name="new-password"]').fill(OWNER.password);
			await p.getByLabel('Confirm password').fill(OWNER.password);
		};
		const claim = (p: Page) => p.getByRole('button', { name: 'Claim this installation' }).click();
		await fill(late, 'late@firstrun.example.net');

		// The browser lets this address through; the engine does not.
		await fill(page, 'first..owner@firstrun.example.net');
		let answer = next('POST', '/v1/setup/claim');
		await claim(page);
		const refused = await answer;
		expect(refused.status()).toBe(400);
		expect(JSON.stringify(await refused.json())).toContain('email'); // the engine names the field
		await expect(page.getByLabel('Email')).toBeFocused();
		await expect(page.getByLabel('Email')).toHaveAccessibleDescription(/Invalid email address/);
		await expect(page.getByRole('alert').filter({ hasText: '{' })).toHaveCount(0);
		await expect(page.getByLabel('Your name')).toHaveValue(OWNER.name);
		await expect(page.locator('input[name="new-password"]')).toHaveValue(OWNER.password);

		await page.getByLabel('Email').fill(OWNER.email);
		answer = next('POST', '/v1/setup/claim');
		await claim(page);
		expect((await answer).status()).toBe(200);
		await expect(page).toHaveURL(/\/onboarding$/);

		answer = next('POST', '/v1/setup/claim', late);
		await claim(late);
		expect((await answer).status()).toBe(404);
		await expect(late.getByRole('alert')).toContainText('This claim link is not valid any more');
		await late.goto(`/setup?token=${token}`);
		await expect(late.getByRole('heading', { name: 'This installation already has an owner' })).toBeVisible();
		await other.close();
		const again = setupLink();
		expect(again.status).not.toBe(0);
		expect(again.stderr).toContain('already claimed');
	});

	test('2. the new owner signs in; this installation asks for no second factor', async () => {
		await page.getByRole('button', { name: 'Account menu' }).click();
		await page.getByRole('menuitem', { name: 'Sign out' }).click();
		await expect(page.getByRole('button', { name: 'Sign in', exact: true })).toBeVisible();
		await page.getByLabel('Email').fill(OWNER.email);
		await page.locator('input[name="password"]').fill('not-the-password-1');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		await expect(page.getByText('Incorrect email or password.')).toBeVisible();

		await page.locator('input[name="password"]').fill(OWNER.password);
		const answer = next('POST', '/v1/admin/login');
		await page.getByRole('button', { name: 'Sign in', exact: true }).click();
		expect((await answer).status()).toBe(200);
		// Straight to the dashboard: no code step and no enrolment screen.
		await expect(page.getByRole('heading', { name: 'Welcome back' })).toBeVisible();
		const me = await read<{ email: string; isInstallationAdmin: boolean; totpEnrollmentRequired?: boolean }>('/me');
		expect(me).toMatchObject({ email: OWNER.email, isInstallationAdmin: true });
		expect(me.totpEnrollmentRequired).toBeFalsy();
	});

	test('3. onboarding saves name and currency, and the preview link opens or says why not', async () => {
		await page.goto('/onboarding');
		await page.getByLabel('Store name').fill(STORE_NAME);
		await page.getByLabel('Suggest a currency for').selectOption('DE');
		await page.getByRole('button', { name: 'Continue' }).click();
		await page.getByRole('button', { name: 'Continue to the preview' }).click();
		await expect(page.getByText('points at this admin')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Create a preview link' })).toHaveCount(0);
		expect(await read('/settings/store')).toMatchObject({ name: STORE_NAME, currency: 'EUR' });

		await page.getByRole('link', { name: 'Open the store profile' }).click();
		await page.getByRole('button', { name: 'Edit profile' }).click();
		await page.getByLabel('Storefront URL').fill(SHOP_URL);
		const answer = next('PATCH', '/v1/admin/settings/store');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		expect((await answer).status()).toBe(200);

		await page.goto('/onboarding');
		await page.getByRole('button', { name: 'Continue' }).click();
		await page.getByRole('button', { name: 'Continue to the preview' }).click();
		await page.getByRole('button', { name: 'Create a preview link' }).click();
		const link = page.getByRole('link', { name: /^Open storefront preview/ });
		await expect(link).toHaveAttribute('href', new RegExp(`^${SHOP_URL}/\\?preview_token=`));
		const opened = context.waitForEvent('page');
		await link.click();
		const shop = await opened;
		await expect(shop.getByRole('heading', { name: 'Store is visible' })).toBeVisible();
		await expect(shop.locator('pre')).toContainText(STORE_NAME);
		await shop.goto(SHOP_URL);
		await expect(shop.getByRole('heading', { name: 'Store is private' })).toBeVisible();
		await shop.close();
		await page.getByRole('button', { name: 'Go to dashboard' }).click();
	});

	test('4. the checklist shows what blocks publishing, and the engine refuses to publish', async () => {
		await expect(checklist()).toBeVisible();
		const ready = await screenAgrees();
		expect([ready.payments.blocksPublish, ready.email.blocksPublish, ready.recoveryKit.blocksPublish]).toEqual([true, true, true]);

		const answer = next('PATCH', '/v1/admin/settings/publish');
		await checklist().getByRole('button', { name: 'Publish store' }).click();
		const refused = await answer;
		expect(refused.status()).toBe(409);
		expect((await refused.json()).failing).toEqual(['payments', 'email', 'recoveryKit']);
		for (const label of Object.values(LABELS)) await expect(checklist().getByRole('alert')).toContainText(label);
		expect((await read<{ store: { published: boolean } }>('/dashboard')).store.published).toBe(false);
	});

	test('5. keys are tested before they are saved, refused ones are not saved, and none comes back', async () => {
		await checklist().getByRole('alert').getByRole('link', { name: 'Open payments' }).click();
		await expect(page.getByRole('heading', { name: 'Payments', level: 1 })).toBeVisible();

		/** Tries `bad` (refused, nothing saved), then `good` in the same dialog. */
		const addKey = async (provider: string, field: string, label: string, bad: Record<string, string>, good: Record<string, string>) => {
			const before = await saved(provider.toLowerCase(), field);
			const dialog = await openKey(provider, label);
			const fill = async (values: Record<string, string>) => { for (const [name, v] of Object.entries(values)) await dialog.getByLabel(name).fill(v); };
			const asked = (await providerCalls()).length;
			await fill(bad);
			await dialog.getByRole('button', { name: 'Test and save' }).click();
			await expect(dialog.getByRole('alert')).toContainText(`${provider} rejected`);
			expect(await saved(provider.toLowerCase(), field)).toEqual(before);
			await fill(good);
			await dialog.getByRole('button', { name: 'Test and save' }).click();
			await expect(dialog).toHaveCount(0);
			expect((await providerCalls()).slice(asked).map((c) => c.ok)).toEqual([false, true]);
			expect(await saved(provider.toLowerCase(), field)).toMatchObject({ configured: true, last4: Object.values(good)[0]!.slice(-4) });
		};
		const testConnection = async (provider: string) => {
			await card(provider).getByRole('button', { name: 'Test connection' }).click();
			await expect(connection(provider)).toContainText('Connection OK');
		};

		await addKey('Stripe', 'test:secretKey', 'Secret key', { 'New secret key': 'sk_test_firstrun_refused_0000' }, { 'New secret key': KEYS.stripeTest });
		// A refused replacement leaves the saved key as it was.
		const replace = await openKey('Stripe', 'Secret key');
		await replace.getByLabel('New secret key').fill('sk_test_firstrun_refused_9999');
		await replace.getByRole('button', { name: 'Test and save' }).click();
		await expect(replace.getByRole('alert')).toContainText('Your current key is still in use');
		await replace.getByRole('button', { name: 'Cancel' }).click();
		expect(await saved('stripe', 'test:secretKey')).toMatchObject({ last4: KEYS.stripeTest.slice(-4) });
		const publishable = await openKey('Stripe', 'Publishable key');
		await publishable.getByLabel('New publishable key').fill(KEYS.stripePublishable);
		await publishable.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(publishable).toHaveCount(0);
		await testConnection('Stripe');

		await addKey('NMI', 'test:securityKey', 'Security key', { 'New security key': 'firstrun-nmi-refused' }, { 'New security key': KEYS.nmi });
		await testConnection('NMI');

		const pair = (publicKey: string, privateKey: string) => ({ 'New public key': publicKey, 'New private key (optional)': privateKey });
		await addKey('Sezzle', 'sandbox:publicKey', 'Public key', pair(KEYS.sezzlePublic, 'firstrun-sezzle-refused'), pair(KEYS.sezzlePublic, KEYS.sezzlePrivate));
		expect(await saved('sezzle', 'sandbox:privateKey')).toMatchObject({ configured: true, last4: KEYS.sezzlePrivate.slice(-4) });
		await testConnection('Sezzle');

		// Test keys alone do not open a store.
		expect((await read<Readiness>('/system/checklist')).payments.ok).toBe(false);
		await card('Stripe').getByRole('radio', { name: 'Live keys' }).click();
		await addKey('Stripe', 'live:secretKey', 'Secret key', { 'New secret key': 'sk_live_firstrun_refused_0000' }, { 'New secret key': KEYS.stripeLive });
		await testConnection('Stripe');
		// Neither do live keys that passed their test, while checkout still runs on the test ones.
		expect((await read<Readiness>('/system/checklist')).payments).toMatchObject({ ok: false, blocksPublish: true });
		expect((await read<Readiness>('/system/checklist')).payments.detail).toContain('Checkout still uses test keys');
		expect((await providerCalls()).map((c) => c.host)).toEqual(expect.arrayContaining(['api.stripe.com', 'sandbox.nmi.com', 'sandbox.gateway.sezzle.com']));

		await page.reload();
		await expect(keyRow('NMI', 'Security key')).toContainText(KEYS.nmi.slice(-4));
		const shown = await page.content();
		for (const key of Object.values(KEYS)) expect(shown).not.toContain(key);
	});

	test('6. with the engine stopped the screen says unavailable, keeps the owner signed in, and recovers', async () => {
		await expect(page.getByRole('heading', { name: 'Payments', level: 1 })).toBeVisible();
		const cookies = await context.cookies();
		await stopEngine();

		await card('NMI').getByRole('button', { name: 'Test connection' }).click();
		await expect(connection('NMI')).toContainText('The server is unavailable');
		await expect(page).toHaveURL(/\/settings\/payments$/);

		await page.reload();
		await expect(page.getByText('The server is not answering')).toBeVisible();
		await expect(page.getByLabel('Password')).toHaveCount(0);
		await expect(page).toHaveURL(/\/settings\/payments$/);
		expect(await context.cookies()).toEqual(cookies);

		await startEngine('--keep');
		await page.getByRole('button', { name: 'Try again' }).click();
		await expect(page.getByRole('heading', { name: 'Payments', level: 1 })).toBeVisible();
		await expect(keyRow('NMI', 'Security key')).toContainText(KEYS.nmi.slice(-4));
		expect(await context.cookies()).toEqual(cookies);
	});

	test('7. email and recovery kit are done, and the store publishes', async () => {
		await page.goto('/settings/email');
		await page.getByLabel('Host').fill('smtp.firstrun.example.net');
		await page.getByLabel('Port').fill('587');
		await page.getByLabel('From address').fill('shop@firstrun.example.net');
		await page.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(page.getByText('Email settings saved').first()).toBeVisible();
		expect((await read<Readiness>('/system/checklist')).email.ok).toBe(false); // saved is not tested
		await page.getByPlaceholder('you@example.com').fill(OWNER.email);
		await page.getByRole('button', { name: 'Send test email' }).click();
		await expect(page.getByText('Test email sent').first()).toBeVisible();
		await expect.poll(() => readFileSync(MAILBOX_FILE, 'utf8')).toContain(OWNER.email);

		await page.goto('/');
		await line('Recovery kit').getByRole('button', { name: 'Download recovery kit' }).click();
		const confirm = page.getByRole('dialog', { name: 'Confirm it\'s you' });
		await confirm.locator('input[type="password"]').fill('not-the-password-1');
		await confirm.getByRole('button', { name: 'Confirm' }).click();
		await expect(confirm.getByRole('alert')).toContainText('invalid password');
		await confirm.locator('input[type="password"]').fill(OWNER.password);
		const download = page.waitForEvent('download');
		await confirm.getByRole('button', { name: 'Confirm' }).click();
		expect(JSON.parse(readFileSync(await (await download).path(), 'utf8'))).toMatchObject({ masterKey: MASTER_KEY });

		await expect(line('Recovery kit')).toContainText('Verified');
		await expect(line('Payments')).toContainText('Checkout still uses test keys');
		const refusal = next('PATCH', '/v1/admin/settings/publish');
		await checklist().getByRole('button', { name: 'Publish store' }).click();
		const refused = await refusal;
		expect([refused.status(), (await refused.json()).failing]).toEqual([409, ['payments']]);

		// Real money at checkout: the live publishable key, then the switch to live.
		await checklist().getByRole('alert').getByRole('link', { name: 'Open payments' }).click();
		await card('Stripe').getByRole('radio', { name: 'Live keys' }).click();
		const publishable = await openKey('Stripe', 'Publishable key');
		await publishable.getByLabel('New publishable key').fill(KEYS.stripeLivePublishable);
		await publishable.getByRole('button', { name: 'Save', exact: true }).click();
		await expect(publishable).toHaveCount(0);
		await card('Stripe').getByRole('button', { name: 'Switch to live…' }).click();
		const switched = next('PATCH', '/v1/admin/settings/payments/stripe-mode');
		await page.getByRole('button', { name: 'Switch to live', exact: true }).click();
		expect((await switched).status()).toBe(200);
		await page.goto('/');
		await expect(checklist()).toBeVisible();
		const ready = await screenAgrees();
		expect(Object.values(ready).filter((l) => l.blocksPublish)).toEqual([]);
		for (const label of Object.values(LABELS)) await expect(line(label)).toContainText('Verified');

		expect((await fetch(`${API_URL}/v1/shop/identity`)).status).toBe(404);
		const answer = next('PATCH', '/v1/admin/settings/publish');
		await checklist().getByRole('button', { name: 'Publish store' }).click();
		expect((await answer).status()).toBe(200);
		await expect(page.getByText('Store published').first()).toBeVisible();
		await expect(checklist()).toHaveCount(0);
		expect((await read<{ store: { published: boolean } }>('/dashboard')).store.published).toBe(true);
		expect((await fetch(`${API_URL}/v1/shop/identity`)).status).toBe(200);

		// Over the whole run, no answer the browser got held a provider key.
		await Promise.all(reading);
		expect(answers.length).toBeGreaterThan(20);
		for (const key of Object.values(KEYS)) expect(answers.filter((a) => a.includes(key))).toEqual([]);
	});
});
