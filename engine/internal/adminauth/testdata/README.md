Produced by the TypeScript engine, never by hand and never by Go.

- `adminauth.jsonl.gz` (gzip -9n): `scripts/oracle/adminauth.vec.ts`, seed 5, n 8. Every route of the package, requested by every kind of caller
  (owner, manager, staff, read_only, another store's owner, a member of both stores, an agent token, an expired session, an expired agent token,
  a forged credential, nobody) over two shops, with the one-time items each request needs seeded under tokens the generator knows.
- `adminauth-strict.jsonl.gz`: the same generator with `FUZZ_REQUIRE_TOTP=privileged FUZZ_PASSKEYS=0`, seed 9, n 2: every owner and manager must
  enrol a second factor, and the passkey routes are off.
- `qr.jsonl.gz`: the SVG that uqr 0.1.3 makes of 158 texts (the otpauth addresses of the setup route and the edge cases of the encoder), node,
  seed 7. `qr_test.go` compares the bytes.

Set `ENGINE_ADMINAUTH_CORPUS` or `ENGINE_ADMINAUTH_STRICT_CORPUS` to test a larger file, plain or gzipped.

Regenerate by copying `adminauth.vec.ts` with `admincatalog-lib.vec.ts`, `catalog-lib.vec.ts` and `fuzz-lib.ts` to the sandbox copy of the TypeScript
sources (engine/README.md), on one fresh clone of the template with `DATABASE_URL` (runtime role) and `OWNER_URL`, and `FUZZ_SEED`, `FUZZ_N`,
`FUZZ_OUT`, `ASSET_DIR`, `RATE_LIMIT_BACKEND=memory`, `STOREFRONT_URL=https://store.example.com`, `SMTP_FROM=shop@default.example.com`,
`CLOUDFLARE_API_TOKEN` and `CLOUDFLARE_ZONE_ID` set to "synthetic", `CACHE_ADMIN_TOKEN=synthetic-cache-admin-token-synthetic-cache` and
`SELLRIGHT_MASTER_KEY` set to 43 times "k". The generator sets the rest of its environment itself (agent tokens live 30 days, the hub client
"hub" with the secret "hub-secret", the issuer https://admin.example.com). It never reaches the network: the mailer is replaced and what it was
asked to send is recorded with each request.

What two runs cannot share is masked the same way by the generator (`maskBody`, `maskCookie`) and by the Go test (`answerMasks`): session, CSRF,
challenge, setup and agent tokens, recovery codes, authenticator secrets and the QR code made of them, handoff codes, the random address of an
agent, and the seconds of a Retry-After. The comparison of the QR code is `qr_test.go`; the answers show `<svg>`. Rows are compared as the
generator dumps them: sealed secrets and password hashes as "is there one" and the hash format, the time step of a spent code as "is it the
current one", the tokens the generator seeded by name and the ones the engine issued as "issued".

A request the TypeScript engine fails on with a 500 is not recorded; none occurred in these runs.
