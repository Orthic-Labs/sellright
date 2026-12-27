// Payment Element options shared by every mount (checkout payment panel, checkout resume panel, orders/[code], license
// checkout). A plain module so unit tests can import it (Qwik component files cannot be).
//
// An open accordion with radios, in a fixed order: card first, then the pay-later methods, then Cash App, Link and
// crypto last. Methods the gateway account has not enabled (or that do not apply to the amount, currency or country) are
// skipped by Stripe, never shown. Apple Pay and Google Pay are not offered here: they are buttons in the express row. Neither is Link: with it
// Klarna opens with "Save my information" ticked and an empty email and phone of its own, and PLACE ORDER is refused (#691).
import type { StripePaymentElementOptions } from '@stripe/stripe-js';

export const PAYMENT_METHOD_ORDER = ['card', 'affirm', 'klarna', 'afterpay_clearpay', 'cashapp', 'link', 'crypto'] as const;

/** The address fields the Payment Element's billing defaults are filled from (checkout's AppState address shapes). */
export interface BillingDefaultsSource {
	countryCode?: string | null; postalCode?: string | null; province?: string | null; city?: string | null;
	streetLine1?: string | null; streetLine2?: string | null; fullName?: string | null; phoneNumber?: string | null;
}

/** #400: the Payment Element's billing defaults, from the address the card is billed to (the panel picks it). The country counts as
 *  soon as it is known, the rest once the address is complete: a ZIP that is still being typed is not offered. Without them Stripe falls back to the visitor's geo country (India for a US shipment in the review), so the card's
 *  country/ZIP did not match where the order ships. Undefined when no country is known yet (Stripe's own default stands). */
export function billingDefaultValues(src: BillingDefaultsSource | null | undefined, complete: boolean, email?: string | null): StripePaymentElementOptions['defaultValues'] | undefined {
	const country = src?.countryCode?.trim().toUpperCase();
	if (!src || !country || !/^[A-Z]{2}$/.test(country)) return undefined;
	if (!complete) return { billingDetails: { address: { country } } };
	const v = (x: string | null | undefined) => (x && x.trim() ? x.trim() : undefined);
	const address = { country, postal_code: v(src.postalCode), state: v(src.province), city: v(src.city), line1: v(src.streetLine1), line2: v(src.streetLine2) };
	// #691: Klarna, Afterpay and others ask for these again when the form does not have them.
	const person = Object.fromEntries(Object.entries({ name: v(src.fullName), email: v(email), phone: v(src.phoneNumber) }).filter(([, x]) => x !== undefined));
	return { billingDetails: { ...person, address: Object.fromEntries(Object.entries(address).filter(([, x]) => x !== undefined)) } };
}

type Snapshot = { fullName?: string | null; line1?: string | null; line2?: string | null; city?: string | null; province?: string | null; postalCode?: string | null; country?: string | null; phone?: string | null };

/** The same from an order that exists already ("Finish your order"): the address it is billed to, else the one it ships to (#691). */
export function orderBillingDefaults(order: { shippingAddress?: unknown; billingAddress?: unknown; contactEmail?: string | null; customerEmail?: string | null }): StripePaymentElementOptions['defaultValues'] | undefined {
	const ship = order.shippingAddress as Snapshot | null | undefined;
	const bill = order.billingAddress as Snapshot | null | undefined;
	const a = bill?.line1 ? bill : ship;
	if (!a) return undefined;
	return billingDefaultValues({ countryCode: a.country, postalCode: a.postalCode, province: a.province, city: a.city, streetLine1: a.line1, streetLine2: a.line2,
		fullName: a.fullName, phoneNumber: a.phone || ship?.phone }, !!a.line1, order.contactEmail || order.customerEmail);
}

export function paymentElementOptions(defaultValues?: StripePaymentElementOptions['defaultValues']): StripePaymentElementOptions {
	return {
		...(defaultValues ? { defaultValues } : {}),
		layout: { type: 'accordion', defaultCollapsed: false, radios: 'always', spacedAccordionItems: false },
		wallets: { applePay: 'never', googlePay: 'never', link: 'never' },
		paymentMethodOrder: [...PAYMENT_METHOD_ORDER],
	};
}
