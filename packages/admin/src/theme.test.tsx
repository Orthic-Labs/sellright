// @vitest-environment jsdom
import { act } from 'react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { json, mount, press, serve, settle } from './test/screen';

vi.mock('./auth', () => ({ useAuth: () => ({ store: { slug: 'main' } }) }));
const { ThemeMenu } = await import('./theme');
const { OPEN_APPEARANCE_EVENT } = await import('./components/palette-event');
const { _resetBrandingForTest } = await import('./lib/branding');

const root = document.documentElement;
let saved: unknown, put: unknown[], done: () => void = () => {};
const routes = (look = () => json({ key: 'admin.look', value: saved }) as unknown) => ({
  'GET /preferences/admin.look': look,
  'PUT /preferences/admin.look': (body: unknown) => { put.push(body); return json({}); },
  'GET /branding': () => json({ storeName: 'S', logoUrl: null, theme: { primary: '#F5C518' }, fontFaces: [] }),
});
beforeEach(() => {
  saved = null; put = [];
  localStorage.clear(); root.removeAttribute('style'); root.className = ''; _resetBrandingForTest();
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  serve(routes() as never);
});
afterEach(() => { done(); vi.unstubAllGlobals(); });

const show = async () => {
  const s = await mount(<ThemeMenu />);
  done = s.done;
  const dialog = () => s.container.querySelector<HTMLElement>('[role=dialog]');
  const hit = async (name: string, group?: string) => {
    const b = [...(group ? s.container.querySelector(`[aria-label="${group}"]`)! : s.container).querySelectorAll('button')].find((x) => (x.getAttribute('aria-label') ?? x.textContent) === name);
    expect(b, name).toBeTruthy();
    await act(async () => { b!.click(); });
  };
  return { ...s, dialog, hit };
};
const written = async () => { await act(async () => { await new Promise((ok) => setTimeout(ok, 650)); }); await settle(); return put; };

it('opens from its button and from the menu’s event, and closes on Escape', async () => {
  const s = await show();
  await s.hit('Appearance');
  expect(s.dialog()).not.toBeNull();
  await press('Escape');
  expect(s.dialog()).toBeNull();
  await act(async () => { window.dispatchEvent(new Event(OPEN_APPEARANCE_EVENT)); });
  expect(s.dialog()).not.toBeNull();
});

it('applies a choice at once and saves it for the person', async () => {
  const s = await show();
  await s.hit('Appearance');
  await s.hit('Dark', 'Light or dark');
  expect(root.classList.contains('dark')).toBe(true);
  await s.hit('Dark', 'Sidebar');
  expect(root.dataset.sidebar).toBe('dark');
  expect(await written()).toEqual([{ value: { theme: 'neutral', mode: 'dark', accent: null, sidebar: 'dark' } }]); // one save for both
});

it('takes the look the person saved on another computer', async () => {
  saved = { theme: 'graphite', mode: 'dark', accent: '#2563EB', sidebar: 'dark' };
  await show();
  await settle();
  expect(root.dataset.theme).toBe('graphite');
  expect(root.classList.contains('dark')).toBe(true);
  expect(root.style.getPropertyValue('--accent')).not.toBe('');
  expect(await written()).toEqual([]);
});

it('a choice made before the saved look arrives wins', async () => {
  let answer = () => {};
  serve(routes(() => new Promise((ok) => { answer = () => ok(json({ value: { theme: 'carbon', mode: 'dark' } })); })) as never);
  const s = await show();
  await s.hit('Appearance');
  await s.hit('Porcelain', 'Background');
  await act(async () => { answer(); });
  await settle();
  expect(root.dataset.theme).toBe('porcelain');
});

it('offers the site’s own colour, any other one, and the way back', async () => {
  const s = await show();
  await s.hit('Appearance');
  await settle();
  await s.hit('Your site’s color');
  expect(root.style.getPropertyValue('--accent')).toBe('245 197 24');
  const any = s.container.querySelector<HTMLInputElement>('input[type=color]')!;
  await act(async () => { Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(any, '#123456'); any.dispatchEvent(new Event('input', { bubbles: true })); });
  expect(root.style.getPropertyValue('--accent')).toBe('18 52 86');
  expect((await written()).at(-1)).toEqual({ value: { theme: 'neutral', mode: 'system', accent: '#123456', sidebar: 'match' } });
  await s.hit('Back to standard');
  expect(root.getAttribute('style') ?? '').toBe('');
});
