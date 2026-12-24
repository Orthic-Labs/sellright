# SellRight Architecture

This document describes the current product structure. Historical design and audit documents under `docs/plans/` are snapshots, not deployment status or release certification. See the [changelog](../CHANGELOG.md) and the checks attached to the revision being evaluated.

## Core Shape

| Layer | Choice |
|---|---|
| Engine | One Go binary, `sellright-engine` ([engine/README.md](../engine/README.md)): API, scheduled jobs, migrations and operator commands |
| API | Versioned REST under `/v1`; the OpenAPI contract at `/v1/openapi.json` is built into the binary |
| Data | PostgreSQL, integer cents for money |
| Tenancy | `store` root entity, store-scoped tables, Postgres RLS via `app.current_store` |
| Admin | React + Vite + Tailwind/shadcn-style components |
| Storefront | Reference Qwik storefront in `packages/storefront` over the typed REST client in `packages/storefront-client`; static catalog manifest plus merchant feeds for downstream consumers |
| Payments | Stripe, NMI and Sezzle gateways (`engine/internal/gateway`); per-store gateway accounts with persisted mode/test provenance |
| Email | SMTP; transactional mail goes through the durable `email_outbox` with dedupe keys, retries and dead-letter. The trial licence key mail is sent at once |
| Jobs | Scheduler in the `worker` process; each job is guarded by a lease row (`scheduler_lease`) |

## Repository Layout

```text
engine/        Go engine: cmd/sellright-engine, internal/<domain>, SQL migrations
packages/
  admin/       React admin SPA
  storefront/  reference Qwik storefront
  storefront-client/  typed REST client generated from /v1/openapi.json
  shared/      shared money primitives and types
ios/           native iOS admin
deploy/        installer script, Docker image, isolated demo
docs/          product documentation
```

## Request Model

Every store-scoped request resolves a store, then runs database work through `tenancy.DB.WithStore(ctx, storeID, fn)`.

`WithStore` opens a transaction and sets `app.current_store` for that transaction only. RLS policies use the value to confine reads and writes to one store. No other package imports a Postgres driver (`engine/internal/staticrules` fails the tests). `WithoutStore` is for tables that belong to no store, such as staff accounts, sessions, the store registry and rate-limit counters. With no store selected, store-scoped tables read as empty and refuse writes. A payment webhook must find its store from a provider reference before any store context exists. It uses the `resolve_store_for_gateway_event` SECURITY DEFINER function (migrations `0053`/`0060`), which returns only a `store_id`. Resolution is strict: if the matching references name more than one store, it returns NULL.

This gives SellRight two layers of tenant isolation:

1. Route-level store resolution.
2. Database-level RLS enforcement.

The engine refuses to serve as a superuser or BYPASSRLS role.

## Storefront Route Cache Policy

Decided in one place, `packages/storefront/src/config/route-cache-policy.ts` (ADR-0001, `docs/adr/ADR-0001-edge-cached-shell.md`). Every route is one of three classes: `shell` (`/`, `/shop/`, product pages including the brand `productPath`, `/collections/<slug>`, `/blog`, `/blog/<slug>`, `/about`, `/contact`, `/privacy`, `/terms`, `/returns`, `/press`), `data` (Qwik `q-loader`/`q-data`/`qaction`/`qfunc` and `/v1/*`) or `dynamic` (everything else, including `/checkout/` (DP-5) and its steps, account, sign-in, search, preview requests, non-GET requests, shell paths with any query key other than ad-click tracking, and every unclassified path).

`SHELL_CACHE` (process env, default off) gates the shared cache; `SHELL_CACHE_TTL` sets the edge lifetime (default 300 s). Off, every document is `private, no-store` with a per-request CSP nonce. On, the express entry:

1. strips `Cookie`, `Authorization`, `cf-ipcountry`, `x-preview-token` and `x-qwik-nonce` from a `shell` GET before any context or loader sees it (I-2), and renders it without a nonce and with the bare path (tracking query removed, I-3);
2. buffers the finished body, adds the sha256 of every executable inline script to `script-src` (no nonce, no `'unsafe-inline'`), and marks it `public, max-age=0, s-maxage=<TTL>` only when the status is 200, the body is HTML, there is no `Set-Cookie` and no layout veto (`x-sr-edge-veto`: identity fallback, maintenance on or unknown, authenticated, preview). Anything else stays `private, no-store` (I-6).

