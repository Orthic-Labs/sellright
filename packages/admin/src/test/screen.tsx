// Shared by the screen tests: mounts a tree in jsdom, answers fetch from a table, and drives it as a person would.
import { act, type ReactNode } from 'react';
import { createRoot } from 'react-dom/client';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { vi } from 'vitest';
import '../qa-mocks'; // the API client loads it on its first request; loaded here, that request does not wait

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Body = Record<string, unknown> | undefined;
type Reply = Response | Promise<Response>;
export interface Sent { method: string; path: string; body: Body }

export const json = (body: unknown, status = 200, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json', ...headers } });

/** Answers fetch by "METHOD /path" (without /v1/admin and the query). A path nobody expects fails the request. */
export function serve(routes: Record<string, (body: Body) => Reply>): Sent[] {
  const sent: Sent[] = [];
  vi.stubGlobal('fetch', vi.fn(async (url: string, init?: RequestInit) => {
    const method = init?.method ?? 'GET';
    const path = String(url).replace(/^\/v1\/admin/, '').split('?')[0]!;
    const body = typeof init?.body === 'string' ? JSON.parse(init.body) as Body : undefined;
    sent.push({ method, path, body });
    const route = routes[`${method} ${path}`];
    if (!route) return json({ error: { code: 'NOT_FOUND', message: `no answer for ${method} ${path}` } }, 404);
    return route(body);
  }));
  return sent;
}

/** An answer the test releases when it wants to. */
export function later(): { reply: Promise<Response>; send: (r: Response) => Promise<void> } {
  let release!: (r: Response) => void;
  const reply = new Promise<Response>((r) => { release = r; });
  return { reply, send: async (r) => { release(r); await settle(); } };
}

export async function settle(times = 4) {
  for (let i = 0; i < times; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
}

export async function mount(ui: ReactNode) {
  const container = document.createElement('div');
  document.body.appendChild(container);
  const root = createRoot(container);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  await act(async () => { root.render(<QueryClientProvider client={client}>{ui}</QueryClientProvider>); });
  await settle();
  return { container, client, done: () => { act(() => root.unmount()); container.remove(); } };
}

export async function type(el: Element | null, value: string) {
  if (!el) throw new Error('no field to type in');
  const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
  await act(async () => {
    Object.getOwnPropertyDescriptor(proto, 'value')!.set!.call(el, value);
    el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
  });
}

export async function click(el: Element | null | undefined) {
  if (!el) throw new Error('nothing to click');
  await act(async () => { (el as HTMLElement).click(); });
  await settle();
}

export async function press(key: string, init: KeyboardEventInit = {}) {
  await act(async () => { document.activeElement!.dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...init })); });
}

export const button = (scope: ParentNode, name: string | RegExp) => named(scope, 'button', name) as HTMLButtonElement | undefined;
export const link = (scope: ParentNode, name: string | RegExp) => named(scope, 'a[href]', name) as HTMLAnchorElement | undefined;
function named(scope: ParentNode, selector: string, name: string | RegExp) {
  return [...scope.querySelectorAll(selector)].find((el) => {
    const text = (el.getAttribute('aria-label') ?? el.textContent ?? '').trim();
    return typeof name === 'string' ? text === name : name.test(text);
  });
}

/** The control a label names. */
export function field(scope: ParentNode, label: string): HTMLInputElement {
  const l = [...scope.querySelectorAll('label')].find((x) => x.textContent!.replace(/ \*$/, '').trim() === label);
  const el = l && document.getElementById(l.htmlFor);
  if (!el) throw new Error(`no field labelled ${label}`);
  return el as HTMLInputElement;
}
/** What a screen reader adds to a field after its name. */
export const description = (el: Element) => (el.getAttribute('aria-describedby') ?? '').split(' ').map((id) => document.getElementById(id)?.textContent ?? '').join(' ').trim();
