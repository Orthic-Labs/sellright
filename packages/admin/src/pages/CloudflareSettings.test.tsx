// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ToastProvider } from '../components/Toast';

const role = vi.hoisted(() => ({ now: 'owner' }));
vi.mock('../qa-mocks.js', () => ({ maybeMock: () => null }));
vi.mock('../auth', () => ({ useAuth: () => ({ store: { role: role.now } }) }));
import CloudflareSettings, { TOKEN_PAGE } from './CloudflareSettings';

let root: Root;
let client: QueryClient;
const flush = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const button = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find((node) => node.textContent?.trim() === text)!;
const free = { address: 'https://www.example.com', reason: null, managedByServer: false, connection: null };
const connection = { zone: 'example.com', address: 'https://www.example.com', proxied: true, checkedAt: '2026-01-01T00:00:00.000Z' };

async function show(first: object) {
  let status = first;
  const sent: Array<[string, unknown]> = [];
  vi.stubGlobal('fetch', vi.fn(async (_: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    if (method !== 'GET') { sent.push([method, init?.body ? JSON.parse(String(init.body)) : null]); status = { ...free, connection: method === 'PUT' ? connection : null }; }
    return { ok: true, status: 200, text: async () => JSON.stringify(method === 'GET' ? status : method === 'PUT' ? { connection } : { ok: true }) };
  }));
  const element = document.createElement('div'); document.body.appendChild(element);
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  root = createRoot(element);
  await act(async () => { root.render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><CloudflareSettings /></MemoryRouter></ToastProvider></QueryClientProvider>); }); await flush();
  return sent;
}
afterEach(async () => {
  if (root) await act(async () => root.unmount());
  client?.clear(); vi.unstubAllGlobals(); document.body.innerHTML = ''; role.now = 'owner';
});

it('sends the pasted key once, forgets it, checks again without it and disconnects after a question', async () => {
  const sent = await show(free);
  expect(button('Check again')).toBeUndefined();
  expect(button('Test and save').disabled).toBe(true);
  const input = document.querySelector<HTMLInputElement>('input[type=password]')!;
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, ' synthetic-key ');
    input.dispatchEvent(new Event('input', { bubbles: true }));
  });
  await act(async () => button('Test and save').click()); await flush();
  expect(document.body.textContent).toContain('www.example.com is connected through example.com');
  expect(document.querySelector<HTMLInputElement>('input[type=password]')!.value).toBe('');
  await act(async () => button('Check again').click()); await flush();
  await act(async () => button('Disconnect').click()); await flush();
  expect(sent).toEqual([['PUT', { token: 'synthetic-key' }], ['PUT', {}]]);
  await act(async () => [...document.querySelectorAll<HTMLButtonElement>('[role=alertdialog] button')].find((b) => b.textContent?.trim() === 'Disconnect')!.click()); await flush();
  expect(sent[2]![0]).toBe('DELETE');
  expect(button('Check again')).toBeUndefined();
});

it.each([
  [{ ...free, connection: { ...connection, proxied: false } }, 'do not go through Cloudflare'],
  [{ ...free, address: 'https://new.example.com', connection }, 'moved from www.example.com to new.example.com'],
  [{ ...free, managedByServer: true }, "already set up in the server's configuration"],
  [{ ...free, address: null, reason: 'Set the address first' }, 'Set the address first'],
])('says what needs doing: %#', async (status, text) => {
  await show(status);
  expect(document.body.textContent).toContain(text);
});

it('shows a manager the connection but nothing to change', async () => {
  role.now = 'manager';
  await show({ ...free, connection });
  expect(document.body.textContent).toContain('is connected through example.com');
  expect(document.querySelectorAll('button, input')).toHaveLength(0);
});

it('asks Cloudflare for three permissions, none of which can change the domain', () => {
  expect(JSON.parse(new URL(TOKEN_PAGE).searchParams.get('permissionGroupKeys')!)).toEqual([{ key: 'zone', type: 'read' }, { key: 'dns', type: 'read' }, { key: 'cache', type: 'purge' }]);
});
