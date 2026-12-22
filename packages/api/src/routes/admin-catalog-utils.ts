import { and, asc, eq, inArray, isNull, sql } from 'drizzle-orm';
import { randomBytes } from 'node:crypto';
import { productMatchesRules, parseRules } from '../catalog/collection-rules.js';
import type { Tx } from '../db/client.js';
import * as s from '../db/schema.js';
import { HttpError } from './admin-helpers.js';

// Written out: in a single-table select drizzle renders `${s.product.id}` as a bare "id", which binds to the variant's own
// id inside the subquery, so no price rule ever matched (#508; same cause as #499).
const PRODUCT_ID = sql.raw('"product"."id"');

export async function smartCollectionProducts(tx: Tx, rules: unknown) {
  const parsed = parseRules(rules);
  if (!parsed) return [];
  const rows = await tx
    .select({
      id: s.product.id, name: s.product.name, status: s.product.status, vendor: s.product.vendor,
      productType: s.product.productType, tags: s.product.tags,
      minPrice: sql<number | null>`(select min(price) from product_variant pv where pv.product_id = ${PRODUCT_ID} and pv.deleted_at is null)`,
    })
    .from(s.product)
    .where(isNull(s.product.deletedAt))
    .orderBy(asc(s.product.name), asc(s.product.id));
  return rows
    .filter((r) => productMatchesRules({ name: r.name, vendor: r.vendor, productType: r.productType, tags: r.tags, minPrice: r.minPrice }, parsed))
    .map((r) => ({ id: r.id, name: r.name, status: r.status, position: 0 }));
}

const OWNED = { product: s.product, variant: s.productVariant, asset: s.asset, collection: s.collection, location: s.location, 'option group': s.productOptionGroup, option: s.productOption } as const;

/**
 * Every id a request names must be a row of the store, or the answer is 404 (#509). A foreign key alone accepts a row of any
 * store in the database. `ids` may repeat; `message` replaces the default "<kind> not found".
 */
export async function requireInStore(tx: Tx, storeId: string, kind: keyof typeof OWNED, ids: string | readonly string[], message = `${kind} not found`): Promise<void> {
  const wanted = [...new Set(typeof ids === 'string' ? [ids] : ids)];
  if (!wanted.length) return;
  const table = OWNED[kind] as typeof s.product; // every table above has id and store_id
  const rows = await tx.select({ id: table.id }).from(table).where(and(eq(table.storeId, storeId), inArray(table.id, wanted)));
  const found = new Set(rows.map((r) => r.id));
  if (wanted.some((id) => !found.has(id.toLowerCase()))) throw new HttpError(404, message);
}

/**
 * A new parent must be a collection of the store and must not make a loop. Parent changes of one store wait for each other:
 * two at once could close a loop that neither of them sees.
 */
export async function requireParentCollection(tx: Tx, storeId: string, parentId: string, id?: string): Promise<void> {
  if (id !== undefined) await tx.execute(sql`SELECT pg_advisory_xact_lock(hashtextextended(${`collection-parent:${storeId}`}, 0))`);
  await requireInStore(tx, storeId, 'collection', parentId, 'parent collection not found');
  if (id === undefined) return;
  // UNION drops rows already seen, so a loop stored earlier ends the walk instead of running forever.
  const r = await tx.execute(sql`WITH RECURSIVE up AS (
      SELECT id, parent_id FROM collection WHERE id = ${parentId} AND store_id = ${storeId}
      UNION SELECT c.id, c.parent_id FROM collection c JOIN up ON c.id = up.parent_id WHERE c.store_id = ${storeId})
    SELECT 1 FROM up WHERE id = ${id} LIMIT 1`);
  if (r.rows.length) throw new HttpError(400, 'a collection cannot be inside itself');
}

export async function uniqueSlug(tx: { select: Function }, table: typeof s.product | typeof s.collection, base: string): Promise<string> {
  let slug = base;
  for (let i = 0; i < 5; i++) {
    const [hit] = await (tx as any).select({ id: table.id }).from(table).where(eq(table.slug, slug)).limit(1);
    if (!hit) return slug;
    slug = `${base}-${randomBytes(2).toString('hex')}`;
  }
  return `${base}-${randomBytes(4).toString('hex')}`;
}
