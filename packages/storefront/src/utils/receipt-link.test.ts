import { beforeEach, describe, expect, it } from 'vitest';
import { holdsSecret, isConfirmation, keepReceipt, RECEIPT_LINK_SOURCE, receiptOf } from './receipt-link';

beforeEach(() => { sessionStorage.clear(); window.history.replaceState(null, '', '/'); });

describe('the receipt token stays out of the address the measurement tag sees', () => {
	it('moves from the document address into the tab, and the page still finds it', () => {
		window.history.replaceState({ a: 1 }, '', '/checkout/confirmation/DD-1/?rt=secret&payment_intent=pi_1#x');
		(0, eval)(RECEIPT_LINK_SOURCE);
		expect(location.pathname + location.search + location.hash).toBe('/checkout/confirmation/DD-1/?payment_intent=pi_1#x');
		expect(window.history.state).toEqual({ a: 1 });
		expect(receiptOf('DD-1', new URLSearchParams(location.search))).toBe('secret');
		expect(receiptOf('DD-2', new URLSearchParams())).toBeUndefined();
	});
	it('leaves every other address alone', () => {
		for (const path of ['/orders/DD-1/?rt=secret', '/checkout/confirmation/DD-1/?x=1']) {
			window.history.replaceState(null, '', path);
			(0, eval)(RECEIPT_LINK_SOURCE);
			expect(location.pathname + location.search).toBe(path);
		}
	});
	it('a move within the site leaves it out as well, unless this browser keeps nothing', () => {
		expect(keepReceipt('/checkout/confirmation/DD-1?rt=secret&paymentAttempt=a')).toBe('/checkout/confirmation/DD-1?paymentAttempt=a');
		expect(receiptOf('DD-1', new URLSearchParams())).toBe('secret');
		expect(keepReceipt('/checkout/?rt=secret')).toBe('/checkout/?rt=secret');
		const set = Storage.prototype.setItem;
		Storage.prototype.setItem = () => { throw new Error('full'); };
		try {
			expect(keepReceipt('/checkout/confirmation/DD-1?rt=secret')).toBe('/checkout/confirmation/DD-1?rt=secret');
		} finally {
			Storage.prototype.setItem = set;
		}
	});
	it('knows the pages whose address holds a token or an email address', () => {
		for (const p of ['/private/abc/', '/password-reset/', '/verify', '/sign-in/confirm/', '/track-order/', '/orders/DD-1/']) expect(holdsSecret(p), p).toBe(true);
		for (const p of ['/', '/checkout/confirmation/DD-1/', '/products/verify/', '/sign-in/', '/checkout/']) expect(holdsSecret(p), p).toBe(false);
		expect([isConfirmation('/checkout/confirmation/DD-1/'), isConfirmation('/checkout/')]).toEqual([true, false]);
	});
});
