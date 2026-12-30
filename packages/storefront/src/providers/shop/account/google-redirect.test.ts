import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { GOOGLE_CANCELLED, GOOGLE_FAILED, GOOGLE_REDIRECT_KEY, startGoogleRedirect, takeGoogleReturn } from './google-redirect';

const start = (back = {}) => {
	const go = vi.fn();
	startGoogleRedirect('client-1', back, go);
	return new URL(go.mock.calls[0]![0] as string);
};
const arrive = (fragment: string) => window.history.replaceState(null, '', `/sign-in/google/${fragment}`);

beforeEach(() => sessionStorage.clear());
afterEach(() => vi.restoreAllMocks());

describe('Google sign-in by redirect', () => {
	it('goes to Google asking for an ID token in the fragment, with fresh 32-byte state and nonce', () => {
		const url = start({ next: '/account/orders' });
		expect(url.origin + url.pathname).toBe('https://accounts.google.com/o/oauth2/v2/auth');
		const q = Object.fromEntries(url.searchParams);
		expect(q).toMatchObject({ response_type: 'id_token', response_mode: 'fragment', scope: 'openid email profile', prompt: 'select_account', client_id: 'client-1', redirect_uri: `${window.location.origin}/sign-in/google/` });
		expect(q).not.toHaveProperty('client_secret');
		for (const value of [q.state, q.nonce]) expect(value).toMatch(/^[\w-]{43}$/);
		expect(q.state).not.toBe(q.nonce);
		expect(JSON.parse(sessionStorage.getItem(GOOGLE_REDIRECT_KEY)!)).toEqual({ state: q.state, nonce: q.nonce, next: '/account/orders' });
		expect(start().searchParams.get('state')).not.toBe(q.state);
	});

	it('takes the answer once: the address is emptied, the stored values are used up, nothing is logged', () => {
		const logs = (['log', 'info', 'warn', 'error', 'debug'] as const).map((m) => vi.spyOn(console, m));
		const q = start({ page: '/shop/?x=1' }).searchParams;
		arrive(`#state=${q.get('state')}&id_token=the-token`);
		expect(takeGoogleReturn()).toEqual({ ok: true, credential: 'the-token', nonce: q.get('nonce'), next: null, page: '/shop/?x=1' });
		expect(window.location.hash).toBe('');
		expect(sessionStorage.getItem(GOOGLE_REDIRECT_KEY)).toBeNull();
		arrive(`#state=${q.get('state')}&id_token=the-token`);
		expect(takeGoogleReturn()).toMatchObject({ ok: false, message: GOOGLE_FAILED });
		for (const log of logs) expect(log).not.toHaveBeenCalled();
	});

	it('refuses a wrong or missing state, a visit without a fragment, and a refusal at Google', () => {
		for (const fragment of ['#state=nope&id_token=t', '#id_token=t', '']) {
			start();
			arrive(fragment);
			expect(takeGoogleReturn(), fragment).toMatchObject({ ok: false, message: GOOGLE_FAILED });
			expect(window.location.hash).toBe('');
		}
		const state = start().searchParams.get('state');
		arrive(`#state=${state}&error=access_denied`);
		expect(takeGoogleReturn()).toMatchObject({ ok: false, message: GOOGLE_CANCELLED });
		arrive('#state=&id_token=t');
		expect(takeGoogleReturn()).toMatchObject({ ok: false });
	});

	it('returns only to a path of the shop', () => {
		const q = start({ next: '//evil.example/x', page: 'https://evil.example' }).searchParams;
		arrive(`#state=${q.get('state')}&id_token=t`);
		expect(takeGoogleReturn()).toMatchObject({ ok: true, next: null, page: null });
	});
});
