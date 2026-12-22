/**
 * `sellright functional-check` (WS-E, decision 1.11 step 6). Runs inside the
 * `api` container after an update's migrate+start step, before maintenance
 * mode is lifted. Exits non-zero on ANY failure — the host `sellright update`
 * script treats a non-zero exit as "roll back to the previous images", so
 * every check here must be conservative: no real payment call, no email
 * send, and the cart it creates is deleted before the script returns rather
 * than left as a stray order.
 *
 * Checks, in order:
 *   1. database  - SELECT 1 (same probe as GET /v1/readyz)
 *   2. catalog   - a real product-list (and product-detail) query against BOOTSTRAP_STORE_SLUG (or
 *                  FUNCTIONAL_CHECK_STORE_SLUG), in-process via createApp(),
 *                  not over the network — this must work even before Caddy
 *                  is fronting the new containers.
 *   3. cart      - create a cart with a buyable variant of that store, fetch it
 *                  back and confirm totals computed, then delete it. Stops
 *                  BEFORE POST /v1/shop/checkout — no order, no payment
 *                  gateway call, no confirmation email is ever reachable
 *                  from this path.
 *   4. queue     - if JOBS_ENABLED, confirm the advisory-lock primitive the
 *                  scheduler depends on (pg_try_advisory_lock /
 *                  pg_advisory_unlock) round-trips on this connection. If
 *                  jobs are disabled, this check is skipped and reported as
 *                  such (not a failure — a deployment that disables jobs is
 *                  not thereby "unhealthy").
 */
import { eq } from 'drizzle-orm';
import { createApp } from '../app.js';
import { pool, unsafeUnscopedDb, withStore } from '../db/client.js';
import * as s from '../db/schema.js';
import { env } from '../env.js';

type CheckResult = { name: string; ok: boolean; detail?: string };

const LIST_PAGE = 100;
const MAX_OFFSET = 10_000; // the list route's own bound
const skippedAfterCatalog: CheckResult = { name: 'cart', ok: false, detail: 'skipped (catalog check failed)' };

async function checkDatabase(): Promise<CheckResult> {
  try {
    const res = await pool.query('SELECT 1');
    return { name: 'database', ok: (res.rowCount ?? 0) >= 1 };
  } catch (e) {
    return { name: 'database', ok: false, detail: (e as Error).message };
  }
}

async function checkQueue(): Promise<CheckResult> {
  if (env.JOBS_ENABLED !== '1') {
    return { name: 'queue', ok: true, detail: 'skipped (JOBS_ENABLED != 1)' };
  }
  const client = await pool.connect();
  try {
    // Namespace 0x53525350 mirrors leader-lock.ts's "SRSP" scheduler
    // namespace; key 0 is reserved here for this health check so it can never
    // collide with a real per-job key (see leader-lock.ts's key map).
    const key = { ns: 0x53525350, id: 0 };
    const got = await client.query('SELECT pg_try_advisory_lock($1, $2) AS ok', [key.ns, key.id]);
    const ok = got.rows[0]?.ok === true;
    if (ok) await client.query('SELECT pg_advisory_unlock($1, $2)', [key.ns, key.id]);
    return { name: 'queue', ok, detail: ok ? undefined : 'advisory lock unavailable' };
  } catch (e) {
    return { name: 'queue', ok: false, detail: (e as Error).message };
  } finally {
    client.release();
  }
}

