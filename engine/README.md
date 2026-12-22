# SellRight Go engine

The commerce engine in Go, ported slice by slice from `packages/api` (issue #486). It serves nothing in production yet.
The TypeScript engine is the reference: same responses, same stored rows, same hashed bytes.

## Rules for every port

1. **Read the TypeScript source first, all of it, including its comments.** They record past incidents. Port the behaviour,
   not a tidier version. If the source looks wrong, do not copy the bug silently and do not fix it silently: report it.
2. **Prove it against the TypeScript code, not against your reading of it.** Pure functions get a random corpus produced by
   the real functions (see `scripts/oracle/money-fuzz.vec.ts` and `internal/money/corpus_test.go`): results and errors must
   match on every row. Database functions run the same scenario through both engines and compare the rows.
3. **Database access is `tenancy.WithStore` and `*tenancy.Tx` only.** No other package imports a Postgres driver
   (`internal/staticrules` fails the build). Always bind parameters; keep the store id in the predicate as the source does.
4. **Money is `int64` minor units.** Wrap every float product in `float64(...)` before adding, so arm64 cannot fuse it.
   `jsnum` has `Math.round`, `toLowerCase`, `Number()`, `String.length`, `trim`; `jsonx.Marshal` has `JSON.stringify` bytes.
5. **Absent, null and zero are different.** Use pointers or `json.RawMessage` where the source distinguishes them. A missing
   required amount is an error at the boundary.
6. **No package-level mutable state.** A cache or counter belongs to one struct with one owner and a mutex. Tests run with
   the race detector.
7. **Closed sets are closed.** A switch over a state or kind has a default that fails.
8. **Never log or return** a secret, a token, a full e-mail in an error, or a provider's raw response.
9. Package layout: `internal/<domain>`. Comments say what the reader cannot see from the code: why, and what must not change.

## Running things

Everything runs in the sandbox (`/home/vendure/go-phase0`), never against a live database, process, env file or key.

- `/home/vendure/go-phase0/run bash -c 'CGO_ENABLED=1 bash /home/vendure/go-phase0/bin/go-test.sh ./internal/<pkg>/...'`:
  gofmt, vet and race tests on a fresh database cloned from the synthetic template (runtime role `sellright_app`).
- Corpus generators go in `scripts/oracle/<name>.vec.ts` and are copied to `/home/vendure/go-phase0/src/packages/api/phase0/`
  to run: `pnpm exec vitest run --config vitest.phase0.config.ts phase0/<name>.vec.ts`. Check in a small sample under
  `testdata/` (under 2 MB) with the seed used.

## Settings

The engine reads the same variables as the TypeScript engine, and the file that `DOTENV_CONFIG_PATH` names with dotenv's
grammar (`config.LoadEnvFile`): a variable already set wins, a file that cannot be read stops the start, and a `.env` in the
working directory is not looked for. Two settings are its own: `SELLRIGHT_MIGRATIONS_DIR` (required; the folder with
`meta/_journal.json`) and `IMAGE_CODEC` (`node <repo>/engine/scripts/image-codec.mjs <a package.json from which sharp
resolves>`; without it image uploads are refused). `serve` answers requests; `worker` also runs the jobs and wants
`JOBS_ENABLED=1`.

## Operator commands

`sellright-engine migrate | bootstrap | setup-link | seed-admin | agent-token | maintenance | gen-signing-key |
totp-secrets | functional-check` are the scripts of `packages/api/src/scripts` with their arguments, environment names,
output and exit codes (`internal/operator`). `migrate` is the only thing that changes the schema (`internal/migrator`,
owner credential in `DATABASE_URL`, folder in `MIGRATIONS_DIR`, else `SELLRIGHT_MIGRATIONS_DIR`); either engine can
continue where the other stopped. Serving and the worker still only verify.

## Hosted demo

`sellright-engine demo` is the isolated demo of `deploy/demo` (`internal/demo`): the same gates, visitor sandboxes,
request policy and limits. `scripts/e2e/demo.mjs` puts both through the same visit and compares answers and rows. Two
things stay in the TypeScript demo: its read-only mode, and `run.mjs --seed` / `--migrate`, which prepare the database.

## Appliance (Docker)

`engine/Dockerfile` builds the API image of the Go engine (build context: the repository root): a static binary, the
migrations folder, and Node for two things only — the image codec (`scripts/image-codec.mjs` with sharp) and the files
under `/app/dist`, which replace themselves with the binary (`appliance/run.js`). So `deploy/compose.yaml`,
`sellright.sh` and `install.sh` run either image with the same commands, volumes, user, port and health check.
The TypeScript image is the default.

- Switch: `SELLRIGHT_API_SUFFIX=-go` in `deploy/.env` (image `<prefix>-api-go:<tag>`), then `sellright update`; unset it
  and update again to go back. A failed update rolls back to the previous image whichever engine it holds. An install
  made before this needs the new `compose.yaml` and `sellright.sh` first.
- From source: `sellright update --from-source` adds `deploy/compose.build.go.yaml` itself; by hand, add it after
  `compose.build.yaml`.
- Restore uses `sellright-engine restore receive|stage|assert-empty|snapshot|promote|rollback` when the helper
  container's `/app/ENGINE` says `go`, with the rules of the script it gives the TypeScript image.
- No signed `-api-go` image is published yet, so only the source path can install it.

