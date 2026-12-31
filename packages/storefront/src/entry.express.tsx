// Must stay the first import: removes Node 26's server-side Web Storage globals before any app module evaluates.
import './utils/no-server-web-storage.server';
import {
 createQwikRouter,
 type PlatformNode,
} from"@qwik.dev/router/middleware/node";
import"dotenv/config";
import express from"express";
import { createHash, randomBytes } from"node:crypto";
import { join, dirname, basename, posix } from"node:path";
import { fileURLToPath } from"node:url";
import render from"./entry.ssr";
import { sellrightRequestCookie } from"./utils/sellright-request-context.server";
import { sellrightRequestHost } from"./utils/sellright-request-host.server";
import { resolvePreviewToken, sellrightPreviewToken } from"./utils/sellright-preview-token.server";
import { assertProdApiConfigured } from"./constants";
import { NO_STORE_CACHE_CONTROL, createErrorNoStoreMiddleware, createShellCacheMiddleware, createShellRequestMiddleware, isShellRender, markShellRender, shellCacheEnabled, shellExcludedPaths, shellRenderUrl, shellTtlSeconds } from"./config/route-cache-policy";
import { leanCss } from "./platform/lean-css.server";
import { shellRenderContext } from"./platform/shell-render-context.server";
import { snapshotGuard } from"./utils/snapshot-guard";
import { precompressedStatic } from"./utils/precompressed-static";
import { keepBuild } from "./platform/keep-build.server";
import { createErrorPathLog } from "./utils/error-path-log";
import { createServerFunctionGuard, createServerFunctionRateLimit } from "./utils/qrl-guard";
import { readFileSync } from 'node:fs';
import { brotliCompressSync, constants as zlib } from 'node:zlib';
import { appleClientId, appleIdentityCsp, appleSignInHosts, appleSignInRefusedForMissingPin } from "./config/apple-signin";
import { googleClientId, googleIdentityCsp, googleSignInHosts, googleSignInRefusedForMissingPin } from"./config/google-signin";
import { socialSignInIdsForHost, storeGatewaysForHost } from "./utils/social-sign-in.server";
import { GATEWAYS_HEADER } from "./platform/dns-prefetch";
import { appPageForCustomer, sharedSignIn, signInInstead } from "./utils/app-sign-in";
import { createCanonicalUrlMiddleware, parseCanonicalSections } from"./utils/canonical-url";
import { buildCsp, builtScriptPolicy } from"./utils/csp";
import { noOutsideScripts } from "./utils/no-outside-scripts";
import { theme } from"./theme/theme.config";
import { analyticsCsp } from"./platform/head-analytics";
import { BRAND_HEAD, BRAND_REDIRECTS, DECLARED_CONTENT } from"./platform/brand-data";
import { createPagePolicy, STRICT_OPENER_POLICY } from "./platform/page-policy";
import { createLegacyRedirects } from "./platform/legacy-redirects";
import { getRouterOrigin, validatedRequestHost } from"./utils/trusted-request.server";

declare global {
 interface QwikRouterPlatform extends PlatformNode {}
}

// Directories where the static assets are located. Derived from THIS file's
// own directory name rather than a literal 'dist', so an alternate build
// (SELLRIGHT_BUILD_SUFFIX=demo -> outDir 'dist-demo'/'server-demo', see
// vite.config.ts + adapters/express/vite.config.mts) finds its own sibling
// dist-<suffix> at runtime instead of accidentally reading a leftover plain
// 'dist' from a different build sitting next to it. A stray 'dist' with
// mismatched asset hashes silently 404s every image/script it references.
const selfDir = dirname(fileURLToPath(import.meta.url));
const distDirName = basename(selfDir).replace(/^server/, 'dist');
const distDir = join(selfDir, "..", distDirName);
const buildDir = join(distDir,"build");
const assetsDir = join(distDir,"assets");

// Allow for dynamic port and host
const PORT = parseInt(process.env.PORT ?? '4100', 10);
const HOST = process.env.HOST ?? 'localhost';

