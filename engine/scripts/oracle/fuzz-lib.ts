/** Shared parts of the oracle generators: seeded randomness, one-field corruption and row output. */
import { closeSync, openSync, writeSync } from 'node:fs';

let seed = Number(process.env.FUZZ_SEED ?? 1);
export const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
export const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
export const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
export const chance = (p: number) => rnd() < p;
export const hex = (n = 64) => Array.from({ length: n }, () => '0123456789abcdef'[int(0, 15)]).join('');
export const uuid = () => `${hex(8)}-${hex(4)}-4${hex(3)}-8${hex(3)}-${hex(12)}`;
export const price = () => pick([() => int(0, 5), () => int(1, 999), () => int(1000, 99999), () => pick([101, 333, 999, 1, 2, 3, 2500]), () => int(100000, 5000000)])();
export const RATES = [0, 0, 875, 1000, 2000, 725, 1, 9999, 1900];
export const N = (fallback: number) => Number(process.env.FUZZ_N ?? fallback);

/** A V8 syntax error quotes the text, so only its type is compared. */
export const run = (f: () => unknown): { out: unknown } | { error: string; code?: string } => {
  try { return { out: f() ?? null }; } catch (e) {
    return { error: e instanceof SyntaxError ? 'Unreadable JSON' : (e as Error).message, ...((e as any).code ? { code: (e as any).code } : {}) };
  }
};

type Path = Array<string | number>;
export function paths(v: any, at: Path = [], out: Path[] = []): Path[] {
  if (v && typeof v === 'object') for (const k of Object.keys(v)) { const p = [...at, Array.isArray(v) ? Number(k) : k]; out.push(p); paths(v[k], p, out); }
  return out;
}
const parent = (root: any, p: Path) => p.slice(0, -1).reduce((v, k) => v[k], root);
/** Every value one field is replaced with; undefined deletes it. */
export function replacements(v: any): unknown[] {
  const common = [undefined, null, 0, 1, -1, 1.5, '', 'x', true, false, [], {}, [null], 2147483648];
  if (typeof v === 'number') common.push(v + 1, v - 1, -v, String(v), [v], 1e21);
  if (typeof v === 'string') common.push(v.toUpperCase(), v.toLowerCase(), v + 'a', v.slice(1), [v], ' ' + v);
  if (typeof v === 'boolean') common.push(!v, String(v));
  if (Array.isArray(v)) common.push([...v].reverse(), v.slice(1), [...v, null], [...v, 0], [...v, ...v], { ...v }, 'ab', { length: v.length });
  else if (v && typeof v === 'object') common.push({ ...v, extra: 1 }, { ...v, _x: { B: 1, a: [2], 10: 3, 9: null } }, Object.fromEntries(Object.entries(v).reverse()), [v]);
  return common.filter(x => x === undefined || JSON.stringify(x) !== JSON.stringify(v) || typeof v === 'object');
}
export function corrupt<T>(root: T, p: Path, value: unknown): T {
  const copy = JSON.parse(JSON.stringify(root)), o = parent(copy, p), k = p[p.length - 1]!;
  if (value === undefined) { if (Array.isArray(o)) o.splice(Number(k), 1); else delete o[k]; } else o[k] = JSON.parse(JSON.stringify(value));
  return copy;
}
export function writer() {
  const fd = openSync(process.env.FUZZ_OUT!, 'w'); const counts: Record<string, number> = {}; let buffer: string[] = [];
  const flush = () => { if (buffer.length) writeSync(fd, buffer.join('\n') + '\n'); buffer = []; };
  return { row(kind: string, input: unknown, result: object) { counts[kind] = (counts[kind] ?? 0) + 1; if ('error' in result) counts[`${kind} errors`] = (counts[`${kind} errors`] ?? 0) + 1;
    buffer.push(JSON.stringify({ kind, in: input, ...result })); if (buffer.length > 500) flush(); },
  end() { flush(); closeSync(fd); console.log(JSON.stringify(counts)); } };
}
