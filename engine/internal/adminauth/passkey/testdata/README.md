Produced by the TypeScript engine, never by hand and never by Go. `passkey.jsonl.gz` (gzip -9n): `scripts/oracle/adminauth-passkey.vec.ts`, seed 11, n 6.
`passkey-off.jsonl.gz`: the same generator with `PASSKEYS_ENABLED=0`, seed 60, n 2 (every route answers 404 FEATURE_DISABLED, the review route excepted).
Set `ENGINE_PASSKEY_CORPUS` or `ENGINE_PASSKEY_OFF_CORPUS` to test a larger file. Run the generator as internal/admincatalog/testdata/README.md says
(copy it with `admincatalog-lib.vec.ts`, `catalog-lib.vec.ts` and `fuzz-lib.ts` to the sandbox's `phase0/`, `DATABASE_URL` the runtime role, `OWNER_URL`,
`FUZZ_SEED`, `FUZZ_N`, `FUZZ_OUT`, `ASSET_DIR`, `RATE_LIMIT_BACKEND=memory`, `STOREFRONT_URL=https://store.example.com`, the same Cloudflare and master key
variables) with `PASSKEYS_ENABLED=1` or `0` (the default is on).

The generator holds a software authenticator (ES256, attestation none, user verification, counters, user handle): its attestations and assertions go through
the real app, and the same bytes go through the Go handlers. Challenges and nonces are made predictable on both sides (sha256 of "request id:purpose:n"), so a
response signed for one engine verifies in the other; session tokens, CSRF tokens and recovery codes stay random and are masked in answers and cookies, as is the
wait of a 429 ("try again in <n>s": it depends on the time the corpus took to record). Lists of passkeys in an options answer are compared as sets: the
TypeScript engine has no ORDER BY there. Every key in the corpus is synthetic.