// Create the Qwik Router Node middleware
// getOrigin: behind an HTTPS-terminating proxy the socket is plain http, so the framework's own origin never matches a
// browser form POST's Origin header (newsletter confirm/unsubscribe) and it answers 403. Derive it from the trusted
// boundary only (utils/trusted-request.server.ts); undefined keeps the framework default.
const { router, notFound } = createQwikRouter({
 render,
 getOrigin: getRouterOrigin,
});

// Create the express server
const app = express();
// No framework banner header (the license-flow buy pages never sent one; nothing reads it).
app.disable('x-powered-by');
// #364: first in the chain so every 404 and 5xx (static, guard, router, notFound) is named in the log (utils/error-path-log.ts).
app.use(createErrorPathLog());
// Every 4xx/5xx and temporary 3xx leaves `private, no-store`, whichever handler (static, guard, router, notFound, express error) answers.
app.use(createErrorNoStoreMiddleware());

// API / payment-provider origins the storefront legitimately talks to.
// Pulled from env so dev (127.0.0.1:3300) and prod (the real API host) both
// work without editing this file. 'self' always covers same-origin SSR calls.
const apiOrigin = (process.env.VITE_SELLRIGHT_API_URL || '')
	.replace(/\/(shop-api)?\/?$/, '')
	.trim();
// Google Identity origins join the CSP only for a request whose validated host belongs to the pinned store with
// Google sign-in on (config/google-signin.ts, the same decision the sign-in page makes): per request, never per process.
if (googleSignInRefusedForMissingPin()) {
	console.error('[google-signin] VITE_GOOGLE_CLIENT_ID is set but VITE_SELLRIGHT_STORE_SLUG is not: Google sign-in is disabled (it is only supported for a deployment pinned to a single store).');
}
else if (googleClientId() && googleSignInHosts().length === 0) {
	console.error('[google-signin] VITE_GOOGLE_CLIENT_ID is set but SELLRIGHT_GOOGLE_SIGNIN_HOSTS is empty: Google sign-in is disabled on every host (list the pinned store\'s public hosts, comma-separated).');
}

// Sign in with Apple: same per-host gating and the same startup diagnostics as Google.
if (appleSignInRefusedForMissingPin()) {
	console.error('[apple-signin] VITE_APPLE_CLIENT_ID is set but VITE_SELLRIGHT_STORE_SLUG is not: Apple sign-in is disabled (it is only supported for a deployment pinned to a single store).');
}
else if (appleClientId() && appleSignInHosts().length === 0) {
	console.error('[apple-signin] VITE_APPLE_CLIENT_ID is set but SELLRIGHT_APPLE_SIGNIN_HOSTS is empty: Apple sign-in is disabled on every host (list the pinned store\'s public hosts, comma-separated).');
}

// ADR-0001 (config/route-cache-policy.ts): read once per process. Default off: both shell middlewares are inert, so every document
// keeps the per-request nonce CSP and `private, no-store`.
const SHELL_CACHE_ON = shellCacheEnabled();

// I-2, structural: with SHELL_CACHE=1 a `shell` GET loses Cookie, Authorization, cf-ipcountry and preview/nonce inputs here, before
// the CSP nonce, the cookie/host contexts and every Qwik loader below, and is marked for the response-end check.
// The app's sign-in page, signed out, is the same for everybody: a cache near the phone may keep it. Its query stays with the browser.
if (SHELL_CACHE_ON) app.use((req, res, next) => {
  const page = sharedSignIn(req.method, req.originalUrl, req.headers.cookie);
  if (page) { markShellRender(req, res); res.locals.sharedSignIn = page; }
  next();
});
app.use(createShellRequestMiddleware({ enabled: SHELL_CACHE_ON, exclude: shellExcludedPaths() }));
// The loaders' shellRender() redacts values only inside a request marked as a shell render (excluded/dynamic: as switch off).
app.use((req, res, next) => shellRenderContext.run(isShellRender(res), next));

