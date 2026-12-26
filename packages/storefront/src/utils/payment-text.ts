/** What the API tells a shopper about a payment (`engine/internal/orders/facts.go` `Payment`). Of a card: its brand and last four, nothing more. */
export interface PaymentFacts {
	method: string;
	state: string;
	cardBrand?: string | null;
	cardLast4?: string | null;
}

const BRANDS: Record<string, string> = { amex: 'American Express', american_express: 'American Express', mastercard: 'Mastercard', jcb: 'JCB', unionpay: 'UnionPay', diners: 'Diners Club' };
const METHODS: Record<string, string> = { stripe: 'card', nmi: 'card', paypal: 'PayPal' };

const words = (value: string) => {
	const text = value.replace(/([a-z])([A-Z])/g, '$1 $2').replace(/[_-]+/g, ' ').trim();
	return text.charAt(0).toUpperCase() + text.slice(1);
};

/** What was paid with, as the order mail names it: "Visa ending 4242", "card" when the card is not known, "Sezzle". */
export function paymentMethodName(p: PaymentFacts): string {
	if (p.cardBrand && p.cardLast4) return `${BRANDS[p.cardBrand.toLowerCase()] ?? words(p.cardBrand)} ending ${p.cardLast4}`;
	return METHODS[p.method.toLowerCase()] ?? words(p.method);
}

/** One payment as a sentence for the shopper, never the gateway's name or its state: "Paid with Visa ending 4242". */
export function paymentText(p: PaymentFacts): string {
	const name = paymentMethodName(p);
	switch (p.state) {
		case 'captured': return `Paid with ${name}`;
		case 'authorized': return `Authorized with ${name}`;
		case 'pending': return `Payment with ${name} is pending`;
		case 'declined':
		case 'failed': return `Payment with ${name} did not go through`;
		default: return `${words(name)}: ${p.state}`;
	}
}
