/**
 * How the admin looks (#741): a palette, light or dark, an accent colour of one's own and the sidebar. The browser keeps it for the first
 * paint (public/look.js), the store keeps it for the person (preference `admin.look`). Whatever colour is picked, text on it and in it
 * reads at 4.5:1.
 */
import { contrast, mix } from './branding';

export const THEMES = [
  { id: 'neutral', name: 'Neutral', swatch: '#18181B', dark: '#F0F0F2', page: ['#FAFAFA', '#101012'] },
  { id: 'graphite', name: 'Graphite', swatch: '#5B5BD6', dark: '#7C7CF0', page: ['#F7F8FA', '#0E0F13'] },
  { id: 'porcelain', name: 'Porcelain', swatch: '#0A5DFA', dark: '#4D8DFF', page: ['#FFFFFF', '#08090A'] },
  { id: 'carbon', name: 'Carbon', swatch: '#985C00', dark: '#F5A623', page: ['#F7F3EC', '#14110D'] },
  { id: 'vermillion', name: 'Vermillion', swatch: '#C03811', dark: '#FF6242', page: ['#FBF8F6', '#16110F'] },
] as const;
export type ThemeId = (typeof THEMES)[number]['id'];
export type Mode = 'light' | 'dark' | 'system';
export type Sidebar = 'match' | 'dark';
/** `accent` null is the palette's own colour. */
export interface Look { theme: ThemeId; mode: Mode; accent: string | null; sidebar: Sidebar }

export const DEFAULT_LOOK: Look = { theme: 'neutral', mode: 'system', accent: null, sidebar: 'match' };
const HEX = /^#[0-9a-f]{6}$/i;

/** A look as stored, by this version or an older one; what is not understood is the default. */
export function readLook(v: unknown): Look | null {
  if (!v || typeof v !== 'object') return null;
  const o = v as Record<string, unknown>;
  return {
    theme: THEMES.find((t) => t.id === o.theme)?.id ?? DEFAULT_LOOK.theme,
    mode: o.mode === 'light' || o.mode === 'dark' ? o.mode : 'system',
    accent: typeof o.accent === 'string' && HEX.test(o.accent) ? o.accent.toUpperCase() : null,
    sidebar: o.sidebar === 'dark' ? 'dark' : 'match',
  };
}
export const sameLook = (a: Look, b: Look) => a.theme === b.theme && a.mode === b.mode && a.accent === b.accent && a.sidebar === b.sidebar;

const toward = (color: string, to: string, ok: (c: string) => boolean): string => {
  let c = color;
  for (let i = 1; i <= 40 && !ok(c); i++) c = mix(color, to, i / 40);
  return c;
};
const channels = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16)).join(' ');
/** The surfaces a colour has to read on: the lightest and the darkest that any palette has, per mode. */
const LIGHT = ['#FFFFFF', '#F0EAE0'], DARK = ['#0F1112', '#2A2320'], SHELL = '#22222A';

type Vars = Record<string, string>;
export interface AccentVars { light: Vars; dark: Vars; shell: Vars }

/** The variables a chosen colour sets, for the light page, the dark page and the dark sidebar. */
export function accentVars(accent: string): AccentVars {
  const page = (grounds: string[], button: string, end: string, soft: number): Vars => {
    // A button must stand out from the page: white on white or black on black would not.
    const fill = toward(accent, end, (c) => contrast(c, button) >= 1.55);
    const on = ['#FFFFFF', '#18181B'].find((c) => contrast(c, fill) >= 4.5) ?? '#000000';
    const softFill = mix(grounds[0]!, accent, soft);
    const text = toward(accent, end, (c) => [...grounds, softFill].every((g) => contrast(c, g) >= 4.5));
    return { '--accent': channels(fill), '--accent-hover': channels(mix(fill, on === '#FFFFFF' ? '#000000' : '#FFFFFF', 0.14)), '--on-accent': channels(on), '--accent-soft': channels(softFill), '--accent-text': channels(text) };
  };
  const active = mix(SHELL, accent, 0.18);
  return { light: page(LIGHT, LIGHT[0]!, '#000000', 0.12), dark: page(DARK, DARK[1]!, '#FFFFFF', 0.22), shell: { '--shell-active-bg': channels(active), '--shell-active-text': channels(toward(accent, '#FFFFFF', (c) => contrast(c, active) >= 4.5)) } };
}

export const VARS = ['--accent', '--accent-hover', '--on-accent', '--accent-soft', '--accent-text', '--shell-active-bg', '--shell-active-text'];
export const systemDark = () => window.matchMedia?.('(prefers-color-scheme: dark)').matches ?? false;

export function applyLook(look: Look): void {
  const root = document.documentElement;
  const dark = look.mode === 'dark' || (look.mode === 'system' && systemDark());
  root.dataset.theme = look.theme;
  root.dataset.sidebar = look.sidebar;
  root.classList.toggle('dark', dark);
  for (const v of VARS) root.style.removeProperty(v);
  if (!look.accent) return;
  const vars = accentVars(look.accent);
  for (const [k, v] of Object.entries({ ...vars[dark ? 'dark' : 'light'], ...(look.sidebar === 'dark' ? vars.shell : {}) })) root.style.setProperty(k, v);
}

const KEYS = { theme: 'sr-theme', mode: 'sr-mode', accent: 'sr-accent', sidebar: 'sr-sidebar', vars: 'sr-accent-vars' };

export function storedLook(): Look {
  try {
    const get = (k: string) => localStorage.getItem(k);
    // A palette picked before the sidebar could be chosen came with a dark one, and keeps it.
    return readLook({ theme: get(KEYS.theme), mode: get(KEYS.mode), accent: get(KEYS.accent), sidebar: get(KEYS.sidebar) ?? (get(KEYS.theme) ? 'dark' : 'match') })!;
  } catch { return DEFAULT_LOOK; }
}
export function storeLook(look: Look): void {
  try {
    localStorage.setItem(KEYS.theme, look.theme); localStorage.setItem(KEYS.mode, look.mode); localStorage.setItem(KEYS.sidebar, look.sidebar);
    if (look.accent) { localStorage.setItem(KEYS.accent, look.accent); localStorage.setItem(KEYS.vars, JSON.stringify(accentVars(look.accent))); }
    else { localStorage.removeItem(KEYS.accent); localStorage.removeItem(KEYS.vars); }
  } catch { /* storage blocked: the look lasts until the page closes */ }
}