// Documents and route data are never served from disk.
// The check runs on the DECODED path (the static handler decodes before it reads the file, so `index%2ehtml` would
// otherwise slip through) and covers precompressed copies. An undecodable path is not a static file either.
const NEVER_STATIC = /\.html?(\.(gz|br))?$|(^|\/)q-(data|loader|manifest)[^/]*\.json(\.(gz|br))?$/i; // q-manifest.json: every route and source path of the build; only the server reads it
export const neverServedFromDisk = (rawPath: string): boolean => {
  let decoded: string;
  try { decoded = decodeURIComponent(rawPath); } catch { return true; }
  // Normalise the way the static handler does before it opens a file (dot segments, repeated and trailing slashes),
  // so `index.html/.` or `x/../index.html` is judged as the file it would resolve to.
  const normalized = posix.normalize(decoded.replace(/\\/g, '/')).replace(/\/+$/, '');
  return NEVER_STATIC.test(normalized);
};

// Built files, before the document headers below: a script, font or picture needs none of them, and the policy with its per-request nonce
// cost ~1.6 KB on each of the ~50 small files of a product page (nothing a connection can compress away). A path that is not a file here goes on
// down the chain and gets every header. The order matters twice: `neverServedFromDisk` is declared first, because the bundler otherwise moves
// the handler that uses it behind express.static, which then answered everything uncompressed (e2e/build-files.spec.ts checks the built server).
app.use(['/build', '/assets', '/fonts'], (_req, res, next) => { res.setHeader('X-Content-Type-Options', 'nosniff'); next(); });
app.use(['/build', '/assets', '/fonts'], snapshotGuard);
if (noOutsideScripts()) app.use(['/build', '/assets'], builtScriptPolicy());
app.use('/build', precompressedStatic(buildDir, { skip: neverServedFromDisk }));
app.use('/build', express.static(buildDir, { immutable: true, maxAge: '1y' }));
// What this build does not have, a page from before the last update may still ask for (#734, platform/keep-build.server.ts). Off without a folder.
const keptDir = process.env.SELLRIGHT_KEPT_FILES;
if (keptDir) {
  app.use('/build', precompressedStatic(keptDir, { skip: neverServedFromDisk }));
  app.use('/build', express.static(keptDir, { immutable: true, maxAge: '1y', dotfiles: 'ignore' }));
  keepBuild(buildDir, keptDir, neverServedFromDisk).catch((e) => console.error('[kept-files] pages open during an update will miss their scripts:', e));
}
app.use('/assets', express.static(assetsDir, { immutable: true, maxAge: '1y' }));
app.use('/fonts', express.static(join(distDir, 'fonts'), { immutable: true, maxAge: '1y' }));

