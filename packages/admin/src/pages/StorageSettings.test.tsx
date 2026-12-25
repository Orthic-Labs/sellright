// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { ToastProvider } from '../components/Toast';

vi.mock('../qa-mocks.js', () => ({ maybeMock: () => null }));
import StorageSettings from './StorageSettings';

let root: Root;
let client: QueryClient;
const flush = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const button = (text: string) => [...document.querySelectorAll<HTMLButtonElement>('button')].find((node) => node.textContent?.trim() === text)!;
const input = (label: string) => [...document.querySelectorAll('label')].find((node) => node.textContent?.startsWith(label))!.querySelector('input')
  ?? document.getElementById([...document.querySelectorAll('label')].find((node) => node.textContent?.startsWith(label))!.htmlFor) as HTMLInputElement;
async function fill(node: HTMLInputElement, value: string) {
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(node, value);
    node.dispatchEvent(new Event('input', { bubbles: true }));
  });
}
afterEach(async () => {
  if (root) await act(async () => root.unmount());
  client?.clear(); vi.unstubAllGlobals(); document.body.innerHTML = '';
});

it('keeps the saved key unless one is typed, and tests only what is saved', async () => {
  const config = { endpoint: 'https://a.example.com', region: 'auto', bucket: 'originals', accessKeyId: 'AKIDEXAMPLE1' };
  const sent: Array<[string, string, unknown]> = [];
  vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    if (method !== 'GET') sent.push([method, String(url), JSON.parse(String(init?.body ?? '{}'))]);
    return { ok: true, status: 200, text: async () => JSON.stringify(method === 'GET' ? { config, secretConfigured: true } : method === 'PUT' ? { ok: true } : { working: false, error: 'This bucket does not exist' }) };
  }));
  const element = document.createElement('div'); document.body.appendChild(element);
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  root = createRoot(element);
  await act(async () => { root.render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><StorageSettings /></MemoryRouter></ToastProvider></QueryClientProvider>); }); await flush();

  expect(document.body.textContent).toContain('Not in use yet');
  expect(input('Secret access key').value).toBe('');
  expect(button('Test connection').disabled).toBe(false);
  await fill(input('Bucket'), 'others');
  expect(button('Test connection').disabled).toBe(true);
  await act(async () => button('Save').click()); await flush();
  expect(sent[0]![0]).toBe('PUT');
  expect(sent[0]![1]).toContain('/v1/admin/storage/settings');
  expect(sent[0]![2]).toEqual({ ...config, bucket: 'others' });

  await fill(input('Bucket'), 'originals');
  await act(async () => button('Test connection').click()); await flush();
  expect(sent[1]!.slice(0, 2)).toEqual(['POST', expect.stringContaining('/v1/admin/storage/settings/test')]);
  expect(document.body.textContent).toContain('This bucket does not exist');
});

it('checks every original, page by page, and names what is wrong', async () => {
  const config = { endpoint: 'https://a.example.com', region: 'auto', bucket: 'originals', accessKeyId: 'AKIDEXAMPLE1', verifiedAt: '2026-01-01T00:00:00.000Z' };
  const asked: unknown[] = [];
  vi.stubGlobal('fetch', vi.fn(async (url: RequestInfo | URL, init?: RequestInit) => {
    let answer: unknown = { config, secretConfigured: true, watermark: null };
    if (String(url).endsWith('/assets/originals/check')) {
      const { after } = JSON.parse(String(init!.body)); asked.push(after);
      answer = after ? { checked: 1, wrong: [{ assetId: 'b', path: 's/b.webp', name: 'DSC 2.jpg', reason: 'missing' }], next: null } : { checked: 100, wrong: [], next: 'a' };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify(answer) };
  }));
  const element = document.createElement('div'); document.body.appendChild(element);
  client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
  root = createRoot(element);
  await act(async () => { root.render(<QueryClientProvider client={client}><ToastProvider><MemoryRouter><StorageSettings /></MemoryRouter></ToastProvider></QueryClientProvider>); }); await flush();
  await act(async () => button('Check now').click()); await flush();
  expect(asked).toEqual([null, 'a']);
  expect(document.body.textContent).toContain('1 of 101 originals need a look');
  expect(document.body.textContent).toContain('DSC 2.jpg: not in the bucket');
});
