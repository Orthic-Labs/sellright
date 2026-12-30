import { $, component$, useContextProvider, useStore } from '@qwik.dev/core';
import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { APP_STATE } from '~/constants';

// The modal is the sign-in page's methods in a dialog: what it shows, how it closes and where a sign-in leads.
const { api, path, adopt, dialogs, account } = vi.hoisted(() => ({
	account: { login: vi.fn(), checkEmailStatus: vi.fn(), requestPasswordReset: vi.fn() },
	dialogs: { open: vi.fn(), close: vi.fn() },
	api: { loginWithPasskey: vi.fn(), requestGrantWithPassword: vi.fn(), confirmMailboxGrant: vi.fn(), passkeyOptions: vi.fn(), enrolPasskey: vi.fn(), listPasskeys: vi.fn() },
	path: { value: '/shop/?x=1' },
	adopt: vi.fn(),
}));
vi.mock('~/providers/shop/account/passkeys', () => api);
vi.mock('~/providers/shop/account/account', () => ({ login: account.login, requestPasswordReset: account.requestPasswordReset }));
vi.mock('~/providers/shop/account/check-email', () => ({ checkEmailStatus: account.checkEmailStatus }));
vi.mock('~/providers/shop/account/google-auth', () => ({ loginWithGoogle: vi.fn(), renderGoogleButton: async () => true }));
vi.mock('~/providers/shop/account/apple-auth', () => ({ preloadAppleSdk: async () => {}, signInWithApple: vi.fn(), loginWithApple: vi.fn() }));
vi.mock('./adopt-session', () => ({ adoptSession: async () => adopt() }));
// The test DOM has no showModal; utils/modal-dialog.test.ts covers focus in, the Tab trap and focus back.
vi.mock('~/utils/modal-dialog', () => ({ openModalDialog: () => (dialogs.open(), () => {}), closeModalDialog: () => dialogs.close() }));
vi.mock('@simplewebauthn/browser', () => ({ browserSupportsWebAuthn: () => true }));
vi.mock('@qwik.dev/router', async () => ({ useLocation: () => ({ url: new URL(`https://shop.test${path.value}`) }) }));

const { default: LoginModal } = await import('./LoginModal');

const { closed, succeeded } = { closed: vi.fn(), succeeded: vi.fn() };
const methods = { google: 'g', apple: 'a', passkeys: true, magicLink: true, afterSignInUrl: null as string | null };

const Host = component$<{ after: string | null; callback: boolean; stay?: boolean }>((props) => {
	useContextProvider(APP_STATE, useStore({ customer: {}, shippingAddress: {} }) as never);
	return (
		<LoginModal
			isOpen
			stay={props.stay}
			methods={{ ...methods, afterSignInUrl: props.after }}
			onClose$={$(() => closed())}
			onLoginSuccess$={props.callback ? $(() => succeeded()) : undefined}
		/>
	);
});

let location: { assign: ReturnType<typeof vi.fn>; reload: ReturnType<typeof vi.fn> };
beforeEach(() => {
	path.value = '/shop/?x=1';
	location = { assign: vi.fn(), reload: vi.fn() };
	vi.stubGlobal('window', Object.assign(globalThis.window ?? {}, { location: { pathname: '/shop/', search: '?x=1', hash: '', ...location }, PublicKeyCredential: {} }));
	closed.mockReset();
	succeeded.mockReset();
	adopt.mockReset();
	account.login.mockReset().mockResolvedValue({ ok: false, code: 'invalid_credentials' });
	account.checkEmailStatus.mockReset().mockResolvedValue({ exists: true, needsPasswordSetup: true });
	account.requestPasswordReset.mockReset().mockResolvedValue({ ok: true });
	api.loginWithPasskey.mockReset().mockResolvedValue({ ok: true });
});
afterEach(() => vi.unstubAllGlobals());

async function open(after: string | null = null, callback = false, stay = false) {
	const { document } = await ssrRenderToDom(<Host after={after} callback={callback} stay={stay} />, {});
	await trigger(document.body, '[q-d\\:qinit]', 'd:qinit');
	await vi.waitFor(() => expect(document.querySelector('[data-testid="passkey-signin-button"]')).toBeTruthy(), { timeout: 10_000 });
	return document.body;
}
const passkey = (body: HTMLElement) => trigger(body, '[data-testid="passkey-signin-button"]', 'click');