// Set security headers
app.use(async (req, res, next) => {
	// Per-request CSP nonce. Threaded to Qwik's SSR render via a custom
	// x-qwik-nonce request header -> entry.ssr.tsx reads it back off
	// opts.serverData.requestHeaders -> <Root nonce> + serverData.nonce ->
	// the inline <script nonce=...> tags (this app's own, and the framework's
	// own bootstrap-loader script). Must match the nonce declared in
	// script-src below, or every inline script — including Qwik's own
	// bootstrap loader, meaning NO client-side interactivity at all — gets
	// silently dropped by the browser's CSP.
	//
	// NOT res.locals, NOT a plain `req.customProp`: neither survives the trip
	// through @qwik.dev/router's node-server middleware into this app's
	// render() call (see entry.ssr.tsx for the full trace) — only headers on
	// the request do, via opts.serverData.requestHeaders.
	// ADR-0001 item 4: a shell render (may be shared) gets NO nonce; its CSP is completed with sha256 hashes of the exact inline
	// scripts at response end (createShellCacheMiddleware). Never a shared nonce.
	const shellRender = isShellRender(res);
	const nonce = shellRender ? undefined : randomBytes(16).toString('base64');
	if (nonce) req.headers['x-qwik-nonce'] = nonce;
	else delete req.headers['x-qwik-nonce'];

	// Security Headers - PCI DSS Compliance
	// XSS Protection
	res.setHeader('X-XSS-Protection', '0');

	// Prevent clickjacking
	res.setHeader('X-Frame-Options', noOutsideScripts() ? 'DENY' : 'SAMEORIGIN');
	// A page of its own (routes.json content[].policy) may name another; see createPagePolicy.
	if (noOutsideScripts()) res.setHeader('Cross-Origin-Opener-Policy', STRICT_OPENER_POLICY);

	// Prevent MIME type sniffing
	res.setHeader('X-Content-Type-Options', 'nosniff');

	// Referrer Policy - protect sensitive information in URLs
	res.setHeader('Referrer-Policy', 'strict-origin-when-cross-origin');

	// Permissions Policy - disable unnecessary browser features
	res.setHeader('Permissions-Policy', 'camera=(), microphone=(), geolocation=()');

	// Content Security Policy — tightened (FE-6). Per-directive allowlist
	// instead of the previous `default-src 'self' 'unsafe-inline' data:
	// https: blob:` catch-all, which was effectively no CSP at all (any
	// HTTPS origin + any inline script/style was allowed).
	//
	// Final policy:
	//   default-src 'self'                                    — safe fallback
	//   script-src  'self' 'nonce-<per-request>' https://js.stripe.com
	//               https://sandbox.nmi.com https://secure.nmi.com
	//                                                          — Qwik's inline
	//               bootstrap + this app's inline scripts use the SSR nonce;
	//               Stripe.js (loadStripe) is loaded from js.stripe.com;
	//               NMI Collect.js (loadCollectJs) is loaded from
	//               sandbox.nmi.com (test) / secure.nmi.com (live) — see
	//               services/NmiCollect.ts's collectJsSrc; Turnstile's api.js is
	//               injected without a nonce, hence its origin (when configured)
	//   style-src   'self' 'unsafe-inline'                    — Qwik/Tailwind
	//               emit inline <style> tags per-component with no nonce
	//               support today; unsafe-inline is scoped to STYLE only
	//   img-src     'self' data: https:                       — product/CDN images
	//   font-src    'self'                                    — self-hosted webfonts only
	//   connect-src 'self' https://api.stripe.com
	//               https://sandbox.nmi.com https://secure.nmi.com <api origin>
	//               [+ https://ipapi.co when the browser country fallback is on]
	//                                                          — SellRight API,
	//               Stripe, and NMI Collect.js's own tokenization XHR calls
	//   frame-src   https://js.stripe.com https://hooks.stripe.com
	//               https://sandbox.nmi.com https://secure.nmi.com
	//                                                          — Stripe Payment
	//               Element / 3DS iframes, NMI Collect.js's hosted card
	//               number/expiry/cvv iframes (never this app's own PAN input)
	//               [+ https://challenges.cloudflare.com when a Turnstile site key is set]
	//   object-src  'none'
	//   base-uri    'self'
	//   form-action 'self'
	//   frame-ancestors 'none'
	//   upgrade-insecure-requests
	// The directive list lives in utils/csp.ts (pure, unit-tested). Conditional origins include Cloudflare Turnstile
	// (script-src + frame-src) when a site key is configured, and ipapi.co (connect-src) when the browser country fallback
	// is enabled; SheerID (script-src + frame-src) uses the same built theme flag as its homepage offer.
	// Google Identity origins (script/style/connect/frame) join only when Google sign-in is on.
	const socialIds = await socialSignInIdsForHost(validatedRequestHost(req.headers)).catch(() => ({ google: '', apple: '' }));
	// #425: the store's configured payment gateways (same cached config read) for the head's dns-prefetch hints. Always overwritten:
	// a client-sent value never reaches the render. Store-level and public, so a shell render may carry it.
	req.headers[GATEWAYS_HEADER] = (await storeGatewaysForHost(validatedRequestHost(req.headers)).catch(() => [] as string[])).join(',');
	const cspDirectives = buildCsp({
		nonce,
		apiOrigin,
		turnstileSiteKey: process.env.VITE_TURNSTILE_SITE_KEY,
		ipCountryFallback: process.env.VITE_IP_COUNTRY_FALLBACK,
		sheerIdEnabled: theme.sheerIdEnabled,
		// Per request: this store's own sign-in ids from its admin Settings (same helper as the sign-in page), never a
		// process-wide decision; empty ids add no origins.
		google: googleIdentityCsp(socialIds.google),
		apple: appleIdentityCsp(socialIds.apple),
		// Brand views: GTM origins only when head.json declares analytics (undefined = the policy is unchanged).
		analytics: analyticsCsp(BRAND_HEAD.analytics),
		youtubeEmbed: BRAND_HEAD.embeds?.youtube === true,
		noOutsideScripts: noOutsideScripts(),
	});

	res.setHeader('Content-Security-Policy', cspDirectives);

	// Strict Transport Security - enforce HTTPS (only in production)
	if (process.env.NODE_ENV === 'production') {
		res.setHeader('Strict-Transport-Security', 'max-age=31536000; includeSubDomains; preload');
	}

	next();
});

