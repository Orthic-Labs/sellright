Produced by the TypeScript engine, never by hand and never by Go. `marketing.jsonl.gz` (gzip -9n): `scripts/oracle/marketing.vec.ts`, seed 1, n 7.
Set `ENGINE_MARKETING_CORPUS` to test a larger file. Run the generator as internal/admincatalog/testdata/README.md says. It never reaches
the network: the Listmonk server and the name service are replaced, and what the server answered is recorded with each request.

The TypeScript engine leaves the order of equal rows to the database in the lists of discounts and of account credit; those answers are
compared as sets, and Go orders them by id. Requests it fails on with a 500 are not recorded; `safety_test.go` holds what Go answers instead.
