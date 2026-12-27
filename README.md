English · [简体中文](docs/i18n/README.zh-CN.md) · [日本語](docs/i18n/README.ja.md) · [한국어](docs/i18n/README.ko.md) · [Español](docs/i18n/README.es.md) · [Português (Brasil)](docs/i18n/README.pt-BR.md) · [Français](docs/i18n/README.fr.md) · [Deutsch](docs/i18n/README.de.md) · [हिन्दी](docs/i18n/README.hi.md)

<picture><source media="(prefers-color-scheme: dark)" srcset=".github/banner-dark.svg"><img src=".github/banner.svg" alt="SellRight: multi-store commerce admin and REST API on your own PostgreSQL" style="max-width:100%;height:auto"></picture>

<sub>Banner: the admin of the public demo, with synthetic data, captured 26 December 2026.</sub>

# SellRight

A self-hosted, multi-store commerce backend: a **Go server**, a **React admin served by Go**, and an **optional Qwik storefront on Node.js**. PostgreSQL 17 is the database. The server, its scheduled jobs and the admin are one program; the storefront is a separate one, and you can leave it out and use the REST API.

SellRight keeps catalog, carts, checkout, payments and order operations in one PostgreSQL-backed system. The included Qwik storefront resolves the store per request host; other storefronts consume the API independently. An isolated, synthetic demo storefront is included for evaluation, not merchant deployment.

