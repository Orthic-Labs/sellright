/** Shared by the catalog, content and manifest generators (it holds no tests of its own): random synthetic shops as SQL, and
 *  requests answered by the real app. Go seeds the same SQL and must answer with the same status, headers and bytes. */
import { closeSync, openSync, writeSync } from 'node:fs';
import { Client } from 'pg';
import { chance, int, pick, uuid as random } from './fuzz-lib.js';

/** All packages' tests share one database, so the ids of every generator and seed start differently. */
let prefix = '';
export const uuid = () => prefix + random().slice(8);

export const q = (v: unknown): string => v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v)
  : v instanceof Raw ? v.sql : `'${String(typeof v === 'object' ? JSON.stringify(v) : v).replaceAll("'", "''")}'`;
export class Raw { constructor(readonly sql: string) {} }
export const texts = (v: (string | null)[] | null) => new Raw(v === null ? 'NULL' : `ARRAY[${v.map(q).join(', ')}]::text[]`);
export const json = (v: unknown) => new Raw(q(JSON.stringify(v)));
export const insert = (table: string, row: Record<string, unknown>) => `INSERT INTO ${table} (${Object.keys(row).join(', ')}) VALUES (${Object.values(row).map(q).join(', ')})`;

const LS = String.fromCharCode(0x2028);
export const WORDS = ['Blade', 'blade', 'BLADE', 'Ünï', 'écru', 'Éc', 'Z', 'a', 'A', '10', '9', 'Tea & <b>Milk</b>', `li${LS}ne`, 'quote " \\ \'', '日本', 'ß', '😀', 'é', 'Demo', 'x,y', 'tab\there', '100%', 'a_b', '-dash', '(p)'];
export const name = () => Array.from({ length: int(1, 3) }, () => pick(WORDS)).join(pick([' ', ' ', '-']));
export const when = () => pick(['2024-02-29T23:59:59.999Z', '2025-01-02T03:04:05Z', '2025-06-07T08:09:10.123456Z', '2026-01-01T00:00:00.0009Z', '2026-10-11T12:13:14.5+02:00', '1969-12-31T23:59:59.25Z']);
const maybe = <T>(p: number, f: () => T): T | null => chance(p) ? f() : null;
const cents = () => pick([() => int(0, 9), () => int(100, 9999), () => 2500, () => 2500, () => int(100000, 2147483647)])();
const override = () => maybe(0.5, () => pick([0, -5, 1, 2500, int(100, 9999)]));

export const SPECS = ['Plain text', '<p>Hand made</p><ul><li>One</li><li>Two</li></ul>', 'Nice.<br>SPECS<br/>Blade Material: 14C28N.<br>Handle: G10: black<br>Bad line<br>: none<br>Weight : 3 oz .', '<<b>p>odd</p> &amp;lt; &nbsp;&quot;x&quot; &mdash; &#8212;&#x2014; &bogus;',
  'SPECS\nLabel that is far too long to be a label of any product at all: v\n A: b\n"\n C : d.', 'spec: a: b', '', ' ', 'Inspect the specs', `a${LS}b  c\r\nd "q", e`, 'x &#65;&#x1F600;&AMP; <script>y</script> 1 < 2 > 0', 'spec<br>Blade   Material: M390<br>blade material: other'];

export interface Shop { id: string; slug: string; products: string[]; variants: string[]; productIds: string[]; collections: string[]; posts: string[]; sql: string[] }
export interface ShopOptions { config?: Record<string, unknown>; row?: Record<string, unknown>; slugs: readonly string[]; products?: number; assets?: boolean }

