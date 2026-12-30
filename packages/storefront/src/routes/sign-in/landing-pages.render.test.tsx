import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { describe, expect, it, vi } from 'vitest';

// The two pages an emailed link opens leave for the server-given address without asking for the shop's config.
const { getShopConfig } = vi.hoisted(() => ({ getShopConfig: vi.fn(() => new Promise(() => {})) }));
vi.mock('~/providers/shop/config', () => ({ getShopConfig }));
vi.mock('~/utils/sign-in-config.loader', () => ({ useSignInConfig: () => ({ value: { passkeys: true, magicLink: false, afterSignInUrl: 'https://example.com/welcome' } }) }));
vi.mock('~/providers/shop/account/account', () => ({ consumeMagicLink: async () => ({ ok: true }) }));
vi.mock('~/providers/shop/account/google-auth', () => ({ confirmFederatedSignIn: async () => ({ ok: true }) }));
vi.mock('~/platform/gateway', () => ({ XCircleIcon: () => null }));

const { default: MagicLink } = await import('../account/magic-link/index@public');
const { default: Confirm } = await import('./confirm/index');

const browser = () => {
	const location = { search: '?token=t', pathname: '/x', assign: vi.fn(), replace: vi.fn(), href: '' };
	vi.stubGlobal('window', Object.assign(globalThis.window ?? {}, { location }));
	return location;
};

describe('pages an emailed link opens', () => {
	it('the sign-in link page', async () => {
		const location = browser();
		const { document } = await ssrRenderToDom(<MagicLink />, {});
		await trigger(document.body, '[q-e\\:qvisible]', 'qvisible');
		await vi.waitFor(() => expect(location.replace).toHaveBeenCalledWith('https://example.com/welcome'));
		expect(getShopConfig).not.toHaveBeenCalled();
		vi.unstubAllGlobals();
	});

	it('the confirm page', async () => {
		const location = browser();
		const { document } = await ssrRenderToDom(<Confirm />, {});
		await trigger(document.body, '[q-e\\:qvisible]', 'qvisible');
		await trigger(document.body, '#confirm-sign-in', 'click');
		await vi.waitFor(() => expect(location.assign).toHaveBeenCalledWith('https://example.com/welcome'));
		expect(getShopConfig).not.toHaveBeenCalled();
		vi.unstubAllGlobals();
	});
});
