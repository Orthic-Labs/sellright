#!/usr/bin/env node
// ADR-0001 conformance check (read-only GETs). Walks one sample URL per route class against a base URL and reports the origin's
// Cache-Control, Cloudflare's cf-cache-status and the CSP shape against what the class allows:
//   shell   -> when the switch is on: `public, max-age=0, s-maxage=<n>` (no stale-while-revalidate), nonce-free hash CSP,
//              no Set-Cookie; when off (or any I-6 failure): `private, no-store`.
//   dynamic -> `private, no-store` always.
//   data    -> `private, no-store` always (or a non-2xx with no-store).
// Usage: node deploy/edge-conformance.mjs <baseUrl> [--expect-shell on|off] [--product /products/<slug>/] [--collection /collections/<slug>/]
//        [--blog-post /blog/<slug>/] [--allow <file.json>] [--save-dir <dir>] [--exclude /checkout/,/shop/] [--min-hit 0.9] [--json]
// --exclude: the store's SHELL_CACHE_EXCLUDE; those shell rows are expected private no-store (dynamic). Damned and Rotten run
// `--exclude /checkout/` until their checkout shell is switched on (remove /checkout/ from SHELL_CACHE_EXCLUDE and from this flag).
// --allow: a JSON array of { "text": "<exact copy>", "source": "<file:line or setting>" }: amounts typed into brand/CMS copy (content,
// purged on edit), removed from the body before the value scan. Anything from a price/variant/catalog field still fails.
// The --product page and /shop/ may state prices inside their JSON-LD (setting pdp.priceInJsonLd, on by default). Stock there still fails, and so does a
// price anywhere else in the page. --no-price-in-jsonld: the shop turned the setting off, a price there fails too. (--price-in-jsonld: accepted, no effect.)
// --license: a shop with the license flow. Its /shop/ and /checkout/ read nothing early (platform/early-reads.ts), so they send no Link preload header.
// Exit 1 when any row fails. Sends no cookies; a second shell pass sends a fake signed-in cookie to prove it does not change the body.
import { createHash } from 'node:crypto';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

