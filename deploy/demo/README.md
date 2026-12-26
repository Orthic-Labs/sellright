# Isolated demo

`sellright-engine demo` (`engine/internal/demo`) serves a connected storefront and the real SellRight admin. Each browser receives
its own disposable tenant, catalog, variants, inventory, collections, customers, promotions and sample orders. No real payments,
shipments or customer information belong here, and it is not merchant acceptance evidence.

A visitor chooses what their demo is, in the bar on top of the site and of its admin; both follow. The same choice is an address
parameter, for a link: `/shop?site=shop`, `/?site=portfolio` (a site of seven galleries of drawn landscapes that sells nothing) and
`/?site=prints` (the same portfolio with its shop open and three prints in it). A shop and a portfolio are two stores
(`engine/internal/demo/sites.go`): each keeps what the visitor changed while they look at the other. The pictures
are drawn in the background at the first start and are there within half a minute.

Start at `/shop`. Browse collections and product detail, choose a variant,
edit the cart, select delivery, apply `WELCOME10` and place a demo order. Checkout
uses the real server-pricing, stock-reservation and checkout transaction. The
demo process alone authorizes a deterministic synthetic manual settlement; it does not enable shopper manual payments or change the
generic provider registry. The confirmation links to that actual admin order.

The admin can edit product details/prices/availability, create/archive products
and variants, adjust stock, manage discounts, fulfill/cancel/refund orders and
inspect the synthetic customers and reports, and rename, hide, nest and order collections, order their pictures and choose covers. New variant SKUs must start with
`DEMO-` and use uppercase letters/hyphens. Media uploads, option editing, staff,
settings, gateway configuration and external integrations are disabled; order export is allowed (see the owner-features list below).
This is a product evaluation environment, not gateway acceptance evidence.

## Isolation and Limits

- Only the dedicated `sellright_demo` database is accepted. The runtime role
  must remain non-superuser/non-BYPASSRLS. Never use a merchant/development clone.
- A random visitor token resolves to its server-owned tenant & expiry through a
  hashed session lookup. Browser cookies require same-origin plus CSRF for writes;
  validated explicit bearer tokens support native clients without ambient cookies.
  Client tenant headers cannot override either identity. Invalid Authorization
  fails closed, even when another valid visitor cookie accompanies it.
- Every new tenant and generated admin account expires after one hour. At most
  60 stores are kept, and a visitor who switches has two. Per-visitor caps bound orders, carts,
  products, variants, discounts and audit activity; the edge also has a request cap.
- Reset removes only the store in view: the authenticated visitor's generated store, sessions,
  account and tenant rows, transactionally in foreign-key dependency order.
  Cleanup runs every minute and removes expired visitors. The baseline `demo`
  tenant cannot be reset. Cleanup failure fails readiness closed.
- New visitor tenants start with the points program on at the product defaults
  (1 point per $1, 10 points = $1 off, never expire) and reviews switched on
  (`engine/internal/demo/provision.go`), so the PDP shows "Earn N points" and
  a Reviews section. No review rows are ever seeded: products read "No
  reviews yet" until a real one is approved. The public reviews read (GET
  `/v1/shop/catalog/products/{slug}/reviews`) is allowed; submitting is not.
  Tenants created before this change keep their old settings until they expire.
- Owner features usable in the visitor admin (allowlist in `engine/internal/demo`,
  each body validated): points settings (+ summary / customer balance reads),
  review moderation (approve / reject / reply / settings; the queue is empty
  because no review rows are seeded), order edit preview + commit and order
  address edit (commit settlement limited to `leave_due`, `leave_credit` or a
  manual `record_payment`; `refund_now` and `send_pay_link` are rejected and the
  server forces `notifyCustomer:false`), order export CSV/XLSX, waitlist report
  (+CSV), SEO config/sitemap preview (read-only), blog create/update/delete
  (HTML sanitised by the API, no featured image, at most 20 posts per visitor).
  Still denied: SEO config save / sitemap refresh / IndexNow (CDN purge, search
  engine calls), loyalty adjust/reverse, review delete, tracking import and
  uploads, affiliates, emails, payments/webhooks/staff/SheerID, system/step-up.