Qwik stamps a random per-render container id (`q:instance`, repeated in two inline scripts), so two renders of one shell differ in those bytes; each stored body carries the CSP computed from its own bytes. `deploy/edge-conformance.mjs <baseUrl> --expect-shell on|off` checks each class's `Cache-Control` and `cf-cache-status` against a live host (read-only GETs).

## API Surface

SellRight is REST-first, not GraphQL-first. `sellright-engine routes` prints every route.

Main route groups:

| Area | Examples |
|---|---|
| Health and contract | `/v1/health`, `/v1/openapi.json` |
| Catalog | products, collections, search, stock, static manifest generation |
| Cart and checkout | cart rows, server-priced checkout, shipping/tax/promo validation |
| Payments | payment intents, `/pay`, Stripe webhook receiver |
| Auth/account | register, login, Google auth, passkeys, sessions, password reset, email verification, customer profile, addresses |
| Orders | customer orders, admin order operations, draft orders, refunds, returns |
| Admin | catalog, customers, staff, settings, reports, tax, locations, gift cards, webhooks, affiliates, blog, assets |
| App licensing | app license activation, update manifests, licensed downloads |

## Data Model

The schema is a full commerce schema rather than a thin catalog API. It includes:

- Store registry and admin-user-to-store membership.
- Catalog: products, variants, options, collections, assets, inventory, locations.
- Customers: identity, sessions, addresses, customer tokens.
- Orders: order snapshots, lines, payments, refunds, returns, fulfillments.
- Commerce rules: promotions, gift cards, shipping methods, tax zones, currency rates.
- Operator tools: blog posts, webhooks, affiliates, reports, staff invites, activity.
- Customer-facing flows: contact submissions, restock requests/events, SheerID verifications, disputes, email-change tokens, durable email outbox.
- Order editing (migration 0084): `order_edit` (one row per committed edit: before/after snapshot, `balance`, `settlement`, idempotency key + payload fingerprint), `order_adjustment` (labelled +/- cents applied to the grand total, replaced as a set per edit) and `order.shipping_override` (shipping amount set by hand). Both tables cascade with the order. Migration 0086 adds `order.shipping_method_code` / `shipping_method_name`.
- Amount due: `amountDueForOrder` (`orderstate.AmountDue`) is grand total minus net settled tender. When positive on a Paid/PartiallyRefunded order, payment status reads `balance_due`; `/pay`, NMI, Sezzle and Stripe charge only that amount, and balance attempts are namespaced by settled-tender count so a later edit cannot replay an earlier intent.
- Order status columns: `status` (`open|completed|cancelled|archived`) is a stored generated column; `paymentStatus` and `fulfillmentStatus` are derived at read time from payment/fulfillment rows (`engine/internal/orders`). Only `paymentStatus` can be `balance_due`.
- Loyalty (`store.config.loyalty`, `engine/internal/loyalty`): the append-only `loyalty_ledger` is the only writer of balances; kinds are `earn|redeem|reverse|adjust|expire|import|bonus`. Bonus rules (review, sign-up, first order, birthday) post once via a deterministic `source_ref`; a reversal is a normal `reverse` row and never clears the original `source_ref`. `product_review` (migration 0085) is moderated `pending|approved|rejected`, one per product per reviewer email; the rating aggregate is derived from approved rows, never stored.
- Software sales: licenses, activations, app releases, download artifacts.

Most business tables are store-scoped. A test fails when a table with a `store_id` lacks forced row-level security and a policy; the few tables read before a store is chosen are listed there (`engine/internal/migrations/rules_test.go`).

## Money Path

The money path follows five rules:

1. Store money as integer cents.
2. Compute totals server-side.
3. Treat client prices, shipping, discounts, and tax as suggestions only.
4. Use idempotency keys around payment-sensitive operations.
5. Record state changes and side effects so retries do not double-charge, double-refund, or double-issue.

Money records and an order's move to Paid have one writer, `engine/internal/settlement` ([PENDING-EFFECTS.md](PENDING-EFFECTS.md)).

## Catalog Read Path

Native admin variant creation/detail/edit supports preorder status, nullable
preorder price in cents, and a nullable ISO ship timestamp. Clearing price/date
uses explicit `null`; the editor labels ship timestamps as UTC.

