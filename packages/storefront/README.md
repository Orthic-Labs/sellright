# @sellright/storefront

A generic, themeable e-commerce storefront built with [Qwik](https://qwik.dev/) and Qwik City, wired to the SellRight REST commerce API (`engine`). No brand identity is hardcoded in this package — store name, logo, colors, fonts, contact details, social links, payment providers, and JSON-LD organization data come from configuration (see [Configuring a store](#configuring-a-store)).

Pages: home, shop (with client-side category/search filters), collection/category pages, product detail (with variant selection), cart drawer, checkout, account, order tracking, search, and blog.

## Configuring a store

What can change without a rebuild, and what cannot:

- **Per host, at runtime:** store identity, theme, contact details, social
  links and SEO origin, the payment gateways the store has enabled, and the
  Google and Apple sign-in ids saved in the store's admin Settings.
- **Fallback for one pinned store (development and existing builds):** the
  `VITE_*` variables. Sign-in ids from `VITE_GOOGLE_CLIENT_ID` and
  `VITE_APPLE_CLIENT_ID` are used only with `VITE_SELLRIGHT_STORE_SLUG` set and
  the request's host listed in `SELLRIGHT_GOOGLE_SIGNIN_HOSTS` /
  `SELLRIGHT_APPLE_SIGNIN_HOSTS`.
- **Rebuild only:** brand slots, extra routes, head customisations and the
  commerce flow (`VITE_SR_COMMERCE_FLOW`).

The two configuration sources:

1. **Runtime, per-host (WS-C — one generic image serving any store).** The root
   layout (`src/routes/layout.tsx`, `useStoreIdentityLoader`) fetches store
   identity/theme/contact/social/SEO-origin from `GET /v1/shop/identity` on
   every request, resolved by that request's own Host. The API base itself is
   also runtime-configurable: set `SELLRIGHT_API_URL` (a plain Node env var,
   NOT `VITE_*`) on the running process to point one built image at any API
   instance without a rebuild. Build this way with `pnpm run build:runtime`
   (sets `SELLRIGHT_DISABLE_SSG=1`, now a no-op: no build prerenders pages, because a statically prerendered page
   would freeze whichever store happened to resolve at build time and serve
   it to every visitor of every host).
2. **Build-time, single-store (legacy/dev/offline fallback).** The `VITE_*`
   vars below, read at build time via `src/theme/theme.config.ts`. Still used
   whenever the runtime identity fetch fails for a reason other than "store
   not published" (offline dev, the isolated demo before its wrapper is up),
   and by `VITE_SELLRIGHT_STORE_SLUG` to pin a build to one store instead of
   resolving by Host (sends `x-store-slug` instead of forwarding Host —
   takes precedence over runtime host-resolution when set).

An unpublished store (`config.published === false`, set via
`PATCH /v1/admin/settings/publish`) answers every page with a "Not open yet"
page (status 404, `no-store`, `noindex`), unless the request carries a valid
preview token — either `?preview_token=<token>` (persisted to a cookie for
the rest of the visit) or an `x-preview-token` header. Issue a token via
`POST /v1/admin/settings/preview-token`. A store in maintenance answers with a
"Back soon" page (status 503).

| Variable | Purpose | Default |
|---|---|---|
| `SELLRIGHT_API_URL` | **Runtime** (not `VITE_*`) SellRight API base URL — checked per-request, no rebuild needed | falls back to `VITE_SELLRIGHT_API_URL` |
| `STOREFRONT_CANONICAL_SECTIONS` | **Runtime.** Comma-separated first path segments of public content sections (for example `shop,blog,about,contact`) whose URLs are 301-redirected to one lowercase, slash-terminated shape. Never touches assets, `/v1`, `/api`, loader/action data or non-GET requests | unset (OFF: nothing is redirected) |
| `BEHIND_CLOUDFLARE` | **Runtime.** Set `1` only when every request reaches the origin through an edge that overwrites `cf-ipcountry` (origin locked to Cloudflare; same opt-in as the API's). `/api/country` reads the header only then; otherwise it answers `null` and the browser falls back | unset (header NOT trusted) |
| `VITE_IP_COUNTRY_FALLBACK` | **Build-time and runtime (set both alike).** `0`/`false`/`off` disables the browser's third-party country lookup (ipapi.co) and removes that origin from the CSP `connect-src` | unset (fallback on, origin allowed) |
| `VITE_TURNSTILE_SITE_KEY` | Public Cloudflare Turnstile site key (sign-in, contact, forgot-password, order tracking, newsletter). Set it at build and in the runtime environment: when present the CSP `script-src` and `frame-src` also allow `https://challenges.cloudflare.com` | unset (no widget, origin not allowed) |
| `VITE_SELLRIGHT_API_URL` | Build-time SellRight API base URL (dev/demo/offline fallback) | `http://127.0.0.1:3300` |
| `VITE_SELLRIGHT_STORE_SLUG` | Pin a build to one store (`x-store-slug`) instead of runtime per-host resolution | unset (resolves by request Host) |
| `VITE_PUBLIC_DOMAIN` | Public domain (no protocol), used for canonical/CSP/allowed-hosts | `localhost:4100` |
| `VITE_PUBLIC_SITE_ORIGIN` | Full origin used by sitemap/robots generation | `https://example.com` |
| `VITE_STORE_NAME` | Display name (header, footer, JSON-LD, page titles) | `Storefront Demo` |
| `VITE_STORE_LEGAL_NAME` | Legal entity name (terms/privacy copy) | = `VITE_STORE_NAME` |
| `VITE_STORE_TAGLINE` | One-line tagline (hero, meta description default) | `Quality products, delivered.` |
| `VITE_STORE_SUPPORT_EMAIL` | Public support/contact email | `support@example.com` |
| `VITE_STORE_LOGO_TEXT` | Wordmark text if no logo image configured | = `VITE_STORE_NAME` |
| `VITE_STORE_LOGO_URL` | Logo image path/URL | none (text logo) |
| `VITE_STORE_OG_IMAGE` | og:image / JSON-LD image path | `/og-image.jpg` |
| `VITE_STORE_ADDRESS_STREET` / `_CITY` / `_REGION` / `_POSTAL` / `_COUNTRY` | Postal address for Organization JSON-LD and legal pages | unset (address omitted) |
| `VITE_STORE_SOCIAL_INSTAGRAM` / `_FACEBOOK` / `_TWITTER` / `_TIKTOK` / `_YOUTUBE` | Social profile URLs | unset (icon hidden) |
| `VITE_THEME_COLOR_PRIMARY` / `_SECONDARY` / `_ACCENT` / `_BACKGROUND` / `_SURFACE` / `_TEXT` / `_TEXT_MUTED` / `_BORDER` | Brand colors (CSS custom properties) | neutral blue/gray palette |
| `VITE_THEME_FONT_DISPLAY` / `_BODY` / `_MONO` | Font stacks | Inter (Google Fonts) |
| `VITE_STORE_CURRENCY` / `VITE_STORE_LOCALE` | Currency/locale defaults | `USD` / `en` |
| `VITE_SHOP_CATEGORIES` | Comma-separated shop-page category filter labels | `New,Bestsellers,Sale` |
| `VITE_HOME_SPOTLIGHT_SLUG` | Optional homepage spotlight product slug | unset (section hidden) |
| `VITE_SEZZLE_MERCHANT_UUID` | Enables the Sezzle payment badge/widget | unset (hidden) |

Payment providers (Stripe, NMI, Sezzle) are never hardcoded — the storefront calls `GET /v1/shop/config` on the API and only shows a tender path the store has actually configured server-side (see `src/utils/sellright.ts:srShopConfig`).

See `src/theme/theme.config.ts` for the full typed config surface.

## Development

Development mode uses [Vite's development server](https://vitejs.dev/). During development, the `dev` command will server-side render (SSR) the output.

```shell
pnpm dev
```

## Preview

```shell
pnpm preview
```

## Production

There are three ways to run the storefront. The full installation guide is
[docs/runbooks/installation.md](../../docs/runbooks/installation.md).

### Installer (Ubuntu or Debian server)

```shell
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

The storefront comes built, with its own Node.js, and runs as
`sellright-storefront.service`. No build step and no pnpm.

### Container images

`ghcr.io/orthic-labs/sellright-storefront` is private: pulling it needs read
access to the package. `sellright-engine container init --domain
admin.example.com --storefront shop.example.com` writes a Compose setup with
PostgreSQL, the engine and the storefront; the HTTPS proxy is yours. A
storefront container needs `SELLRIGHT_API_URL` (the engine's address, port
3300), listens on port 4100, and takes `SELLRIGHT_TRUST_FORWARDED_HOST=1` only
when a proxy that sets `X-Forwarded-Host` is the only way in.
With `SELLRIGHT_KEPT_FILES` set to a folder it may write, the server keeps its
script files there for 8 days after an update, for pages that are still open.

### From source (developers)

Needs Node.js 26.15.1 or later and pnpm 12.30.1 or later. From the repository
root:

```shell
pnpm install --frozen-lockfile
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
pnpm --filter @sellright/storefront build:runtime
NODE_ENV=production HOST=127.0.0.1 PORT=4100 SELLRIGHT_API_URL=http://127.0.0.1:3300 \
  pnpm --filter @sellright/storefront serve
```

### IP country lookup

To preselect an address country, the browser first asks the storefront
(`/api/country/`), which answers from the CDN header only when
`BEHIND_CLOUDFLARE=1`. Without an answer it asks the third-party service
ipapi.co, which then sees the visitor's IP address. **This fallback is on by
default.** Turn it off with `VITE_IP_COUNTRY_FALLBACK=0` (set it at build time
and at run time), and mention it in the store's privacy policy while it is on.

### SellRight Catalog Notifications

Automatic IndexNow submission uses `POST /indexnow/`, not the manual GET key.
Configure `INDEXNOW_HOST`, `INDEXNOW_KEY`, optional `INDEXNOW_KEY_LOCATION`,
`INDEXNOW_STORE_ID` (the SellRight store UUID), and `INDEXNOW_WEBHOOK_SECRET`.
Serve the key file on that host as required by the
[IndexNow protocol](https://www.indexnow.org/documentation).
Register a SellRight webhook endpoint for this storefront's HTTPS `/indexnow/`
URL, with the same signing secret and topic `catalog.product_changed`.
Use a distinct endpoint/secret for each store.
