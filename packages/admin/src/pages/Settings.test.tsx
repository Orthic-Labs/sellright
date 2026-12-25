// @vitest-environment jsdom
import { beforeEach, afterEach, expect, it, vi } from 'vitest';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { button, click, field, json, link, mount, serve, type } from '../test/screen';
import { pageKey } from '../lib/base-path';

vi.mock('../auth', () => ({ useAuth: () => ({ me: { email: 'o@example.com' }, store: { slug: 'main', name: 'Main', role: 'owner' }, logout: vi.fn(), refresh: vi.fn() }) }));
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn(), error: vi.fn() }) }));
vi.mock('../components/ShippingMethods', () => ({ default: () => <h2>Shipping methods</h2> }));
vi.mock('../components/PasskeysSection', () => ({ PasskeysSection: () => null }));
const { default: Settings } = await import('./Settings');

const Where = () => <output>{useLocation().pathname}</output>;
const open = (path: string) => mount(<MemoryRouter initialEntries={[path]}><Routes><Route path="/settings" element={<Settings />} /><Route path="/settings/:section" element={<Settings />} /></Routes><Where /></MemoryRouter>);
const nav = (c: HTMLElement) => c.querySelector('nav[aria-label="Settings sections"]') as HTMLElement;

beforeEach(() => {
  localStorage.clear(); sessionStorage.clear();
  serve({ 'GET /settings/store': () => json({ name: 'Main', currency: 'USD', taxRate: 0, storefrontUrl: null }), 'GET /2fa': () => json({ enabled: false }), 'GET /settings/security': () => json({ requireTotp: false, installRequireTotp: 'off' }) });
});
afterEach(() => vi.unstubAllGlobals());

it.each([['/settings', 'Store profile'], ['/settings/shipping', 'Shipping'], ['/settings/security', 'Security'], ['/settings/account', 'Account']])('%s opens its section', async (path, name) => {
  const { container, done } = await open(path);
  expect(nav(container).querySelector('[aria-current=page]')!.textContent!.trim()).toBe(name);
  done();
});

it('every section is a link, and following one moves the address', async () => {
  const { container, done } = await open('/settings');
  await click(link(nav(container), 'Shipping'));
  expect(container.querySelector('output')!.textContent).toBe('/settings/shipping');
  expect(container.textContent).toContain('Shipping methods');
  done();
});

it('an unknown section is the store profile', async () => {
  const { container, done } = await open('/settings/nothing');
  expect(container.querySelector('output')!.textContent).toBe('/settings');
  done();
});

it('settings with their own page are not listed twice', async () => {
  const { container, done } = await open('/settings');
  expect([...nav(container).querySelectorAll('a')].map((a) => a.textContent!.trim())).toEqual(['Store profile', 'Shipping', 'Order numbers', 'Customer sign-in', 'Security', 'Account']);
  done();
});

it('the sections are one page to the layout; the pages beside them are not', () => {
  expect(['/settings', '/settings/shipping', '/settings/sign-in', '/settings/security/'].map(pageKey)).toEqual(Array(4).fill('/settings'));
  expect(['/settings/payments', '/settings/email', '/orders/1'].map(pageKey)).toEqual(['/settings/payments', '/settings/email', '/orders/1']);
});

it('the base tax rate is edited on the tax page', async () => {
  const sent = serve({ 'GET /settings/store': () => json({ taxRate: 825 }), 'PATCH /settings/store': () => json({ ok: true }) });
  const { BaseTaxRate } = await import('../components/BaseTaxRate');
  const { container, done } = await mount(<BaseTaxRate />);
  expect(container.textContent).toContain('8.25%');
  await click(button(container, 'Edit rate'));
  await type(field(container, 'Tax rate %'), '8,5');
  expect(button(container, 'Save')!.disabled).toBe(true);
  await type(field(container, 'Tax rate %'), '7.5');
  await click(button(container, 'Save'));
  expect(sent.find((s) => s.method === 'PATCH')!.body).toEqual({ taxRate: 750 });
  done();
});

it('selling is turned off, and a public site is told what it needs before it sells again', async () => {
  let selling = true;
  const sent = serve({
    'GET /settings/store': () => json({ name: 'Main', currency: 'USD', taxRate: 0, storefrontUrl: null }), 'GET /2fa': () => json({ enabled: false }), 'GET /settings/security': () => json({}),
    'GET /settings/identity': () => json(selling ? {} : { selling }),
    'PATCH /settings/selling': (body) => {
      if ((body as { selling: boolean }).selling) return json({ error: { code: 'READINESS_NOT_MET', message: 'readiness checks not met' }, failing: ['payments'] }, 409);
      selling = false;
      return json({ selling });
    },
  });
  const { container, done } = await open('/settings');
  const box = () => container.querySelector<HTMLInputElement>('input[type=checkbox]')!;
  expect(box().checked).toBe(true);
  await click(box());
  await click(button(document, 'Cancel'));
  expect(sent.filter((x) => x.method === 'PATCH')).toEqual([]);
  await click(box());
  await click(button(document, 'Close the shop'));
  expect(box().checked).toBe(false);
  await click(box());
  expect(sent.filter((x) => x.method === 'PATCH').map((x) => x.body)).toEqual([{ selling: false }, { selling: true }]);
  expect(container.textContent).toContain('Set this up first: Payments.');
  expect(box().checked).toBe(false);
  done();
});
