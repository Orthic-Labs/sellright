import { beforeEach, describe, expect, it, vi } from 'vitest';
import type { AppState } from '~/types';

const HOME = { line1: '1 Saved Road', line2: '', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US', phone: '5125550100', isDefaultShipping: true };
const ADA = { id: 'c1', email: 'ada@example.net', firstName: 'Ada', lastName: 'Saved', phone: '5125550199' };
const EMPTY = { fullName: '', streetLine1: '', streetLine2: '', city: '', province: '', postalCode: '', countryCode: 'US', phoneNumber: '' };
const state = (address = {}, customer = {}) => ({ customer: { id: '', firstName: '', lastName: '', emailAddress: '', phoneNumber: '', ...customer }, shippingAddress: { ...EMPTY, ...address } }) as unknown as AppState;
const TYPED = { streetLine1: '77 Typed Street', city: 'Boston', province: 'MA', postalCode: '02108', phoneNumber: '6175550123' };

let m: typeof import('./saved-address');
beforeEach(async () => { vi.resetModules(); m = await import('./saved-address'); });
const signIn = (s: AppState, saved = HOME) => { m.takeCustomer(s, ADA); m.takeSavedAddress(s, saved, ADA.phone); };

describe('signing in at the checkout', () => {
	it('an empty form takes the account\'s name and saved address', () => {
		const s = state();
		signIn(s);
		expect(s.customer).toMatchObject({ id: 'c1', emailAddress: 'ada@example.net', firstName: 'Ada', lastName: 'Saved' });
		expect(s.shippingAddress).toMatchObject({ streetLine1: '1 Saved Road', city: 'Austin', province: 'TX', postalCode: '78701', phoneNumber: '5125550100' });
	});
	it('a typed address stays, with its name and phone, however often the checkout loads again', () => {
		const s = state(TYPED, { firstName: 'Grace', lastName: 'Typed' });
		for (let i = 0; i < 3; i++) signIn(s);
		expect(s.shippingAddress).toMatchObject(TYPED);
		expect(s.customer).toMatchObject({ id: 'c1', emailAddress: 'ada@example.net', firstName: 'Grace', lastName: 'Typed' });
	});
	it('a half-typed address is never completed from the saved one', () => {
		for (const part of [{ city: 'Boston' }, { postalCode: '02108' }, { province: 'MA' }, { streetLine2: 'Apt 4' }, { city: 'Boston', postalCode: '02108' }]) {
			const s = state(part);
			signIn(s);
			signIn(s);
			expect(s.shippingAddress).toEqual({ ...EMPTY, ...part, phoneNumber: '5125550199' });
		}
	});
	it('a half-typed name is not completed either; no name at all takes the account\'s', () => {
		const half = state({ ...TYPED, phoneNumber: '' }, { firstName: 'Grace' });
		signIn(half);
		expect(half.customer).toMatchObject({ firstName: 'Grace', lastName: '' });
		expect(half.shippingAddress).toMatchObject({ streetLine1: '77 Typed Street', phoneNumber: '5125550199' });
		const none = state(TYPED);
		signIn(none);
		expect(none.customer).toMatchObject({ firstName: 'Ada', lastName: 'Saved' });
	});
	it('what stands in the form counts before the form is complete and hands it over', () => {
		const s = state();
		m.noteTypedAddress({ streetLine1: '77 Typed Street', streetLine2: '', city: 'Boston', province: 'MA', postalCode: '02108' });
		signIn(s);
		signIn(s);
		expect(s.shippingAddress).toMatchObject({ streetLine1: '77 Typed Street', city: 'Boston', province: 'MA', postalCode: '02108' });
		m.noteTypedAddress({ streetLine1: '', streetLine2: '', city: '', province: '', postalCode: '' }); // everything deleted again
		signIn(s);
		expect(s.shippingAddress.streetLine1).toBe('1 Saved Road');
	});
	it('after the order the next checkout starts with the saved address again', () => {
		const s = state(TYPED);
		signIn(s);
		m.endTypedAddress(s);
		signIn(s);
		expect(s.shippingAddress.streetLine1).toBe('1 Saved Road');
	});
	it('the preset country alone is not a typed address', () => {
		const s = state({ countryCode: 'CA' });
		signIn(s);
		expect(s.shippingAddress).toMatchObject({ streetLine1: '1 Saved Road', countryCode: 'US' });
	});
	it('a saved address nobody changed in the form follows a newer saved one; a changed one stays', () => {
		const s = state();
		signIn(s);
		signIn(s, { ...HOME, line1: '2 New Road' });
		expect(s.shippingAddress.streetLine1).toBe('2 New Road');
		s.shippingAddress.streetLine1 = '2 New Road, back door';
		signIn(s);
		expect(s.shippingAddress).toMatchObject({ streetLine1: '2 New Road, back door', city: 'Austin' });
	});
	it('without a saved address nothing changes', () => {
		const s = state({ postalCode: '02108' });
		m.takeSavedAddress(s, undefined);
		expect(s.shippingAddress).toEqual({ ...EMPTY, postalCode: '02108' });
	});
});
