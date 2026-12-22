Produced by the TypeScript engine, never by hand and never by Go. `admincatalog.jsonl.gz` (gzip -9n): `scripts/oracle/admincatalog.vec.ts`, seed 1, n 8.
Set `ENGINE_ADMINCATALOG_CORPUS` to test a larger file, plain or gzipped. Run the generator by copying it with `admincatalog-lib.vec.ts`,
`catalog-lib.vec.ts` and `fuzz-lib.ts` to the sandbox (see engine/README.md) with `DATABASE_URL` (runtime role) and `OWNER_URL` on one
fresh clone of the template, `FUZZ_SEED`, `FUZZ_N`, `FUZZ_OUT`, `ASSET_DIR` (emptied before every scenario), `RATE_LIMIT_BACKEND=memory`,
`STOREFRONT_URL=https://store.example.com`, `SMTP_FROM=shop@default.example.com`, `CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ZONE_ID` set to
"synthetic", `CACHE_ADMIN_TOKEN=synthetic-cache-admin-token-synthetic-cache` and `SELLRIGHT_MASTER_KEY` set to 43 times "k".
The generator never reaches the network: it replaces `fetch`.

The corpus holds what the image library made of each upload, so the test needs no library. `ENGINE_IMAGE_CODEC=<package.json from which
sharp resolves>` also runs `scripts/image-codec.mjs` over the same images and compares the bytes.
