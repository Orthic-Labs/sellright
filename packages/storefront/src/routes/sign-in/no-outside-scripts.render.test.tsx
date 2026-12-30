import { ssrRenderToDom } from '@qwik.dev/core/testing';
import { afterAll, describe, expect, it, vi } from 'vitest';

// A build with no outside script: the sign-in page (and so /login, the same component) names no outside host.
vi.hoisted(() => vi.stubEnv('VITE_NO_OUTSIDE_SCRIPTS', '1'));
vi.mock('~/utils/sign-in-config.loader', () => ({ useSignInConfig: () => ({ value: { passkeys: true, magicLink: true, afterSignInUrl: null } }) }));
vi.mock('@qwik.dev/router', async () => {
	const { inlinedQrl } = await import('@qwik.dev/core');
	const nav = inlinedQrl(() => {}, 'test_navigate_strict');
	let n = 0;
	const loader = () => {
		const google = n++ === 0;
		return () => ({ value: google ? 'g.apps.example' : '' });
	};
	return { routeLoader$: loader, routeLoaderQrl: loader, useNavigate: () => nav, Link: () => null, useLocation: () => ({ url: new URL('https://shop.test/login/') }) };
});
vi.mock('./seo', () => ({ head: {} }));

const { default: SignIn } = await import('./index');
const { default: Login } = await import('../login/index');
afterAll(() => vi.unstubAllEnvs());

describe('without outside script', () => {
	it('/login is the sign-in page, with our own Google button and no outside host in the HTML', async () => {
		expect(Login).toBe(SignIn);
		const { document } = await ssrRenderToDom(<Login />, {});
		const button = document.querySelector('#google-signin-button')!;
		expect(button.tagName).toBe('BUTTON');
		expect(button.textContent).toContain('Continue with Google');
		expect(document.querySelector('link[rel="preload"]')).toBeFalsy();
		const hosts = [...document.documentElement.outerHTML.matchAll(/(?:https?:)?\/\/([a-z0-9-]+(?:\.[a-z0-9-]+)+)/gi)].map((m) => m[1]).filter((h) => h !== 'www.w3.org' && h !== 'shop.test');
		expect(hosts).toEqual([]);
	});
});
