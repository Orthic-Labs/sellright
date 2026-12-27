import type { ShippingAddress } from '~/types';
import { normalizeShippingAddress } from './address-form-utils';

const FIELDS = ['streetLine1', 'streetLine2', 'city', 'province', 'postalCode', 'countryCode'] as const;

/**
 * The shipping address as the form shows it. The form copies what is typed into the page's state a moment after the last keystroke, and only
 * while it is complete; an order must have what the shopper sees when they press Pay, also right after an edit. A field that is not on the
 * page keeps its stored value.
 */
export function shownAddress(stored: ShippingAddress, find: (id: string) => { value: string } | null = (id) => document.getElementById(id) as HTMLInputElement | null): ShippingAddress {
	const shown = { ...stored };
	for (const field of FIELDS) {
		const el = find(field);
		if (el && el.value !== (stored[field] ?? '')) shown[field] = el.value;
	}
	return normalizeShippingAddress(shown);
}