/** A shop with drafts and deleted products, every kind of variant and stock row, and shared slugs. */
export function shop(slug: string, o: ShopOptions): Shop {
  const id = uuid(), sql: string[] = [], s: Shop = { id, slug, products: [], variants: [], productIds: [], collections: [], posts: [], sql };
  const at = '2031-01-01T00:00:00Z'; // later than any clock, so that nothing the engines stamp shows in a version or date
  sql.push(insert('store', { id, slug, name: pick(['Shop', 'Shop & <Sons>', 'Ünï Shop', '']), currency: pick(['USD', 'USD', 'EUR', 'usd']), tax_inclusive: chance(0.4), config: o.config ?? {}, created_at: at, updated_at: at, ...o.row }));
  const assets = Array.from({ length: 6 }, () => uuid());
  assets.forEach((a, i) => sql.push(insert('asset', { id: a, store_id: id, path: pick([`k${i}.jpg`, `/abs/${i}.png`, `https://cdn.example/${i}.webp`, `assets/${i} é.jpg`, i === 5 ? '' : `d/${i}.jpg`]) })));
  const taken = [...o.slugs];
  for (let n = 0; n < (o.products ?? int(4, 9)) && taken.length; n++) {
    const pslug = taken.splice(int(0, taken.length - 1), 1)[0]!, p = uuid();
    s.products.push(pslug); s.productIds.push(p);
    sql.push(insert('product', { id: p, store_id: id, slug: pslug, name: name(), status: pick(['active', 'active', 'active', 'active', 'draft']), description: maybe(0.8, () => pick(SPECS)),
      featured_asset_id: maybe(0.7, () => pick(assets)), deleted_at: maybe(0.1, when), created_at: at, updated_at: when(), vendor: maybe(0.6, () => pick(['Acme', ' acme ', 'Bö', '', '  '])), product_type: maybe(0.6, () => pick(['Knife', 'knife set', ''])),
      tags: texts(maybe(0.7, () => pick([[], ['new'], ['New', 'a%b', null], [' Sale ', 'a_b', 'x"y']]))), seo_title: maybe(0.3, name), seo_description: maybe(0.3, name), metafields: maybe(0.4, () => pick([{ feeds: { title: 'Feed ' + name() } }, { feeds: { title: 5 } }, { feeds: null }, [], json('x')])) }));
    for (const [i, a] of assets.entries()) if (chance(0.35)) sql.push(insert('product_asset', { store_id: id, product_id: p, asset_id: a, position: (i * 7) % 6 }));
    const options: string[] = [];
    for (let g = 0; g < int(0, 2); g++) {
      const gid = uuid(); sql.push(insert('product_option_group', { id: gid, store_id: id, product_id: p, name: pick(['Color', ' Size ', 'Material', 'color']), position: int(0, 1) }));
      for (let k = 0; k < int(1, 3); k++) { const oid = uuid(); options.push(oid); sql.push(insert('product_option', { id: oid, store_id: id, group_id: gid, value: pick(['Forest Green', 'XL', 'ünï', '--', 'Black & Tan']), position: int(0, 2) })); }
    }
    for (let k = 0; k < pick([0, 1, 1, 2, 3, 4]); k++) {
      const v = uuid(), sku = pick([`S${n}-${k}`, `s${n}-0${k}`, `Ü${n}.${k}`, `${n}${k}-1`]) + (chance(0.05) ? ' "q",' : '');
      s.variants.push(v);
      sql.push(insert('product_variant', { id: v, store_id: id, product_id: p, sku: `${sku}`, name: pick([() => name(), () => 'Default', () => ''])(), price: cents(), sale_price: override(), pre_order_price: override(), compare_at_price: override(),
        is_pre_order: chance(0.2), ship_date: maybe(0.3, when), weight_g: maybe(0.3, () => int(0, 900)), barcode: maybe(0.3, () => pick(['0123456789012', ' 99 ', ''])), enabled: !chance(0.15), deleted_at: maybe(0.08, when), created_at: at, updated_at: when(),
        fulfillment_type: pick(['physical', 'physical', 'physical', 'physical', 'digital_download', 'license', 'update_pass']), app_key: maybe(0.2, () => 'app'), backorder_label: maybe(0.4, () => pick(['Ships in 3 weeks', '  Soon ', ' ', '', ' x﻿'])),
        metafields: maybe(0.4, () => pick([{ shipDateLabel: 'Late "May"' }, { shipDateLabel: '' }, { shipDateLabel: 5 }, { shipDateLabel: null }, ['shipDateLabel'], json('text'), { other: 1 }])) }));
      for (const oid of options) if (chance(0.5)) sql.push(insert('variant_option', { store_id: id, variant_id: v, option_id: oid }));
      for (const [i, a] of assets.entries()) if (chance(0.2)) sql.push(insert('variant_asset', { store_id: id, variant_id: v, asset_id: a, position: (i * 5) % 6 }));
      if (chance(0.8)) sql.push(insert('stock', { variant_id: v, store_id: id, ...pick([{ on_hand: 0 }, { on_hand: int(1, 9) }, { on_hand: 3, allocated: 3 }, { on_hand: 3, allocated: 5, incoming: 4 }, { on_hand: 0, incoming: int(1, 9) }, { on_hand: 1, allocated: 6, incoming: 2 }, { on_hand: 2147483647 }]), updated_at: at }));
    }
    for (let r = 0; r < pick([0, 0, 1, 3, 14]); r++) sql.push(insert('product_review', { id: uuid(), store_id: id, product_id: p, author_name: name(), author_email: `r${r}@example.com`, rating: int(1, 5), title: maybe(0.5, name), body: name(), status: pick(['approved', 'approved', 'approved', 'pending', 'rejected']), verified_buyer: chance(0.5), reply: maybe(0.3, name), replied_at: maybe(0.3, when), created_at: when() }));
  }
  return s;
}

