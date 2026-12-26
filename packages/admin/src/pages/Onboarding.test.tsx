// @vitest-environment jsdom
import { act } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ToastProvider } from '../components/Toast';
import { button, click, description, field, json, link, mount, serve, settle, type, type Sent } from '../test/screen';

const store = { storeId: '1', slug: 'main', name: 'My Store', currency: 'EUR', role: 'owner' };
const refresh = vi.fn(async () => {});
vi.mock('../auth', () => ({ useAuth: () => ({ store, refresh }) }));
const { default: Onboarding } = await import('./Onboarding');

let sent: Sent[] = [];
type Routes = Parameters<typeof serve>[0];
const saved = { 'PATCH /settings/store': () => json({ ok: true }) };
async function open(routes: Routes) {
  sent = serve({ ...saved, ...routes });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return mount(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><Onboarding /></MemoryRouter></ToastProvider></QueryClientProvider>);
}
const submit = async (c: HTMLElement) => { await act(async () => { c.querySelector('form')!.requestSubmit(); }); await settle(); };
async function preview(storefront: unknown, token: Routes[string] = () => json({ token: 't', previewUrl: null })) {
  const s = await open({ 'GET /cloudflare/settings': () => json({ address: null, reason: 'No address yet.', managedByServer: false, connection: null }), 'GET /settings/identity': () => json(storefront === undefined ? {} : { storefront }), 'POST /settings/preview-token': token });
  await submit(s.container);
  await click(button(s.container, 'Continue to the preview'));
  return s;
}
const tokens = () => sent.filter((x) => x.path === '/settings/preview-token').length;
beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
afterEach(() => vi.unstubAllGlobals());

describe('the store', () => {
  it('starts from the saved currency; a country only suggests one', async () => {
    const { container, done } = await open({});
    expect(field(container, 'Currency').value).toBe('EUR');
    expect(description(field(container, 'Suggest a currency for'))).toContain('not saved');
    await type(field(container, 'Suggest a currency for'), 'GB');
    expect(field(container, 'Currency').value).toBe('GBP');
    await submit(container);
    expect(sent[0]).toMatchObject({ method: 'PATCH', body: { name: 'My Store', currency: 'GBP' } });
    done();
  });

  it('a portfolio does not sell at first; a shop is left as it is', async () => {
    const { container, done } = await open({ 'PATCH /settings/selling': () => json({ selling: false }) });
    await click(container.querySelector('input[value=portfolio]'));
    expect(container.textContent).not.toContain('Currency');
    await submit(container);
    expect(sent.filter((x) => x.method === 'PATCH').map((x) => [x.path, x.body])).toEqual([['/settings/store', { name: 'My Store' }], ['/settings/selling', { portfolio: true, selling: false }]]);
    done();
  });

  it('a portfolio that also sells asks for a currency; without it nothing about money is asked', async () => {
    const { container, done } = await open({ 'PATCH /settings/selling': () => json({ selling: true }) });
    expect(container.querySelector('input[name=selling]')).toBeNull(); // a shop always sells
    await click(container.querySelector('input[value=portfolio]'));
    const sells = () => container.querySelector<HTMLInputElement>('input[name=selling]')!;
    expect([sells().checked, container.textContent!.includes('Currency')]).toEqual([false, false]);
    await click(sells());
    expect(field(container, 'Currency').value).toBe('EUR');
    await submit(container);
    expect(sent.filter((x) => x.method === 'PATCH').map((x) => [x.path, x.body])).toEqual([
      ['/settings/store', { name: 'My Store', currency: 'EUR' }], ['/settings/selling', { portfolio: true, selling: true }]]);
    done();
  });

  it('services come next and are optional: Cloudflare for every site, the bucket for a portfolio', async () => {
    const services = { 'PATCH /settings/selling': () => json({ selling: false }), 'GET /settings/identity': () => json({}),
      'GET /cloudflare/settings': () => json({ address: 'https://pictures.example.com', reason: null, managedByServer: false, connection: null }),
      'GET /storage/settings': () => json({ config: null, secretConfigured: false, watermark: null }) };
    const shop = await open(services);
    await submit(shop.container);
    expect([shop.container.textContent!.includes('Make a key at Cloudflare'), shop.container.textContent!.includes('bucket')]).toEqual([true, false]);
    shop.done();
    const { container, done } = await open(services);
    await click(container.querySelector('input[value=portfolio]'));
    await submit(container);
    expect([container.textContent!.includes('Make a key at Cloudflare'), container.textContent!.includes('A private bucket for your originals')]).toEqual([true, true]);
    await click(button(container, 'Continue to the preview'));
    expect(container.textContent).toContain('Your site preview');
    expect(sent.filter((x) => x.method === 'PUT')).toEqual([]);
    done();
  });

  it('a refused currency is shown at the field and the form is kept', async () => {
    const { container, done } = await open({ 'PATCH /settings/store': () => json({ error: { code: 'BAD_REQUEST', message: 'currency must be a two-decimal ISO 4217 code' } }, 400) });
    await type(field(container, 'Store name'), 'Blades');
    await type(field(container, 'Currency'), 'jpy');
    await submit(container);
    expect(description(field(container, 'Currency'))).toContain('two-decimal');
    expect(document.activeElement).toBe(field(container, 'Currency'));
    expect(field(container, 'Store name').value).toBe('Blades');
    done();
  });
});

