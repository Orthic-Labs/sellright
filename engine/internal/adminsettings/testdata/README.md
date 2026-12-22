Produced by the TypeScript engine, never by hand and never by Go. `adminsettings.jsonl.gz` (gzip -9n): `scripts/oracle/adminsettings.vec.ts`,
seed 1, n 6. `adminsettings-managed.jsonl.gz`: the same generator with `FUZZ_MANAGED=1`, seed 50, n 3; there the server's configuration
holds the credentials. Set `ENGINE_ADMINSETTINGS_CORPUS` or `ENGINE_ADMINSETTINGS_MANAGED_CORPUS` to test a larger file. Run the generator as
internal/admincatalog/testdata/README.md says. It never reaches the network: Stripe, NMI, Sezzle, the mailer and the name service are
replaced, and what they answered is recorded with each request for the Go test's stand-ins. Every key in the corpus is synthetic.

Encrypted rows are compared without their nonce and ciphertext. The "verify" requests show that Go opens what TypeScript sealed and what a
request before them sealed: the provider stand-in records the key it was asked with.

Requests that the TypeScript engine fails on with a 500 are not recorded; `safety_test.go` holds what Go answers instead.
