import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// /sign-in/google/: Google's answer signs in as any other method does (passkey offer, return address), a refusal leads back.
const { ret, loginWithGoogle, listPasskeys } = vi.hoisted(() => ({ ret: { value: {} as Record<string, unknown> }, loginWithGoogle: vi.fn(), listPasskeys: vi.fn() }));
vi.mock('~/providers/shop/account/google-redirect', () => ({ takeGoogleReturn: () => ret.value }));
vi.mock('~/providers/shop/account/google-auth', () => ({ loginWithGoogle: (...a: unknown[]) => loginWithGoogle(...a) }));
vi.mock('~/providers/shop/account/passkeys', () => ({ listPasskeys, confirmMailboxGrant: async () => ({ ok: false, message: '', cancelled: true }), requestGrantWithPassword: vi.fn(), passkeyOptions: vi.fn(), enrolPasskey: vi.fn() }));
vi.mock('~/utils/sign-in-config.loader', () => ({ useSignInConfig: () => ({ value: { passkeys: true, magicLink: false, afterSignInUrl: null } }) }));

const { default: Return } = await import('./index');
let location: { search: string; pathname: string; assign: ReturnType<typeof vi.fn> };

beforeEach(() => {
	location = { search: '', pathname: '/sign-in/google/', assign: vi.fn() };
	vi.stubGlobal('window', Object.assign(globalThis.window ?? {}, {
		location,
		history: { state: null, replaceState: (_: unknown, __: string, url: string) => (location.search = url.slice(url.indexOf('?'))) },
		PublicKeyCredential: { isUserVerifyingPlatformAuthenticatorAvailable: async () => true },
	}));
	loginWithGoogle.mockReset().mockResolvedValue({ ok: true, passkeyProof: 'proof' });
	listPasskeys.mockReset().mockResolvedValue({ ok: true, items: [] });
});
afterEach(() => vi.unstubAllGlobals());

const open = async () => {
	const { document } = await ssrRenderToDom(<Return />, {});
	await trigger(document.body, '[q-d\\:qinit]', 'd:qinit');
	return document.body;
};
const see = (body: HTMLElement, selector: string) => vi.waitFor(() => expect(body.querySelector(selector)).toBeTruthy(), { timeout: 10_000 });

describe('/sign-in/google/', () => {
	it('sends the token with its nonce and offers a passkey', async () => {
		ret.value = { ok: true, credential: 't', nonce: 'n', next: null, page: '/shop/?x=1' };
		const body = await open();
		await see(body, '[data-testid="passkey-offer"]');
		expect(loginWithGoogle.mock.calls).toEqual([['t', 'n']]);
	});

	it('goes back to the page the modal was opened on', async () => {
		ret.value = { ok: true, credential: 't', nonce: 'n', next: null, page: '/shop/?x=1' };
		loginWithGoogle.mockResolvedValue({ ok: true });
		await open();
		await vi.waitFor(() => expect(location.assign).toHaveBeenCalledWith('/shop/?x=1'));
	});

	it('a `next` wins and brings no offer', async () => {
		ret.value = { ok: true, credential: 't', nonce: 'n', next: '/checkout/', page: null };
		await open();
		await vi.waitFor(() => expect(location.assign).toHaveBeenCalledWith('/checkout/'));
		expect(listPasskeys).not.toHaveBeenCalled();
	});

	it('a refusal shows its reason and the way back, and signs nobody in', async () => {
		ret.value = { ok: false, message: 'Google sign-in was cancelled.', next: null, page: '/shop/' };
		const body = await open();
		await see(body, '#back-to-sign-in');
		expect(body.textContent).toContain('cancelled');
		expect(body.querySelector('#back-to-sign-in')!.getAttribute('href')).toBe('/sign-in?next=%2Fshop%2F');
		expect(loginWithGoogle).not.toHaveBeenCalled();
	});

	it('the confirmation mail case is a message, not a sign-in', async () => {
		ret.value = { ok: true, credential: 't', nonce: 'n' };
		loginWithGoogle.mockResolvedValue({ ok: false, code: 'unknown', message: 'Check your email' });
		const body = await open();
		await see(body, '#back-to-sign-in');
		expect(body.textContent).toContain('Check your email');
		expect(location.assign).not.toHaveBeenCalled();
	});
});
