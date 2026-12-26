import { useEffect } from 'react';
import { OPEN_PALETTE_EVENT, paletteWanted } from './palette-event';

/** Stands in while the quick search loads: a press of Ctrl+K or its button in that moment opens it as soon as it is there. */
export function PaletteWaiting() {
  useEffect(() => {
    const want = () => { paletteWanted.early = true; };
    const onKey = (e: KeyboardEvent) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); want(); } };
    document.addEventListener('keydown', onKey);
    window.addEventListener(OPEN_PALETTE_EVENT, want);
    return () => { document.removeEventListener('keydown', onKey); window.removeEventListener(OPEN_PALETTE_EVENT, want); };
  }, []);
  return null;
}
