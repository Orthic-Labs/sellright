Produced by the TypeScript engine, never by hand and never by Go. `manifest.jsonl.gz` (gzip -9n): `scripts/oracle/manifest.vec.ts`, seed 1, n 36.
Set `ENGINE_MANIFEST_CORPUS` to test a larger file, plain or gzipped. Run the generator by copying it with `catalog-lib.vec.ts` and
`fuzz-lib.ts` to the sandbox (see engine/README.md) with `DATABASE_URL` (runtime role) and `OWNER_URL` on one fresh clone of the
template, `FUZZ_SEED`, `FUZZ_N`, `FUZZ_OUT`, `RATE_LIMIT_BACKEND=memory`, `STOREFRONT_URL=https://store.example.com`,
`GOOGLE_CLIENT_ID=" env-google "` and `SELLRIGHT_MASTER_KEY` set to 43 times "k". The manifest generator also needs a synthetic
`CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ZONE_ID`: it records the purge requests instead of sending them.
