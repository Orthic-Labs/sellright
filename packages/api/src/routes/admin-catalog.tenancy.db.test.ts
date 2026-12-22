/**
 * #509: every id an admin catalog request names (path, body, items of a bulk body) must be a row of the caller's store. A
 * foreign key accepts a row of any store in the database, so each route has to check. The walk sends each route's valid
 * request with one id at a time replaced by the same row of another store, and by an id nobody has: 404, and nothing changes
 * in either store. A route that is not listed here fails the test.
 *
 * Runs the app on the unprivileged role when DATABASE_URL_NONOWNER is set, like admin-agents.db.test.ts.
 */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { Pool } from 'pg';
import { _resetPoolsForTest, initPools, pool } from '../db/client.js';
import { env } from '../env.js';
import { createAdminSession } from '../auth/admin-session.js';
import { buildHttpApp } from '../app.js';
import { adminProducts } from './admin-products.js';
import { adminCatalog } from './admin-catalog.js';
import { adminContent } from './admin-content.js';
import { adminAssets } from './admin-assets.js';

vi.mock('../manifest/stock-hook.js', async (real) => ({ ...(await real<object>()), onStockChanged: () => {}, onCatalogContentChanged: () => {} }));

const DB = process.env.DATABASE_URL ?? env.DATABASE_URL;
assertTestDatabase(DB, 'admin-catalog.tenancy.db.test.ts');
const owner = new Pool({ connectionString: DB });
_resetPoolsForTest(); initPools({ ...env, DATABASE_URL: env.DATABASE_URL_NONOWNER ?? DB });

const app = buildHttpApp();
const ADMIN = 'dddddddd-0000-4000-8000-000000000001';
/** Row n of a kind in store a or b: the same number in both, so that a's row has a twin in b. */
const row = (store: 'a' | 'b', kind: number, n = 1) => `${store.repeat(8)}-000${kind}-4000-8000-00000000000${n}`;
const twin = (id: string) => id.replace(/^a{8}/, 'b'.repeat(8));
const missing = (id: string) => id.replace(/^a{8}/, 'c'.repeat(8));
const STORE = 0, PRODUCT = 1, VARIANT = 2, ASSET = 3, COLLECTION = 4, GROUP = 5, OPTION = 6, LOCATION = 7, POST = 8, PLAIN = 9;
const a = (kind: number, n = 1) => row('a', kind, n);

