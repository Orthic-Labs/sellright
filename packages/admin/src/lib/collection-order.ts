import type { CollectionRow } from '../api';

export type Placed = CollectionRow & { depth: number };

const byName = (a: { name: string }, b: { name: string }) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });

/** Those with the same parent, as visitors see them. The server sends them by name, so equal places keep that order. */
export const siblings = (rows: CollectionRow[], parentId: string | null): CollectionRow[] =>
  rows.filter((r) => r.parentId === parentId).sort((a, b) => (a.position === b.position ? 0 : (a.position ?? Infinity) - (b.position ?? Infinity)));

/** Every collection under its parent. Rows that no parent leads to (a stored loop) come last, so that none is lost. */
export function tree(rows: CollectionRow[]): Placed[] {
  const out: Placed[] = [];
  const seen = new Set<string>();
  const walk = (parentId: string | null, depth: number) => {
    for (const r of siblings(rows, parentId)) if (!seen.has(r.id)) { seen.add(r.id); out.push({ ...r, depth }); walk(r.id, depth + 1); }
  };
  walk(null, 0);
  for (const r of rows) if (!seen.has(r.id)) out.push({ ...r, depth: 0 });
  return out;
}

/** The day in a name like "27.07.2024", "27-07-2024" or "2024-07-27", as a number that sorts. Slashes are left out: 03/04 is two dates. */
export function dayOf(name: string): number | null {
  const iso = /(?<!\d)(\d{4})[-.](\d{1,2})[-.](\d{1,2})(?!\d)/.exec(name);
  const day = iso ? null : /(?<!\d)(\d{1,2})[-.](\d{1,2})[-.](\d{4})(?!\d)/.exec(name);
  const parts = iso ? [iso[1], iso[2], iso[3]] : day ? [day[3], day[2], day[1]] : null;
  if (!parts) return null;
  const [y, m, d] = parts.map(Number) as [number, number, number];
  return m >= 1 && m <= 12 && d >= 1 && d <= 31 ? y * 10_000 + m * 100 + d : null;
}

/** Newest day first; names without a day follow, by name. */
export const newestFirst = (rows: CollectionRow[]): CollectionRow[] => [...rows].sort((a, b) => (dayOf(b.name) ?? 0) - (dayOf(a.name) ?? 0) || byName(a, b));
export const nameOrder = (rows: CollectionRow[]): CollectionRow[] => [...rows].sort(byName);