async function checkCatalogAndCart(): Promise<CheckResult[]> {
  const slug = env.FUNCTIONAL_CHECK_STORE_SLUG ?? env.BOOTSTRAP_STORE_SLUG;
  if (!slug) {
    return [{ name: 'catalog', ok: true, detail: 'skipped (no BOOTSTRAP_STORE_SLUG/FUNCTIONAL_CHECK_STORE_SLUG configured)' },
      { name: 'cart', ok: true, detail: 'skipped (no store configured)' }];
  }
  const app = createApp();
  const headers = { 'x-store-slug': slug, 'content-type': 'application/json' };
  const skippedCart = (detail: string): CheckResult => ({ name: 'cart', ok: true, detail: `skipped (${detail})` });
  const failedCart = (detail: string): CheckResult => ({ name: 'cart', ok: false, detail });

  // The list carries no SKU (#521): only product detail does. Walk the listing and ask the detail of each product the
  // listing shows as available, until one has a variant a cart can take.
  let catalogResult: CheckResult | undefined;
  let sku: string | undefined;
  for (let offset = 0; !sku; offset += LIST_PAGE) {
    const res = await app.request(`/v1/shop/catalog/products?limit=${LIST_PAGE}&offset=${offset}`, { headers });
    if (!res.ok) {
      return [{ name: 'catalog', ok: false, detail: `GET catalog/products -> ${res.status}` }, skippedAfterCatalog];
    }
    const page = await res.json() as { items?: Array<{ slug: string; inStock: boolean }>; total?: number };
    const items = page.items ?? [];
    const total = page.total ?? items.length;
    catalogResult ??= { name: 'catalog', ok: true, detail: `${total} product(s) visible` };
    for (const item of items) {
      if (!item.inStock) continue;
      const detail = await app.request(`/v1/shop/catalog/products/${encodeURIComponent(item.slug)}`, { headers });
      if (!detail.ok) return [{ name: 'catalog', ok: false, detail: `GET catalog/products/${item.slug} -> ${detail.status}` }, skippedAfterCatalog];
      const product = await detail.json() as { variants?: Array<{ sku: string; inStock: boolean; availableQuantity: number | null }> };
      // Detail lists enabled variants only. A null quantity is a variant stock does not limit (digital, licence, pre-order).
      sku = product.variants?.find((v) => v.sku && v.inStock && (v.availableQuantity === null || v.availableQuantity >= 1))?.sku;
      if (sku) break;
    }
    if (items.length === 0 || offset + items.length >= total || offset + LIST_PAGE > MAX_OFFSET) {
      // No product, or none that can be bought, is a fact about the store, not about this release.
      if (!sku) return [catalogResult, skippedCart(total === 0 ? 'test store has no products' : 'test store has no buyable product')];
    }
  }
  const catalog = catalogResult!;

  const createRes = await app.request('/v1/shop/cart', {
    method: 'POST',
    headers,
    body: JSON.stringify({ items: [{ sku, quantity: 1 }] }),
  });
  if (!createRes.ok) return [catalog, failedCart(`POST cart -> ${createRes.status}`)];
  const cart = await createRes.json() as { token?: string };
  if (!cart.token) return [catalog, failedCart('cart response missing token')];

  const getRes = await app.request(`/v1/shop/cart/${cart.token}`, { headers });
  const fetched = getRes.ok ? await getRes.json() as { grandTotal?: number; lines?: Array<{ sku: string; available: boolean }> } : null;
  const totalsOk = getRes.ok && typeof fetched?.grandTotal === 'number';
  const lineOk = !!fetched?.lines?.some((l) => l.sku === sku && l.available);

  // This is a dry run, not a real cart: remove it now rather than rely on a paused scheduler (maintenance mode).
  const removed = await removeCart(slug, cart.token).catch(() => false);

  if (!totalsOk) return [catalog, failedCart(`GET cart -> ${getRes.status}, totals present: ${totalsOk}`)];
  if (!lineOk) return [catalog, failedCart(`cart did not take ${sku}`)];
  return [catalog, {
    name: 'cart', ok: true,
    detail: removed ? 'created, priced and cleaned up; no checkout/payment call made'
      : 'created and priced; clean-up failed, the cart expires by itself; no checkout/payment call made',
  }];
}

/** Delete the dry-run cart inside its store: outside a store row-level security hides it from the delete. */
async function removeCart(slug: string, token: string): Promise<boolean> {
  const [store] = await unsafeUnscopedDb.select({ id: s.store.id }).from(s.store).where(eq(s.store.slug, slug)).limit(1);
  if (!store) return false;
  return withStore(store.id, async (tx) => {
    const [cart] = await tx.select({ id: s.cart.id }).from(s.cart).where(eq(s.cart.token, token)).limit(1);
    if (!cart) return false;
    await tx.delete(s.cartLine).where(eq(s.cartLine.cartId, cart.id));
    await tx.delete(s.cart).where(eq(s.cart.id, cart.id));
    return true;
  });
}

async function main(): Promise<void> {
  const results: CheckResult[] = [];
  results.push(await checkDatabase());
  results.push(...await checkCatalogAndCart());
  results.push(await checkQueue());
  if (env.FUNCTIONAL_CHECK_FORCE_FAIL === 'true') {
    // Test/CI-only forced failure — see env.ts. Appended after every real
    // check has already run (so a real bug is still visible in the log),
    // deliberately never short-circuits them.
    results.push({ name: 'forced-failure', ok: false, detail: 'FUNCTIONAL_CHECK_FORCE_FAIL=true' });
  }

  for (const r of results) {
    console.log(`[functional-check] ${r.ok ? 'PASS' : 'FAIL'} ${r.name}${r.detail ? ` — ${r.detail}` : ''}`);
  }
  const failed = results.filter((r) => !r.ok);
  if (failed.length > 0) {
    console.error(`[functional-check] ${failed.length} check(s) failed`);
    process.exitCode = 1;
  } else {
    console.log('[functional-check] all checks passed');
  }
}

main()
  .catch((e) => {
    console.error('[functional-check] crashed', e);
    process.exitCode = 1;
  })
  .finally(async () => {
    await pool.end().catch(() => undefined);
  });
