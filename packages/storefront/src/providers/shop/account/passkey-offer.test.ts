import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dismissPasskeyOffer, OFFER_WAIT_MS, passkeyOfferDue, platformAuthenticator } from './passkey-offer';

const { listPasskeys } = vi.hoisted(() => ({ listPasskeys: vi.fn() }));
vi.mock('./passkeys', () => ({ listPasskeys }));

const yes = Promise.resolve(true);

beforeEach(() => {
	localStorage.clear();
	window.history.replaceState(null, '', '/sign-in');
	listPasskeys.mockReset().mockResolvedValue({ ok: true, items: [] });
});
afterEach(() => { vi.useRealTimers(); vi.unstubAllGlobals(); });

describe('passkey offer', () => {
	it('is due for a store with passkeys, a device that can hold one and an account without one', async () => {
		expect(await passkeyOfferDue(true, yes)).toBe(true);
	});

	it('is not due otherwise', async () => {
		expect(await passkeyOfferDue(false, yes)).toBe(false);
		expect(await passkeyOfferDue(undefined, yes)).toBe(false);
		expect(await passkeyOfferDue(true, Promise.resolve(false))).toBe(false);
		listPasskeys.mockResolvedValue({ ok: true, items: [{ id: 'p' }] });
		expect(await passkeyOfferDue(true, yes)).toBe(false);
		listPasskeys.mockResolvedValue({ ok: false, code: 'UNKNOWN', message: 'x' });
		expect(await passkeyOfferDue(true, yes)).toBe(false);
		listPasskeys.mockRejectedValue(new Error('down'));
		expect(await passkeyOfferDue(true, yes)).toBe(false);
	});

	it('is skipped for a sign-in that came for a page of the shop, not for the account home', async () => {
		window.history.replaceState(null, '', '/sign-in?next=%2Fcheckout%2F');
		expect(await passkeyOfferDue(true, yes)).toBe(false);
		expect(listPasskeys).not.toHaveBeenCalled();
		window.history.replaceState(null, '', '/sign-in?next=%2Faccount');
		expect(await passkeyOfferDue(true, yes)).toBe(true);
	});

	it('stays dismissed in this browser, and blocked storage breaks nothing', async () => {
		dismissPasskeyOffer();
		expect(await passkeyOfferDue(true, yes)).toBe(false);
		vi.stubGlobal('localStorage', { getItem: () => { throw new Error('blocked'); }, setItem: () => { throw new Error('blocked'); } });
		expect(() => dismissPasskeyOffer()).not.toThrow();
		expect(await passkeyOfferDue(true, yes)).toBe(true);
	});

	it('gives up after 400 ms when the answers do not come', async () => {
		vi.useFakeTimers();
		expect(OFFER_WAIT_MS).toBe(400);
		for (const [platform, list] of [[new Promise<boolean>(() => {}), Promise.resolve({ ok: true, items: [] })], [yes, new Promise(() => {})]] as const) {
			listPasskeys.mockReturnValue(list);
			let due: boolean | undefined;
			void passkeyOfferDue(true, platform).then((v) => (due = v));
			await vi.advanceTimersByTimeAsync(399);
			expect(due).toBeUndefined();
			await vi.advanceTimersByTimeAsync(1);
			expect(due).toBe(false);
		}
	});

	it('takes a browser without the question as a device that cannot', async () => {
		expect(await platformAuthenticator()).toBe(false);
		vi.stubGlobal('PublicKeyCredential', { isUserVerifyingPlatformAuthenticatorAvailable: async () => true });
		expect(await platformAuthenticator()).toBe(true);
	});
});
