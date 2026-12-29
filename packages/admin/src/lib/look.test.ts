// @vitest-environment jsdom
import { readFileSync } from 'node:fs';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { contrast } from './branding';
import { DEFAULT_LOOK, THEMES, accentVars, applyLook, readLook, storeLook, storedLook, type Look } from './look';

const css = readFileSync('src/theme-tokens.css', 'utf8');
const hex = (channels: string) => '#' + channels.trim().split(/\s+/).map((n) => Number(n).toString(16).padStart(2, '0')).join('');
/** The tokens a palette ends up with: the light block, and in dark mode the dark one over it. */
function tokens(theme: string, dark: boolean): Record<string, string> {
  const all: Record<string, string> = {};
  for (const [, selector, body] of css.replace(/\/\*[\s\S]*?\*\//g, '').matchAll(/([^{}]+)\{([^{}]*)\}/g)) {
    if (!selector!.includes(`[data-theme="${theme}"]`) || (selector!.includes('.dark') && !dark)) continue;
    for (const [, k, v] of body!.matchAll(/(--[\w-]+):([\d ]+);/g)) all[k!] = hex(v!);
  }
  return all;
}
const memory = () => { const m = new Map<string, string>(); return { getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k), clear: () => m.clear() }; };

beforeEach(() => {
  vi.stubGlobal('localStorage', memory());
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  const r = document.documentElement; r.removeAttribute('style'); r.className = ''; delete r.dataset.theme; delete r.dataset.sidebar;
});

describe('palettes', () => {
  for (const { id } of THEMES) for (const dark of [false, true]) {
    it(`${id} ${dark ? 'dark' : 'light'}: text reads on every surface`, () => {
      const t = tokens(id, dark);
      const pairs = [['--text', '--bg'], ['--text', '--surface'], ['--text', '--surface-2'], ['--text-muted', '--bg'], ['--text-muted', '--surface'], ['--text-muted', '--surface-2'], ['--on-accent', '--accent'], ['--accent', '--surface'], ['--accent', '--accent-soft'],
        ['--shell-text', '--shell-bg'], ['--shell-muted', '--shell-bg'], ['--shell-active-text', '--shell-active-bg']];
      for (const [a, b] of pairs) expect(contrast(t[a!]!, t[b!]!), `${a} on ${b}`).toBeGreaterThanOrEqual(4.5);
    });
  }
  it('neutral is the standard one', () => {
    expect(css).toMatch(/:root,\n\[data-theme="neutral"\]/);
    expect(DEFAULT_LOOK).toEqual({ theme: 'neutral', mode: 'system', accent: null, sidebar: 'match' });
  });
});

describe('a colour of one’s own', () => {
  const colours = ['#FFFFFF', '#000000', '#F5C518', '#FFFF00', '#00FFFF', '#808080', '#767676', '#2563EB', '#FF0000', '#00FF00', '#0000FF', '#C0FFEE', '#101012', '#FF6242'];
  for (const c of colours) it(`${c} reads on every palette`, () => {
    const v = accentVars(c);
    const h = (mode: 'light' | 'dark' | 'shell', k: string) => hex(v[mode][k]!);
    expect(contrast(h('shell', '--shell-active-text'), h('shell', '--shell-active-bg'))).toBeGreaterThanOrEqual(4.4);
    for (const mode of ['light', 'dark'] as const) {
      expect(contrast(h(mode, '--on-accent'), h(mode, '--accent')), `${mode} label`).toBeGreaterThanOrEqual(4.4); // 4.5 before rounding to whole channels
      expect(contrast(h(mode, '--on-accent'), h(mode, '--accent-hover')), `${mode} label, pointer on it`).toBeGreaterThanOrEqual(4.4);
      for (const { id } of THEMES) {
        const t = tokens(id, mode === 'dark');
        for (const s of ['--bg', '--surface', '--surface-2']) expect(contrast(h(mode, '--accent-text'), t[s]!), `${mode} ${id} ${s}`).toBeGreaterThanOrEqual(4.4);
        expect(contrast(h(mode, '--accent'), t['--surface']!), `${mode} ${id} button on page`).toBeGreaterThanOrEqual(1.5);
        expect(contrast(t['--text']!, h(mode, '--accent-soft')), `${mode} ${id} text on soft`).toBeGreaterThanOrEqual(4.5);
      }
      expect(contrast(h(mode, '--accent-text'), h(mode, '--accent-soft'))).toBeGreaterThanOrEqual(4.4);
    }
  });
  it('a bright yellow stays yellow on buttons', () => expect(hex(accentVars('#F5C518').light['--accent']!)).toBe('#f5c518'));
});

describe('kept', () => {
  it('reads what older versions stored: the palette stays, with its dark sidebar', () => {
    localStorage.setItem('sr-theme', 'carbon'); localStorage.setItem('sr-mode', 'dark');
    expect(storedLook()).toEqual({ theme: 'carbon', mode: 'dark', accent: null, sidebar: 'dark' });
  });
  it('is the standard look without a choice, or with nonsense', () => {
    expect(storedLook()).toEqual(DEFAULT_LOOK);
    expect(readLook({ theme: 'x', mode: 1, accent: 'red;}', sidebar: [] })).toEqual(DEFAULT_LOOK);
    expect(readLook(null)).toBeNull();
  });
  const looks: Look[] = [DEFAULT_LOOK, { theme: 'graphite', mode: 'dark', accent: '#F5C518', sidebar: 'dark' }, { theme: 'neutral', mode: 'light', accent: '#2563EB', sidebar: 'match' }, { theme: 'porcelain', mode: 'light', accent: '#D6286F', sidebar: 'dark' }];
  for (const look of looks) it(`the early script paints what the app paints: ${JSON.stringify(look)}`, () => {
    const r = document.documentElement;
    const painted = () => ({ theme: r.dataset.theme, sidebar: r.dataset.sidebar, dark: r.classList.contains('dark'), style: [...r.style].sort().map((k) => `${k}:${r.style.getPropertyValue(k)}`) });
    storeLook(look);
    expect(storedLook()).toEqual(look);
    applyLook(look);
    const app = painted();
    r.removeAttribute('style'); r.className = ''; delete r.dataset.theme; delete r.dataset.sidebar;
    new Function(readFileSync('public/look.js', 'utf8'))();
    expect(painted()).toEqual(app);
  });
  it('no script is written into the page: the security policy refuses it', () => {
    const html = readFileSync('index.html', 'utf8');
    expect(html).toContain('<script src="/look.js"></script>');
    expect(html).not.toMatch(/<script>/);
  });
});
