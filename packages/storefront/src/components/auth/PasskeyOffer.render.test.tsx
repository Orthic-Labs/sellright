import { $, component$ } from '@qwik.dev/core';
import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { beforeEach, describe, expect, it, vi } from 'vitest';

// Every way out of the offer leads on.
const { api, done } = vi.hoisted(() => ({
	api: { requestGrantWithPassword: vi.fn(), confirmMailboxGrant: vi.fn(), passkeyOptions: vi.fn(), enrolPasskey: vi.fn(), listPasskeys: vi.fn() },
	done: vi.fn(),
}));
vi.mock('~/providers/shop/account/passkeys', () => api);

const { PasskeyOffer } = await import('./PasskeyOffer');
const Host = component$<{ password?: string; proof?: string }>(({ password, proof }) => <PasskeyOffer password={password} proof={proof} onDone$={$(() => done())} />);

const open = async (password?: string, proof?: string) => {
	const { document } = await ssrRenderToDom(<Host password={password} proof={proof} />, {});
	const click = (id: string) => trigger(document.body, `[data-testid="passkey-offer-${id}"]`, 'click');
	return { document, click };
};
const leftOnce = () => vi.waitFor(() => expect(done).toHaveBeenCalledTimes(1), { timeout: 8000 });

beforeEach(() => {
	done.mockReset();
	api.requestGrantWithPassword.mockReset().mockResolvedValue({ ok: true, grant: 'g' });
	api.passkeyOptions.mockReset().mockImplementation(async (grant: string) => ({ ok: true, options: { challenge: grant } }));
	api.enrolPasskey.mockReset().mockResolvedValue({ ok: true });
	api.confirmMailboxGrant.mockReset().mockResolvedValue({ ok: true, grant: 'from-proof' });
});

describe('passkey offer step', () => {
	it('says what it is for', async () => {
		const { document } = await open();
		expect(document.body.innerHTML).toContain('Sign in faster next time');
		expect(document.body.innerHTML).toContain('Add a passkey so you can sign in with your fingerprint, face or device PIN.');
		expect(document.body.innerHTML).toContain('Not now');
	});

	it('"Not now" leads on and is remembered', async () => {
		const { click } = await open('secret');
		await click('skip');
		await leftOnce();
		expect(api.enrolPasskey).not.toHaveBeenCalled();
	});

	it('adds a passkey against the password just typed, then leads on', async () => {
		const { click } = await open('secret');
		await click('add');
		await leftOnce();
		expect(api.requestGrantWithPassword).toHaveBeenCalledWith('secret');
		expect(api.enrolPasskey.mock.calls[0][0]).toEqual({ challenge: 'g' });
	});

	it('a cancelled prompt leads on at once', async () => {
		api.enrolPasskey.mockResolvedValue({ ok: false, code: 'CANCELLED', message: 'cancelled', cancelled: true });
		const { click } = await open('secret');
		await click('add');
		await leftOnce();
	});

	it('an error is shown briefly, then leads on', async () => {
		api.requestGrantWithPassword.mockResolvedValue({ ok: false, code: 'UNKNOWN', message: 'No luck' });
		const { document, click } = await open('secret');
		void click('add');
		await vi.waitFor(() => expect(document.body.innerHTML).toContain('No luck'));
		await leftOnce();
		expect(api.enrolPasskey).not.toHaveBeenCalled();
	});

	it('adds a passkey with the proof of the sign-in: one click, no password, no mail', async () => {
		const { document, click } = await open(undefined, 'the-proof');
		expect(document.querySelector('input')).toBeFalsy();
		await click('add');
		await leftOnce();
		expect(api.confirmMailboxGrant).toHaveBeenCalledWith('the-proof');
		expect(api.enrolPasskey.mock.calls[0][0]).toEqual({ challenge: 'from-proof' });
		expect(api.confirmMailboxGrant, 'the proof counts once').toHaveBeenCalledTimes(1);
		expect(api.requestGrantWithPassword).not.toHaveBeenCalled();
	});

	it('a proof that no longer counts leads on without a passkey', async () => {
		api.confirmMailboxGrant.mockResolvedValue({ ok: false, code: 'CEREMONY_INVALID', message: 'Expired' });
		const { document, click } = await open(undefined, 'old-proof');
		void click('add');
		await vi.waitFor(() => expect(document.body.innerHTML).toContain('Expired'));
		await leftOnce();
		expect(api.enrolPasskey).not.toHaveBeenCalled();
	});
});
