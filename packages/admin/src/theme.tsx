/**
 * The Appearance panel in the top bar (#741): light or dark, a colour, a palette and the sidebar, applied while you pick. The browser
 * keeps the choice for the first paint, the store keeps it for the person (preference `admin.look`), so it is there on the next computer too.
 */
import { useCallback, useEffect, useRef, useState } from 'react';
import { Check, Monitor, Moon, Palette, Plus, Sun } from 'lucide-react';
import { api } from './api';
import { useAuth } from './auth';
import { OPEN_APPEARANCE_EVENT } from './components/palette-event';
import { useDialogFocus } from './components/useDialogFocus';
import { loadBranding } from './lib/branding';
import { DEFAULT_LOOK, THEMES, applyLook, readLook, sameLook, storeLook, storedLook, systemDark, type Look, type Mode, type Sidebar } from './lib/look';

const PATH = '/preferences/admin.look';
const MODES: { id: Mode; label: string; icon: typeof Sun }[] = [{ id: 'light', label: 'Light', icon: Sun }, { id: 'dark', label: 'Dark', icon: Moon }, { id: 'system', label: 'Automatic', icon: Monitor }];
const COLOURS = [{ name: 'Blue', hex: '#2563EB' }, { name: 'Violet', hex: '#7046E8' }, { name: 'Green', hex: '#15803D' }, { name: 'Orange', hex: '#EA580C' }, { name: 'Pink', hex: '#D6286F' }];

function useLook() {
  const { store } = useAuth();
  const slug = store?.slug;
  const [look, setLook] = useState<Look>(storedLook);
  const touched = useRef(false);
  const saving = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(() => {
    applyLook(look);
    if (look.mode !== 'system') return;
    const mq = window.matchMedia?.('(prefers-color-scheme: dark)');
    const again = () => applyLook(look);
    mq?.addEventListener('change', again);
    return () => mq?.removeEventListener('change', again);
  }, [look]);
  useEffect(() => {
    if (!slug) return;
    let live = true;
    touched.current = false;
    api.get<{ value: unknown }>(PATH).then((r) => {
      const saved = readLook(r.value);
      if (!live || touched.current || !saved) return; // a colour picked before the answer came wins
      storeLook(saved);
      setLook((now) => (sameLook(now, saved) ? now : saved));
    }).catch(() => undefined);
    return () => { live = false; };
  }, [slug]);
  const change = useCallback((part: Partial<Look>) => {
    touched.current = true;
    setLook((now) => {
      const next = { ...now, ...part };
      storeLook(next);
      if (saving.current) clearTimeout(saving.current);
      saving.current = setTimeout(() => { void api.put(PATH, { value: next }).catch(() => undefined); }, 500);
      return next;
    });
  }, []);
  return { look, change };
}

const heading = 'mb-1.5 text-[12px] font-medium text-muted';
const segment = (on: boolean) => `flex flex-1 items-center justify-center gap-1.5 rounded-md px-2 py-1.5 text-[12px] font-medium transition-colors ${on ? 'bg-surface text-ink shadow-card ring-1 ring-line-strong' : 'text-muted hover:text-ink'}`;
const dot = 'grid h-6 w-6 flex-none place-items-center rounded-full ring-1 ring-line-strong ring-offset-1 ring-offset-surface';

function Swatch({ hex, name, on, pick }: { hex: string; name: string; on: boolean; pick: () => void }) {
  return (
    <button type="button" title={name} aria-label={name} aria-pressed={on} onClick={pick} className={`${dot} ${on ? 'ring-2 ring-ink' : ''}`} style={{ background: hex }}>
      {on && <Check size={14} aria-hidden="true" className="text-white mix-blend-difference" />}
    </button>
  );
}