> **Demo:** Try it at [demo.sellright.cc](https://demo.sellright.cc) with its admin: a synthetic shop, [a portfolio](https://demo.sellright.cc/?site=portfolio), or [a portfolio that sells prints](https://demo.sellright.cc/?site=prints). The bar on top switches between them.

| Admin | Storefront |
|---|---|
| [![Admin home of the demo shop: orders to fulfil, revenue and recent orders](.github/demo-admin.png)](https://demo.sellright.cc/admin) | [![Storefront of the demo shop: four products with prices](.github/demo-storefront.png)](https://demo.sellright.cc) |

<sub>Both from [demo.sellright.cc](https://demo.sellright.cc), captured 26 December 2026.</sub>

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
| Customers and content | Accounts, Google sign-in, product reviews, affiliates, newsletter, blog, photo galleries and portfolio sites, with or without a shop, SEO and sitemaps, transactional email |
| Software sales | Licences with device activation, protected updates and downloads, Stripe subscriptions, App Store purchases |
| Admin | Multiple stores, staff roles and permissions, two-factor and passkeys, reports, API tokens for [AI agents and scripts](docs/ADMIN-AGENTS.md) |
| Integration | REST with an OpenAPI contract, webhooks, static catalog exports, typed storefront client |
| Storefront | Generic Qwik storefront that resolves the store from the request host |
| Mobile | [SellRight Admin for iOS](ios/README.md) covers store operations; push and Live Activities require APNs setup ([guide](docs/IOS-PUSH-SETUP.md)). Android is planned. |

## Stack

| Part | Built with |
|---|---|
| Server | One Go program: API, scheduled jobs, migrations, HTTPS, installer and updater |
| Database | PostgreSQL 17 (tested on 19 too), row-level security between stores, money as integer cents |
| Admin | React 19, Vite, Tailwind CSS |
| Storefront (optional) | Qwik 2 (release candidate) on Node.js 26 |
| iOS app | Native Swift |
| Releases | Signed with Sigstore; native install on Ubuntu and Debian (x86-64, ARM64), or Docker images |

See [architecture](docs/ARCHITECTURE.md) for boundaries and [features](docs/FEATURES.md) for detail.

## Install on your Linux server

You need Ubuntu 22.04, 24.04 or 26.04, or Debian 12 or 13, with systemd, on x86-64 or ARM64; 1 GB of memory (2 GB with the storefront) and 5 GB of free disk; a domain for the admin, and another for the shop if you want the storefront, both pointing at the server; and ports 80 and 443 free (or `--no-tls` behind your own web server).

```sh
curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com --storefront shop.example.com
```

It installs SellRight and PostgreSQL, gets the HTTPS certificates, and prints a private link that works once. Open it, create the owner account, choose a shop or a portfolio (a portfolio can sell prints too), name it, and connect Cloudflare and picture storage if you want them. Do not share the link, or the recovery kit. `sudo sellright update` installs new versions, and goes back by itself when one does not work.

To check and read the installer first, see [Read the installer before you run it](docs/runbooks/installation.md#read-the-installer-before-you-run-it). Backups are in [Backup and recovery](docs/runbooks/recovery.md).

## Run with Docker Compose

**The Docker images are private.** An anonymous pull is refused: you need read access to the packages, and to run `docker login ghcr.io` with a token that has `read:packages`, before any of this. HTTPS, backups and updates are yours.

```sh
mkdir sellright && cd sellright   # a new, empty folder
docker run --rm --user "$(id -u):$(id -g)" -v "$PWD:/out" ghcr.io/orthic-labs/sellright:0.4.18 container init --domain admin.example.com --storefront shop.example.com
docker compose up -d --wait
docker compose exec -T sellright sellright-engine setup-link
```

The last command prints a one-time token for `https://admin.example.com/setup?token=<token>`. The web server setup, login, updates, backup and restore are in [With Docker Compose](docs/runbooks/installation.md#with-docker-compose).

## Develop from source

Go 1.27.5 or later ([engine/go.mod](engine/go.mod)), Node.js 26.15.1 or later ([.nvmrc](.nvmrc)), pnpm 12.30.1 or later ([package.json](package.json)) and PostgreSQL 17.

```sh
pnpm install --frozen-lockfile
pnpm --dir packages/admin install --frozen-lockfile
pnpm engine:build
```

Make a database with a schema owner and an unprivileged runtime role, on a PostgreSQL of your own that holds no real data. The passwords below are for your machine only; see the [database-role runbook](docs/runbooks/postgres-app-role.md) for the roles.

```sh
psql -h 127.0.0.1 -U postgres -d postgres -v ON_ERROR_STOP=1 <<'SQL'
CREATE ROLE sellright LOGIN PASSWORD 'dev-owner';
CREATE ROLE sellright_app LOGIN NOINHERIT PASSWORD 'dev-app';
CREATE ROLE sellright_resolver NOLOGIN NOINHERIT BYPASSRLS;
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
CREATE DATABASE sellright_dev OWNER sellright;
\connect sellright_dev
GRANT CONNECT ON DATABASE sellright_dev TO sellright_app;
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;
SQL
```

Migrate, then create a first store and its owner (the password is typed, not stored in your shell history):

```sh
export DATABASE_URL=postgres://sellright:dev-owner@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine migrate
printf 'Owner password (12 characters or more): '; read -rs ADMIN_PASSWORD; echo; export ADMIN_PASSWORD
BOOTSTRAP_STORE_SLUG=shop ADMIN_EMAIL=you@example.com engine/bin/sellright-engine bootstrap
unset ADMIN_PASSWORD
export DATABASE_URL=postgres://sellright_app:dev-app@127.0.0.1:5432/sellright_dev
engine/bin/sellright-engine serve
```

`serve` answers requests on port 3300 and runs **no** scheduled jobs. When you need them (mail, payment recovery, releasing reserved stock), run `JOBS_ENABLED=1 engine/bin/sellright-engine worker` in its place; it does both. The API contract of this development server is at `http://localhost:3300/v1/openapi.json`.

The admin's development server and the storefront are processes of their own. Each takes a terminal:

```sh
pnpm --dir packages/admin dev   # http://127.0.0.1:4300
```

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront dev   # http://localhost:4100
```

To run the built storefront by itself against an API, without the development server:

```sh
pnpm --filter @sellright/shared --filter @sellright/storefront-client build
VITE_SELLRIGHT_STORE_SLUG=shop pnpm --filter @sellright/storefront build:runtime
SELLRIGHT_API_URL=http://127.0.0.1:3300 pnpm --filter @sellright/storefront serve   # port 4100
```

`VITE_SELLRIGHT_STORE_SLUG` pins the build to one store. Without it the storefront picks the store by the request's host name, which then has to be one of the store's host names ([storefront settings](packages/storefront/README.md)). See [the engine](engine/README.md) for its rules and tests.

## Verify

```sh
pnpm verify         # admin, storefront and client
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres   # a disposable PostgreSQL 17 that trusts local connections
engine/scripts/ci/template.sh engine/bin/sellright-engine
pnpm engine:test    # the engine
pnpm deps:audit     # optional
```

On every pull request GitHub runs the engine tests, format, vet and builds; lint, types and the admin, client and storefront tests and builds; the browser suites; and the server installer and Docker Compose rehearsals. It does not run `pnpm deps:audit`. A commit on `main` with exactly the files its pull request passed with is not tested again.

## Documentation

- [Installing and running](docs/runbooks/installation.md)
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

<picture><source media="(prefers-color-scheme: dark)" srcset=".github/orthic-labs-mark.svg"><img src=".github/orthic-labs-mark-light.svg" alt="Orthic Labs" width="22" style="max-width:100%;height:auto"></picture> **[Orthic Labs](https://orthiclabs.com)** · [github.com/Orthic-Labs](https://github.com/Orthic-Labs) · More: [Legion](https://github.com/Orthic-Labs/legion) · [Ember](https://github.com/Orthic-Labs/ember) · [SwiftRight](https://github.com/Orthic-Labs/swiftright) · [RightKit](https://github.com/bogusyogi/rightkit) · [RustRight](https://github.com/bogusyogi/rustright)