type Call = { path?: Record<string, string>; body?: unknown };
const p = { path: { id: a(PRODUCT) } }, v = { path: { id: a(VARIANT) } }, c = { path: { id: a(COLLECTION) } }, g = { path: { groupId: a(GROUP) } };
/** A valid request of store a for every route that takes ids. */
const CALLS: Record<string, Call[]> = {
  'GET /v1/admin/products/:id': [p],
  'PATCH /v1/admin/products/:id': [{ ...p, body: { featuredAssetId: a(ASSET) } }],
  'DELETE /v1/admin/products/:id': [p],
  'POST /v1/admin/products/:id/assets': [{ ...p, body: { assetId: a(ASSET, 2) } }],
  'DELETE /v1/admin/products/:id/assets/:assetId': [{ path: { id: a(PRODUCT), assetId: a(ASSET) } }],
  'POST /v1/admin/products/:id/variants': [{ ...p, body: { sku: 'NEW', name: 'New', price: 1 } }],
  'GET /v1/admin/products/:id/options': [p],
  'POST /v1/admin/products/:id/option-groups': [{ ...p, body: { name: 'Size', values: ['S'] } }],
  'PUT /v1/admin/products/:id/option-groups/reorder': [{ ...p, body: { order: [a(GROUP)] } }],
  'POST /v1/admin/option-groups/:groupId/options': [{ ...g, body: { value: 'XL' } }],
  'PUT /v1/admin/option-groups/:groupId/options/reorder': [{ ...g, body: { order: [a(OPTION)] } }],
  'PATCH /v1/admin/variants/:id': [{ ...v, body: { price: 5 } }],
  'DELETE /v1/admin/variants/:id': [v],
  'PATCH /v1/admin/variants/:id/stock': [{ ...v, body: { onHand: 5 } }],
  'PATCH /v1/admin/variants/stock/bulk': [{ body: { items: [{ id: a(VARIANT), onHand: 5 }, { id: a(VARIANT, 2), onHand: 6 }] } }],
  'POST /v1/admin/variants/:id/stock/adjust': [{ ...v, body: { delta: 1, reason: 'count' } }],
  'PATCH /v1/admin/variants/:id/incoming': [{ ...v, body: { incoming: 5, backorderLabel: 'Soon' } }],
  'POST /v1/admin/variants/:id/stock/receive': [{ ...v, body: { quantity: 1 } }],
  'GET /v1/admin/variants/:id/stock/history': [v],
  'GET /v1/admin/variants/:id/stock/locations': [v],
  'GET /v1/admin/variants/:id/movements': [v],
  'PATCH /v1/admin/variants/:id/location-stock': [{ ...v, body: { locationId: a(LOCATION), onHand: 4 } }],
  'POST /v1/admin/variants/:id/transfer': [{ ...v, body: { fromLocationId: a(LOCATION), toLocationId: a(LOCATION, 2), quantity: 1 } }],
  'PUT /v1/admin/variants/:id/options': [{ ...v, body: { optionIds: [a(OPTION)] } }],
  'POST /v1/admin/collections': [{ body: { name: 'New', parentId: a(COLLECTION) } }],
  'GET /v1/admin/collections/:id': [c],
  'PATCH /v1/admin/collections/:id': [{ ...c, body: { parentId: a(COLLECTION, 2) } }, { ...c, body: { imageAssetId: a(ASSET) } }],
  'DELETE /v1/admin/collections/:id': [c],
  'POST /v1/admin/collections/:id/products': [{ ...c, body: { productId: a(PRODUCT) } }],
  'DELETE /v1/admin/collections/:id/products/:productId': [{ path: { id: a(COLLECTION), productId: a(PRODUCT) } }],
  'DELETE /v1/admin/assets/:id': [{ path: { id: a(ASSET, 2) } }],
  'POST /v1/admin/blog': [{ body: { title: 'New', featuredAssetId: a(ASSET) } }],
  'GET /v1/admin/blog/:id': [{ path: { id: a(POST) } }],
  'PATCH /v1/admin/blog/:id': [{ path: { id: a(POST) }, body: { featuredAssetId: a(ASSET) } }],
  'DELETE /v1/admin/blog/:id': [{ path: { id: a(POST) } }],
};
/** Routes that take no row id. The key of a blog create request is the client's own word, namespaced by store. */
const NO_IDS = ['GET /v1/admin/products', 'POST /v1/admin/products', 'GET /v1/admin/stock/tree', 'GET /v1/admin/inventory', 'GET /v1/admin/locations', 'POST /v1/admin/locations',
  'GET /v1/admin/collections', 'GET /v1/admin/assets', 'POST /v1/admin/assets', 'GET /v1/admin/blog', 'GET /v1/admin/blog/requests/:key'];

let token = '';
const send = (route: string, call: Call) => {
  const [method, template] = route.split(' ') as [string, string];
  const path = template.replace(/:(\w+)/g, (_, k: string) => call.path![k]!);
  return app.request(path, { method, headers: { authorization: `Bearer ${token}`, 'x-store-slug': 'store-a', ...(call.body === undefined ? {} : { 'content-type': 'application/json' }) }, body: call.body === undefined ? undefined : JSON.stringify(call.body) });
};
const admin = (method: string, path: string, body?: unknown) => send(`${method} ${path}`, { body });

const TABLES = ['product', 'product_variant', 'stock', 'stock_movement', 'location', 'stock_location', 'asset', 'product_asset', 'collection', 'collection_product', 'product_option_group', 'product_option', 'variant_option', 'blog_post', 'audit_log', 'edge_purge_pending'];
const rows = async () => (await owner.query(TABLES.map((t) => `SELECT '${t} ' || to_jsonb(x)::text AS r FROM ${t} x`).join(' UNION ALL ') + ' ORDER BY 1')).rows.map((r) => r.r as string);

