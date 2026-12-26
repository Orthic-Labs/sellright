import { describe, expect, it } from 'vitest';
import { isPortfolio, isSellingPage, sells } from './selling';

describe('a site that does not sell', () => {
	it('only says so itself', () => {
		expect([sells({}), sells({ selling: true }), sells({ selling: false })]).toEqual([true, true, false]);
	});
	it('is a portfolio, and one that says so may sell', () => {
		expect([isPortfolio({}), isPortfolio({ selling: false }), isPortfolio({ portfolio: true }), isPortfolio({ selling: true, portfolio: true })]).toEqual([false, true, true, true]);
	});
	it('has no page to buy on, and keeps the pages of orders it took before', () => {
		for (const p of ['/shop/', '/shop', '/shop/a-shirt/', '/products/a-shirt/', '/collections/new/', '/search/', '/checkout/']) expect(isSellingPage(p), p).toBe(true);
		for (const p of ['/', '/shopping-list/', '/galleries/', '/blog/shop/', '/checkout/confirmation/A-1/', '/checkout/payment/', '/orders/A-1/', '/track-order/', '/account/']) expect(isSellingPage(p), p).toBe(false);
	});
});