export interface Ask { m: string; p: string; h: Record<string, string> }
export type Answer = Ask & { s: number; rh: Record<string, string>; b: string };
/** Runs build for every scenario; ask sends one request to the real app and records the answer. */
export async function generate(kind: string, fallback: number, app: { request(p: string, i: RequestInit): Response | Promise<Response> },
  build: (n: number, tag: string, seed: (sql: string[]) => Promise<void>, ask: (p: string, h?: Record<string, string>, m?: string) => Promise<Answer>, record: (step: unknown) => void) => Promise<void>) {
  prefix = ['catalog', 'content', 'manifest'].indexOf(kind).toString() + (Number(process.env.FUZZ_SEED ?? 1) & 0xffffff).toString(16).padStart(7, 'c');
  const owner = new Client({ connectionString: process.env.OWNER_URL! }); await owner.connect();
  const N = Number(process.env.FUZZ_N ?? fallback), fd = openSync(process.env.FUZZ_OUT!, 'w'), counts: Record<string, number> = {}; let asked = 0;
  for (let n = 0; n < N; n++) {
    const steps: unknown[] = [];
    await build(n, `${kind}-${process.env.FUZZ_SEED ?? 1}-${n}`,
      async (sql) => { await owner.query(sql.join(';\n')); steps.push({ sql }); },
      async (p, h = {}, m = 'GET') => {
        const headers = { 'x-request-id': `r${++asked}`, ...h }, res = await app.request(p, { method: m, headers });
        const a: Answer = { m, p, h: headers, s: res.status, rh: Object.fromEntries(res.headers.entries()), b: await res.text() };
        steps.push(a); counts[res.status] = (counts[res.status] ?? 0) + 1; return a;
      },
      (step) => { steps.push(step); const k = String((step as { op: string }).op); counts[k] = (counts[k] ?? 0) + 1; });
    writeSync(fd, JSON.stringify({ steps }) + '\n');
  }
  closeSync(fd); await owner.end(); console.log(`rows ${N} ${kind}: ${asked} requests ${JSON.stringify(counts)}`);
}
export const enc = encodeURIComponent;
export { chance, int, pick };
