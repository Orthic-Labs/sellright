// @vitest-environment jsdom
// The phone drawer: focus goes in, stays in, and comes back.
import { act } from 'react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { button, click, json, link, mount, press, serve, settle } from '../test/screen';

const store = { storeId: '1', slug: 'main', name: 'Main', currency: 'USD', role: 'owner' };
vi.mock('../auth', () => ({ useAuth: () => ({ me: { email: 'o@example.com' }, store, stores: [store], setStore: vi.fn(), logout: vi.fn() }) }));
vi.mock('../theme', () => ({ ThemeMenu: () => null }));
const { default: Layout } = await import('./Layout');

let widen: () => void = () => {};
beforeEach(() => {
  localStorage.clear(); sessionStorage.clear();
  Element.prototype.scrollIntoView = vi.fn();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: (_: string, f: () => void) => { widen = f; }, removeEventListener: vi.fn() }));
  serve({ 'GET /orders/tab-counts': () => json({}) });
});
afterEach(() => vi.unstubAllGlobals());

const open = async () => {
  const s = await mount(<MemoryRouter><Routes><Route element={<Layout />}><Route path="*" element={<button>on the page</button>} /></Route></Routes></MemoryRouter>);
  const menu = button(s.container, 'Open navigation')!;
  menu.focus();
  await click(menu);
  return { ...s, menu, drawer: s.container.querySelector('#app-sidebar') as HTMLElement, page: s.container.querySelector('section.main') as HTMLElement };
};

it('opens as a dialog with the page behind it out of reach', async () => {
  const { drawer, page, done } = await open();
  expect([drawer.getAttribute('role'), drawer.getAttribute('aria-modal')]).toEqual(['dialog', 'true']);
  expect(page.hasAttribute('inert')).toBe(true);
  expect(drawer.contains(document.activeElement)).toBe(true);
  done();
});

it('Tab goes round inside it, in both directions', async () => {
  const { drawer, done } = await open();
  const controls = [...drawer.querySelectorAll<HTMLElement>('button, a[href]')];
  const last = controls[controls.length - 1]!;
  last.focus();
  await press('Tab');
  expect(document.activeElement).toBe(controls[0]);
  await press('Tab', { shiftKey: true });
  expect(document.activeElement).toBe(last);
  done();
});

it.each([
  ['Escape', async () => press('Escape')],
  ['the close button', async () => click(button(document, 'Close navigation'))],
  ['the backdrop', async () => click(document.querySelector('.navbackdrop'))],
  ['following a link', async () => click(link(document, 'Orders'))],
])('%s closes it and returns to the menu button', async (_name, close) => {
  const { drawer, page, menu, done } = await open();
  await close(); await settle();
  expect(drawer.getAttribute('data-open')).toBe('false');
  expect(drawer.hasAttribute('role')).toBe(false);
  expect(page.hasAttribute('inert')).toBe(false);
  expect(document.activeElement).toBe(menu);
  done();
});

it('a window that becomes wide lets go of the focus', async () => {
  const { drawer, page, done } = await open();
  await act(async () => { widen(); });
  expect(drawer.getAttribute('data-open')).toBe('false');
  expect(page.hasAttribute('inert')).toBe(false);
  done();
});

it('has one entry per setting', async () => {
  const { drawer, done } = await open();
  await click(button(drawer, 'Configuration'));
  const links = [...drawer.querySelectorAll('a')];
  expect(new Set(links.map((a) => a.getAttribute('href'))).size).toBe(links.length);
  expect(new Set(links.map((a) => a.textContent)).size).toBe(links.length);
  done();
});