beforeEach(async () => {
  await owner.query('TRUNCATE store CASCADE'); await owner.query('DELETE FROM "session"'); await owner.query('DELETE FROM admin_user');
  await owner.query(`INSERT INTO admin_user (id, email) VALUES ('${ADMIN}', 'owner@tenancy.test')`);
  for (const x of ['a', 'b'] as const) {
    const id = (kind: number, n = 1) => row(x, kind, n), store = id(STORE);
    await owner.query(`INSERT INTO store (id, slug, name) VALUES ('${store}', 'store-${x}', '${x}');
      INSERT INTO asset (id, store_id, path) VALUES ('${id(ASSET)}', '${store}', '${x}/1.webp'), ('${id(ASSET, 2)}', '${store}', '${x}/2.webp');
      INSERT INTO product (id, store_id, slug, name, status) VALUES ('${id(PRODUCT)}', '${store}', 'p', 'P', 'active');
      INSERT INTO product_asset (product_id, asset_id, store_id) VALUES ('${id(PRODUCT)}', '${id(ASSET)}', '${store}');
      INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES ('${id(VARIANT)}', '${store}', '${id(PRODUCT)}', 'V1', 'V1', 100), ('${id(VARIANT, 2)}', '${store}', '${id(PRODUCT)}', 'V2', 'V2', 100);
      INSERT INTO stock (variant_id, store_id, on_hand, incoming) VALUES ('${id(VARIANT)}', '${store}', 9, 3);
      INSERT INTO location (id, store_id, name, code) VALUES ('${id(LOCATION)}', '${store}', 'L1', 'L1'), ('${id(LOCATION, 2)}', '${store}', 'L2', 'L2');
      INSERT INTO stock_location (variant_id, location_id, store_id, on_hand) VALUES ('${id(VARIANT)}', '${id(LOCATION)}', '${store}', 5);
      INSERT INTO product_option_group (id, store_id, product_id, name) VALUES ('${id(GROUP)}', '${store}', '${id(PRODUCT)}', 'Color');
      INSERT INTO product_option (id, store_id, group_id, value) VALUES ('${id(OPTION)}', '${store}', '${id(GROUP)}', 'Red');
      INSERT INTO collection (id, store_id, slug, name) VALUES ('${id(COLLECTION)}', '${store}', 'c1', 'C1'), ('${id(COLLECTION, 2)}', '${store}', 'c2', 'C2'), ('${id(COLLECTION, 3)}', '${store}', 'c3', 'C3');
      INSERT INTO blog_post (id, store_id, title, slug) VALUES ('${id(POST)}', '${store}', 'T', 't')`);
  }
  // Administrator of store a only.
  await owner.query(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('${ADMIN}', '${a(STORE)}', 'owner')`);
  token = await createAdminSession(ADMIN);
});
afterAll(async () => { await pool.end(); await owner.end(); });

describe('ids of another store', () => {
  it('has a case for every admin catalog route', () => {
    const registered = [adminProducts, adminCatalog, adminContent, adminAssets].flatMap((r) => r.routes).map((r) => `${r.method} ${r.path}`);
    expect([...new Set(registered)].sort()).toEqual([...Object.keys(CALLS), ...NO_IDS].sort());
  });

  for (const [route, calls] of Object.entries(CALLS)) it(route, async () => {
    for (const call of calls) {
      const text = JSON.stringify(call), ids = [...text.matchAll(/aaaaaaaa-[0-9a-f-]{27}/g)];
      expect(ids.length).toBeGreaterThan(0);
      // The valid request before this one queued a page purge, whose row goes away in the background.
      await vi.waitFor(async () => expect((await owner.query('SELECT 1 FROM edge_purge_pending')).rowCount).toBe(0), 5000);
      const before = await rows();
      for (const m of ids) for (const other of [twin, missing]) {
        const changed = text.slice(0, m.index) + other(m[0]) + text.slice(m.index + m[0].length);
        // The one order a client may send for another parent is refused as such: the parent itself is checked.
        const refused = /reorder$/.test(route) && changed.includes(`"order":["${other(m[0])}"]`) ? 400 : 404;
        expect({ changed, status: (await send(route, JSON.parse(changed) as Call)).status }).toEqual({ changed, status: refused });
      }
      expect(await rows()).toEqual(before);
      expect((await send(route, call)).status).toBe(200); // the request was otherwise valid
    }
  });
});

describe('collections', () => {
  const patch = (n: number, body: unknown) => admin('PATCH', `/v1/admin/collections/${a(COLLECTION, n)}`, body);
  const parents = async () => (await owner.query(`SELECT parent_id FROM collection WHERE store_id = '${a(STORE)}' ORDER BY id`)).rows.map((r) => r.parent_id as string | null);

  it('are never their own parent, directly or further up', async () => {
    expect((await patch(1, { parentId: a(COLLECTION, 1) })).status).toBe(400);
    expect((await patch(2, { parentId: a(COLLECTION, 1) })).status).toBe(200);
    expect((await patch(3, { parentId: a(COLLECTION, 2) })).status).toBe(200);
    expect((await patch(1, { parentId: a(COLLECTION, 3) })).status).toBe(400);
    expect(await parents()).toEqual([null, a(COLLECTION, 1), a(COLLECTION, 2)]);
    expect((await patch(3, { parentId: a(COLLECTION, 1) })).status).toBe(200);
    expect((await patch(2, { parentId: null })).status).toBe(200);
  });

  it('cannot close a loop between two edits at the same moment', async () => {
    const answers = await Promise.all([patch(1, { parentId: a(COLLECTION, 2) }), patch(2, { parentId: a(COLLECTION, 1) })]);
    expect(answers.map((r) => r.status).sort()).toEqual([200, 400]);
  });

  it('can leave a loop that was stored before this check', async () => {
    await owner.query(`UPDATE collection SET parent_id = CASE id WHEN '${a(COLLECTION, 1)}' THEN '${a(COLLECTION, 2)}'::uuid ELSE '${a(COLLECTION, 1)}'::uuid END WHERE id IN ('${a(COLLECTION, 1)}', '${a(COLLECTION, 2)}')`);
    expect((await patch(3, { parentId: a(COLLECTION, 1) })).status).toBe(200);
    expect((await patch(1, { parentId: null })).status).toBe(200);
  });

  it('take an empty update as no change', async () => {
    const before = await rows();
    const res = await patch(1, {});
    expect([res.status, await res.json()]).toEqual([200, { id: a(COLLECTION) }]);
    expect(await rows()).toEqual(before);
  });

  it('match a price rule in the admin list (#508: the subquery read the variant\'s own id)', async () => {
    await owner.query(`UPDATE collection SET rules = '{"match":"all","conditions":[{"field":"price","op":"lt","value":"101"}]}' WHERE id = '${a(COLLECTION)}'`);
    const body = await (await admin('GET', `/v1/admin/collections/${a(COLLECTION)}`)).json() as { products: { id: string }[] };
    expect(body.products.map((x) => x.id)).toEqual([a(PRODUCT)]);
  });
});

describe('paging', () => {
  it('shows every blog post once, also those created in the same millisecond', async () => {
    await owner.query(`DELETE FROM blog_post; INSERT INTO blog_post (id, store_id, title, slug, created_at)
      SELECT ('aaaaaaaa-0009-4000-8000-' || lpad(i::text, 12, '0'))::uuid, '${a(STORE)}', 'T' || i, 't' || i, timestamptz '2024-01-01T00:00:00.123Z' + (i * 37 % 1000) * interval '1 microsecond' FROM generate_series(1, 7) i`);
    const seen: string[] = [];
    for (let cursor: string | null = '', n = 0; cursor !== null && n < 9; n++) {
      const page = await (await admin('GET', `/v1/admin/blog?limit=2${cursor ? `&cursor=${encodeURIComponent(cursor)}` : ''}`)).json() as { items: { slug: string }[]; nextCursor: string | null };
      seen.push(...page.items.map((x) => x.slug)); cursor = page.nextCursor;
    }
    expect(seen).toEqual(['t7', 't6', 't5', 't4', 't3', 't2', 't1']);
  });

  it('shows every product of one name once', async () => {
    await owner.query(`INSERT INTO product (store_id, slug, name) SELECT '${a(STORE)}', 's' || i, 'Same' FROM generate_series(1, 20) i`);
    const seen: string[] = [];
    for (let page = 1; page <= 7; page++) seen.push(...((await (await admin('GET', `/v1/admin/products?q=Same&page=${page}&pageSize=3`)).json()) as { items: { id: string }[] }).items.map((x) => x.id));
    expect(new Set(seen).size).toBe(20);
    expect(seen).toEqual([...seen].sort());
  });

  it('answers a search in a fixed order', async () => {
    await owner.query(`INSERT INTO customer (store_id, email, created_at) SELECT '${a(STORE)}', 'find' || i || '@example.com', timestamptz '2024-01-01' + i * interval '1 day' FROM generate_series(1, 9) i`);
    const body = await (await admin('GET', '/v1/admin/search?q=find')).json() as { customers: { email: string }[] };
    expect(body.customers.map((x) => x.email)).toEqual([9, 8, 7, 6, 5, 4].map((i) => `find${i}@example.com`));
  });
});
