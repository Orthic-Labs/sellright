// @vitest-environment jsdom
// Orders and Inventory on a phone. jsdom has no layout: this pins the markup and focus the phone styles rely on, and
// e2e/phone.spec.ts measures the result in a browser.
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, json, mount, serve, settle } from '../test/screen';

const store = { slug: 'main', role: 'owner', currency: 'USD' };
vi.mock('../auth', () => ({ useAuth: () => ({ store }) }));
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn(), error: vi.fn() }) }));
const { default: Orders } = await import('./Orders');
const { default: Inventory } = await import('./Inventory');

const order = { code: 'SR1', state: 'Paid', paymentStatus: 'paid', fulfillmentStatus: 'unfulfilled', grandTotal: 100, currency: 'USD', placedAt: null, createdAt: '2026-01-01T00:00:00Z', email: 'a@example.com', openQty: 1, shippedQty: 0 };
let phone = true;
beforeEach(() => {
  phone = true; localStorage.clear(); sessionStorage.clear();
  vi.stubGlobal('matchMedia', () => ({ matches: phone }));
  serve({
    'GET /orders': () => json({ items: [order], total: 1, page: 1, pageSize: 25 }), 'GET /orders/tab-counts': () => json({ all: 1 }), 'GET /shipping-methods': () => json({ items: [] }),
    'GET /inventory': () => json({ items: [{ variantId: 'v1', sku: 'KNIFE-1', name: 'Black', productName: 'Knife', onHand: 4, allocated: 1, available: 3 }], total: 1, page: 1, pageSize: 25 }),
  });
});
afterEach(() => vi.unstubAllGlobals());
const show = (ui: React.ReactNode) => mount(<MemoryRouter>{ui}</MemoryRouter>);
const frame = () => new Promise((r) => requestAnimationFrame(r));

it('the quick view takes the focus on a phone and gives it back to its order', async () => {
  const { container, done } = await show(<Orders />);
  const row = container.querySelector('tr[data-id=SR1]') as HTMLElement;
  await click(row);
  expect(document.activeElement).toBe(container.querySelector('.insp'));
  await click(button(container, 'Close quick view'));
  await frame(); await settle(1);
  expect(container.querySelector('.insp')).toBeNull();
  expect(document.activeElement).toBe(row);
  done();
});

it('beside the list on a desktop, the quick view leaves the focus alone', async () => {
  phone = false;
  const { container, done } = await show(<Orders />);
  await click(container.querySelector('tr[data-id=SR1]'));
  expect(container.querySelector('.insp')).not.toBeNull();
  expect(document.activeElement).toBe(document.body);
  done();
});

it('both lists stay tables for a screen reader when laid out as cards', async () => {
  for (const ui of [<Orders key="o" />, <Inventory key="i" />]) {
    const { container, done } = await show(ui);
    const table = container.querySelector('table')!;
    expect(table.getAttribute('role')).toBe('table');
    expect([...table.querySelectorAll('tr')].every((r) => r.getAttribute('role') === 'row')).toBe(true);
    expect([...table.querySelectorAll('td')].every((c) => c.getAttribute('role') === 'cell')).toBe(true);
    expect([...table.querySelectorAll('th')].every((c) => c.getAttribute('role') === 'columnheader')).toBe(true);
    done();
  }
});

it('an inventory card labels each value; its title and checkbox need no label', async () => {
  const { container, done } = await show(<Inventory />);
  const cells = [...container.querySelectorAll('tbody td')];
  expect(cells.map((c) => c.getAttribute('data-label'))).toEqual([null, null, 'SKU', 'Status', 'Committed', 'Incoming', 'Sellable', 'On hand', 'Adjust']);
  expect(cells[0]!.hasAttribute('data-select')).toBe(true);
  done();
});
