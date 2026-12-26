import { ssrRenderToDom } from '@qwik.dev/core/testing';
import { QwikRouterMockProvider } from '@qwik.dev/router';
import { describe, expect, it } from 'vitest';
import type { ShippingAddress } from '~/types';
import AddressCard from './AddressCard';

const address = { id: 'a1', fullName: 'Ada Lovelace', streetLine1: '1 Main St', streetLine2: '', city: 'Reno', province: 'NV', postalCode: '89501', countryCode: 'US', phoneNumber: '775-555-0100', company: '' } as ShippingAddress;
const card = async (over: Partial<ShippingAddress>) => {
	const { document } = await ssrRenderToDom(<QwikRouterMockProvider><AddressCard address={{ ...address, ...over }} /></QwikRouterMockProvider>, {});
	return { text: document.body.textContent ?? '', icons: document.querySelectorAll('path[d^="M2.25 6.75"]').length };
};

describe('AddressCard', () => {
	it('shows the postal code, and the phone with its icon', async () => {
		const { text, icons } = await card({});
		expect(text).toContain('Reno, NV 89501');
		expect(text).toContain('775-555-0100');
		expect(icons).toBe(1);
	});
	it('without a phone or a state: no phone icon, no stray comma', async () => {
		const { text, icons } = await card({ phoneNumber: '', province: '', city: 'Singapore', postalCode: '018956' });
		expect(text).toContain('Singapore, 018956');
		expect(icons).toBe(0);
	});
});
