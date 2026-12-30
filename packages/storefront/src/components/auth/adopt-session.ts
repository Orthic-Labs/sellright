// What a sign-in on the page in front of the visitor takes over: the customer, their addresses, and no guest leftovers.
import { getMe, clearCustomerCacheAfterMutation } from '~/services/customer';
import { LocalAddressService } from '~/services/LocalAddressService';
import type { ActiveCustomer, AppState } from '~/types';

export async function adoptSession(appState: AppState): Promise<void> {
	try {
		const customer = await getMe();
		if (customer) {
			appState.customer = {
				title: '',
				firstName: customer.firstName ?? '',
				id: customer.id,
				lastName: customer.lastName ?? '',
				emailAddress: customer.email,
				phoneNumber: customer.phone ?? '',
			} as ActiveCustomer;
			try {
				clearCustomerCacheAfterMutation();
				await LocalAddressService.syncFromServer(customer.id);
				const addresses = LocalAddressService.getAddresses();
				// The checkout's own field names.
				appState.addressBook = addresses.map((a) => ({
					id: a.id,
					fullName: a.fullName,
					streetLine1: a.line1,
					streetLine2: a.line2 || '',
					company: a.company || '',
					city: a.city,
					province: a.province,
					postalCode: a.postalCode,
					countryCode: a.country,
					phoneNumber: a.phone || '',
					defaultShippingAddress: a.isDefaultShipping,
					defaultBillingAddress: a.isDefaultBilling,
				}));
				const first = addresses.find((a) => a.isDefaultShipping) || addresses[0];
				if (first && !appState.shippingAddress.streetLine1) {
					appState.shippingAddress = {
						id: first.id,
						fullName: first.fullName,
						streetLine1: first.line1,
						streetLine2: first.line2 || '',
						city: first.city,
						province: first.province,
						postalCode: first.postalCode,
						countryCode: first.country,
						phoneNumber: first.phone || '',
						company: first.company || '',
					};
				}
			} catch (e) {
				console.warn('[LoginModal] Address sync after login failed:', e);
			}
		}
	} catch (e) {
		console.error('Failed to update customer data:', e);
	}
	if (typeof sessionStorage !== 'undefined') sessionStorage.removeItem('guestCheckoutData');
}
