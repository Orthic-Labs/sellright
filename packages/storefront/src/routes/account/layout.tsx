import { Slot, component$, useContext, useOnDocument, $ } from '@qwik.dev/core';
import { AccountNav } from '~/components/account/AccountNav';
import { RequestHandler } from '@qwik.dev/router';
import { APP_STATE, CUSTOMER_NOT_DEFINED_ID, AUTH_TOKEN, HOST_AUTH_TOKEN } from '~/constants';
import { getMe } from '~/services/customer';
import { LocalAddressService } from '~/services/LocalAddressService';
import { sanitizePhoneNumber } from '~/utils/validation';
import { bootstrapCustomer } from '~/providers/shop/account/bootstrap.server';
import { srErrorStatus } from '~/utils/sellright';
import { theme } from '~/theme/theme.config';
import { signInHref } from '~/utils/sign-in-next';

/** /account/* pages that must work before a session exists (they use layout-public.tsx). */
const PUBLIC_ACCOUNT_PATHS = new Set(['/account/magic-link']);

// T16: Server-side auth guard — redirect to /sign-in if no token. A named layout (index@public.tsx) only swaps the
// chrome: this layout's onRequest still runs for every /account/* route, so the public pages are exempted here.
export const onRequest: RequestHandler = async ({ cookie, redirect, url, headers, sharedMap }) => {
	if (PUBLIC_ACCOUNT_PATHS.has(url.pathname.replace(/\/+$/, ''))) return;
	if (theme.isDemo) throw redirect(302, '/sign-in');
	// A sign-in asked for by a page returns to it; the account home is where a sign-in goes anyway.
	const signIn = /^\/account\/?$/.test(url.pathname) ? '/sign-in' : signInHref(url.pathname + url.search);
	if (cookie.get(HOST_AUTH_TOKEN)?.value || cookie.get(AUTH_TOKEN)?.value) return;
	if (!cookie.get('authToken')?.value && !cookie.get('__vendure_session')?.value) throw redirect(302, signIn);
	try {
		await bootstrapCustomer(headers, sharedMap);
	} catch (error) {
		if (srErrorStatus(error) !== 401) throw error;
		throw redirect(302, signIn);
	}
};

export default component$(() => {
	const appState = useContext(APP_STATE);

	// T17: Load customer data on init (qinit — eager, runs right after hydration)
	useOnDocument('qinit', $(async () => {
		const activeCustomer = await getMe();
		if (activeCustomer) {
			appState.customer = {
				// The saved Title (Mr/Ms/Dr…) from GET /v1/shop/auth/me; the generated `getMe` type does not declare it yet.
				title: (activeCustomer as { title?: string | null }).title ?? '',
				firstName: activeCustomer.firstName ?? '',
				id: activeCustomer.id,
				lastName: activeCustomer.lastName ?? '',
				emailAddress: activeCustomer.email,
				phoneNumber: sanitizePhoneNumber(activeCustomer.phone ?? ''),
			};

			if (activeCustomer.id !== CUSTOMER_NOT_DEFINED_ID && appState.addressBook.length === 0) {
				try {
					await LocalAddressService.syncFromServer(activeCustomer.id);
					const addresses = LocalAddressService.getAddresses();
					// appState.addressBook / appState.shippingAddress use the
					// checkout area's own long-standing field names — map the
					// native LocalAddress shape onto them at this boundary.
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

					if (addresses.length > 0) {
						const defaultShipping = addresses.find(a => a.isDefaultShipping) || addresses[0];
						if (defaultShipping?.phone && !appState.customer.phoneNumber) {
							appState.customer.phoneNumber = sanitizePhoneNumber(defaultShipping.phone);
						}

						if (defaultShipping && !appState.shippingAddress.streetLine1) {
							appState.shippingAddress = {
								id: defaultShipping.id,
								fullName: defaultShipping.fullName,
								streetLine1: defaultShipping.line1,
								streetLine2: defaultShipping.line2 || '',
								city: defaultShipping.city,
								province: defaultShipping.province,
								postalCode: defaultShipping.postalCode,
								countryCode: defaultShipping.country,
								phoneNumber: defaultShipping.phone || '',
								company: defaultShipping.company || '',
							};

							if (typeof sessionStorage !== 'undefined') {
								sessionStorage.setItem('countryCode', defaultShipping.country);
								sessionStorage.setItem('countrySource', 'customer');
							}
						}
					}
				} catch (error) {
					console.error('Failed to sync addresses in account layout:', error);
				}
			}
		} else {
			window.location.href = '/';
		}
	}));

	return (
		<div class="min-h-screen bg-[var(--color-parchment)]">
			<AccountNav />
			<div class="max-w-[1400px] mx-auto px-4 sm:px-6 lg:px-8 w-full py-6 sm:py-8 lg:py-12">
				<Slot />
			</div>
		</div>
	);
});