const args = process.argv.slice(2);
const flag = (name, dflt) => { const i = args.indexOf(name); return i >= 0 ? args[i + 1] : dflt; };
const base = (args.find((a) => /^https?:\/\//.test(a)) ?? '').replace(/\/+$/, '');
if (!base) { console.error('usage: edge-conformance.mjs <baseUrl> [--expect-shell on|off] [--product PATH] [--collection PATH] [--blog-post PATH] [--json]'); process.exit(2); }
const expectShell = flag('--expect-shell', 'off');
const json = args.includes('--json');
const allowFile = flag('--allow', null);
// --save-dir: every fetched body is kept (so a later "what did the edge serve" question has evidence).
const saveDir = flag('--save-dir', null);
const priceInJsonLd = !args.includes('--no-price-in-jsonld');
const license = args.includes('--license');
const stripSlash = (p) => (p.length > 1 && p.endsWith('/') ? p.slice(0, -1) : p);
const EXCLUDED = new Set((flag('--exclude', '') ?? '').split(',').map((p) => p.trim()).filter(Boolean).map(stripSlash));
if (saveDir) mkdirSync(saveDir, { recursive: true });
let saved = 0;
const ALLOWED_COPY = allowFile ? JSON.parse(readFileSync(allowFile, 'utf8')).map((e) => e.text).filter(Boolean).sort((a, b) => b.length - a.length) : [];

const ROWS = [
	// DP-5/DP-6 reversed (2026-11-04): /shop/ and /checkout/ are shell rows (value/stock/identity scan, signed-in byte identity, hash CSP);
	// a store that lists either in SHELL_CACHE_EXCLUDE passes it with --exclude (the row is then expected private no-store). The query
	// URLs the shop must keep dynamic (Damned's /shop/?facets=, Rotten's /shop/?style=) are checked as dynamic rows below.
	['shell', '/'], ['shell', '/shop/'], ['shell', flag('--product', null)], ['shell', flag('--collection', null)],
	['shell', '/blog/'], ['shell', flag('--blog-post', null)], ['shell', '/about/'], ['shell', '/contact/'],
	['shell', '/privacy/'], ['shell', '/terms/'], ['shell', '/returns/'], ['shell', '/checkout/'],
	['dynamic', '/shop/?facets=conformance'], ['dynamic', '/shop/?style=long'], ['dynamic', '/checkout/?conformance=1'],
	['dynamic', '/checkout/payment/'], ['dynamic', '/checkout/cart-link/'], ['dynamic', '/account/'], ['dynamic', '/sign-in/'],
	['dynamic', '/search/?q=a'], ['dynamic', '/track-order/'], ['dynamic', '/verify/'], ['dynamic', '/forgot-password/'],
	['dynamic', '/?preview_token=conformance'], ['dynamic', '/collections/x/?page=2'], ['dynamic', '/edge-conformance-unknown/'],
	['dynamic', '/checkout/confirmation/CONFORMANCE1/'], ['dynamic', '/checkout/conformance-alias/'], ['dynamic', '/account/orders/'],
	['dynamic', '/api/session/'], ['dynamic', '/api/live/checkout-summary/'], ['dynamic', '/api/live/shop-catalog/'], ['dynamic', '/cache/'],
	['data', '/v1/shop/me'],
].filter(([, p]) => p).map(([cls, p]) => [cls === 'shell' && EXCLUDED.has(stripSlash(p)) ? 'dynamic' : cls, p]);

const LINK_ENTRY = '<\\/[A-Za-z0-9\\-._~\\/?=&%]*>; rel=preload; as=fetch; crossorigin=use-credentials';
const LINK_PRELOAD = new RegExp(`^${LINK_ENTRY}(, ${LINK_ENTRY})*$`);
const isNoStore = (cc) => /\bno-store\b/.test(cc) && !/\bpublic\b|s-maxage/.test(cc);
const isShellPublic = (cc) => /^public, max-age=0, s-maxage=\d+$/.test(cc);

// K-1: Qwik stamps a random per-render container id (q:instance, also inside the qFuncs_/_qwikEv inline scripts). Two renders of
// the same anonymous shell differ only there; compare bodies with it replaced.
// Cloudflare Email Address Obfuscation rewrites every mailto with a random XOR key per response (cdn-cgi email-protection
// href + data-cfemail); not visitor data, so it is normalised too.
const withoutInstance = (body) => {
	const id = /q:instance="([^"]+)"/.exec(body)?.[1];
	return (id ? body.replaceAll(id, 'QINSTANCE') : body)
		.replace(/\/cdn-cgi\/l\/email-protection#[0-9a-f]+/g, '/cdn-cgi/l/email-protection#CF')
		.replace(/data-cfemail="[0-9a-f]+"/g, 'data-cfemail="CF"')
		// Cloudflare JavaScript detections (bot management) inject a per-response ray id and token.
		.replace(/__CF\$cv\$params=\{r:'[0-9a-f]+',t:'[A-Za-z0-9+/=]+'\}/g, '__CF$cv$params={CF}')
		.replace(/\/cdn-cgi\/challenge-platform\/scripts\/jsd\/main\.js\?ray=[0-9a-f]+/g, '/cdn-cgi/challenge-platform/scripts/jsd/main.js?ray=CF');
};

// DP-1/I-1: a shell body carries no price and no stock. Flags currency amounts in markup or state and non-zero value fields in
// serialised state (a redacted field is 0, null or false). Brand copy that names an amount fails too: keep amounts out of the shell.
const VALUE_PATTERNS = [
	/[$€£₹]\s?\d[\d,]*(?:\.\d{2})?/g,
	/\b\d[\d,]*\.\d{2}\s?(?:USD|EUR|GBP|INR)\b/g,
	/"(?:price|priceWithTax|minPrice|maxPrice|salePrice|compareAtPrice|preOrderPrice|unitPrice|stockLevel)"\s*:\s*"?[1-9]/g,
	/"inStock"\s*:\s*true/g,
	// Stock wording a shell must never paint (availability is read live; the shell shows "not known yet").
	/schema\.org\/(?:InStock|OutOfStock|PreOrder|BackOrder)/g,
	/class="[^"]*sr-badge-soldout[^"]*">[^<]+/g,
];
// Blog pages are CMS writing (amounts in titles, excerpts and keywords are content, purged on edit): only the field patterns apply.
const isBlog = (path) => /^\/blog(\/|$)/.test(path);
const valueHits = (body, path = '') => {
	const page = priceInJsonLd && (path === flag('--product', null) || path === '/shop/')
		? body.replace(/<script[^>]*type="application\/ld\+json"[^>]*>[\s\S]*?<\/script>/g, (ld) => ld.replace(/"(?:price|lowPrice|highPrice)"\s*:\s*"?[\d.]+"?/g, '""'))
		: body;
	const scanned = ALLOWED_COPY.reduce((b, text) => b.replaceAll(text, ''), page);
	const patterns = isBlog(path) ? VALUE_PATTERNS.slice(2) : VALUE_PATTERNS;
	return [...new Set(patterns.flatMap((re) => scanned.match(re) ?? []))].slice(0, 5);
};

async function get(path, headers = {}) {
	const r = await fetch(`${base}${path}`, { headers: { 'user-agent': 'sellright-edge-conformance/1', ...headers }, redirect: 'manual' });
	const body = await r.text();
	if (saveDir) writeFileSync(join(saveDir, `${String(++saved).padStart(3, '0')}${headers.cookie ? '-signed' : ''}${path.replace(/[^a-z0-9]+/gi, '_')}.html`), body);
	return { status: r.status, cc: r.headers.get('cache-control') ?? '', cf: r.headers.get('cf-cache-status') ?? '-', csp: r.headers.get('content-security-policy') ?? '',
		setCookie: r.headers.get('set-cookie'), link: r.headers.get('link') ?? '', diag: r.headers.get('x-sr-edge') ?? '', hash: createHash('sha256').update(withoutInstance(body)).digest('hex').slice(0, 12),
		values: valueHits(body, path) };
}

const results = [];
for (const [cls, path] of ROWS) {
	const res = await get(path);
	const problems = [];
	if (cls === 'shell' && expectShell === 'on' && res.status === 200) {
		if (!isShellPublic(res.cc)) problems.push(`cache-control ${res.cc || '(none)'} (diag ${res.diag || '-'})`);
		if (res.setCookie) problems.push('set-cookie on a cacheable response');
		const scriptSrc = res.csp.split(/;\s*/).find((d) => d.startsWith('script-src ')) ?? '';
		if (/nonce-|unsafe-inline/.test(scriptSrc)) problems.push('script-src has a nonce or unsafe-inline');
		const signed = await get(path, { cookie: '__Host-sr_cust=conformance; sr_cust=conformance; sr_cart=conformance; countryCode=DE', authorization: 'Bearer conformance' });
		if (signed.hash !== res.hash) problems.push(`signed-in body differs (${signed.hash} vs ${res.hash})`);
		// ADR-0001 Early Hints: the Link preload header is cached with the shell, so identical for every visitor and fixed URLs only.
		if (signed.link !== res.link) problems.push(`Link header differs for a signed-in visitor (${signed.link || '(none)'} vs ${res.link || '(none)'})`);
		if (res.link && !LINK_PRELOAD.test(res.link)) problems.push(`Link header malformed: ${res.link}`);
		if (res.link && /conformance|countryCode|shipCountry|sr_cart|token=/i.test(res.link)) problems.push(`Link header carries a visitor value: ${res.link}`);
		if (license ? res.link : /^\/(shop|checkout)\/$/.test(path) && !res.link) problems.push(license ? `a license shop reads nothing early, yet sends ${res.link}` : 'shell has no Link preload header');
		if (res.values.length) problems.push(`price/stock value in shell body: ${res.values.join(' | ')}`);
	} else if (!isNoStore(res.cc)) {
		problems.push(`expected private no-store, got ${res.cc || '(none)'}`);
	} else if (/rel=preload/.test(res.link)) {
		// Rollback (SHELL_CACHE_EXCLUDE) and every dynamic page: today's response, no Early Hints preload header.
		problems.push(`private no-store response carries a Link preload header: ${res.link}`);
	}
	results.push({ class: cls, path, status: res.status, cacheControl: res.cc, cfCacheStatus: res.cf, diag: res.diag, ok: problems.length === 0, problems });
}

// --min-hit <ratio>: with the switch on, every OK shell row is fetched again; the share served as cf-cache-status HIT must reach
// the ratio (ADR-0001 QS-1a), else one FAIL row reports it. A row fetched first as MISS/EXPIRED is normally HIT on the re-fetch.
const minHit = Number(flag('--min-hit', '0')) || 0;
if (minHit > 0 && expectShell === 'on') {
	const shellOk = results.filter((r) => r.class === 'shell' && r.ok && r.status === 200);
	let hits = 0;
	for (const r of shellOk) if ((await get(r.path)).cf === 'HIT') hits++;
	const ratio = shellOk.length ? hits / shellOk.length : 1;
	const ok = ratio >= minHit;
	results.push({ class: 'hit-ratio', path: `${hits}/${shellOk.length} shell rows HIT`, status: 0, cacheControl: '', cfCacheStatus: '', diag: '', ok, problems: ok ? [] : [`HIT ratio ${ratio.toFixed(2)} < ${minHit}`] });
}

if (json) console.log(JSON.stringify({ base, expectShell, results }, null, 2));
else for (const r of results) console.log(`${r.ok ? 'OK  ' : 'FAIL'} ${r.class.padEnd(7)} ${String(r.status).padEnd(3)} cf=${r.cfCacheStatus.padEnd(8)} ${r.path}  [${r.cacheControl}]${r.problems.length ? `  <- ${r.problems.join('; ')}` : ''}`);
process.exit(results.every((r) => r.ok) ? 0 : 1);
