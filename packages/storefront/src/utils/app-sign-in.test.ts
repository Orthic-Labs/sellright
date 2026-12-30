import { describe, expect, it, vi } from 'vitest';
import { appSignInPath, askAppSignIn, readAppSignInAsk } from './app-sign-in';

const PATH = '/api/account/v1/session/app';
const ASK = { redirect_uri: 'http://127.0.0.1:52011/signed-in', code_challenge: 'c+/=x', state: 's 1&2' };

describe('appSignInPath', () => {
	it('is there only for a path under /api/ in a build without outside scripts', () => {
		expect(appSignInPath(PATH, true)).toBe(PATH);
		expect(appSignInPath(PATH, false)).toBeNull();
		for (const raw of [undefined, '', '//evil.example/api/x', 'https://evil.example/api/x', '/v1/shop/auth/me', '/api/../v1/shop', '/api/a?b=c']) expect(appSignInPath(raw, true)).toBeNull();
	});
});

describe('readAppSignInAsk', () => {
	it('gives the values as the app wrote them', () => expect(readAppSignInAsk(`?${new URLSearchParams(ASK)}`)).toEqual(ASK));
	it('refuses a value that is missing, empty or there twice', () => {
		for (const name of Object.keys(ASK)) {
			const q = new URLSearchParams(ASK);
			q.append(name, 'second');
			expect(readAppSignInAsk(`?${q}`)).toBeNull();
			q.delete(name);
			expect(readAppSignInAsk(`?${q}`)).toBeNull();
			q.set(name, '');
			expect(readAppSignInAsk(`?${q}`)).toBeNull();
		}
	});
});

describe('askAppSignIn', () => {
	const answer = (status: number, body: unknown) => vi.fn(async () => new Response(JSON.stringify(body), { status })) as unknown as typeof fetch & ReturnType<typeof vi.fn>;
	it('sends the three values and nothing else, and gives the address back unchanged', async () => {
		const send = answer(200, { return_to: 'http://127.0.0.1:52011/signed-in?code=x' });
		expect(await askAppSignIn(PATH, ASK, send)).toEqual({ kind: 'go', to: 'http://127.0.0.1:52011/signed-in?code=x' });
		const [url, init] = send.mock.calls[0]!;
		expect(url).toBe(PATH);
		expect(JSON.parse(init.body)).toEqual(ASK);
		expect(init).toMatchObject({ method: 'POST', credentials: 'same-origin', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer' });
	});
	it('says what each refusal means', async () => {
		for (const [status, body, kind] of [[400, {}, 'bad-link'], [401, {}, 'signed-out'], [403, { error: 'email_unverified' }, 'unverified'], [403, { error: 'origin' }, 'later'], [429, {}, 'later'], [500, {}, 'later'], [200, {}, 'later'], [200, null, 'later'], [200, { return_to: '' }, 'later']] as const)
			expect(await askAppSignIn(PATH, ASK, answer(status, body))).toEqual({ kind });
		expect(await askAppSignIn(PATH, ASK, (async () => { throw new TypeError('offline'); }) as typeof fetch)).toEqual({ kind: 'later' });
	});
});
