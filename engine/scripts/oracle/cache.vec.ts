/** Generator for internal/cache: every purge trigger under random deployment settings and Cloudflare answers. Go must send the
 *  same calls in the same order, return the same outcome and leave the same rows in the retry queue. */
import { closeSync, openSync, writeSync } from 'node:fs';
import { test, vi } from 'vitest';
import { Client } from 'pg';
import { env } from '../src/env.js';
import { withStore } from '../src/db/client.js';
import * as hook from '../src/cache/purge-hook.js';
import { drainPendingPurges, purgeBackoffSeconds } from '../src/cache/purge-queue.js';
import { purgeCloudflareUrls, resolveCloudflareConfig } from '../src/cache/cloudflare-purge.js';
import { chance, int, pick } from './fuzz-lib.js';

const ID = 'cac4e000-0000-4000-8000-000000000001', SLUG = 'cache-shop';
const ROWS = `SELECT coalesce(jsonb_agg(jsonb_build_object('event', event, 'spec', spec, 'status', status, 'attempts', attempts, 'error', last_error, 'wait', round(extract(epoch FROM next_attempt_at - now())::numeric / 10) * 10) ORDER BY event, spec::text, attempts, status), '[]')::text AS v FROM edge_purge_pending WHERE store_slug LIKE 'cache-%'`;

