import type { RequestHandler } from '@qwik.dev/router';
import { apiBase, storeResolutionHeaders } from '~/utils/sellright';
import { previewTokenHeaders } from '~/utils/sellright-preview-token.server';

// Thin proxies to the SellRight API's own SEO routes (engine/internal/content/seo.go)
// — the API is the source of truth for sitemaps, robots.txt,
// and the IndexNow key file; this storefront never reconstructs them locally.
//
// WS-C: resolves the API base and the store via the SAME per-request logic
// `sr()` (utils/sellright.ts) uses — apiBase() (runtime SELLRIGHT_API_URL,
// falling back to build-time VITE_SELLRIGHT_API_URL) and
// storeResolutionHeaders() (x-store-slug when a build pins one, else the
// incoming request's own Host forwarded as x-forwarded-host). Previously this
// file kept its own copy of the old build-time-only logic (a hardcoded
// VITE_SELLRIGHT_STORE_SLUG default of 'demo', no Host forwarding at all),
// so every JSON-LD Organization/WebSite/Product schema and every sitemap/
// robots.txt response silently resolved 'demo' (or the dev API) on ANY real
// multi-store deployment, regardless of which store's storefront was
// actually being requested.
async function proxy(path: string): Promise<{ status: number; body: string; contentType: string }> {
  try {
    const res = await fetch(`${apiBase()}${path}`, {
      headers: { ...storeResolutionHeaders(), accept: '*/*' },
      signal: AbortSignal.timeout(10000),
    });
    const body = await res.text();
    return { status: res.status, body, contentType: res.headers.get('content-type') || 'text/plain; charset=utf-8' };
  } catch {
    return { status: 503, body: '', contentType: 'text/plain; charset=utf-8' };
  }
}

/** What a preview shows is for its holder: no shared cache may keep it, whether the token came by query or by cookie. */
export function seoCacheControl(status: number, seconds = 300): string {
  if (Object.keys(previewTokenHeaders()).length) return 'private, no-store';
  return status === 200 ? `public, max-age=${seconds}` : 'no-store';
}

export type SitemapKind = 'index' | 'main' | 'products' | 'blog' | 'collections' | 'galleries';

const SITEMAP_PATH: Record<SitemapKind, string> = {
  index: '/v1/shop/seo/sitemap.xml',
  main: '/v1/shop/seo/sitemap-main.xml',
  products: '/v1/shop/seo/sitemap-products.xml',
  blog: '/v1/shop/seo/sitemap-blog.xml',
  collections: '/v1/shop/seo/sitemap-collections.xml',
  galleries: '/v1/shop/seo/sitemap-galleries.xml',
};

export function sitemapHandler(kind: SitemapKind): RequestHandler {
  return async ({ send, headers }) => {
    const { status, body, contentType } = await proxy(SITEMAP_PATH[kind]);
    headers.set('Content-Type', contentType);
    headers.set('Cache-Control', seoCacheControl(status));
    send(status === 200 ? 200 : 503, body || '<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9"></urlset>');
  };
}

export const robotsHandler: RequestHandler = async ({ send, headers }) => {
  const { status, body, contentType } = await proxy('/v1/shop/seo/robots.txt');
  headers.set('Content-Type', contentType);
  headers.set('Cache-Control', seoCacheControl(status));
  send(status === 200 ? 200 : 503, body || 'User-agent: *\nDisallow: /\n');
};

/** GET /{key}.txt IndexNow key-file — key value/existence is entirely backend
 *  config (`config.indexNowKey` on the store row); this route never hardcodes
 *  a key. Returns null when IndexNow isn't configured or the path doesn't match. */
/** The only file names a key can have: the API accepts 8-128 hex characters and serves the key lower-cased. */
const INDEXNOW_KEY_FILE = /^[a-f0-9]{8,128}\.txt$/;

export async function indexNowKeyFile(requestedFile: string): Promise<{ status: number; body: string } | null> {
  // Any other single-segment path (bot probes like /wp-login.php, /.env) cannot be the key file: no API call (#362).
  if (!INDEXNOW_KEY_FILE.test(requestedFile)) return null;
  const { status, body } = await proxy('/v1/shop/seo/indexnow-key.txt');
  if (status !== 200 || !body.trim()) return null;
  const key = body.trim();
  if (requestedFile !== `${key}.txt`) return null;
  return { status: 200, body: key };
}

/** The IndexNow key VALUE, straight from backend store config — never an env
 *  var. Used by the /indexnow webhook + manual-submit routes to build the
 *  IndexNow API payload and keyLocation URL; `null` when not configured. */
export async function getIndexNowKey(): Promise<string | null> {
  const { status, body } = await proxy('/v1/shop/seo/indexnow-key.txt');
  if (status !== 200) return null;
  const key = body.trim();
  return key || null;
}

/** Organization + WebSite JSON-LD, live from backend store config — never
 *  generated locally (the storefront has no theme-derived org data of its
 *  own that's more current than the backend's). */
export async function jsonLdOrganization(): Promise<Record<string, unknown>[]> {
  const { status, body } = await proxy('/v1/shop/seo/jsonld/organization');
  if (status !== 200 || !body) return [];
  try {
    const parsed = JSON.parse(body) as { items?: Record<string, unknown>[] };
    return Array.isArray(parsed.items) ? parsed.items : [];
  } catch {
    return [];
  }
}

/** Product JSON-LD for one slug — offers.price/availability are live-stock
 *  derived on the backend (org-wide "never cache stock" rule), so this is
 *  fetched per-request, never cached here either. Returns null on any
 *  failure (missing product, siteUrl not configured, network error) so the
 *  page still renders without a broken/stale schema. */
export async function jsonLdProduct(slug: string): Promise<Record<string, unknown> | null> {
  const { status, body } = await proxy(`/v1/shop/seo/jsonld/products/${encodeURIComponent(slug)}`);
  if (status !== 200 || !body) return null;
  try {
    const parsed = JSON.parse(body) as Record<string, unknown>;
    return Object.keys(parsed).length > 0 ? parsed : null;
  } catch {
    return null;
  }
}
