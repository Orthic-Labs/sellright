# Extending SellRight

SellRight is the generic commerce product. A private build adds its own rules, routes, jobs and tables through `compose.Extensions` (`engine/internal/compose`). The zero value is the public engine.

There is no plugin loading at run time. A private build has its own `main` and passes `Extensions` to `compose.New` (serve) or `compose.NewWorker` (worker). Go only lets code inside the `engine` module import `internal` packages, so keep that `main` in your copy of the repository, for example under `engine/cmd/`. Start from `engine/cmd/sellright-engine/main.go`.

## `compose.Extensions`

| Field | Adds |
|---|---|
| `Payment` | payment policies, asked after the default one in order ([PAYMENT-POLICY](policies/PAYMENT-POLICY.md)) |
| `Licensing` | app and device rules ([ENTITLEMENTS](policies/ENTITLEMENTS.md)) |
| `Formats` | signed token versions above the frozen v:2 |
| `StoreKit` | per-app purchase policies ([STOREKIT-POLICY](policies/STOREKIT-POLICY.md)) |
| `Invoices` | knowledge of subscription invoices from an earlier platform |
| `Agents` | which private routes agent tokens may use |
| `Releases` | rules for publishing app releases ([RELEASE-REGISTRATION](policies/RELEASE-REGISTRATION.md)) |
| `Mount` | own routes, middleware and jobs |
| `Tracks` | own migration journals |
| `Reports` | how the deployment appears in build-info and effective-config |
| `Verifier` | App Store signature check; nil uses Apple's roots. Only a test build sets it |

## Routes and jobs: `Mount`

`Mount(ctx, compose.Parts)` receives the built parts (database, stores, auth, limiter, licences, mailer, HTTP client and others). Use these and build no second one. `Parts.Config.Lookup` reads your own settings. It returns `compose.Mounted`:

- `Routes`: `"METHOD /path/{param}"` or `"* /path"`. A route the API already has stops the start.
- `Surface`: middleware (`Wrap`), CORS answers for exact paths, larger body limits, and routes that may keep their own `Cache-Control`.
- `Jobs`: run in the worker after the engine's. Name each lease `plugin:<plugin>:<name>`.
- `Close`: ends what the routes left running.

Database access is `tenancy.DB.WithStore` and `*tenancy.Tx` only.

Admin mutations of a private build are denied to agent tokens unless `Agents` allows them. A policy cannot allow a route the engine denies.

## Tables: `Tracks`

A `migrations.Track` is `{Name, Dir, Schema, Table}`. `Dir` holds the `.sql` files and `meta/_journal.json`. Serving starts only when each track is current. `operator.MigrateTracks` (`engine/internal/operator`) applies tracks with the owner credential. Each track needs its own journal table. The runtime role needs rights on your schema, including `SELECT` on the journal table.

## Licence revocation

The licence service has `RevokeLicense`, `RestoreLicense` and `RevocationFeed`. The public engine does not mount them; a private build adds them in `Mount` through `Parts.Licences`. See [UPSTREAM-PHASE5](policies/UPSTREAM-PHASE5.md).

## Settings that need no code

| Variable | Effect |
|---|---|
| `STORE_HOST_STRIP_PREFIXES=www,buy` | Strips these leading labels before matching a request host against `store.config.hostnames` |
| `DEV_DEFAULT_STORE_SLUG` | Fallback store outside production (default `damned`) |
| `FORBIDDEN_SENDER_DOMAINS` | Sender domains refused at start and on each send |
| `APPS_APP_KEY_HEADERS` | Default `x-viewright-app,x-app-key` |
| `APPS_DEVICE_HEADER` | Default `x-viewright-device` |
| `APPS_LICENSE_HEADER` | Default `x-viewright-license` |
| `APPS_FALLBACK_STORE_SLUG` | Store for app keys that name none; unset refuses them |
