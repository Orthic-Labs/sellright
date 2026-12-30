import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { beforeEach, expect, it, vi } from 'vitest';

const { api } = vi.hoisted(() => ({ api: { login: vi.fn(), requestMagicLink: vi.fn(async () => ({ ok: true })), requestPasswordReset: vi.fn(async () => ({ ok: true })), resendVerification: vi.fn(async () => ({ ok: true })), register: vi.fn(async () => ({ step: 'success' })), done: vi.fn() } }));
vi.mock('~/providers/shop/account/account', () => ({ login: api.login, requestMagicLink: api.requestMagicLink, requestPasswordReset: api.requestPasswordReset, resendVerification: api.resendVerification, passwordResetFailureMessage: () => 'failed' }));
vi.mock('./signup-flow', () => ({ registerCustomerFromSignup: api.register }));
vi.mock('~/providers/shop/account/check-email', () => ({ checkEmailStatus: async () => ({ needsPasswordSetup: false }) }));
vi.mock('~/providers/shop/account/google-auth', () => ({ loginWithGoogle: vi.fn(), renderGoogleButton: vi.fn() }));
vi.mock('~/providers/shop/account/apple-auth', () => ({ preloadAppleSdk: async () => {}, signInWithApple: vi.fn(), loginWithApple: vi.fn() }));
vi.mock('~/providers/shop/account/passkeys', () => ({ loginWithPasskey: vi.fn() }));
vi.mock('~/providers/shop/account/passkey-offer', () => ({ passkeyOfferDue: async () => false, platformAuthenticator: async () => false }));
vi.mock('./PasskeyOffer', () => ({ PasskeyOffer: () => null }));
vi.mock('./SignInError', () => ({ SignInError: (p: { message: string }) => <p data-testid="said">{p.message}</p> }));

const { SignInPanel } = await import('./SignInPanel');
type View = 'signin' | 'signup';
const open = async (view: View = 'signin') => (await ssrRenderToDom(<SignInPanel methods={{ google: '', apple: '', passkeys: false, magicLink: true } as never} initialView={view} onDone$={() => api.done()} />, {})).document.body;
const said = (body: HTMLElement, text: string) => vi.waitFor(() => expect(body.querySelector('[data-testid="said"]')?.textContent).toContain(text));
const fill = async (body: HTMLElement, values: Record<string, string>) => {
	for (const [name, value] of Object.entries(values)) {
		const all = `input[autocomplete="${name}"]`;
		body.querySelectorAll<HTMLInputElement>(all).forEach((el) => (el.value = value));
		await trigger(body, all, 'input');
	}
};
const signUp = async () => {
	const body = await open('signup');
	await fill(body, { 'given-name': 'Ada', 'family-name': 'Byron', email: 'ada@example.com', 'new-password': 'a long password' });
	await trigger(body, 'button.btn-ready', 'click');
	await vi.waitFor(() => expect(body.querySelector('[data-testid="email-confirmed"]')).toBeTruthy());
	return body;
};
beforeEach(() => void Object.values(api).forEach((f) => f.mockClear()));

it('the mailed link without an address: asks for it, looks like a link, and sends nothing', async () => {
	const body = await open();
	const link = '[data-testid="magic-link-request"]';
	expect(body.querySelector(link)!.getAttribute('aria-disabled')).toBeNull();
	await trigger(body, link, 'click');
	await said(body, 'Enter your email address');
	expect(api.requestMagicLink).not.toHaveBeenCalled();
	await fill(body, { email: 'ada@example.com' });
	await trigger(body, link, 'click');
	await vi.waitFor(() => expect(api.requestMagicLink).toHaveBeenCalledTimes(1));
});

it('after signing up: the mail can be sent again, once', async () => {
	const body = await signUp();
	await trigger(body, '[data-testid="signup-resend"]', 'click');
	await vi.waitFor(() => expect(body.textContent).toContain('We sent it again'));
	expect(api.resendVerification).toHaveBeenCalledWith('ada@example.com', '');
	expect(body.querySelector('[data-testid="signup-resend"]')).toBeFalsy();
});

it('after confirming: one press signs in with what was typed; not confirmed yet is said', async () => {
	const body = await signUp();
	api.login.mockResolvedValueOnce({ ok: false, code: 'not_verified', message: '' }).mockResolvedValueOnce({ ok: true });
	await trigger(body, '[data-testid="email-confirmed"]', 'click');
	await said(body, 'not confirmed yet');
	await trigger(body, '[data-testid="email-confirmed"]', 'click');
	await vi.waitFor(() => expect(api.done).toHaveBeenCalledTimes(1));
	expect(api.login).toHaveBeenLastCalledWith('ada@example.com', 'a long password', expect.anything());
});
