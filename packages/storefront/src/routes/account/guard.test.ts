import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it, vi } from 'vitest';
import { safeNextPath, signInDestination } from '~/utils/sign-in-next';

// The account guard: a signed-out visitor is sent to sign in and, from a page other than the account home, back to it.
vi.mock('~/providers/shop/account/bootstrap.server', () => ({ bootstrapCustomer: async () => { throw Object.assign(new Error('signed out'), { status: 401 }); } }));
vi.mock('~/components/account/AccountNav', () => ({ AccountNav: () => null }));
vi.mock('~/utils/sellright', () => ({ srErrorStatus: (e: { status?: number }) => e.status }));
vi.mock('~/services/customer', () => ({ getMe: vi.fn() }));
vi.mock('~/services/LocalAddressService', () => ({ LocalAddressService: {} }));
vi.mock('~/constants', () => ({ APP_STATE: {}, AUTH_TOKEN: 'sr_cust_session', HOST_AUTH_TOKEN: '__Host-sr_cust_session', CUSTOMER_NOT_DEFINED_ID: '' }));
vi.mock('~/theme/theme.config', () => ({ theme: { isDemo: false } }));
vi.mock('@qwik.dev/core', () => ({ Slot: () => null, component$: (c: unknown) => c, useContext: () => ({}), useOnDocument: () => {}, $: (f: unknown) => f }));

const { onRequest } = await import('./layout');

const sentTo = async (address: string, cookies: Record<string, string> = {}) => {
	let to: string | undefined;
	await (onRequest as (e: unknown) => Promise<void>)({
		url: new URL(address, 'https://shop.test'), headers: new Headers(), sharedMap: new Map(),
		cookie: { get: (name: string) => (cookies[name] ? { value: cookies[name] } : null) },
		redirect: (_: number, target: string) => { to = target; return new Error('redirect'); },
	}).catch((e) => { if (e.message !== 'redirect') throw e; });
	return to;
};

describe('account guard', () => {
	it('sends the account home to a plain sign-in', async () => {
		for (const path of ['/account', '/account/', '/account/?utm_source=x']) expect(await sentTo(path), path).toBe('/sign-in');
	});

	it('names any other account page, with its query, as where to return to', async () => {
		for (const cookies of [{}, { authToken: 'stale' }] as Record<string, string>[]) {
			const to = await sentTo('/account/orders/?page=2&sort=new', cookies);
			expect(to).toBe(`/sign-in?next=${encodeURIComponent('/account/orders/?page=2&sort=new')}`);
			expect(signInDestination(new URL(to!, 'https://shop.test').search)).toBe('/account/orders/?page=2&sort=new');
		}
	});

	// The router adds the slash (/sign-in to /sign-in/) before any page renders; this pins that it carries the query along.
	it('keeps ?next= through the trailing-slash redirect', () => {
		const router = readFileSync(join(process.cwd(), 'node_modules/@qwik.dev/router/lib/chunks/user-response.mjs'), 'utf8');
		expect(router).toContain('ev.redirect(HttpStatus.MovedPermanently, ensureSlash(pathname) + search)');
	});

	it('a hostile path stays refused', async () => {
		const to = await sentTo('/account/orders/?next=//evil.example');
		expect(signInDestination(new URL(to!, 'https://shop.test').search)).toBe('/account/orders/?next=//evil.example'); // still this shop's page
		expect(await sentTo(`/account/orders/?q=${'a'.repeat(2100)}`)).toBe('/sign-in');
		for (const hostile of ['//evil.example', '/\\evil.example', 'https://evil.example', '/\t/evil.example']) expect(safeNextPath(hostile), hostile).toBeNull();
	});
});
