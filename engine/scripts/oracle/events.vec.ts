/** Differential scenarios for internal/events: outbox rows written by the real emitters. The catalogue publisher is replaced
 *  by a recorder, because it is another package. */
import { it, vi } from 'vitest';
const published: any[] = [];
vi.mock('../src/manifest/stock-hook.js', async (real) => ({ ...(await real() as object), onCatalogContentChanged: (slug: string, ids: string[], o: any) => { published.push({ slug, id: ids[0], collections: o.collectionSlugs }); } }));
import { sql } from 'drizzle-orm';
import { closePools } from '../src/db/client.js';
import { emitProductChanged, emitVariantProductChanged } from '../src/webhooks/catalog.js';
import { emitCanaryWebhook, emitEvent, emitEvents } from '../src/webhooks/emit.js';
import { chance, generate, insert, int, pick } from './cart-lib.js';

const TOPICS = ['order.paid', 'order.created', 'catalog.product_changed', 'health.canary', '*'];
const payload = () => pick<any>([{ orderId: 'x', n: int(0, 9) }, { a: '<é>& ', nested: { canary: true } }, [1, { canary: 1 }], 'text', 5, true, [], {}, { canary: false }, { marker: 'health.canary' }, { marker: 'other' }, { big: 9007199254740991, f: 1.5, z: null }]);
it('writes the scenarios', async () => {
  await generate('events', 100, (s) => `SELECT jsonb_build_object('deliveries', (SELECT jsonb_agg(jsonb_build_object('endpoint', endpoint_id, 'topic', topic, 'payload', payload, 'status', status, 'attempts', attempts, 'due', next_attempt_at <= now(), 'rest', concat(last_error, delivered_at, claimed_at, first_failed_at))
    ORDER BY id) FROM webhook_delivery WHERE store_id = '${s}'))::text AS dump`, async (sc, call, start) => {
    const S = sc.store;
    for (let i = 0, n = int(0, 4); i < n; i++) sc.seed.push(insert('webhook_endpoint', { id: sc.id('b', i), store_id: S, url: 'https://example.invalid/' + i, secret: 's', enabled: chance(0.85), topics: TOPICS.filter(() => chance(0.4)) }).replace('ARRAY[]::text[]', "'{}'"));
    for (const i of [0, 1]) { sc.seed.push(insert('product', { id: sc.id('6', i), store_id: S, slug: 'prod-' + i, name: 'P', status: 'active' }), insert('product_variant', { id: sc.id('7', i), store_id: S, product_id: sc.id('6', i), sku: 'V' + i, name: 'V', price: 1 })); }
    for (const i of [0, 1, 2, 3]) { sc.seed.push(insert('collection', { id: sc.id('5', i), store_id: S, slug: pick(['z', 'a', 'M', 'é']) + i, name: 'C', published: chance(0.7), rules: chance(0.3) ? { any: 1 } : null })); if (chance(0.5)) sc.seed.push(insert('collection_product', { store_id: S, collection_id: sc.id('5', i), product_id: sc.id('6', int(0, 1)) })); }
    await start();
    for (let k = 0, n = int(4, 9); k < n; k++) {
      const topic = pick(TOPICS), kind = pick(['emit', 'emit', 'many', 'canary', 'product', 'variant', 'rollback']);
      published.length = 0;
      if (kind === 'emit') { const p = payload(); await call({ op: kind, topic, payload: p }, (tx) => emitEvent(tx, S, topic, p).then(() => null)); }
      else if (kind === 'many') { const ps = Array.from({ length: int(0, 3) }, payload); await call({ op: kind, topic, payloads: ps }, (tx) => emitEvents(tx, S, topic, ps).then(() => null)); }
      else if (kind === 'canary') { const endpointId = sc.id('b', int(0, 3)); await call({ op: kind, endpointId, payload: { run: k, marker: 'x' } }, (tx) => emitCanaryWebhook(tx, S, endpointId, { run: k, marker: 'x' })); }
      else { const missing = chance(0.1), id = missing ? sc.id('9', 9) : sc.id(kind === 'variant' ? '7' : '6', int(0, 1));
        await call({ op: kind, id }, async (tx) => { if (kind === 'variant') await emitVariantProductChanged(tx, S, id); else await emitProductChanged(tx, S, id); if (kind === 'rollback') await tx.execute(sql`SELECT 1/0`); return null; });
        sc.ops.at(-1)!.published = [...published]; }
    }
  });
  await closePools();
});
