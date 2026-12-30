import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { afterAll, describe, expect, it, vi } from 'vitest';

vi.hoisted(() => { vi.stubEnv('VITE_NO_OUTSIDE_SCRIPTS', '1'); vi.stubEnv('VITE_APP_SIGN_IN_PATH', '/api/account/v1/session/app'); });
vi.mock('~/routes/layout', () => ({ useStoreIdentityLoader: () => ({ value: { identity: { storeName: 'Shop' } } }) }));
const me = vi.hoisted(() => vi.fn());
vi.mock('~/providers/shop/account/bootstrap.server', () => ({ bootstrapCustomer: me }));
vi.mock('../../[...catchall]/index', () => ({ notFoundMarkup: () => <p>not found</p> }));

const page = await import('./index');
const back = await import('../../signed-in/app/index');
afterAll(() => vi.unstubAllEnvs());

const headersOf = async (onRequest: unknown, search = '', cookies: Record<string, string> = {}) => {
	const headers = new Headers(), status = vi.fn();
	const sent: string[] = [];
	await (onRequest as (e: unknown) => Promise<void> | void)({ headers, status, method: 'GET', url: new URL(`https://shop.test/sign-in/app/${search}`), sharedMap: new Map(), cookie: { get: (n: string) => (cookies[n] ? { value: cookies[n] } : null) }, redirect: (_: number, to: string) => { sent.push(to); return new Error('redirect'); } })?.catch((e: Error) => { if (e.message !== 'redirect') throw e; });
	return { referrer: headers.get('Referrer-Policy'), status: status.mock.calls, sent };
};

describe('/sign-in/app and /signed-in/app', () => {
	const ASK = '?redirect_uri=http%3A%2F%2F127.0.0.1%3A52011%2Fsigned-in&code_challenge=c&state=s';
	it('signed out: the server goes to the sign-in at once, and it leads back here', async () => {
		const { sent } = await headersOf(page.onRequest, ASK);
		expect(sent).toEqual([`/sign-in/?next=${encodeURIComponent('/sign-in/app/' + ASK)}`]);
		expect(me).not.toHaveBeenCalled();
	});
	it('a session that has ended goes there too; a shop that does not answer does not', async () => {
		me.mockRejectedValueOnce(Object.assign(new Error('x'), { status: 401 }));
		expect((await headersOf(page.onRequest, ASK, { '__Host-sr_cust': 'old' })).sent).toHaveLength(1);
		me.mockRejectedValueOnce(Object.assign(new Error('x'), { status: 503 }));
		expect((await headersOf(page.onRequest, ASK, { '__Host-sr_cust': 'x' })).sent).toEqual([]);
	});
	it('not handed over: a press brings a new answer to the same question; without one there is no button', async () => {
		vi.stubGlobal('sessionStorage', { getItem: () => null, setItem: vi.fn(), removeItem: vi.fn() });
		const { document: bare } = await ssrRenderToDom(<back.default />, {});
		await trigger(bare.body, '[q-e\\:qinit],[q-d\\:qinit]', 'qinit');
		expect(bare.body.textContent).toContain('Go back to the Shop app');
		expect(bare.querySelector('button')).toBeFalsy();
		vi.unstubAllGlobals();
	});
	it('the question being waited on: only this tab, an hour, and a way back of ours', async () => {
		const { askedByApp } = await import('~/utils/app-sign-in');
		const kept = (value: unknown) => vi.stubGlobal('sessionStorage', { getItem: () => JSON.stringify(value) });
		vi.stubGlobal('window', { location: { host: 'shop.test' } });
		kept({ search: ASK, at: Date.now() }); expect(askedByApp()).toBe(ASK);
		kept({ search: ASK, at: Date.now() - 3_600_001 }); expect(askedByApp()).toBeNull();
		kept({ search: ASK.replace('127.0.0.1', '10.0.0.1'), at: Date.now() }); expect(askedByApp()).toBeNull();
		vi.unstubAllGlobals();
	});
	it('send no referrer, and do not exist in a shop that has not set the service', async () => {
		for (const r of [page.onRequest, back.onRequest]) expect(await headersOf(r)).toEqual({ referrer: 'no-referrer', status: [], sent: [] });
		vi.stubEnv('VITE_APP_SIGN_IN_PATH', '');
		for (const r of [page.onRequest, back.onRequest]) expect((await headersOf(r)).status).toEqual([[404]]);
		vi.stubEnv('VITE_APP_SIGN_IN_PATH', '/api/account/v1/session/app');
	});
});