Admin catalog changes enqueue
`catalog.product_changed` in the existing transactional webhook outbox.
Its payload is `{ storeId, productId, slug }`, including the original slug after
soft deletion. Endpoints are matched by store and topic; delivery uses the
existing HMAC signature and bounded retries. This generic event contains no
storefront host, IndexNow identity or merchant-specific behavior. Storefronts
can use it to notify their configured search engines. Bulk imports, blog edits
and order-driven stock changes do not emit this admin-catalog event.

The preferred browse path is a static catalog manifest:

- `shop-catalog.json` for listing/search primitives.
- Per-product detail files for product pages.
- Dynamic REST remains available for account, checkout, live stock, and admin.

Publication is opt-in: `JOBS_ENABLED=1`, `CATALOG_MANIFEST_JOBS_ENABLED=1`,
explicit `STORE_SLUG`, and a dedicated `CATALOG_DIR`, on a `sellright-engine worker`
process. Changes publish at once, and a `catalog-manifest-drain` job runs every two
minutes as the safety net.

Each publication writes a complete `generations/<uuid>/` tree, then atomically
swaps the `current` symlink. Consumers must resolve `current` once, validate
`marker.json` (`format` 1 or 2, `source: sellright`, matching store and
generation, parsable non-future `generatedAt`), and read files from that pinned
directory. The SellRight storefront reader has no age-based expiry (the
publisher regenerates on every stock change); it falls back to REST data during
SSR only when the snapshot is missing or invalid, and fails closed if that also
fails.
Never point it at a legacy Vendure directory. The previous generation is kept, with
a ten-minute grace period for in-flight readers. An `owner.json` claim prevents
different stores from sharing one destination. Configure a separate destination
per store; one process publishes only its explicit `STORE_SLUG`.

This keeps storefront browsing cheap and fast while preserving a transactional backend for money and account flows.

## Browser E2E Harness

`packages/admin/e2e` and `packages/storefront/e2e` (Playwright) run against production builds. `engine/scripts/e2e/start.mjs` recreates a dedicated `*_e2e` database, migrates and bootstraps it, and starts the engine binary (`pnpm engine:build`). The storefront suite also starts `mock-gateways.mjs` (payment gateways, webhook receiver, SMTP sink), so checkout, payment code and outbox workers are real while gateways are mocked.

## Security Model

Built-in controls:

- Postgres RLS with FORCE on store-scoped tables.
- Dedicated non-owner runtime role (NOBYPASSRLS); startup fails on a privileged role. Only the operator commands change the schema, with the owner credential.
- Admin and shop CSRF guards for cookie-backed mutation requests.
- Rate limiting for sensitive auth and checkout paths.
- Password reset, email verification, and email-change token tables.
- TOTP replay guard.
- Webhook idempotency plus narrow SECURITY DEFINER tenant resolution for pre-context gateway events.
- Durable, deduplicated dispute records with signed provider webhooks and operator alerting.
- Turnstile anti-bot (fail-closed when configured) on contact, register, login, and reset paths.
- Transactional `audit_log` records for sensitive staff/settings/payment mutations.
- No raw card handling in the intended payment architecture.

## Deployment Model

`sellright-engine serve` answers requests. `sellright-engine worker` answers requests and runs the jobs (`JOBS_ENABLED=1`). Both check the schema at start and never change it; `sellright-engine migrate` does.

- `deploy/install.sh` and `sellright-engine host` install and look after a server of its own: install, update, backup and restore.
- `sellright-engine container` covers Docker Compose; `deploy/docker/Dockerfile` builds the images.
- Settings are environment variables, or a file named by `DOTENV_CONFIG_PATH`.

See [installation](runbooks/installation.md) and [recovery](runbooks/recovery.md); the [README](../README.md) says how to run from source.

See [Email Delivery](EMAIL.md) for SMTP and per-app sender routing, and [EXTENDING.md](EXTENDING.md) for private builds.

## Verification Gate

```bash
pnpm verify        # admin, storefront and client
pnpm engine:test   # the engine, against a disposable PostgreSQL
```

[engine/README.md](../engine/README.md) says how to prepare the test database.

## Migrations

See [runbooks/migrations.md](runbooks/migrations.md). Postgres role settings and pool sizes
are in [runbooks/postgres-app-role.md](runbooks/postgres-app-role.md).
