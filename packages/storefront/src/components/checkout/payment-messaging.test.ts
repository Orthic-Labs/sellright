// @vitest-environment node
import { describe, expect, it } from 'vitest';
import { paymentMessagingOptions, expectsMessaging, firstPlaces } from './payment-messaging';

const BASE = { gatewayConfigured: true, publishableKey: 'pk_test_x', amountCents: 7500, currency: 'usd', countryCode: 'US' };

describe('paymentMessagingOptions', () => {
	it('feeds the charged amount and currency to the messaging element', () => {
		expect(paymentMessagingOptions(BASE)).toEqual({ publishableKey: 'pk_test_x', amount: 7500, currency: 'USD', countryCode: 'US' });
	});
	it('shows nothing for a store without the card gateway', () => {
		expect(paymentMessagingOptions({ ...BASE, gatewayConfigured: false })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, publishableKey: '' })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, gatewayConfigured: null })).toBeNull();
	});
	it('shows nothing for a zero, unknown or non-integer total', () => {
		expect(paymentMessagingOptions({ ...BASE, amountCents: 0 })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, amountCents: null })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, amountCents: 12.5 })).toBeNull();
	});
	it('shows nothing for a currency the element does not support', () => {
		expect(paymentMessagingOptions({ ...BASE, currency: 'JPY' })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, currency: '' })).toBeNull();
	});
	it('#400: only for a country the element serves, and always naming it (never left to the IP country)', () => {
		expect(paymentMessagingOptions({ ...BASE, countryCode: 'in' })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, countryCode: '' })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, countryCode: null })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, countryCode: 'us' })?.countryCode).toBe('US');
	});
	it('#836: a currency with one home country only there; a shared one in every country the element serves', () => {
		expect(paymentMessagingOptions({ ...BASE, countryCode: 'GB' })).toBeNull();
		expect(paymentMessagingOptions({ ...BASE, currency: 'GBP', countryCode: 'GB' })?.countryCode).toBe('GB');
		expect(paymentMessagingOptions({ ...BASE, currency: 'EUR', countryCode: 'DE' })?.countryCode).toBe('DE');
	});
});

describe('expectsMessaging (#687)', () => {
	it('only in the country of the currency', () => {
		expect(expectsMessaging({ currency: 'USD', countryCode: 'US' })).toBe(true);
		expect(expectsMessaging({ currency: 'USD', countryCode: 'GB' })).toBe(false);
		expect(expectsMessaging({ currency: 'CHF', countryCode: 'CH' })).toBe(false);
		expect(expectsMessaging(null)).toBe(false);
	});
});

describe('firstPlaces: what the page keeps free above the form before it knows everything (#828)', () => {
	const first = (over: Partial<Parameters<typeof firstPlaces>[0]> = {}) => firstPlaces({ loading: true, stripe: true, wallets: false, currency: 'USD', ...over });
	it('a Stripe shop keeps both places from its first paint, a shop without Stripe none', () => {
		expect(first()).toEqual({ wallets: true, line: 'US' });
		expect(first({ stripe: false })).toEqual({ wallets: false, line: null });
	});
	it('no line where pay-later methods have no home country', () => {
		for (const currency of ['EUR', 'INR', '', null]) expect(first({ currency }).line).toBeNull();
		expect(first({ currency: 'gbp' }).line).toBe('GB');
	});
	it('not known: as before, the wallets only', () => {
		expect(first({ stripe: null })).toEqual({ wallets: true, line: null });
	});
	it('once the page has loaded, what is really there decides', () => {
		expect(first({ loading: false })).toEqual({ wallets: false, line: null });
		expect(first({ loading: false, wallets: true })).toEqual({ wallets: true, line: null });
	});
});
