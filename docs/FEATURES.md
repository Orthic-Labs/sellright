# SellRight Features

Last reviewed: 2026-12-24

SellRight is a commerce backend for operators who want ownership, multi-store control, and a standard REST contract without building every commerce primitive from zero.

## Product Capabilities

| Capability | Status | Notes |
|---|---|---|
| Multi-store backend | Built | One schema, multiple stores, RLS isolation. |
| REST + OpenAPI | Built | The contract at `/v1/openapi.json` is built into the engine. |
| React admin | Built | Dashboard, catalog, orders, customers, settings, reports, staff, marketing, content, assets. |
| Catalog management | Built | Products, variants, collections, options, images, inventory, locations. |
| Static catalog manifest | Built | Fast storefront browse path with generated JSON. |
| Checkout | Built | Server-priced checkout with stock allocation, shipping, tax, coupons, gift-card tender. |
| Payments layer | Built | Stripe, NMI and Sezzle gateways with per-store accounts and test/live mode; mode-bound webhook settlement, reconciliation, refunds and dispute records. |
| Refunds and returns | Built | Gateway refunds with per-line restock, from the admin. |
| Customer auth/account | Built | Register, login, Google, Apple, passkeys (offered after another sign-in), mailed sign-in links, all of them also in the sign-in window at the checkout; optional sign-in of a store's own app through the browser; sessions, profile, addresses, password reset, email verification. |
| Transactional email | Built | SMTP-backed event email flows. |
| Promotions | Built | Coupons, automatic discounts, eligibility, usage constraints. |
| Gift cards | Built | Gift-card creation, redemption, transaction ledger. |
| Tax and shipping | Built | Store rates, country tax zones, flat/conditional shipping methods. |
| Staff/RBAC | Built | Staff invites, store membership, role/permission model. The admin offers staff only the pages they can use, and tells the second of two people who edit the same thing instead of overwriting the first. |
| Webhooks | Built | Outbound webhooks plus inbound Stripe webhook route. |
| Affiliates | Built | Affiliate tracking and admin surfaces. |
| Blog/content | Built | Blog CMS routes and admin surface. |
| Photo galleries | Built | Pictures of a collection, ordered in the admin; galleries inside galleries, in an order of their own; storefront pages at `/galleries/` with a viewer; picture sitemap. A picture can be sold: its menu makes the product, and visitors find it under the picture. |
| Private client galleries | Built | A gallery can have a private link, made on its page in the admin: a client opens it while the gallery stays off the site. A new link ends the old one. The page is kept out of caches, the sitemap and search engines, and carries no analytics tag. The link is the only key: whoever has it sees the pictures. |
| Private originals | Built | Optional: a store keeps the untouched file of every new picture in its own private S3-compatible bucket (Cloudflare R2, Amazon S3), up to 100 MB each; for R2 one pasted key is enough, SellRight makes the bucket; visitors get versions of up to 2048 pixels. An owner can download them, and gallery pictures can carry a watermark. The bucket is not part of the store's backup. [Guide](guides/picture-storage.md) |
| Cloudflare connection | Built | Optional: an owner pastes a Cloudflare key that can only read the zone and DNS and clear the cache. The admin finds the zone, tests the key and shows whether visitors go through Cloudflare; changed pages are then cleared at the edge. It does not change DNS. |
| Portfolio sites | Built | The first setup and Settings ask for shop or portfolio. The home page of a portfolio opens with the first gallery and shows the others as a wall. A checkbox says whether it also sells: without it there is no shop, cart, checkout or product page, and the admin shows only what a portfolio needs. Orders taken before keep working. |
| App/software licensing | Built | License issuance, device activation, update manifests, licensed downloads. |
| Subscriptions / recurring billing | Built | Stripe Billing; backing order → first invoice issues the license, renewals extend the entitlement; admin list + per-customer view + hosted Customer Portal. |
| Order bulk ops | Built | Bulk cancel / trash (soft-delete) / restore / gated purge (cascade). |
| Server cart lifecycle | Built | Server-authoritative cart, TTL + extend-on-activity, abandonment/cleanup jobs, checkout-reads-from-cart (fail-closed). |
| Order editing | Built | Preview/commit edits to a paid order (lines, adjustments, coupon, shipping, address) with live stock deltas; settle by refund, manual payment, or emailed balance pay link. |
| Balance payments | Built | Paid orders with an amount due accept `/pay`, NMI, Sezzle and Stripe payments for the balance only; `balance_due` payment status. |
| Points and rewards | Built | Earn/redeem ledger, bonus rules (review, sign-up, first order, birthday), product multipliers, admin settings and liability dashboard, `/account/rewards`. |
| Product reviews | Built | Moderated reviews with verified-buyer flag, admin reply, review bonus, rating aggregate. |
| Customer returns | Built | Customer return requests in the storefront account; admin approves with optional restock. The store's inbox and the customer are mailed on a request, and the customer when it is declined, with the reason staff give. |
| Agent access | Built | Admin identities with API tokens and ordinary roles, for scripts and AI operators (`docs/ADMIN-AGENTS.md`). |
| Two-factor and passkeys | Built | Second factor and passkey sign-in for admin users. |
| Warehouse sync | Built | VeraCore: paid orders go out, tracking and stock come back. |
| Incoming stock and backorders | Built | Sell against stock that is on its way, with its date. |
| Restock requests | Built | Shoppers ask to be told; the admin has a waitlist report. |
| Account credit and verification | Built | Customer account credit; SheerID verification. |
| App Store purchases | Built | Verified StoreKit purchases become licences. |
| Installer, updates, backups | Built | Signed releases, one-command install, `sellright update` with automatic return, nightly backups. |
| Browser e2e suites | Built | Playwright admin and storefront suites in CI. |
| Carrier labels/rates | Not built | Manual/flat-rate fulfillment exists; carrier integrations are later. |
| Additional shopper payment providers | Deferred | Add PayPal/COD/other providers only when a concrete deployment requires them. |

