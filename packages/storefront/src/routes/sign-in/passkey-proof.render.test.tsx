import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Sign-in by Google, Apple, mailed link or code: the offer adds the passkey with the proof that came back, in one prompt.
// Without a proof there is no offer.
const { api, result } = vi.hoisted(() => ({
	api: { confirmMailboxGrant: vi.fn(), requestGrantWithPassword: vi.fn(), passkeyOptions: vi.fn(async (grant: string) => ({ ok: true, options: { challenge: grant } })), enrolPasskey: vi.fn(), listPasskeys: vi.fn(), loginWithPasskey: vi.fn() },
	result: { value: { ok: true } as { ok: true; passkeyProof?: string }, google: undefined as undefined | ((c: string) => unknown) },
}));
vi.mock('~/providers/shop/account/passkeys', () => api);
vi.mock('~/providers/shop/account/account', () => ({
	consumeMagicLink: async () => result.value,
	consumeMagicLinkCode: async () => result.value,
	requestMagicLink: async () => ({ ok: true }),
}));
vi.mock('~/providers/shop/account/google-auth', () => ({
	confirmFederatedSignIn: async () => result.value,
	loginWithGoogle: async () => result.value,
	renderGoogleButton: async (_: unknown, __: unknown, onCredential: (c: string) => unknown) => ((result.google = onCredential), true),
}));
vi.mock('~/providers/shop/account/apple-auth', () => ({
	preloadAppleSdk: async () => {},
	signInWithApple: async () => ({ status: 'token', identityToken: 't' }),
	loginWithApple: async () => result.value,
}));
vi.mock('~/platform/gateway', () => ({ XCircleIcon: () => null }));
vi.mock('@simplewebauthn/browser', () => ({ browserSupportsWebAuthn: () => true }));
vi.mock('@qwik.dev/router', async () => {
	const { inlinedQrl } = await import('@qwik.dev/core');
	const nav = inlinedQrl(() => undefined, 'test_navigate_proof');
	const loader = () => () => ({ value: 'client-id' });
	return { routeLoader$: loader, routeLoaderQrl: loader, useNavigate: () => nav, Link: () => null, useLocation: () => ({ url: new URL('https://shop.test/sign-in/') }) };
});
vi.mock('~/utils/sign-in-config.loader', () => ({ useSignInConfig: () => ({ value: { passkeys: true, magicLink: true, afterSignInUrl: 'https://example.com/welcome' } }) }));
vi.mock('~/utils/social-sign-in.server', () => ({ socialSignInIdsForHost: async () => ({ google: '', apple: '' }) }));
vi.mock('~/utils/trusted-request.server', () => ({ validatedRequestHost: () => 'shop.test' }));
vi.mock('~/components/auth/SignInError', () => ({ SignInError: () => null }));
vi.mock('./seo', () => ({ head: {} }));

const { default: SignIn } = await import('./index');
const { default: MagicLink } = await import('../account/magic-link/index@public');
const { default: Confirm } = await import('./confirm/index');

type Body = HTMLElement;
const see = (body: Body, selector: string) => vi.waitFor(() => expect(body.querySelector(selector)).toBeTruthy(), { timeout: 10_000 });
const visible = (body: Body) => trigger(body, '[q-e\\:qvisible]', 'qvisible');
const type = async (body: Body, selector: string, value: string) => {
	(body.querySelector(selector) as HTMLInputElement).value = value;
	await trigger(body, selector, 'input');
};

const methods = {
	google: async () => {
		const { document } = await ssrRenderToDom(<SignIn />, {});
		vi.stubGlobal('document', document); // the page looks its button's place up there
		await visible(document.body);
		await vi.waitFor(() => expect(result.google).toBeTruthy());
		await result.google!('credential');
		return document.body;
	},
	apple: async () => {
		const { document } = await ssrRenderToDom(<SignIn />, {});
		await trigger(document.body, '#apple-signin-button', 'click');
		return document.body;
	},
	code: async () => {
		const { document } = await ssrRenderToDom(<SignIn />, {});
		await type(document.body, 'input[type="email"]', 'a@example.com');
		await trigger(document.body, '[data-testid="magic-link-request"]', 'click');
		await see(document.body, '[data-testid="magic-code-form"]');
		await type(document.body, '[data-testid="magic-code-input"]', '123456');
		await trigger(document.body, '[data-testid="magic-code-form"]', 'submit');
		return document.body;
	},
	'mailed link': async () => {
		const { document } = await ssrRenderToDom(<MagicLink />, {});
		await visible(document.body);
		return document.body;
	},
	'confirmation link': async () => {
		const { document } = await ssrRenderToDom(<Confirm />, {});
		await visible(document.body);
		await trigger(document.body, '#confirm-sign-in', 'click');
		return document.body;
	},
};

let location: { assign: ReturnType<typeof vi.fn>; replace: ReturnType<typeof vi.fn> };
const left = () => location.assign.mock.calls.length + location.replace.mock.calls.length;

beforeEach(() => {
	location = { assign: vi.fn(), replace: vi.fn() };
	vi.stubGlobal('window', Object.assign(globalThis.window ?? {}, {
		location: { search: '?token=t', pathname: '/sign-in/', href: '', ...location },
		PublicKeyCredential: { isUserVerifyingPlatformAuthenticatorAvailable: async () => true },
	}));
	result.google = undefined;
	api.listPasskeys.mockReset().mockResolvedValue({ ok: true, items: [] });
	api.confirmMailboxGrant.mockReset().mockResolvedValue({ ok: true, grant: 'g' });
	api.requestGrantWithPassword.mockReset();
	api.enrolPasskey.mockReset().mockResolvedValue({ ok: true });
});
afterEach(() => vi.unstubAllGlobals());

describe.each(Object.entries(methods))('passkey offer after sign-in by %s', (_, signIn) => {
	it('one click adds the passkey with the proof and leads on', async () => {
		result.value = { ok: true, passkeyProof: 'proof' };
		const body = await signIn();
		await see(body, '[data-testid="passkey-offer-add"]');
		expect(api.enrolPasskey).not.toHaveBeenCalled();
		await trigger(body, '[data-testid="passkey-offer-add"]', 'click');
		await vi.waitFor(() => expect(left()).toBeGreaterThan(0));
		expect(api.confirmMailboxGrant.mock.calls).toEqual([['proof']]);
		expect(api.enrolPasskey).toHaveBeenCalledTimes(1);
		expect(api.requestGrantWithPassword).not.toHaveBeenCalled();
	});

	it('no proof, no offer', async () => {
		result.value = { ok: true };
		const body = await signIn();
		if (_ === 'google' || _ === 'apple' || _ === 'code') await new Promise((resolve) => setTimeout(resolve, 100));
		else await vi.waitFor(() => expect(left()).toBeGreaterThan(0));
		expect(body.querySelector('[data-testid="passkey-offer"]')).toBeFalsy();
		expect(api.listPasskeys).not.toHaveBeenCalled();
	});
});
