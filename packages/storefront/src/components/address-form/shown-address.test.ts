import { describe, expect, it } from 'vitest';
import type { ShippingAddress } from '~/types';
import { shownAddress } from './shown-address';

const stored = { fullName: 'A B', streetLine1: '1 Old Road', city: 'Austin', province: 'TX', postalCode: '78701', countryCode: 'US', phoneNumber: '1' } as ShippingAddress;
const form = (fields: Record<string, string>) => (id: string) => (id in fields ? { value: fields[id]! } : null);

describe('shownAddress', () => {
	it('takes what the fields show, also when it is no longer complete', () => {
		expect(shownAddress(stored, form({ streetLine1: '9 New Road', streetLine2: '', postalCode: '' }))).toEqual({ ...stored, streetLine1: '9 New Road', postalCode: '' });
	});
	it('keeps the stored address where a field is not on the page', () => {
		expect(shownAddress(stored, form({}))).toEqual(stored);
	});
	it('writes Indian states and cities the way the form does', () => {
		expect(shownAddress({ ...stored, countryCode: 'IN' }, form({ city: 'pune' })).city).toBe('Pune');
	});
});
