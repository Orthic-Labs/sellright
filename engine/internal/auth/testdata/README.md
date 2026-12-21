Produced by the TypeScript engine, never by hand and never by Go. `FUZZ_OUT` is an output directory, `FUZZ_N` the size.

- `pure.jsonl` (and `ratelimit.jsonl` in package `ratelimit`): `scripts/oracle/auth-pure.vec.ts`, `FUZZ_N=20 FUZZ_SEED=1`.
- `guard.jsonl.gz` (gzip -9n): `scripts/oracle/auth-guard.vec.ts`, complete. The first line holds the route table and the distinct
  answers; every other line is method, path, principal, transport and the answer's index.
- `rows.jsonl.gz` (gzip -9n): `scripts/oracle/auth-rows.vec.ts`, `FUZZ_N=100 FUZZ_SEED=1 FUZZ_SAMPLE=1`. It needs `DATABASE_URL` (runtime role) and
  `OWNER_URL` on one fresh sandbox `*_test` database.

Set `ENGINE_AUTH_CORPUS` to a directory with larger files of the same names. When an admin route is added, regenerate
`guard.jsonl.gz`. `scripts/oracle/auth-live.vec.ts` with `go test -tags crossengine` runs both engines on one database.
