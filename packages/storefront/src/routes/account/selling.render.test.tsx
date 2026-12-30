import { component$, useContextProvider, useStore } from '@qwik.dev/core';
import { ssrRenderToDom, trigger } from '@qwik.dev/core/testing';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { APP_STATE } from '~/constants';

// The account menu and overview of a store that sells and of one that sells nothing.
const { shop, getOrders, loadLoyaltyProgram } = vi.hoisted(() => ({
	shop: { selling: undefined as boolean | undefined },
	getOrders: vi.fn(async () => ({ total: 3, items: [] })),
	loadLoyaltyProgram: vi.fn(async () => ({})),
}));
vi.mock('~/routes/layout', () => ({ useStoreIdentityLoader: () => ({ value: { identity: { selling: shop.selling } } }) }));
vi.mock('@qwik.dev/router', () => ({ Link: component$((p: { href: string }) => <a href={p.href} />), useLocation: () => ({ url: new URL('https://shop.test/account/') }) }));
vi.mock('~/services/customer', () => ({ getOrders: () => getOrders() }));
vi.mock('~/components/loyalty/loyalty-program', () => ({ loadLoyaltyProgram: () => loadLoyaltyProgram() }));
vi.mock('~/components/loyalty/LoyaltyBalanceCard', () => ({ LoyaltyBalanceCard: component$(() => <div id="loyalty-card" />) }));
vi.mock('~/providers/shop/account/account', () => ({ logout: vi.fn(), requestEmailChange: vi.fn(), updateProfile: vi.fn() }));
vi.mock('~/components/modal/Modal', () => ({ Modal: component$(() => null) }));

const { AccountNav } = await import('~/components/account/AccountNav');
const { default: Overview } = await import('./index');

const Page = component$(() => {
	useContextProvider(APP_STATE, useStore({ customer: { emailAddress: 'a@example.com' } }) as never);
	return (<div><AccountNav /><Overview /></div>);
});

const render = async (selling: boolean | undefined) => {
	shop.selling = selling;
	const { document } = await ssrRenderToDom(<Page />, {});
	await trigger(document.body, '[q-d\\:qinit]', 'd:qinit').catch(() => undefined);
	return { document, links: () => [...document.body.innerHTML.matchAll(/<a\b[^>]*?\shref="([^"]*)"/g)].map((m) => m[1]) };
};

beforeEach(() => { getOrders.mockClear(); loadLoyaltyProgram.mockClear(); });

describe('account pages', () => {
	it('lists orders, addresses and rewards, counts orders and shows loyalty while the store sells', async () => {
		for (const selling of [undefined, true]) {
			getOrders.mockClear();
			const { document, links } = await render(selling);
			await vi.waitFor(() => expect(getOrders).toHaveBeenCalledTimes(1));
			expect(links()).toEqual(expect.arrayContaining(['/account/orders', '/account/address-book', '/account/orders/']));
			expect(document.querySelector('#loyalty-card')).toBeTruthy();
			await trigger(document.body, '[q-e\\:qvisible]', 'qvisible');
			await vi.waitFor(() => expect(links()).toContain('/account/rewards'));
		}
	});

	it('has none of them, and asks for no orders, while the store sells nothing', async () => {
		const { document, links } = await render(false);
		await trigger(document.body, '[q-e\\:qvisible]', 'qvisible').catch(() => undefined);
		expect(links()).toEqual(['/account', '/account/password', '/account/passkeys', '/contact']);
		expect(document.querySelector('#loyalty-card')).toBeFalsy();
		expect(document.body.textContent).not.toContain('Total Orders');
		expect(getOrders).not.toHaveBeenCalled();
		expect(loadLoyaltyProgram).not.toHaveBeenCalled();
	});
});
