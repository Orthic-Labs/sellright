import { describe, expect, it } from 'vitest';
import { orderConfirmation, shippingNotification, orderRefundConfirmation, orderUpdated, type OrderEmailDetails } from './templates.js';
import { paymentLabel } from './order-details.js';

const store = { name: 'Test Store', currency: 'USD', storefrontUrl: 'https://shop.example.test', fromEmail: 'store@example.test' };
const details: OrderEmailDetails = {
  placedAt: new Date('2026-11-25T16:30:50Z'), email: 'buyer@example.test', currency: 'USD',
  lines: [{ name: 'Basilisk · White G10', sku: 'PFBBASWHT', quantity: 2, unitPrice: 4500, lineTotal: 9000, notice: 'Ships in 3 weeks' }],
  subtotal: 9000, discountTotal: 1000, shippingTotal: 0, taxTotal: 650, grandTotal: 8650, couponCodes: ['SAVE10'],
  shippingMethod: 'USPS Ground',
  shippingAddress: { fullName: 'Pat Buyer', line1: '12 Example Rd', line2: 'Unit 3', city: 'Cordele', province: 'GA', postalCode: '31015', country: 'US', phone: '5550100' },
  billingAddress: { fullName: 'Pat Buyer', line1: '9 Billing St', city: 'Albany', province: 'GA', postalCode: '31701', country: 'US' },
  payment: 'Visa ending 4242',
};

const mustShow = ['12 Example Rd', 'Unit 3', 'Cordele, GA 31015', 'Phone: 5550100', '9 Billing St', 'buyer@example.test', 'Visa ending 4242',
  'SKU PFBBASWHT', '2 × 45.00 USD', 'Ships in 3 weeks', 'Subtotal: 90.00 USD', 'Discount (SAVE10): -10.00 USD', 'Shipping (USPS Ground): Free', 'Tax: 6.50 USD', 'Total: 86.50 USD', '2026-11-25'];

describe('order emails carry the full order (#466)', () => {
  const rendered = {
    confirmation: orderConfirmation(store, { code: 'DD1', grandTotal: 8650, currency: 'USD', lines: [], details }),
    shipping: shippingNotification(store, { code: 'DD1', trackingCode: '9400', carrier: 'USPS', details }),
    refund: orderRefundConfirmation(store, { code: 'DD1', amount: 100, currency: 'USD', refundedTotal: 100, grandTotal: 8650, details }),
    updated: orderUpdated(store, { code: 'DD1', currency: 'USD', beforeTotal: 9000, afterTotal: 8650, changes: [], balance: 0, details }),
  };
  for (const [kind, r] of Object.entries(rendered)) {
    it(`${kind}: html and text show address, items, totals, contact and payment`, () => {
      for (const s of mustShow) {
        expect(r.html, `${kind} html: ${s}`).toContain(s);
        expect(r.text, `${kind} text: ${s}`).toContain(s);
      }
    });
  }

  it('escapes customer-entered address text', () => {
    const r = orderConfirmation(store, { code: 'DD1', grandTotal: 1, currency: 'USD', lines: [], details: { ...details, shippingAddress: { line1: '<b>x</b>' } } });
    expect(r.html).not.toContain('<b>x</b>');
  });

  it('names points/credit the columns do not cover', () => {
    const r = orderConfirmation(store, { code: 'DD1', grandTotal: 8150, currency: 'USD', lines: [], details: { ...details, grandTotal: 8150 } });
    expect(r.text).toContain('Rewards / credit: -5.00 USD');
  });

  it('payment labels', () => {
    expect(paymentLabel('nmi', { card: { brand: 'visa', last4: '4242' } })).toBe('Visa ending 4242');
    expect(paymentLabel('sezzle', {})).toBe('Sezzle');
    expect(paymentLabel('stripe', null)).toBe('Card');
  });
});
