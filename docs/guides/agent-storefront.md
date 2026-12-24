# Build a storefront with a coding agent

## Who owns what

- **The API** decides price, stock, tax, shipping, discounts, orders and payment state. A front end only shows them.
- **Checkout** is the shipped storefront's. A theme does not write or change cart, checkout or payment code.
- **Browser code holds no admin credential**: no admin password, no `sra_` agent token, no payment secret. It calls `/v1/shop/…` only.
- **A theme is code.** Files in `src/brand-slots/` run on the server. Review the changes, and do not take a theme folder from someone you do not trust.
- **The agent does not deploy, publish the shop or take payments.** Those are the owner's decisions.

## 1. A synthetic shop to work against

From a clone of the repository, with Go (see `engine/go.mod`), Node.js 26, pnpm and a **disposable** PostgreSQL 17 that lets local users in without a password:

```sh
pnpm install
pnpm --filter @sellright/storefront-client build
pnpm engine:build
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a superuser of the disposable server
engine/scripts/ci/template.sh engine/bin/sellright-engine              # makes sr_template_test
createdb -O sellright -T sr_template_test shop_dev
psql -d postgres -c 'GRANT CONNECT ON DATABASE shop_dev TO sellright_app'
DATABASE_URL=postgres://sellright_app@127.0.0.1:$PGPORT/shop_dev PORT=3300 DEV_DEFAULT_STORE_SLUG=phase0-shop \
  engine/bin/sellright-engine serve
```

The shop has one product in stock (`e2e-in-stock-tee`, SKU `E2E-INSTOCK-1`), one sold out, and flat shipping. It has no payment provider, so no money can move. In a second terminal, `pnpm --filter @sellright/storefront dev` shows it on `http://localhost:4100`.

## 2a. Change the look of the shipped storefront (preferred)

- Colours and fonts: `packages/storefront/src/brand/tokens.css`.
- Brand-specific parts: `packages/storefront/src/brand-slots/`.
- Name, logo, tagline and contact details are store settings, not code (`GET /v1/shop/identity`).

Check with `pnpm --filter @sellright/storefront build:runtime`.

## 2b. Or make your own catalog pages

The API contract is [`openapi.json`](../../packages/storefront-client/openapi.json). `@sellright/storefront-client` is its typed client; it is not on npm, so use it from the clone, or generate types from the file.

```ts
import { createStorefrontClient, request } from '@sellright/storefront-client';

const api = createStorefrontClient({ baseUrl: 'http://127.0.0.1:3300' }).raw;
const { items } = await request(api.GET('/v1/shop/catalog/products'));
const stock = await request(api.GET('/v1/shop/catalog/products/{slug}/stock', { params: { path: { slug: items[0].slug } } }));
```

- Also: `/v1/shop/catalog/products/{slug}`, `/v1/shop/catalog/collections`, `/v1/shop/catalog/search`, `/v1/shop/identity`.
- Read stock when you show it. Do not build it into pages or cache it.
- To sell, link to the shipped checkout: `https://shop.example.com/checkout/cart-link/?products=SKU:2,OTHER-SKU`. It takes up to 10 SKUs, 1 to 10 of each, and replaces the shopper's cart.
- Call the API from your server, or through a proxy on your pages' own address.

## 3. Check the order path

Run these against the synthetic shop only. They end in an unpaid order.

| Call | Expect |
|---|---|
| `POST /v1/shop/shipping-methods` with `country`, `items` | the flat rate |
| `POST /v1/shop/cart/estimate` with `items`, `shippingMethodCode`, `shipCountry` | `grandTotal`, `quoteHash` |
| `POST /v1/shop/checkout` with an `idempotency-key` header; `items`, `shippingMethodCode`, `email`, `shippingAddress`, `acceptedQuoteHash` | `code`, `receiptToken`, state `PendingPayment` |
| `GET /v1/shop/orders/{code}/state?rt={receiptToken}` | `paymentStatus: pending` |

A request that times out may still have worked. Send the checkout again with the **same** key and body: it answers with the same order. The same key with a different body is refused (`IDEMPOTENCY_PAYLOAD_MISMATCH`).

On a production store, sign-in and public forms need a `turnstileToken`, unless the operator has set `TURNSTILE_DISABLED=true`.

## 4. A real store

- **Unpublished shop**: the owner gives you the private preview link from the admin's setup (`?preview_token=…`; API calls take it as `x-preview-token`). A new link ends the one before. Keep it out of the repository and the built pages. Agent tokens cannot make one.
- **Admin work** (products, pictures, content): the owner makes an agent under Admin → Staff → Agent access. Start with read-only. The token stays on your machine; see [agent access](../ADMIN-AGENTS.md) for what agents can never do.
- **Running your own build**: the installer, the images and `sellright update` ship the neutral storefront. Serving another one is a separate deployment that the owner sets up and keeps up to date.