## Admin Surface

The admin SPA includes pages for:

- Dashboard and activity.
- Products, product creation, product detail.
- Collections and collection detail.
- Inventory and locations.
- Orders (sortable, with saved views), order detail, draft orders, abandoned carts.
- Customers and customer detail.
- Returns, gift cards, discounts.
- Reports, affiliates, import tracking.
- Blog/content, marketing/Listmonk, webhooks.
- Settings, staff, tax zones, currency rates.
- Order editing, order export, tracking grid/CSV import, points program, reviews moderation, waitlist report, SEO/sitemaps, customer verification.

## Storefront Surface

The storefront-facing API supports:

- catalog browse/search/product lookup;
- stock visibility;
- cart and checkout;
- guest and customer auth;
- account profile and addresses;
- order history, rewards balance, return requests;
- product reviews and rating summary;
- shipping eligibility;
- blog/newsletter support;
- payment intent creation and payment settlement.

## Commerce Rules

SellRight keeps the core rules explicit:

- Prices are selected on the server.
- Discounts are applied with line-level rounding.
- Tax and shipping are recalculated at checkout.
- Stock is reserved under transaction control.
- Payment-sensitive actions use idempotency.
- Refunds are ledgered and provider-aware.
- Store context is enforced at the database layer.

## App Licensing Surface

The software-sales subsystem supports catalog products that issue app licenses:

- license rows issued from paid order lines;
- a license list with the end of each key, and the whole key on request, with an audit entry;
- app key scoping;
- license activation by device;
- seat limits;
- updates eligibility;
- protected update manifests;
- protected download artifacts, each store's files in its own folder (`DOWNLOAD_DIR/<store id>/`).

This is distinct from licensing SellRight itself as a backend product.

## Launch status

The canonical launch-candidate gate is [`docs/plans/REMAINING-WORK.md`](plans/REMAINING-WORK.md). This feature inventory intentionally does not maintain a second launch checklist; historical migration requirements such as NMI/Sezzle parity are not SellRight release requirements.
