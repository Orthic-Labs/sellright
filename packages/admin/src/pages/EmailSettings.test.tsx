// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';

const mocks = vi.hoisted(() => ({
  status: { envManaged: false, credentialConfigured: true, config: { preset: 'custom', host: 'smtp.example.com', port: 587, secure: false, user: 'u' } },
  put: vi.fn(async (_path: string, _body: unknown) => ({ ok: true })),
}));
vi.mock('../api', () => ({ api: { get: async () => mocks.status, put: mocks.put, post: vi.fn() } }));
vi.mock('../components/Toast', () => ({ useToast: () => ({ success: vi.fn(), error: vi.fn() }) }));

import EmailSettings from './EmailSettings';

let root: Root;
let client: QueryClient;
const inputs = () => [...document.querySelectorAll('input')];
const password = () => document.querySelector<HTMLInputElement>('input[type="password"]')!;
const save = () => [...document.querySelectorAll('button')].find((b) => b.textContent === 'Save')!;
async function fill(input: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, value);
    input.dispatchEvent(new Event('input', { bubbles: true }));
  });
}
beforeEach(async () => {
  mocks.put.mockClear();
  const element = document.createElement('div'); document.body.appendChild(element);
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  root = createRoot(element);
  await act(async () => { root.render(<QueryClientProvider client={client}><EmailSettings /></QueryClientProvider>); });
  await act(async () => { await new Promise((done) => setTimeout(done, 20)); });
});
afterEach(async () => {
  await act(async () => root.unmount());
  client.clear();
  document.body.innerHTML = '';
});

it('asks for the password again when the mail server changes, and only then', async () => {
  const host = inputs().find((i) => i.value === 'smtp.example.com')!;
  expect(document.body.textContent).toContain('leave blank to keep it');
  expect(save().disabled).toBe(false);
  await fill(host, 'smtp2.example.com');
  expect(document.body.textContent).toContain('Enter the password again');
  expect(save().disabled).toBe(true);
  await fill(password(), 'synthetic');
  expect(save().disabled).toBe(false);
  await act(async () => save().click());
  expect(mocks.put).toHaveBeenCalledWith('/email/settings', expect.objectContaining({ host: 'smtp2.example.com', credential: 'synthetic' }));
  await fill(password(), '');
  await fill(host, 'SMTP.example.com');
  expect(save().disabled).toBe(false);
});
