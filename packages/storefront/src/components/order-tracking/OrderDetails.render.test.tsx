import { ssrRenderToDom } from '@qwik.dev/core/testing';
import { describe, expect, it } from 'vitest';
import type { TrackedOrder } from '~/sellright/types/content';
import { OrderDetails } from './OrderDetails';
import { getLatestPreOrderShipDate } from './order-details-utils';

const order: TrackedOrder = {
  code: 'LABEL', state: 'Paid', displayStatus: 'Processing', placedAt: null, currency: 'USD',
  subtotal: 1000, shippingTotal: 0, taxTotal: 0, discountTotal: 0, grandTotal: 1000,
  shippingAddress: null, fulfillments: [], payments: [],
  lines: [{ sku: 'LABEL', name: 'Label fixture', productName: null, quantity: 1, unitPrice: 1000, lineTotal: 1000,
    isPreOrder: true, shipDate: '2027-01-01T00:00:00Z', shipDateLabel: 'Fall & <script>unsafe()</script>' }],
};

describe('shipping copy rendering', () => {
  it('escapes labels & prefers them over timestamp display without changing date arithmetic', async () => {
    const { document } = await ssrRenderToDom(<OrderDetails order={order} />, {});
    expect(document.body.textContent).toContain('Fall & <script>unsafe()</script>');
    expect(document.body.innerHTML).not.toContain('<script>unsafe()</script>');
    expect(document.body.textContent).not.toContain('January 1, 2027');
    expect(getLatestPreOrderShipDate(order)?.toISOString()).toBe('2027-01-01T00:00:00.000Z');
  });
});

describe('line name', () => {
  const named = async (line: Partial<TrackedOrder['lines'][number]>) => {
    const { document } = await ssrRenderToDom(<OrderDetails order={{ ...order, lines: [{ ...order.lines[0]!, ...line }] }} />, {});
    return [document.querySelector('h4')?.textContent, document.querySelector('img')?.getAttribute('alt')];
  };
  it('names the product and its variant, on the photo too', async () => {
    expect(await named({ productName: 'Camp Shirt', name: 'Medium - Cloud white', image: 'a/b.webp' })).toEqual(['Camp Shirt · Medium · Cloud white', 'Camp Shirt · Medium · Cloud white']);
  });
  it('an older order without the product keeps its line name', async () => {
    expect((await named({ productName: null, name: 'Medium' }))[0]).toBe('Medium');
  });
});

describe('payment', () => {
  it('names the card and the day as the rest of the site does, never the gateway or its state', async () => {
    const { document } = await ssrRenderToDom(<OrderDetails order={{ ...order, payments: [{ method: 'stripe', state: 'captured', amount: 1000, providerRef: null, errorMessage: null, createdAt: '2026-12-26T12:27:00.000Z', cardBrand: 'visa', cardLast4: '4242' }] }} />, {});
    const text = document.body.textContent ?? '';
    expect(text).toContain('Paid with Visa ending 4242');
    expect(text).toContain('Dec 26, 2026');
    expect(text).not.toMatch(/stripe|captured/i);
  });
});

describe('order summary', () => {
  it('shows discount and tax so the rows add up to the total (#393)', async () => {
    const { document } = await ssrRenderToDom(<OrderDetails order={{ ...order, subtotal: 21940, discountTotal: 2194, shippingTotal: 0, taxTotal: 1810, grandTotal: 21556 }} />, {});
    const text = document.body.textContent ?? '';
    expect(text).toContain('Discount');
    expect(text).toContain('-$21.94');
    expect(text).toContain('Tax');
    expect(text).toContain('$18.10');
  });
});

describe('backorder (#446)', () => {
  const plain: TrackedOrder = { ...order, lines: [{ ...order.lines[0], isPreOrder: false, shipDate: null, shipDateLabel: null }] };
  it('a backorder line shows its label and the order shows the one sentence', async () => {
    const o: TrackedOrder = { ...plain, hasBackorder: true, lines: [{ ...plain.lines[0], backorder: true, shipLabel: 'Ships in 3 weeks' }] };
    const { document } = await ssrRenderToDom(<OrderDetails order={o} />, {});
    expect(document.querySelector('[data-backorder-line]')?.textContent).toBe('Ships in 3 weeks');
    expect(document.querySelectorAll('[data-backorder-order-note]')).toHaveLength(1);
    expect(document.body.textContent).toContain('Your whole order ships together when these items arrive.');
  });
  it('a backorder line without a label says "Ships later"; no backorder shows nothing', async () => {
    const o: TrackedOrder = { ...plain, lines: [{ ...plain.lines[0], backorder: true, shipLabel: null }] };
    expect((await ssrRenderToDom(<OrderDetails order={o} />, {})).document.querySelector('[data-backorder-line]')?.textContent).toBe('Ships later');
    const none = (await ssrRenderToDom(<OrderDetails order={plain} />, {})).document;
    expect(none.querySelector('[data-backorder-line]')).toBeFalsy();
    expect(none.querySelector('[data-backorder-order-note]')).toBeFalsy();
  });
});
