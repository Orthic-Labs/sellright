// What a sign-in on the page in front of the visitor takes over: the customer, their addresses, and no guest leftovers.
import { getMe, clearCustomerCacheAfterMutation } from '~/services/customer';
import { LocalAddressService } from '~/services/LocalAddressService';
import type { AppState } from '~/types';
import { takeCustomer, takeSavedAddress } from '~/utils/saved-address';

export async function adoptSession(appState: AppState): Promise<void> {
	try {
		const customer = await getMe();
		if (customer) {
			takeCustomer(appState, customer);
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
				takeSavedAddress(appState, addresses.find((a) => a.isDefaultShipping) || addresses[0], customer.phone);
			} catch (e) {
				console.warn('[LoginModal] Address sync after login failed:', e);
			}
		}
	} catch (e) {
		console.error('Failed to update customer data:', e);
	}
	if (typeof sessionStorage !== 'undefined') sessionStorage.removeItem('guestCheckoutData');
}