// Per-request context: thread the incoming cookie header through to every
// sr() fetch this request triggers (SSR data loads need the caller's own
// session/visitor cookie, not an anonymous server-to-server call — see
// utils/sellright-request-context.server.ts). Must wrap the router itself,
// not just start before it, so the AsyncLocalStorage context is live for the
// whole async render.
app.use((req, _res, next) => {
	sellrightRequestCookie.run(req.headers.cookie, next);
});

// WS-C: thread the incoming Host (X-Forwarded-Host preferred only behind a declared trusted proxy — same precedence
// the API's resolveStoreForRequest applies) through to every sr() fetch this
// request triggers, so SSR data loads resolve the SAME store a browser
// request to this host would get. Nested inside the cookie ALS.run above is
// fine — both are independent AsyncLocalStorage instances.
app.use((req, _res, next) => {
	// Same trusted boundary as the Google decision and the form-POST origin: the connection's Host, or X-Forwarded-Host
	// only when SELLRIGHT_TRUST_FORWARDED_HOST=1 (utils/trusted-request.server.ts). A forged header is never forwarded.
	const host = validatedRequestHost(req.headers) || undefined;
	sellrightRequestHost.run(host, next);
});

// Publish/preview gate: thread the request's preview token (query or cookie) to every sr()/client fetch as x-preview-token.
// A shell request already lost Cookie (and carries no preview query) in createShellRequestMiddleware, so it gets none.
app.use((req, _res, next) => {
	sellrightPreviewToken.run(resolvePreviewToken({ url: req.originalUrl, cookie: req.headers.cookie }), next);
});

// Snapshot guard (utils/snapshot-guard.ts): a document-shaped path is a plain no-store 404, answered before the static
// handlers and the canonical redirect, so neither a stale prerendered file nor a cacheable 301 can answer it.
app.use(snapshotGuard);

// Root static assets with custom cache control. Documents and route data are never served from disk: an .html file
// or a loader/route-data JSON left in dist (for example by an older build that prerendered pages) would bypass the
// router and the no-store policy and carry build-time availability, so those requests skip the static handler (neverServedFromDisk, above).
const rootStatic = express.static(distDir, {
  index: false, // Pages need fresh loaders and the per-request CSP nonce.
  // V33: root files (favicon, icons, og images, IndexNow/verification files) are not content-hashed, so no `immutable`;
  // one hour bounds how long a replaced file lingers. q-manifest.json and root scripts keep their revalidate rule below.
  maxAge: '1h',
  redirect: false,
  dotfiles: 'allow',
  setHeaders: (res, path) => {
    const fileName = path.split('/').pop() || '';
    // For q-manifest.json and service workers, never cache.
    if (fileName === 'q-manifest.json' || (fileName.endsWith('.js') && !path.includes('/build/'))) {
      res.setHeader('Cache-Control', 'public, max-age=0, must-revalidate');
    }
  },
});
app.use((req, res, next) => (neverServedFromDisk(req.path) ? next() : rootStatic(req, res, next)));

// Fail-closed default for everything past the static handlers (documents, loader/action data, 404s): the value comes
// from the one policy file. Routes that are provably stock-free (sitemaps, robots) and the layout's own header
// override it; Qwik's 404 handler and any route that sets nothing inherit it, so an unknown path is never stored.
app.use((_req, res, next) => {
  res.setHeader('Cache-Control', NO_STORE_CACHE_CONTROL);
  next();
});

