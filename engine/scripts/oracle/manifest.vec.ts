/** Catalogue generations written by the real publisher over random shops and random edits: every file's bytes, the error of a
 *  refused publication, and the pages purged after it. */
import { mkdtemp, readdir, readFile, rm, utimes } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'vitest';
import { invalidateStoreCache } from '../src/store-context.js';
import { publishCatalogManifest } from '../src/manifest/catalog.js';
import { chance, generate, insert, int, name, pick, q, shop, texts, uuid } from './catalog-lib.vec.js';

const purged: unknown[] = [];
globalThis.fetch = (async (_url: string, init: { body: string }) => { purged.push(JSON.parse(init.body)); return new Response(JSON.stringify({ success: true, errors: [] }), { status: 200 }); }) as never;

async function files(dir: string) {
  const out: Record<string, string> = {}, current = join(dir, 'current');
  for (const f of ['shop-catalog.json', 'shop-catalog.v2.json']) out[f] = await readFile(join(current, f), 'utf8');
  for (const d of ['products', 'products-v2']) for (const f of await readdir(join(current, d))) out[`${d}/${f}`] = await readFile(join(current, d, f), 'utf8');
  return out;
}

test('manifest', async () => {
  await generate('manifest', 60, { request: () => { throw new Error('unused'); } }, async (n, tag, seed, _ask, record) => {
    const config = { ...pick([{}, { pricing: { variantRule: 'sale' } }]), ...pick([{}, { catalog: { showDisabledVariants: true } }, { catalog: { showDisabledVariants: 'true' } }]), ...pick([{}, { seo: { productUrlPattern: '/shop/{slug}/' } }]) };
    const s = shop(tag, { slugs: n % 12 === 11 ? ['tee', 'UPPER'] : ['tee', 'pan-1', '0', '12', '7', 'a_b', 'long-name', 'z'], products: n === 5 ? 0 : int(3, 8), config }), other = shop(`${tag}-b`, { slugs: ['tee', 'z'], products: 2 });
    for (let i = 0; i < 3; i++) {
      const id = uuid();
      s.sql.push(insert('collection', { id, store_id: s.id, slug: ['all', 'rule', 'ü b'][i], name: name(), published: i !== 2 || chance(0.5), rules: i === 1 && chance(0.7) ? { match: 'all', conditions: [{ field: 'title', op: 'contains', value: 'a' }] } : null }));
      for (const p of s.productIds) if (chance(0.5)) s.sql.push(insert('collection_product', { store_id: s.id, collection_id: id, product_id: p }));
    }
    // The publisher reads products by name alone, so equal names would come in whatever order the database likes.
    await seed([...s.sql, ...other.sql, `UPDATE product SET name = name || ' ' || slug WHERE store_id = '${s.id}'`]);
    const dir = await mkdtemp(join(tmpdir(), 'catalogport-')); let before: Record<string, string> = {};
    const step = async (what: string, args: { variantIds?: string[]; productIds?: string[]; purge?: boolean } = {}) => {
      purged.length = 0; const out: Record<string, unknown> = { op: what, store: tag, args };
      try {
        const r = await publishCatalogManifest({ outDir: dir, storeSlug: tag, ...args }), now = await files(dir);
        out.products = r.products; 
        out.files = Object.fromEntries(Object.entries(now).map(([k, v]) => [k, before[k] === v ? null : v])); before = now;
      } catch (e) { out.error = (e as Error).message; }
      out.purged = purged.map((p) => JSON.parse(JSON.stringify(p))); record(out);
    };
    await step('full');
    const some = <T,>(xs: T[]) => xs.length ? [pick(xs), ...(chance(0.3) ? [pick(xs)] : [])] : [];
    for (let i = 0; i < 9; i++) {
      const v = some(s.variants), p = some(s.productIds), list = (x: string[]) => x.length ? x.map(q).join(', ') : `'${uuid()}'`;
      switch (pick(['stock', 'stock', 'stock', 'edit', 'rename', 'archive', 'variant', 'unknown', 'foreign', 'full', 'tamper', 'both', 'new'])) {
        case 'stock': await seed([`UPDATE stock SET on_hand = ${int(0, 3)}, incoming = ${int(0, 2)}, allocated = ${int(0, 3)} WHERE variant_id IN (${list(v)})`]); await step('stock', { variantIds: v, purge: false }); break;
        case 'edit': await seed([`UPDATE product SET name = ${q(name())} || ' ' || slug, description = ${q(name())}, tags = ${texts(['t']).sql} WHERE id IN (${list(p)})`]); await step('edit', { productIds: p }); break;
        case 'rename': await seed([`UPDATE product SET slug = ${q('new-' + i)} WHERE id = ${list(p.slice(0, 1))}`]); await step('rename', { productIds: p.slice(0, 1) }); break;
        case 'archive': await seed([`UPDATE product SET ${pick(["status = 'draft'", 'deleted_at = now()', "status = 'active', deleted_at = NULL"])} WHERE id IN (${list(p)})`]); await step('archive', { productIds: p }); break;
        case 'variant': await seed([`UPDATE product_variant SET ${pick(['enabled = NOT enabled', 'sale_price = 1', 'is_pre_order = NOT is_pre_order', 'deleted_at = now()'])} WHERE id IN (${list(v)})`]); await step('variant', { variantIds: v }); break;
        case 'unknown': await step('unknown', { variantIds: [uuid()] }); break;
        case 'foreign': await step('foreign', { productIds: some(other.productIds), variantIds: some(other.variants) }); break;
        case 'full': await step('full', chance(0.5) ? { purge: false } : {}); break;
        case 'tamper': { const f = pick(Object.keys(before)); if (f) { await utimes(join(dir, 'current', f), 1, 1); record({ op: 'touch', file: f }); } await step('tampered', { productIds: p, purge: chance(0.5) }); break; }
        case 'both': await step('both', { productIds: p, variantIds: v }); break;
        case 'new': { const id = uuid(); s.productIds.push(id); await seed([insert('product', { id, store_id: s.id, slug: `added-${i}`, name: `${name()} added-${i}`, status: 'active', created_at: '2026-01-01T00:00:00Z' })]); await step('new', { productIds: [id] }); break; }
      }
      invalidateStoreCache?.();
    }
    await rm(dir, { recursive: true });
  });
}, 600000);
