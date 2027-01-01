// Pay-over-time messaging at the top of checkout (pure decision; CheckoutPaymentMessaging.tsx mounts it).
//
// It is the card gateway's own messaging element, fed the amount the shopper will be charged. Which installment
// methods it names (Affirm, Klarna, Afterpay) is decided by the gateway account's enabled payment methods, the same
// set its payment form offers at the payment step, so the page never advertises a method checkout cannot take. A store
// without that gateway, an unsupported currency, or a zero total shows nothing.

/** Currencies the messaging element accepts (its published option type). */
export const MESSAGING_CURRENCIES = ['AUD', 'CAD', 'CHF', 'CZK', 'DKK', 'EUR', 'GBP', 'NOK', 'NZD', 'PLN', 'SEK', 'USD'] as const;
export type MessagingCurrency = typeof MESSAGING_CURRENCIES[number];
/** #400: countries the messaging element serves (@stripe/stripe-js 10.1.0 PaymentMethodMessaging `countryCode`). Without a
 *  country the element asks Stripe with the visitor's IP country and an unsupported one (e.g. IN) answers 400 on every
 *  config request, so the element is mounted only for these countries and always told which one. */
export const MESSAGING_COUNTRIES = ['AT', 'AU', 'BE', 'CA', 'CH', 'CZ', 'DE', 'DK', 'ES', 'FI', 'FR', 'GB', 'GR', 'IE', 'IT', 'NL', 'NO', 'NZ', 'PL', 'PT', 'RO', 'SE', 'US'] as const;
export type MessagingCountry = typeof MESSAGING_COUNTRIES[number];

/** The height of the line, on a phone and on a wide screen alike (measured with Stripe's own, #687). */
export const MESSAGING_HEIGHT = '48px';
const HOME: Partial<Record<MessagingCurrency, MessagingCountry>> = { AUD: 'AU', CAD: 'CA', GBP: 'GB', NZD: 'NZ', USD: 'US' };
export const MESSAGING_HOMES = Object.values(HOME);
/** The one country whose shoppers get pay-later methods in this currency; null when the currency has several (EUR) or none known. */
export const messagingHome = (currency: string | null | undefined): MessagingCountry | null => HOME[(currency ?? '').toUpperCase() as MessagingCurrency] ?? null;

/** Pay-later methods are offered to shoppers in the country of the currency. Only there is it worth keeping the line's place free before
 *  it arrives; elsewhere Stripe answers with an empty one. */
export const expectsMessaging = (o: Pick<PaymentMessagingOptions, 'currency' | 'countryCode'> | null | undefined): boolean => !!o && HOME[o.currency] === o.countryCode;

/** What the page keeps free above the form while it does not know everything yet, so that the form stays where it is drawn first (#828). `stripe` is
 *  the store's card gateway as the server knew it when it made the page; null: not known, both as before. The line's place is for shoppers in the
 *  currency's own country: `line` is that country, and the page hides the place for the others before its first paint (checkout-styles.ts, #836). */
export function firstPlaces(o: { loading: boolean; stripe: boolean | null; wallets: boolean; currency: string | null | undefined }): { wallets: boolean; line: MessagingCountry | null } {
	return {
		wallets: o.wallets || (o.loading && o.stripe !== false),
		line: o.loading && o.stripe === true ? messagingHome(o.currency) : null,
	};
}

export interface PaymentMessagingInputs {
	gatewayConfigured: boolean | null | undefined;
	publishableKey: string | null | undefined;
	amountCents: number | null | undefined;
	currency: string | null | undefined;
	/** The shopper's country: checkout's shipping country, else the visitor's (geo) country. Unknown or unsupported = none. */
	countryCode: string | null | undefined;
}

export interface PaymentMessagingOptions {
	publishableKey: string;
	amount: number;
	currency: MessagingCurrency;
	countryCode: MessagingCountry;
}

export function paymentMessagingOptions(inputs: PaymentMessagingInputs): PaymentMessagingOptions | null {
	if (!inputs.gatewayConfigured || !inputs.publishableKey) return null;
	const amount = inputs.amountCents ?? 0;
	if (!Number.isSafeInteger(amount) || amount <= 0) return null;
	const currency = (inputs.currency ?? '').toUpperCase();
	if (!(MESSAGING_CURRENCIES as readonly string[]).includes(currency)) return null;
	const countryCode = (inputs.countryCode ?? '').trim().toUpperCase();
	if (!(MESSAGING_COUNTRIES as readonly string[]).includes(countryCode)) return null;
	// A currency with one home country: everywhere else Stripe answers with an empty box, which would take a place of its own (#836).
	const home = messagingHome(currency);
	if (home && home !== countryCode) return null;
	return { publishableKey: inputs.publishableKey, amount, currency: currency as MessagingCurrency, countryCode: countryCode as MessagingCountry };
}
