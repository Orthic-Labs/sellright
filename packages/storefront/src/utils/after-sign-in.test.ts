import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { goAfterSignIn } from './sign-in-next';

const LANDING = 'https://example.com/welcome';
const go = vi.fn();
const leave = vi.fn();
const fetched = vi.fn();
const after = async (search: string, address: string | null | undefined = LANDING) => {
	window.history.replaceState(null, '', `/sign-in${search}`);
	await goAfterSignIn(go, address, leave);
};

beforeEach(() => { go.mockReset(); leave.mockReset(); fetched.mockReset(); vi.stubGlobal('fetch', fetched); });
afterEach(() => vi.unstubAllGlobals());

describe('after a sign-in', () => {
	it('goes to the store address with a full load when nothing else was asked for, and asks the API nothing', async () => {
		for (const search of ['', '?next=/account', '?next=%2Faccount%2F', '?next=https://evil.example', '?next=%2F%2Fevil.example', '?next=%2F%5Cevil.example', '?afterSignInUrl=https://evil.example']) {
			leave.mockReset();
			await after(search);
			expect(leave.mock.calls, search).toEqual([[LANDING]]);
		}
		expect(go).not.toHaveBeenCalled();
		expect(fetched).not.toHaveBeenCalled();
	});

	it('returns to the page of the shop the shopper came to sign in for', async () => {
		await after('?next=%2Faccount%2Forders%2F');
		expect(go.mock.calls).toEqual([['/account/orders/']]);
		expect(leave).not.toHaveBeenCalled();
	});

	it('goes to the account when the store has no address or an unsafe one, and never to a hostile ?next=', async () => {
		for (const address of [null, '', 'http://example.com', 'javascript:alert(1)', 'https://a:b@example.com', '/elsewhere']) await after('', address);
		await after('?next=%2F%2Fevil.example', null);
		expect(leave).not.toHaveBeenCalled();
		expect(go.mock.calls).toEqual(Array(7).fill(['/account']));
	});
});
