<picture><source media="(prefers-color-scheme: dark)" srcset=".github/banner-dark.svg"><img src=".github/banner.svg" alt="SellRight: multi-store commerce admin and REST API on your own PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Banner: new-product form in a development store, captured 13 June 2026.</sub>

# SellRight

A self-hosted, multi-store commerce backend with a REST API, a browser-based admin and a generic storefront.

SellRight keeps catalog, carts, checkout, payments and order operations in one PostgreSQL-backed system. The included Qwik storefront resolves the store per request host; other storefronts consume the API independently. An isolated, synthetic demo storefront is included for evaluation, not merchant deployment.

> **Demo:** Try the synthetic shop at [demo.sellright.cc](https://demo.sellright.cc).

> **Status:** Pre-1.0; suitable for development and evaluation. Production adoption requires gateway acceptance, migration rehearsal, backups and rollback verification. Implemented adapters do not mean every merchant deployment passed acceptance.

> **License:** Apache License 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

## What you get

| Area | Included |
|---|---|
| Catalog | Products, variants, options, collections, images, inventory across locations, incoming stock and backorders, restock requests |
| Selling | Coupons and automatic discounts, gift cards, account credit, points and rewards, tax zones, shipping methods, currency rates, SheerID verification |
| Checkout | Persistent carts separate from orders; server-authoritative prices; stock reserved in the database |
| Payments | Stripe, NMI and Sezzle; reconciliation, refunds and dispute records. An implemented adapter is not a claim that every merchant deployment has passed acceptance |
| Orders | Draft orders, order editing with balance payments, partial fulfillment, tracking import, customer returns, abandoned carts, warehouse sync (VeraCore) |
| Customers and content | Accounts, Google sign-in, product reviews, affiliates, newsletter, blog, SEO and sitemaps, transactional email |
| Software sales | Licences with device activation, protected updates and downloads, Stripe subscriptions, App Store purchases |
| Admin | Multiple stores, staff roles and permissions, two-factor and passkeys, reports, API tokens for [AI agents and scripts](docs/ADMIN-AGENTS.md) |
| Integration | REST with an OpenAPI contract, webhooks, static catalog exports, typed storefront client |
| Storefront | Generic Qwik storefront that resolves the store from the request host |
| Mobile | [SellRight Admin for iOS](ios/README.md) covers store operations; push and Live Activities require APNs setup ([guide](docs/IOS-PUSH-SETUP.md)). Android is planned. |

## Stack

| Part | Built with |
|---|---|
| Server | One Go program: API, scheduled jobs, migrations, HTTPS, installer and updater |
| Database | PostgreSQL 17, row-level security between stores, money as integer cents |
| Admin | React 19, Vite, Tailwind CSS |
| Storefront (optional) | Qwik 2 (release candidate) on Node.js 26 |
| iOS app | Native Swift |
| Releases | Signed with Sigstore; native install on Ubuntu and Debian (x86-64, ARM64), or Docker images |

See [architecture](docs/ARCHITECTURE.md) for boundaries and [features](docs/FEATURES.md) for detail.

## Run it

On a server of its own (Ubuntu 22.04, 24.04 or 26.04, Debian 12 or 13), with your domains pointing at it:

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

It installs SellRight and PostgreSQL, gets the HTTPS certificates, and prints a link that makes you the owner. `sudo sellright update` installs new versions, and goes back by itself when one does not work.

There is a Docker image with an example Compose file too. Both are in [Installing and running SellRight](docs/runbooks/installation.md); backups are in [Backup and recovery](docs/runbooks/recovery.md).

## Develop

Go (the version in `engine/go.mod`), Node.js 26 with the pnpm version in `package.json`, and PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

The engine takes its settings from environment variables. Create a development database with a schema owner and a separate, unprivileged runtime role ([database-role runbook](docs/runbooks/postgres-app-role.md)), then:

```sh
DATABASE_URL='<schema owner>' engine/bin/sellright-engine migrate
DATABASE_URL='<schema owner>' engine/bin/sellright-engine bootstrap   # with BOOTSTRAP_STORE_SLUG, ADMIN_EMAIL and ADMIN_PASSWORD
DATABASE_URL='<runtime role>' engine/bin/sellright-engine serve
pnpm --dir packages/admin dev
```

The API contract is at `http://localhost:3300/v1/openapi.json`. See [the engine](engine/README.md) for its rules and tests.

## Verify

```sh
pnpm verify         # admin, storefront and client
pnpm engine:test    # the engine, against a disposable PostgreSQL
pnpm deps:audit
```

Every pull request runs the tests and the browser suites on GitHub.

## Documentation

- [Architecture](docs/ARCHITECTURE.md)
- [Email delivery](docs/EMAIL.md)
- [Migrations](docs/runbooks/migrations.md)
- [Isolated synthetic demo](deploy/demo/README.md)
- [Contributing](CONTRIBUTING.md)
- [Security reporting](SECURITY.md)
- [Changelog](CHANGELOG.md)

## License

SellRight is licensed under the **Apache License 2.0**. See [LICENSE](LICENSE) and [NOTICE](NOTICE).

---

<picture><source media="(prefers-color-scheme: dark)" srcset=".github/orthic-labs-mark.svg"><img src=".github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · More: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [Pulse](https://github.com/Orthic-Labs/pulse) · [RightKit](https://github.com/Orthic-Labs/rightkit) · [RustRight](https://github.com/Orthic-Labs/rustright)
