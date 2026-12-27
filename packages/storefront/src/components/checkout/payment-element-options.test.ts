import { describe, expect, it } from 'vitest';
import { PAYMENT_METHOD_ORDER, paymentElementOptions, billingDefaultValues, orderBillingDefaults } from './payment-element-options';

describe('paymentElementOptions', () => {
	it('is an open accordion with radios, no wallets, card first and crypto last', () => {
		expect(paymentElementOptions()).toEqual({
			layout: { type: 'accordion', defaultCollapsed: false, radios: 'always', spacedAccordionItems: false },
			wallets: { applePay: 'never', googlePay: 'never', link: 'never' },
			paymentMethodOrder: ['card', 'affirm', 'klarna', 'afterpay_clearpay', 'cashapp', 'link', 'crypto'],
		});
	});

	it('hands each mount its own order array (the shared constant cannot be mutated through it)', () => {
		const a = paymentElementOptions();
		a.paymentMethodOrder!.reverse();
		expect(paymentElementOptions().paymentMethodOrder).toEqual([...PAYMENT_METHOD_ORDER]);
	});
});

describe('billingDefaultValues (#400)', () => {
	const us = { countryCode: 'us', postalCode: '94107', province: 'CA', city: 'San Francisco', streetLine1: '1 Market St', streetLine2: '' };
	it('fills country, ZIP and the rest from a complete address', () => {
		expect(billingDefaultValues(us, true)).toEqual({ billingDetails: { address: { country: 'US', postal_code: '94107', state: 'CA', city: 'San Francisco', line1: '1 Market St' } } });
	});
	it('offers only the country while the address is still being typed', () => {
		expect(billingDefaultValues({ ...us, postalCode: '94' }, false)).toEqual({ billingDetails: { address: { country: 'US' } } });
	});
	it('hands over the name, email address and phone that the shopper has typed (#691)', () => {
		const src = { ...us, fullName: ' Ada Buyer ', phoneNumber: '5125550111' };
		expect(billingDefaultValues(src, true, 'ada@example.net')).toMatchObject({ billingDetails: { name: 'Ada Buyer', email: 'ada@example.net', phone: '5125550111', address: { country: 'US' } } });
		expect(billingDefaultValues({ ...src, phoneNumber: '' }, true, null)!.billingDetails).not.toHaveProperty('phone');
		expect(billingDefaultValues(src, true, null)!.billingDetails).not.toHaveProperty('email');
		expect(billingDefaultValues(src, false, 'ada@example.net'), 'nothing while the address is being typed').toEqual({ billingDetails: { address: { country: 'US' } } });
	});
	it('no known country: no defaults (Stripe keeps its own)', () => {
		expect(billingDefaultValues({ countryCode: '' }, true)).toBeUndefined();
		expect(billingDefaultValues(undefined, true)).toBeUndefined();
	});
	it('mounts with the defaults when given, and without them otherwise', () => {
		expect(paymentElementOptions(billingDefaultValues(us, true))).toHaveProperty('defaultValues.billingDetails.address.country', 'US');
		expect(paymentElementOptions()).not.toHaveProperty('defaultValues');
	});
});

describe('orderBillingDefaults (#691)', () => {
	const ship = { fullName: 'Ada Buyer', line1: '1 Market St', line2: null, city: 'San Francisco', province: 'CA', postalCode: '94107', country: 'US', phone: '5125550111' };
	it('takes the shipping address, name, phone and email of the order', () => {
		expect(orderBillingDefaults({ shippingAddress: ship, contactEmail: 'ada@example.net' })).toEqual({ billingDetails: { name: 'Ada Buyer', email: 'ada@example.net', phone: '5125550111',
			address: { country: 'US', postal_code: '94107', state: 'CA', city: 'San Francisco', line1: '1 Market St' } } });
	});
	it('the address the order is billed to wins', () => {
		const d = orderBillingDefaults({ shippingAddress: ship, billingAddress: { ...ship, fullName: 'Bo Payer', postalCode: 'SW1A 1AA', country: 'GB', phone: null }, customerEmail: 'bo@example.net' });
		expect(d).toMatchObject({ billingDetails: { name: 'Bo Payer', email: 'bo@example.net', phone: '5125550111', address: { country: 'GB', postal_code: 'SW1A 1AA' } } });
	});
	it('an order without an address: no defaults', () => {
		expect(orderBillingDefaults({ shippingAddress: null })).toBeUndefined();
	});
});
