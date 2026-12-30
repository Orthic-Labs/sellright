# SellRight engine

The commerce engine: API, scheduled jobs, schema migrations and operator commands in one Go binary, `sellright-engine`.

## Rules

1. **Database access is `tenancy.WithStore` and `*tenancy.Tx` only.** No other package imports a Postgres driver
   (`internal/staticrules` fails the build). Always bind parameters, and keep the store id in the predicate.
2. **Money is `int64` minor units.** Wrap every float product in `float64(...)` before adding, so arm64 cannot fuse it.
   `jsnum` and `jsonx` keep the number and JSON rules that stored hashes depend on.
3. **Absent, null and zero are different.** Use pointers or `json.RawMessage` where that matters. A missing required amount is
   an error at the boundary.
4. **No package-level mutable state.** A cache or counter belongs to one struct with one owner and a mutex. Tests run with
   the race detector.
5. **Closed sets are closed.** A switch over a state or kind has a default that fails.
6. **Never log or return** a secret, a token, a full e-mail in an error, or a provider's raw response.
7. **A customer id is a random UUID, made by the database, never changed and never given again.** Services outside SellRight
   key accounts by it, so a counter, a reused id or an id set by an import would open one person's account to another.
8. Package layout: `internal/<domain>`. Comments say what the reader cannot see from the code: why, and what must not change.

## Running and testing

```sh
pnpm engine:build                                   # engine/bin/sellright-engine
export PGHOST=127.0.0.1 PGPORT=5432 PGUSER=postgres # a disposable PostgreSQL 17, never one that holds real data
engine/scripts/ci/template.sh engine/bin/sellright-engine
engine/scripts/ci/test.sh 1 1 ./internal/<pkg>      # each package gets its own copy of the template database
```

Settings are environment variables (`internal/config`), or a file named by `DOTENV_CONFIG_PATH`: a variable already set wins, and
a file that cannot be read stops the start.

## Processes

| Command | What it does |
|---|---|
| `serve` | Answers requests. Runs no jobs, and refuses `JOBS_ENABLED=1`. |
| `worker` | Answers requests and runs the scheduled jobs. Needs `JOBS_ENABLED=1`. Installations and Docker Compose run this. |
| `verify` | Checks settings, database role and schema, then exits. |
| `routes` | Prints every API route as JSON. |

The migrations and the API contract (`internal/server/openapi.json`) are built into the binary.

## Recorded answers

Many tests compare the engine with recordings under `testdata/`. They were made by the engine this one replaced, a TypeScript
service in `packages/api`, so that both gave the same responses, stored rows and hashes. That engine and the generators
(`engine/scripts/oracle`) were removed on 2026-12-23; comments and READMEs that name their files refer to the last commit that has
them, `6c1d116f`. The recordings stay as regression tests. When you change a behaviour on purpose, correct the rows it changes by
hand, say so in the commit, and add an ordinary Go test for the new behaviour; do not regenerate a recording with this engine.

## Operator commands

`sellright-engine migrate | bootstrap | setup-link | seed-admin | agent-token | maintenance | gen-signing-key | totp-secrets |
functional-check` (`internal/operator`). `migrate` is the only thing that changes the schema (`internal/migrator`, owner
credential in `DATABASE_URL`). Serving and the worker only check it.

## Server and container commands

- `sellright-engine host <command>` looks after a server of its own: install, update, backup, restore (`internal/host`). An
  installation calls it as `sellright`.
- `sellright-engine container init | prepare | healthy` is for Docker Compose (`internal/container`).

## Hosted demo

`sellright-engine demo` is the isolated demo (`internal/demo`); see [deploy/demo](../deploy/demo/README.md).