describe('LoginModal', () => {
	it('is a labelled modal dialog with every method of the sign-in page', async () => {
		const body = await open();
		expect(dialogs.open).toHaveBeenCalled();
		const dialog = body.querySelector('dialog')!;
		expect(dialog.getAttribute('role')).toBe('dialog');
		expect(dialog.getAttribute('aria-modal')).toBe('true');
		expect(dialog.getAttribute('aria-label')).toBe('Sign in');
		for (const selector of ['input[type="email"]', 'input[type="password"]', '#login-google-signin-button', '#login-apple-signin-button', '[data-testid="passkey-signin-button"]', '[data-testid="magic-link-request"]'])
			expect(body.querySelector(selector), selector).toBeTruthy();
		for (const text of ['Forgot your password', 'Create an account']) expect(body.textContent).toContain(text);
	});

	it('Escape, the backdrop and the close button close it', async () => {
		const body = await open();
		let n = 0;
		for (const [selector, event] of [['dialog', 'cancel'], ['[data-testid="login-modal-backdrop"]', 'click'], ['[data-testid="login-modal-close"]', 'click']]) {
			await trigger(body, selector!, event!);
			n++;
			await vi.waitFor(() => expect(closed, `${selector} ${event}`).toHaveBeenCalledTimes(n));
		}
		expect(location.reload).not.toHaveBeenCalled();
	});

	it('after a sign-in reloads this page, or leaves for the store’s address', async () => {
		await passkey(await open());
		await vi.waitFor(() => expect(location.reload).toHaveBeenCalled());
		expect(adopt).toHaveBeenCalled();
		await passkey(await open('https://example.com/welcome'));
		await vi.waitFor(() => expect(location.assign).toHaveBeenCalledWith('https://example.com/welcome'));
	});

	it('reloads this page instead of the store’s address when the opener asked to stay', async () => {
		await passkey(await open('https://example.com/welcome', false, true));
		await vi.waitFor(() => expect(location.reload).toHaveBeenCalled());
		expect(location.assign).not.toHaveBeenCalled();
	});

	it('at checkout, or for a caller that waits, stays and calls back', async () => {
		await passkey(await open('https://example.com/welcome', true));
		await vi.waitFor(() => expect(succeeded).toHaveBeenCalled());
		path.value = '/checkout/';
		await passkey(await open('https://example.com/welcome'));
		await vi.waitFor(() => expect(closed).toHaveBeenCalledTimes(2));
		expect(location.reload).not.toHaveBeenCalled();
		expect(location.assign).not.toHaveBeenCalled();
	});

	const type = async (body: HTMLElement, selector: string, value: string) => {
		(body.querySelector(selector) as HTMLInputElement).value = value;
		await trigger(body, selector, 'input');
	};
	const press = async (body: HTMLElement, label: string) => {
		const button = Array.from(body.querySelectorAll('button')).find((b) => b.textContent?.trim() === label)!;
		button.setAttribute('data-press', '');
		await trigger(body, '[data-press]', 'click');
		button.removeAttribute('data-press');
	};
	const setUp = async (body: HTMLElement) => {
		await vi.waitFor(() => expect(body.querySelector('[data-testid="set-password"]')).toBeTruthy());
		await trigger(body, '[data-testid="set-password-send"]', 'click');
		await vi.waitFor(() => expect(account.requestPasswordReset).toHaveBeenCalledTimes(1));
		await vi.waitFor(() => expect(body.textContent).toContain('sent instructions to reset your password'));
	};

	it('an account without a password gets "Set your password" after a failed sign-in or a reset, checkout included', async () => {
		for (const [at, callback] of [['/shop/', false], ['/checkout/', true]] as const) {
			path.value = at;
			for (const by of ['signin', 'forgot']) {
				account.checkEmailStatus.mockClear();
				account.requestPasswordReset.mockClear();
				const body = await open(null, callback);
				await type(body, 'input[type="email"]', 'a@example.com');
				expect(account.checkEmailStatus).not.toHaveBeenCalled();
				if (by === 'signin') {
					await type(body, 'input[type="password"]', 'wrong-password');
					await press(body, 'Sign in');
				} else await press(body, 'Forgot your password? Reset it');
				await setUp(body);
				expect(account.checkEmailStatus).toHaveBeenCalledTimes(1);
				expect(account.checkEmailStatus).toHaveBeenCalledWith('a@example.com', '', '');
			}
		}
		expect(succeeded).not.toHaveBeenCalled();
	});

	it('any other account keeps the one message and is asked about once', async () => {
		account.checkEmailStatus.mockResolvedValue({ exists: false, needsPasswordSetup: false });
		const body = await open();
		await type(body, 'input[type="email"]', 'a@example.com');
		await type(body, 'input[type="password"]', 'wrong-password');
		await press(body, 'Sign in');
		await vi.waitFor(() => expect(body.textContent).toContain("That email and password don't match."));
		await press(body, 'Forgot your password? Reset it');
		await vi.waitFor(() => expect(account.requestPasswordReset).toHaveBeenCalledTimes(1));
		expect(account.checkEmailStatus).toHaveBeenCalledTimes(1);
		expect(body.querySelector('[data-testid="set-password"]')).toBeFalsy();
	});
});
