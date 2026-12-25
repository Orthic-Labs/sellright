// @vitest-environment jsdom
// The order of collections: moved one by one or sorted, always as a whole list of one parent.
import { afterEach, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { ToastProvider } from '../components/Toast';
import { button, click, json, mount, serve, settle } from '../test/screen';

const store = { storeId: '1', slug: 'main', name: 'Main', currency: 'USD', role: 'owner', selling: false as const };
vi.mock('../auth', () => ({ useAuth: () => ({ store }) }));
const { default: Collections } = await import('./Collections');
afterEach(() => vi.unstubAllGlobals());

const row = (id: string, name: string, parentId: string | null = null, position?: number) => ({ id, slug: id, name, parentId, products: 0, position });
const page = async () => {
  const sent = serve({
    'GET /collections': () => json({ items: [row('fair', 'Fair'), row('d1', '03.08.2024', 'fair'), row('d2', '27.07.2024', 'fair'), row('d3', '30.12.2023', 'fair'), row('zoo', 'Zoo', null, 0)] }),
    'PUT /collections/reorder': () => json({ ok: true }),
  });
  const s = await mount(<ToastProvider><MemoryRouter><Collections /></MemoryRouter></ToastProvider>);
  await settle();
  return { ...s, orders: () => sent.filter((s) => s.path === '/collections/reorder').map((s) => (s.body as { collectionIds: string[] }).collectionIds) };
};
const choose = async (menu: string, item: string) => { await click(button(document, menu)); await click([...document.querySelectorAll<HTMLElement>('[role=menuitem]')].find((e) => e.textContent === item)!); await settle(); };

it('shows each gallery under its parent and moves it among its own', async () => {
  const { container, orders, done } = await page();
  expect([...container.querySelectorAll('tbody tr td:first-child')].map((e) => e.textContent)).toEqual(['Zoo', 'Fair', '03.08.2024', '27.07.2024', '30.12.2023']);
  await choose('Order of 30.12.2023', 'Move up');
  await choose('Order of Zoo', 'Move down');
  expect(orders()).toEqual([['d1', 'd3', 'd2'], ['fair', 'zoo']]);
  done();
});

it('sorts the galleries inside one by the date in their names', async () => {
  const { orders, done } = await page();
  await choose('Order of Fair', 'Sort the galleries inside by date, newest first');
  expect(orders()).toEqual([['d1', 'd2', 'd3']]);
  await click(button(document, 'Sort'));
  expect([...document.querySelectorAll('[role=menuitem]')].map((e) => e.textContent)).toEqual(['Sort all by name']); // no dates at the top
  done();
});