test('cache', async () => {
  const owner = new Client({ connectionString: process.env.OWNER_URL! }); await owner.connect();
  const seed = `INSERT INTO store (id, slug, name) VALUES ('${ID}', '${SLUG}', 'Cache shop')`; await owner.query(seed);
  const fd = openSync(process.env.FUZZ_OUT!, 'w'), N = Number(process.env.FUZZ_N ?? 1500), counts: Record<string, number> = {}; writeSync(fd, JSON.stringify({ seed, rows: ROWS }) + '\n');
  let calls: unknown[] = [], answers: string[] = [], open = 0;
  vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
    open++;
    try {
      const h = new Headers(init.headers), mode = answers.shift() ?? 'ok'; calls.push([new URL(url).pathname, h.get('authorization'), JSON.parse(String(init.body))]);
      await new Promise((r) => setTimeout(r, 0));
      if (mode === 'throw') throw new TypeError('fetch failed');
      return new Response(mode === 'text' ? 'gateway' : JSON.stringify({ success: mode !== 'false' }), { status: mode === 'refuse' ? 403 : 200 });
    } finally { open--; }
  });
  hook._setPurgeRetryPolicyForTest({ backoffBaseMs: 1 });
  const slugs = ['a', 'b c', 'ünï', "q'x", '', 'a'], paths = ['/products/a/', '/shop/b/', '', '/products/a/', '/products/ü%20/'];
  const some = <T>(l: T[], n: number) => Array.from({ length: int(0, n) }, () => pick(l));
  for (let n = 0; n < N; n++) {
    const config = { STOREFRONT_URL: pick(['https://store.example.com', 'https://Shop.example.com//', 'http://localhost:4000']), STOREFRONT_ORIGIN_BY_STORE: pick([undefined, undefined, `${SLUG}=https://own.example.com/`, `other=https://x.example, ${SLUG.toUpperCase()} = https://b.example.com\n${SLUG}=https://www.multi.example.com`]),
      CLOUDFLARE_API_TOKEN: pick(['t0', 't0', 't0', undefined]), CLOUDFLARE_API_TOKEN_BY_APP: pick([undefined, `${SLUG}=t1`, 'other=t2', `${SLUG}=`]), CLOUDFLARE_ZONE_ID: pick(['z0', 'z0', undefined]), CLOUDFLARE_ZONE_ID_BY_APP: pick([undefined, `x=1;${SLUG}=z1`]),
      STOREFRONT_HOSTS_BY_STORE: pick([undefined, undefined, `${SLUG}=own.example.com|WWW.multi.example.com| shop.example.com |own.example.com`, `${SLUG}=www.multi.example.com|b.multi.example`]), CLOUDFLARE_ZONE_ID_BY_HOST: pick([undefined, 'b.multi.example=zb', 'www.multi.example.com=zw,own.example.com=zo']) };
    for (const [k, v] of Object.entries(config)) (env as any)[k] = v;
    calls = []; answers = Array.from({ length: int(0, 7) }, () => pick(['ok', 'ok', 'refuse', 'throw', 'false', 'text']));
    const op = pick(['afterPublish', 'detached', 'blog', 'collections', 'config', 'rollback', 'host', 'urls', 'drain', 'drain', 'standard', 'configured', 'lost']);
    // The database hands out due rows in no order, so in a drain every row gets the same answer.
    if (op === 'drain') answers = Array(40).fill(pick(['ok', 'refuse', 'throw', 'false', 'text']));
    const step: any = { config, answers: [...answers], op };
    const scope = chance(0.15) ? null : { productPaths: chance(0.05) ? Array.from({ length: 120 }, (_, i) => `/p/${i}/`) : some(paths, 5), collectionSlugs: some(slugs, 4) };
    if (chance(0.3)) await owner.query('DELETE FROM edge_purge_pending'), step.clear = true;
    const sql: string[] = [];
    if (op === 'drain') for (let i = 0; i < int(0, 5); i++) sql.push(`INSERT INTO edge_purge_pending (store_id, store_slug, event, spec, attempts, status, next_attempt_at, created_at) VALUES ('${ID}', '${pick([SLUG, 'cache-gone'])}', 'collection', '${pick(['{"everything":true}', `{"urls":["https://own.example.com/${i}"]}`, '{"urls":["https://own.example.com/s"]}', '{"urls":5}', '[]', '{"everything":false}'])}', ${pick([0, 1, 3, 8, 9])}, '${pick(['pending', 'pending', 'pending', 'dead'])}', now() ${pick(['-', '-', '+'])} interval '${600 + i} seconds', now() - interval '${pick([1, 29, 31])} days')`);
    for (const s of sql) await owner.query(s);
    step.sql = sql;
    const tx = (fn: (tx: any) => Promise<unknown>) => withStore(ID, fn);
    switch (op) {
      case 'afterPublish': step.scope = scope; step.out = await hook.purgeAfterPublish(SLUG, scope); break;
      case 'detached': { const path = scope?.productPaths[0]; step.scope = path ? { productPaths: [path], collectionSlugs: scope!.collectionSlugs } : null; hook.onCatalogCacheChanged(SLUG, { productPath: path, collectionSlugs: scope?.collectionSlugs }); break; }
      case 'blog': step.slugs = some(slugs, 4); await tx((t) => hook.queueBlogContentPurgeInTx(t, SLUG, step.slugs)); break;
      case 'collections': step.slugs = some(slugs, 4); await tx((t) => hook.queueCollectionPurgeInTx(t, SLUG, step.slugs)); break;
      case 'config': await tx((t) => hook.queueStoreShellConfigPurgeInTx(t, SLUG)); break;
      case 'lost': await tx((t) => hook.queueStoreShellConfigPurgeInTx(t, 'cache-none')); break; // no such store
      case 'rollback': await tx(async (t) => { await hook.queueStoreShellConfigPurgeInTx(t, SLUG); throw new Error('no'); }).catch(() => {}); break;
      case 'host': step.out = await hook.purgeHostForMaintenance(SLUG); break;
      case 'urls': step.urls = chance(0.1) ? Array.from({ length: 65 }, (_, i) => `https://own.example.com/${i}`) : some(['https://own.example.com/a?b=c d', 'https://www.multi.example.com', 'https://WWW.multi.example.com/x#y', 'https://other.example/', "https://own.example.com/ü/<x>'{y}?q='é'"], 5); step.out = await purgeCloudflareUrls(SLUG, step.urls); break;
      case 'drain': step.out = await drainPendingPurges((e, s, p) => hook.runPurge(e, s, p, { maxAttempts: 1, quiet: true })); break;
      case 'standard': step.out = hook.standardPurgeUrls(SLUG); break;
      case 'configured': step.out = resolveCloudflareConfig(SLUG) !== null; break;
    }
    const waiting = async () => (await owner.query(`SELECT count(*)::int AS n FROM edge_purge_pending WHERE attempts = 0 AND status = 'pending' AND created_at > now() - interval '1 minute'`)).rows[0].n;
    if (['detached', 'blog', 'collections', 'config', 'lost'].includes(op)) { let quiet = 0; while (quiet < 4) { await new Promise((r) => setTimeout(r, 4)); quiet = open === 0 && await waiting() === 0 ? quiet + 1 : 0; } }
    step.calls = calls; step.left = (await owner.query(ROWS)).rows[0].v; counts[op] = (counts[op] ?? 0) + 1;
    writeSync(fd, JSON.stringify(step) + '\n');
  }
  writeSync(fd, JSON.stringify({ backoff: Array.from({ length: 14 }, (_, i) => purgeBackoffSeconds(i)) }) + '\n');
  closeSync(fd); await owner.end(); console.log(`rows ${N} cache: ${JSON.stringify(counts)}`);
});