describe('the storefront preview', () => {
  it.each([
    ['not_configured', 'No storefront is connected'], ['admin_address', 'points at this admin'], ['other_store', 'belongs to another store'],
  ])('without a shop (%s) it explains and makes no link', async (reason, text) => {
    const { container, done } = await preview({ kind: 'none', url: null, reason });
    expect(container.textContent).toContain(text);
    expect(button(container, 'Create a preview link')).toBeUndefined();
    expect(tokens()).toBe(0);
    expect(button(container, 'Go to dashboard')).toBeDefined();
    done();
  });

  it('a server that does not say where the shop is gets no preview', async () => {
    const { container, done } = await preview(undefined);
    expect(container.textContent).toContain('No storefront to preview');
    expect(tokens()).toBe(0);
    done();
  });

  it.each(['external', 'bundled'])('makes a link to an %s shop only when asked', async (kind) => {
    const { container, done } = await preview({ kind, url: 'https://shop.example.com', reason: null }, () => json({ token: 't', previewUrl: 'https://shop.example.com/?preview=t' }));
    expect(tokens()).toBe(0);
    await click(button(container, 'Create a preview link'));
    expect(tokens()).toBe(1);
    expect(link(container, /^Open storefront preview/)!.href).toBe('https://shop.example.com/?preview=t');
    expect(button(container, 'Copy preview link')).toBeDefined();
    done();
  });

  it('never offers a link to another address than the shop', async () => {
    const { container, done } = await preview({ kind: 'external', url: 'https://shop.example.com', reason: null }, () => json({ token: 't', previewUrl: 'https://admin.example.com/?preview=t' }));
    await click(button(container, 'Create a preview link'));
    expect(link(container, /^Open storefront preview/)).toBeUndefined();
    expect(container.textContent).not.toContain('admin.example.com');
    done();
  });

  it('can be tried again after a failure', async () => {
    let ok = false;
    const { container, done } = await preview({ kind: 'external', url: 'https://shop.example.com', reason: null },
      () => (ok ? json({ token: 't', previewUrl: 'https://shop.example.com/?preview=t' }) : json({ error: { code: 'X', message: 'not now' } }, 500)));
    await click(button(container, 'Create a preview link'));
    expect(container.querySelector('[role=alert]')!.textContent).toContain('not now');
    ok = true;
    await click(button(container, 'Try again'));
    expect(link(container, /^Open storefront preview/)).toBeDefined();
    done();
  });
});
