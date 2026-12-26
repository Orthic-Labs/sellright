import { describe, expect, it } from 'vitest';
import { paymentText } from './payment-text';

const visa = { cardBrand: 'visa', cardLast4: '4242' };
describe('paymentText', () => {
	it.each([
		[{ method: 'stripe', state: 'captured', ...visa }, 'Paid with Visa ending 4242'],
		[{ method: 'nmi', state: 'captured', cardBrand: 'Amex', cardLast4: '0005' }, 'Paid with American Express ending 0005'],
		[{ method: 'stripe', state: 'captured', cardBrand: null, cardLast4: null }, 'Paid with card'],
		[{ method: 'sezzle', state: 'captured' }, 'Paid with Sezzle'],
		[{ method: 'storeCredit', state: 'captured' }, 'Paid with Store Credit'],
		[{ method: 'gift_card', state: 'captured' }, 'Paid with Gift card'],
		[{ method: 'stripe', state: 'authorized', ...visa }, 'Authorized with Visa ending 4242'],
		[{ method: 'sezzle', state: 'pending' }, 'Payment with Sezzle is pending'],
		[{ method: 'stripe', state: 'declined', ...visa }, 'Payment with Visa ending 4242 did not go through'],
		[{ method: 'stripe', state: 'failed' }, 'Payment with card did not go through'],
		[{ method: 'stripe', state: 'new_state' }, 'Card: new_state'],
	])('%j', (payment, text) => { expect(paymentText(payment)).toBe(text); });
});
