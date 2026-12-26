import { useEffect, useRef, type RefObject } from 'react';

const ITEMS = '[role^="menuitem"]:not(:disabled), button:not(:disabled)';

/**
 * The keys of an open popover menu: focus starts on its first item, the arrows go round, Home and End go to the ends, Escape and Tab
 * close it. After Escape the focus is back where it was, on the button that opened the menu.
 */
export function useMenuKeys<T extends HTMLElement>(open: boolean, close: () => void): RefObject<T | null> {
  const menu = useRef<T>(null);
  const closing = useRef(close);
  closing.current = close;
  useEffect(() => {
    if (!open) return;
    const opener = document.activeElement as HTMLElement | null;
    const items = () => [...(menu.current?.querySelectorAll<HTMLElement>(ITEMS) ?? [])];
    items()[0]?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') { e.preventDefault(); closing.current(); opener?.focus(); return; }
      if (e.key === 'Tab') { closing.current(); opener?.focus(); return; }
      const all = items();
      const at = all.indexOf(document.activeElement as HTMLElement);
      const to = { ArrowDown: (at + 1) % all.length, ArrowUp: (Math.max(at, 0) - 1 + all.length) % all.length, Home: 0, End: all.length - 1 }[e.key];
      if (to === undefined || !all.length) return;
      e.preventDefault();
      all[to]!.focus();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [open]);
  return menu;
}
