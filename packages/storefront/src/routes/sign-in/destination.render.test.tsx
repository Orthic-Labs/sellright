import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// The real sign-in page: `?view=signup` is server-rendered as the sign-up form, and a sign-in leaves for the store's address.
const { search, navigate, assign, getShopConfig } = vi.hoisted(() => ({ search: { value: '' }, navigate: vi.fn(), assign: vi.fn(), getShopConfig: vi.fn() }));
vi.mock('~/providers/shop/account/passkeys', () => ({ loginWithPasskey: async () => ({ ok: true }) }));
vi.mock('~/providers/shop/checkout/checkout', () => ({ getShopConfig: () => getShopConfig() }));
vi.mock('~/providers/shop/config', () => ({ getShopConfig: () => getShopConfig() }));
// The address is the server's: the browser's config never holds it here.
vi.mock('~/utils/sign-in-config.loader', () => ({ useSignInConfig: () => ({ value: { passkeys: true, magicLink: false, afterSignInUrl: 'https://example.com/welcome' } }) }));
vi.mock('@simplewebauthn/browser', () => ({ browserSupportsWebAuthn: () => true }));
vi.mock('@qwik.dev/router', async () => {
	const { inlinedQrl } = await import('@qwik.dev/core');
	const nav = inlinedQrl((...a: unknown[]) => navigate(...a), 'test_navigate_after');
	return {
		routeLoader$: () => () => ({ value: '' }), routeLoaderQrl: () => () => ({ value: '' }), useNavigate: () => nav, Link: () => null,
		useLocation: () => ({ url: new URL(`https://shop.test/sign-in/${search.value}`) }),
	};
});
vi.mock('~/utils/social-sign-in.server', () => ({ socialSignInIdsForHost: async () => ({ google: '', apple: '' }) }));
vi.mock('~/utils/trusted-request.server', () => ({ validatedRequestHost: () => 'shop.test' }));
vi.mock('~/components/auth/SignInError', () => ({ SignInError: () => null }));
vi.mock('./seo', () => ({ head: {} }));

const { default: SignIn } = await import('./index');
const heading = async (query: string) => {
	search.value = query;
	return (await ssrRenderToDom(<SignIn />, {})).document.querySelector('h1')?.textContent;
};

beforeEach(() => { navigate.mockReset(); assign.mockReset(); getShopConfig.mockReset().mockResolvedValue({ auth: { passkeys: true } }); });

describe('sign-in page', () => {
	it('opens the sign-up form for ?view=signup and sign-in for anything else, in the server render', async () => {
		expect(await heading('?view=signup')).toBe('Create your account');
		for (const query of ['', '?view=signin', '?view=SIGNUP', '?view=success', '?view=']) expect(await heading(query), query).toBe('Sign in');
	});

	it('leaves for the server-given address with a full page load, asking for no config to leave', async () => {
		vi.stubGlobal('window', Object.assign(globalThis.window ?? {}, { location: { pathname: '/sign-in/', search: '', assign } }));
		search.value = '';
		const { document } = await ssrRenderToDom(<SignIn />, {});
		await trigger(document.body, '[q-e\\:qvisible]', 'qvisible');
		await vi.waitFor(() => expect(document.querySelector('[data-testid="passkey-signin-button"]')).toBeTruthy(), { timeout: 10_000 });
		// From here on a config request would never answer: leaving must need none.
		getShopConfig.mockReset().mockReturnValue(new Promise(() => {}));
		await trigger(document.body, '[data-testid="passkey-signin-button"]', 'click');
		await vi.waitFor(() => expect(assign).toHaveBeenCalledWith('https://example.com/welcome'));
		expect(navigate).not.toHaveBeenCalled();
		expect(getShopConfig).not.toHaveBeenCalled();
		vi.unstubAllGlobals();
	});
});
