// @vitest-environment jsdom
// A site that sells nothing: the menu leaves out what only a shop needs.
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { json, link, mount, serve } from '../test/screen';

const store: Record<string, unknown> = { storeId: '1', slug: 'main', name: 'Main', currency: 'USD', role: 'owner', selling: false };
vi.mock('../auth', () => ({ useAuth: () => ({ me: { email: 'o@example.com' }, store, stores: [store], setStore: vi.fn(), logout: vi.fn() }) }));
vi.mock('../theme', () => ({ ThemeMenu: () => null }));
const { default: Layout } = await import('./Layout');

beforeEach(() => { localStorage.clear(); Element.prototype.scrollIntoView = vi.fn(); vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn() })); });
afterEach(() => vi.unstubAllGlobals());
const menu = async (orders: number) => {
  serve({ 'GET /orders/tab-counts': () => json({ all: orders, tofulfil: 0 }) });
  const s = await mount(<MemoryRouter><Routes><Route element={<Layout />}><Route path="*" element={<p>page</p>} /></Route></Routes></MemoryRouter>);
  return { ...s, items: [...s.container.querySelectorAll('nav a')].map((a) => a.textContent), groups: [...s.container.querySelectorAll('nav .grp')].map((g) => g.textContent) };
};

it('shows galleries, and no shop pages', async () => {
  const { container, items, groups, done } = await menu(0);
  expect(items).toEqual(['Home', 'Galleries', 'Marketing', 'Blog', 'Activity', 'Settings', 'Email', 'Picture storage', 'Cloudflare', 'SEO', 'Staff', 'Webhooks']);
  expect(groups).toEqual(['Your site', 'Pictures', 'Grow', 'Insights', 'Configuration']);
  expect(link(container, 'Galleries')!.getAttribute('href')).toBe('/collections');
  done();
});

it('keeps the orders of a site that sold before', async () => {
  const { items, done } = await menu(3);
  expect(items.slice(0, 5)).toEqual(['Home', 'Orders', 'Returns', 'Customers', 'Galleries']);
  done();
});

it('one that sells has the whole menu, with galleries', async () => {
  delete store.selling;
  store.portfolio = true;
  const { items, groups, done } = await menu(0);
  expect(items).toEqual(expect.arrayContaining(['Orders', 'Products', 'Galleries', 'Payments']));
  expect(items).not.toContain('Collections');
  expect(groups).not.toContain('Your site');
  done();
});
