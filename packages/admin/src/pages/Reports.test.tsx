// @vitest-environment jsdom
// A report that failed is not an empty report, and every row that leads somewhere is a link.
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, json, link, mount, serve } from '../test/screen';

vi.mock('../auth', () => ({ useAuth: () => ({ store: { slug: 'main', name: 'Main', currency: 'USD' } }) }));
vi.mock('../components/SetupChecklist', () => ({ default: () => null }));
const { default: Reports } = await import('./Reports');
const { default: Dashboard } = await import('./Dashboard');

const sales = { totalRevenue: 5000, totalOrders: 2, series: ['01', '02', '03', '04'].map((d) => ({ day: `2026-01-${d}`, orders: 1, revenue: 1250 })) };
const empty = () => json({ items: [] });
const failed = () => json({ error: { message: 'the report timed out' } }, 500);
beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
afterEach(() => vi.unstubAllGlobals());
const show = (ui: React.ReactNode) => mount(<MemoryRouter>{ui}</MemoryRouter>);

it('reports: failed, empty and filled are three different things', async () => {
  let up = false;
  serve({ 'GET /reports/sales': () => json(sales), 'GET /reports/top-products': () => (up ? empty() : failed()), 'GET /reports/top-customers': failed });
  const { container, done } = await show(<Reports />);
  expect(container.textContent).toContain('Could not load top products');
  expect(container.textContent).toContain('Could not load top customers');
  expect(container.textContent).not.toContain('No product sales yet');
  expect(container.textContent).not.toContain('No customer activity yet');
  up = true;
  await click(button(container, 'Try again'));
  expect(container.textContent).toContain('No product sales yet');
  expect(container.textContent).toContain('Could not load top customers');
  done();
});

it('reports: a customer row is a link', async () => {
  serve({ 'GET /reports/sales': () => json(sales), 'GET /reports/top-products': empty, 'GET /reports/top-customers': () => json({ items: [{ id: 'c1', email: 'a@example.com', spent: 100, orders: 1 }] }) });
  const { container, done } = await show(<Reports />);
  expect(link(container, 'a@example.com')!.getAttribute('href')).toBe('/customers/c1');
  done();
});

const dashboard = { store: { slug: 'main', name: 'Main', currency: 'USD', published: true }, revenue: 1, orders: 1, aov: 1, pendingFulfillment: 0, customers: 1, lowStock: 0,
  recentOrders: [{ code: 'SR 1/2', state: 'Paid', grandTotal: 100, currency: 'USD', placedAt: null, createdAt: '2026-01-01T00:00:00Z', email: 'a@example.com' }] };

it('dashboard: a recent order is a link, and a failed trend says so', async () => {
  let up = false;
  serve({ 'GET /dashboard': () => json(dashboard), 'GET /reports/sales': () => (up ? json(sales) : failed()) });
  const { container, done } = await show(<Dashboard />);
  expect(link(container, 'SR 1/2')!.getAttribute('href')).toBe('/orders/SR%201%2F2');
  expect(container.textContent).toContain('The 30-day trend could not be loaded');
  up = true;
  await click(button(container, 'Try again'));
  expect(container.textContent).toContain('Last 30 days');
  expect(container.textContent).not.toContain('could not be loaded');
  done();
});

it('dashboard: payments setup leads to the payments page', async () => {
  serve({ 'GET /dashboard': () => json({ ...dashboard, orders: 0, recentOrders: [] }), 'GET /reports/sales': () => json(sales) });
  const { container, done } = await show(<Dashboard />);
  expect(link(container, /^Set up payments/)!.getAttribute('href')).toBe('/settings/payments');
  done();
});
