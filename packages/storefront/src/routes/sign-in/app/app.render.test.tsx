import { ssrRenderToDom } from '@qwik.dev/core/testing';
import { afterAll, describe, expect, it, vi } from 'vitest';

vi.hoisted(() => { vi.stubEnv('VITE_NO_OUTSIDE_SCRIPTS', '1'); vi.stubEnv('VITE_APP_SIGN_IN_PATH', '/api/account/v1/session/app'); });
vi.mock('~/routes/layout', () => ({ useStoreIdentityLoader: () => ({ value: { identity: { storeName: 'Shop' } } }) }));
vi.mock('../../[...catchall]/index', () => ({ notFoundMarkup: () => <p>not found</p> }));

const page = await import('./index');
const back = await import('../../signed-in/app/index');
afterAll(() => vi.unstubAllEnvs());

const headersOf = (onRequest: unknown) => {
	const headers = new Headers(), status = vi.fn();
	(onRequest as (e: unknown) => void)({ headers, status });
	return { referrer: headers.get('Referrer-Policy'), status: status.mock.calls };
};

describe('/sign-in/app and /signed-in/app', () => {
	it('come from the server without a button: who is signed in is not known yet', async () => {
		const { document } = await ssrRenderToDom(<page.default />, {});
		expect(document.querySelector('[data-testid="app-sign-in"]')!.getAttribute('data-step')).toBe('loading');
		expect(document.querySelector('button, form')).toBeFalsy();
		expect((await ssrRenderToDom(<back.default />, {})).document.body.textContent).toContain('Go back to the app');
	});
	it('send no referrer, and do not exist in a shop that has not set the service', () => {
		for (const r of [page.onRequest, back.onRequest]) expect(headersOf(r)).toEqual({ referrer: 'no-referrer', status: [] });
		vi.stubEnv('VITE_APP_SIGN_IN_PATH', '');
		for (const r of [page.onRequest, back.onRequest]) expect(headersOf(r).status).toEqual([[404]]);
		vi.stubEnv('VITE_APP_SIGN_IN_PATH', '/api/account/v1/session/app');
	});
});