- All customer identity/address data is server-generated synthetic data. The
  checkout never accepts card details or user contact information.
- Stripe/NMI/Sezzle credentials and gateway accounts are rejected; no scheduler
  starts; SMTP is disabled and outbound `fetch` is denied. Core commerce may
  enqueue synthetic outbox records, but no dispatcher runs and reset removes them.
- No database migration or extra runtime dependency is required. The provisioner
  uses the existing runtime DML grants, never the owner connection.

## Native Admin Login

Native clients use the normal admin API shape: POST `/v1/admin/login` with
`Content-Type: application/json` & `{"email":"admin","password":"admin","returnToken":true}`.
Originless login always creates a fresh isolated sandbox, ignores ambient cookies
& returns its bearer token without setting browser cookies. Send that token as
`Authorization: Bearer <token>` on subsequent requests; tenant selection comes
from that token, including when a different `X-Store-Slug` is supplied.

Browser login retains same-origin protection & returns a token only when
`returnToken:true` is explicitly requested. Every Origin-present mutation still
requires a valid same-origin Origin, even with bearer authentication. Cookie
mutations also require the matching CSRF cookie/header pair. POST
`/v1/admin/logout` revokes the authenticated token, retaining sandbox data until
expiry cleanup. POST `/demo/reset` deletes only the authenticated sandbox.

## Setup

PostgreSQL 17 binaries at `/usr/lib/postgresql/17/bin`, Node and pnpm matching the repository, Go and PM2.

1. Build: `pnpm install --frozen-lockfile`, `pnpm --dir packages/admin install --frozen-lockfile`, `pnpm engine:build`,
   `pnpm --dir packages/admin build`, and the storefront with `pnpm --filter @sellright/storefront run build:demo`.
2. Create `~/.local/state/sellright-demo` with mode 0700 and initialize a **new** cluster at `postgres` in it, on port 5545, with
   `--auth-local=trust --auth-host=reject --username=sr_demo_owner`. Its Unix socket is inside that private folder and there is no
   TCP listener. Start it: `pm2 start deploy/demo/ecosystem.config.cjs --only sellright-demo-db`.
3. Create the database `sellright_demo` (UTF8, from `template0`) and the runtime role `sellright_demo_app` with the grants of the
   [database-role runbook](../../docs/runbooks/postgres-app-role.md): no superuser, no BYPASSRLS, no schema changes.
4. `node deploy/demo/configure.mjs` writes `runtime.json` (mode 0600) into that folder; it prints no credentials.
5. Run `engine/bin/sellright-engine migrate` with `DATABASE_URL` set to the file's `DATABASE_URL_OWNER`. The demo makes its own
   baseline store in an empty database.
6. Start and check:

```sh
pm2 start deploy/demo/ecosystem.config.cjs
curl --fail http://172.22.0.1:4310/v1/readyz
pm2 save
```

On a host without the Docker bridge, set `DEMO_BIND_HOST` to `127.0.0.1` in the ecosystem file. Any other address is refused.
Readiness reports `synthetic:true`, `interactiveAdmin:true`, `isolatedVisitors:true`.

## Public edge

Route only `demo.sellright.cc` through a TLS proxy (`nginx.conf.example`). Preserve Host and scheme, lock the origin to Cloudflare
when it fronts it, and keep the backend and database ports off the public network. Do not reuse a merchant vhost, customer
database, gateway account or mail configuration. The apex product domain is deliberately not accepted by the demo.

## Checks

The engine's tests of `./internal/demo` (see [the engine](../../engine/README.md)) and `node --test deploy/demo/*.test.mjs`. After a
rollout, verify two independent browsers, checkout to admin refund, product, stock and discount changes, reset, desktop and mobile.

There is no destructive reset endpoint. A maintenance reset means stopping this demo, confirming the exact private cluster and
database, and recreating only its synthetic state. Do not adapt these commands to a merchant database.
