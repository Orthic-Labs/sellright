import type { ActiveCustomer, AppState } from '~/types';

/** What a customer's record and saved addresses have in common, whichever read they came from. */
export interface KnownCustomer { id: string; email: string; firstName?: string | null; lastName?: string | null; phone?: string | null }
export interface SavedAddress {
	line1?: string | null; line2?: string | null; city?: string | null; province?: string | null; postalCode?: string | null; country?: string | null;
	phone?: string | null; isDefaultShipping?: boolean;
}

/** The address as it was filled in from the account. While the form still shows exactly that, a newer saved one may replace it. */
let filled = '';
const shown = (a: AppState['shippingAddress']): string =>
	JSON.stringify([a.streetLine1, a.streetLine2, a.city, a.province, a.postalCode, a.countryCode].map((v) => (v ?? '').trim()));

export type AddressDraft = Pick<AppState['shippingAddress'], 'streetLine1' | 'streetLine2' | 'city' | 'province' | 'postalCode'>;
/** What stands in the form. The form gives the app state an address only when all of it, the name and the email are valid. */
let draft: AddressDraft | undefined;
export const noteTypedAddress = (typed: AddressDraft): void => { draft = { ...typed }; };

const now = (appState: AppState): AppState['shippingAddress'] => ({ ...appState.shippingAddress, ...draft });

/** The shopper typed an address of their own, or began to, or changed the saved one. The country alone is preset, not typed. */
export const hasTypedAddress = (appState: AppState): boolean => {
	const a = now(appState);
	return [a.streetLine1, a.streetLine2, a.city, a.province, a.postalCode].some((v) => !!v?.trim()) && shown(a) !== filled;
};

/** The order is placed: its address was for that order. The next checkout of a signed-in customer starts with the saved one. */
export function endTypedAddress(appState: AppState): void {
	draft = undefined;
	filled = shown(appState.shippingAddress);
}

/**
 * A signed-in customer comes to a checkout form that may already be filled in: before signing in, or on an earlier visit to the page.
 * What the shopper typed is where the parcel goes. The address is one piece: with any part of it typed all of it stays, empty parts
 * empty, or a typed city would complete a saved street to a place that does not exist. First and last name are one piece as well.
 */
export function takeCustomer(appState: AppState, customer: KnownCustomer): void {
	const typed = hasTypedAddress(appState);
	const before = appState.customer;
	const name = typed && (before?.firstName?.trim() || before?.lastName?.trim()) ? before : customer;
	appState.customer = {
		title: (typed && before?.title) || '',
		firstName: name.firstName ?? '',
		id: customer.id,
		lastName: name.lastName ?? '',
		emailAddress: customer.email,
		phoneNumber: customer.phone ?? '',
	} as ActiveCustomer;
	if (typed) appState.shippingAddress = { ...now(appState), phoneNumber: appState.shippingAddress.phoneNumber || (customer.phone ?? '') };
}

export function takeSavedAddress(appState: AppState, saved: SavedAddress | undefined, phone?: string | null): void {
	if (!saved || hasTypedAddress(appState)) return;
	appState.shippingAddress = {
		...appState.shippingAddress,
		streetLine1: saved.line1 || '',
		streetLine2: saved.line2 || '',
		city: saved.city || '',
		province: saved.province || '',
		postalCode: saved.postalCode || '',
		countryCode: saved.country || appState.shippingAddress.countryCode || '',
		phoneNumber: saved.phone || phone || '',
	};
	draft = undefined;
	filled = shown(appState.shippingAddress);
}
