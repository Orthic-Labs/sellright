import { describe, expect, it, vi } from 'vitest';
import { appMayReturnTo, appSignInPath, askAppSignIn, readAppSignInAsk, SIGN_IN_ADDRESS_SCRIPT, sharedSignIn, appPageForCustomer, signInInstead } from './app-sign-in';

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
	it('gives the values as the app wrote them', () => expect(readAppSignInAsk(`?${new URLSearchParams(ASK)}`, 'shop.test')).toEqual(ASK));
	it('refuses a value that is missing, empty or there twice', () => {
		for (const name of Object.keys(ASK)) {
			const q = new URLSearchParams(ASK);
			q.append(name, 'second');
			expect(readAppSignInAsk(`?${q}`, 'shop.test')).toBeNull();
			q.delete(name);
			expect(readAppSignInAsk(`?${q}`, 'shop.test')).toBeNull();
			q.set(name, '');
			expect(readAppSignInAsk(`?${q}`, 'shop.test')).toBeNull();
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

describe('the way back to the app', () => {
	it('is a port of this computer or the site\'s own page', () => {
		for (const good of ['http://127.0.0.1:52011/signed-in', 'https://shop.test/signed-in/app']) expect(appMayReturnTo(good, 'shop.test'), good).toBe(true);
		for (const bad of ['https://evil.example/signed-in', 'https://evil.example/signed-in/app', 'http://127.0.0.1:80/signed-in', 'http://127.0.0.1:99999/signed-in', 'http://localhost:52011/signed-in', 'http://127.0.0.1:52011/signed-in?x', 'http://127.0.0.1:52011@evil.example/signed-in', 'javascript:alert(1)']) expect(appMayReturnTo(bad, 'shop.test'), bad).toBe(false);
	});
});

describe('signInInstead', () => {
	const url = `/sign-in/app?${new URLSearchParams(ASK)}`;
	const to = `/sign-in/?next=${encodeURIComponent(`/sign-in/app/?${new URLSearchParams(ASK)}`)}`;
	it('signed out: the sign-in, leading back; the script in the page gives the browser the same address', () => {
		expect(signInInstead('GET', url, 'shop.test', undefined, PATH)).toBe(to);
		const replaced: string[] = [];
		new Function('location', 'history', 'document', SIGN_IN_ADDRESS_SCRIPT)({ origin: 'https://shop.test', pathname: '/sign-in/app', search: url.slice(url.indexOf('?')) }, { state: null, replaceState: (_: unknown, __: string, u: string) => replaced.push(u) }, { documentElement: { classList: { add: () => {} } } });
		expect(replaced).toEqual([to]);
	});
	it('new=1, and only that, puts the form for a new account first, in both', () => {
		const fresh = `${url}&new=1`;
		const at = signInInstead('GET', fresh, 'shop.test', undefined, PATH);
		expect(at).toMatch(/^\/sign-in\/\?view=signup&next=/);
		const replaced: string[] = [];
		new Function('location', 'history', 'document', SIGN_IN_ADDRESS_SCRIPT)({ origin: 'https://shop.test', pathname: '/sign-in/app', search: fresh.slice(fresh.indexOf('?')) }, { state: null, replaceState: (_: unknown, __: string, u: string) => replaced.push(u) }, { documentElement: { classList: { add: () => {} } } });
		expect(replaced).toEqual([at]);
		expect(signInInstead('GET', `${url}&new=2`, 'shop.test', undefined, PATH)).toMatch(/^\/sign-in\/\?next=/);
	});
	it('/sign-in/app/new is the same as new=1; the shared page says nothing about who asked', () => {
		const q = url.slice(url.indexOf('?'));
		expect(signInInstead('GET', `/sign-in/app/new${q}`, 'shop.test', undefined, PATH)).toBe(to.replace('?next', '?view=signup&next'));
		expect(sharedSignIn('GET', url, 'other=1', PATH)).toBe('/sign-in/');
		expect(sharedSignIn('GET', `/sign-in/app/new${q}`, undefined, PATH)).toBe('/sign-in/?view=signup');
		expect(sharedSignIn('GET', url, '__Host-sr_cust=x', PATH)).toBeNull();
		expect(sharedSignIn('GET', `${url}&new=1`, undefined, PATH)).toBeNull();
		expect(sharedSignIn('GET', '/sign-in/app/?refused=1', undefined, PATH)).toBeNull();
		const gone: string[] = [];
		new Function('location', 'history', 'document', SIGN_IN_ADDRESS_SCRIPT)({ origin: 'https://shop.test', pathname: '/sign-in/app/', search: q.replace('127.0.0.1', 'evil.example'), replace: (u: string) => gone.push(u) }, { state: null, replaceState: () => {} }, { documentElement: { classList: { add: () => {} } } });
		expect(gone).toEqual(['/sign-in/app/?refused=1']);
		expect(appPageForCustomer('GET', `/sign-in/app/new${q}`, '__Host-sr_cust=x', PATH)).toBe(`/sign-in/app/${q}`);
		expect(appPageForCustomer('GET', url, '__Host-sr_cust=x', PATH)).toBeNull();
	});
	it('with a session cookie, a link from elsewhere, another page or no service: nothing', () => {
		expect(signInInstead('GET', url, 'shop.test', 'a=b; __Host-sr_cust=x', PATH)).toBeNull();
		expect(signInInstead('GET', url.replace('127.0.0.1', 'evil.example'), 'shop.test', '', PATH)).toBeNull();
		expect(signInInstead('GET', url.replace('/sign-in/app', '/sign-in/'), 'shop.test', '', PATH)).toBeNull();
		expect(signInInstead('POST', url, 'shop.test', '', PATH)).toBeNull();
		expect(signInInstead('GET', url, 'shop.test', '', null)).toBeNull();
	});
});