export function ThemeMenu() {
  const { look, change } = useLook();
  const [open, setOpen] = useState(false);
  const [site, setSite] = useState<string | null>(null);
  const root = useRef<HTMLDivElement>(null);
  const panel = useRef<HTMLDivElement>(null);
  const close = useCallback(() => setOpen(false), []);
  useDialogFocus(open, panel, close);
  useEffect(() => {
    const show = () => setOpen(true);
    window.addEventListener(OPEN_APPEARANCE_EVENT, show);
    return () => window.removeEventListener(OPEN_APPEARANCE_EVENT, show);
  }, []);
  useEffect(() => {
    if (!open) return;
    void loadBranding().then((b) => setSite(b.theme?.primary?.toUpperCase() ?? null));
    const outside = (e: MouseEvent) => { if (!root.current?.contains(e.target as Node)) setOpen(false); };
    document.addEventListener('mousedown', outside);
    return () => document.removeEventListener('mousedown', outside);
  }, [open]);

  const theme = THEMES.find((t) => t.id === look.theme)!;
  const dark = look.mode === 'dark' || (look.mode === 'system' && systemDark());
  const offered = [...(site && /^#[0-9A-F]{6}$/.test(site) ? [{ name: 'Your site’s color', hex: site }] : []), ...COLOURS.filter((c) => c.hex !== site)];
  const own = look.accent !== null && !offered.some((c) => c.hex === look.accent);

  return (
    <div className="relative" ref={root}>
      <button type="button" onClick={() => setOpen((o) => !o)} aria-label="Appearance" aria-haspopup="dialog" aria-expanded={open}
        className="flex h-[30px] items-center gap-1.5 rounded-lg px-2 text-[12.5px] font-medium text-muted hover:bg-surface-2 hover:text-ink">
        <Palette size={16} aria-hidden="true" /><span className="hidden sm:inline">Appearance</span>
      </button>
      {open && (
        <div ref={panel} role="dialog" aria-label="Appearance" tabIndex={-1}
          className="fixed right-3 top-[52px] z-50 max-h-[calc(100dvh-64px)] w-[304px] max-w-[calc(100vw-24px)] overflow-y-auto rounded-xl border border-line bg-surface p-4 text-ink shadow-modal animate-fade-in focus:outline-none">
          <div className="mb-3 flex items-center justify-between">
            <h2 className="text-[14px] font-semibold">Appearance</h2>
            <button type="button" disabled={sameLook(look, DEFAULT_LOOK)} onClick={() => change(DEFAULT_LOOK)} className="rounded text-[12px] text-muted hover:text-ink disabled:invisible">Back to standard</button>
          </div>
          <div className="flex gap-1 rounded-lg bg-surface-2 p-1" role="group" aria-label="Light or dark">
            {MODES.map(({ id, label, icon: Icon }) => <button key={id} type="button" aria-pressed={look.mode === id} onClick={() => change({ mode: id })} className={segment(look.mode === id)}><Icon size={14} aria-hidden="true" />{label}</button>)}
          </div>

          <p className={`${heading} mt-4`}>Color</p>
          <div className="flex flex-wrap gap-2.5 p-0.5" role="group" aria-label="Color">
            <Swatch hex={dark ? theme.dark : theme.swatch} name={`${theme.name}’s own color`} on={!look.accent} pick={() => change({ accent: null })} />
            {offered.map((c) => <Swatch key={c.hex} hex={c.hex} name={c.name} on={look.accent === c.hex} pick={() => change({ accent: c.hex })} />)}
            <label title="Any color" className={`${dot} relative cursor-pointer overflow-hidden focus-within:ring-2 focus-within:ring-ink ${own ? 'ring-2 ring-ink' : ''}`}
              style={{ background: own ? look.accent! : 'conic-gradient(#ef4444,#eab308,#22c55e,#06b6d4,#3b82f6,#d946ef,#ef4444)' }}>
              {own ? <Check size={14} aria-hidden="true" className="text-white mix-blend-difference" /> : <span className="grid h-4 w-4 place-items-center rounded-full bg-surface"><Plus size={11} aria-hidden="true" /></span>}
              <input type="color" aria-label="Any color" value={look.accent ?? theme.swatch} onChange={(e) => change({ accent: e.target.value.toUpperCase() })} className="absolute inset-0 h-full w-full cursor-pointer opacity-0" />
            </label>
          </div>

          <p className={`${heading} mt-4`}>Background</p>
          <div className="grid grid-cols-2 gap-1.5" role="group" aria-label="Background">
            {THEMES.map((t) => (
              <button key={t.id} type="button" aria-pressed={look.theme === t.id} onClick={() => change({ theme: t.id })}
                className={`flex items-center gap-2 rounded-lg border px-2 py-1.5 text-left text-[12.5px] ${look.theme === t.id ? 'border-ink font-medium' : 'border-line hover:bg-surface-2'}`}>
                <span aria-hidden="true" className="grid h-5 w-5 flex-none place-items-center rounded-md ring-1 ring-line-strong" style={{ background: t.page[dark ? 1 : 0] }}><span className="h-2 w-2 rounded-full" style={{ background: look.accent ?? (dark ? t.dark : t.swatch) }} /></span>
                {t.name}
              </button>
            ))}
          </div>

          <p className={`${heading} mt-4`}>Sidebar</p>
          <div className="flex gap-1 rounded-lg bg-surface-2 p-1" role="group" aria-label="Sidebar">
            {([['match', 'Like the page'], ['dark', 'Dark']] as [Sidebar, string][]).map(([id, label]) => <button key={id} type="button" aria-pressed={look.sidebar === id} onClick={() => change({ sidebar: id })} className={segment(look.sidebar === id)}>{label}</button>)}
          </div>
          <p className="mt-3 text-[11.5px] leading-snug text-muted">Only for you, on every computer you sign in on.</p>
        </div>
      )}
    </div>
  );
}
