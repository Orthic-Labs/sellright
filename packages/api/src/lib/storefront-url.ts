/**
 * Canonical public URL of a store's storefront (store.config.storefrontUrl).
 * Sezzle/Stripe return URLs and email links are built from it, so it must be a
 * clean origin (+ optional path prefix): https only, except plain http on a
 * loopback host for local/e2e stacks. No credentials, query or fragment. The host
 * is a DNS name, a dotted IPv4 address or a bracketed IPv6 address: the URL
 * parser alone lets through names like `a"b.example` and reads `127.1` as an address.
 * Returns the normalised string without a trailing slash, or null if invalid.
 */
export function normalizeStorefrontUrl(raw: string): string | null {
  let url: URL;
  try { url = new URL(raw.trim()); } catch { return null; }
  const loopback = url.hostname === 'localhost' || url.hostname === '127.0.0.1' || url.hostname === '[::1]';
  if (url.protocol !== 'https:' && !(url.protocol === 'http:' && loopback)) return null;
  if (url.username || url.password || url.search || url.hash) return null;
  if (!plainHost(url.hostname, raw)) return null;
  return (url.origin + url.pathname).replace(/\/+$/u, '');
}

const DNS_NAME = /^[a-z0-9_-]+(\.[a-z0-9_-]+)*\.?$/u;

function plainHost(host: string, raw: string): boolean {
  if (host.startsWith('[')) return true;
  if (/^\d+\.\d+\.\d+\.\d+$/u.test(host)) return writtenHost(raw) === host;
  return DNS_NAME.test(host) && !/^\d/u.test(host.replace(/\.$/u, '').split('.').at(-1)!);
}

/** The host as the caller spelled it, lower-cased, for an input the URL parser accepted. */
function writtenHost(raw: string): string {
  const authority = raw.trim()
    .replace(/^[\u0000-\u0020]+|[\u0000-\u0020]+$/gu, '')
    .replace(/[\t\n\r]/gu, '')
    .replace(/\\/gu, '/')
    .replace(/^[a-z]+:\/*/iu, '')
    .split(/[/?#]/u)[0]!;
  return authority.slice(authority.lastIndexOf('@') + 1).replace(/:\d*$/u, '').toLowerCase();
}