// ADR-0001 I-6 (config/route-cache-policy.ts): for a response the request middleware marked as a shell render, buffer the body, add
// the sha256 of every executable inline script to script-src, and promote to `public, max-age=0, s-maxage=<SHELL_CACHE_TTL>` only
// if status 200, text/html, no Set-Cookie and no loader veto (identity fallback, maintenance, unpublished...). Else no-store.
app.use(createShellCacheMiddleware({
  enabled: SHELL_CACHE_ON,
  ttlSeconds: shellTtlSeconds(),
  sha256Base64: (text) => createHash('sha256').update(text, 'utf8').digest('base64'),
  lean: leanCss, // #427: only the styles the page can use
  // Level 6: 3 to 4 ms for a page. 11 is smaller still but takes up to 0.45 s, which the visitor of a page the edge does not hold would wait for.
  pack: (html) => brotliCompressSync(html, { params: { [zlib.BROTLI_PARAM_QUALITY]: 6, [zlib.BROTLI_PARAM_MODE]: zlib.BROTLI_MODE_TEXT, [zlib.BROTLI_PARAM_SIZE_HINT]: html.length } }),
}));

// URL canonicalisation for public sections (STOREFRONT_CANONICAL_SECTIONS, default OFF). It sits after the snapshot guard
// (documents and route data skip the static handlers above and are never redirected: they carry a file extension) and after
// every asset handler, and it inherits the no-store default above. Only page GET/HEAD requests are ever redirected.
// routes.json redirects: legacy URLs 301 to their live page (platform/legacy-redirects.ts), before canonicalisation and routing.
app.use(createLegacyRedirects(BRAND_REDIRECTS));
if (noOutsideScripts()) app.use(createPagePolicy(DECLARED_CONTENT));

app.use(createCanonicalUrlMiddleware(parseCanonicalSections(process.env.STOREFRONT_CANONICAL_SECTIONS)));

// ADR-0001 I-3: a shell render sees the bare path (its query is tracking-only; Qwik would serialise it into the page). No-op
// unless SHELL_CACHE=1 marked this request a shell render.
app.use(shellRenderUrl);

// Signed out at the app's sign-in page: answered with the sign-in itself, not with a way there (utils/app-sign-in.ts).
app.use((req, res, next) => {
  const to = (res.locals.sharedSignIn as string | undefined)
    ?? signInInstead(req.method, req.originalUrl, validatedRequestHost(req.headers) ?? '', req.headers.cookie)
    ?? appPageForCustomer(req.method, req.originalUrl, req.headers.cookie);
  if (to) req.originalUrl = req.url = to;
  next();
});

// #332: per-IP limit on server-function POSTs (429), and an unknown/unloadable QRL (Q6) is a 404 with one sampled warn line.
app.use(createServerFunctionRateLimit({ limit: Number(process.env.SELLRIGHT_SERVER_FN_PER_MINUTE) || 60 }));

// Use Qwik Router's page and endpoint request handler
// #332: every symbol hash this build ships (dist/q-manifest.json; the '@qwik-client-manifest' import is empty in this
// entry); an id outside it (a replayed old build) is a 404 before the router. No manifest: the check is off.
const knownServerFunctionHashes = (() => {
	try {
		const m = JSON.parse(readFileSync(join(distDir, 'q-manifest.json'), 'utf8')) as { symbols?: Record<string, { hash?: string }> };
		return new Set(Object.values(m.symbols ?? {}).flatMap((sym) => (sym.hash ? [sym.hash] : [])));
	} catch {
		return new Set<string>();
	}
})();
app.use(createServerFunctionGuard({ knownHashes: knownServerFunctionHashes })(router));

// Use Qwik Router's 404 handler
app.use(notFound);

// Fail loud rather than silently serving a dev API URL: VITE_SELLRIGHT_PROD_URL
// is inlined at build time, so if a production build was produced without it,
// this Node process (NODE_ENV=production) refuses to start rather than serve
// checkout/catalog traffic against a dev-port default nothing is listening on
// in prod. Checked here — at actual server startup — not at build time (see
// constants.ts assertProdApiConfigured for why the build itself must not throw).
assertProdApiConfigured(process.env.NODE_ENV, process.env.SELLRIGHT_API_URL);

// Start the express server
app.listen(PORT, HOST, () => {
 console.log(`Server started: http://${HOST}:${PORT}/`);
 // pm2 `wait_ready`: tell the process manager the listener is up (no-op when not forked with an IPC channel). A20/D6.
 process.send?.('ready');
});
