Produced by the TypeScript engine, never by hand and never by Go. `adminsystem.jsonl.gz` (gzip -9n): `scripts/oracle/adminsystem.vec.ts`, seed 21, n 9
(every third world is an install with no admin, for the first-run claim). `adminsystem-off.jsonl.gz`: the same generator with `FUZZ_OFF=1`, seed 27,
n 6: no hub, no push, and the server's configuration holds the Stripe live key, the mail relay and the NMI accounts. Set `ENGINE_ADMINSYSTEM_CORPUS` or
`ENGINE_ADMINSYSTEM_OFF_CORPUS` to test a larger file. Run the generator as internal/admincatalog/testdata/README.md says (it also needs
`SELLRIGHT_MASTER_KEY`, 43 times "k"; a build directory holding BUILD-INFO.json and drizzle/meta/_journal.json at the package root), with the
extra variable `FUZZ_OFF=1` for the second file. It never reaches the network: the hub's targets, Stripe-less providers and the canary's webhook check
are replaced, and what the targets answered is recorded with each request for the Go test's stand-in.

`build/` is the artifact the build-info answer was made from: copies of BUILD-INFO.json and drizzle/meta/_journal.json of the TypeScript run. Its `time` is a fixed
day long past, because the masks name a recent time by how many days ago it was, which changes every day.

`effective.jsonl.gz`: `scripts/oracle/adminsystem-effective.vec.ts`, seed 41, 700 cases of store settings and environment, each with TypeScript's
config/v1 answer (build and process replaced on both sides; the signing key is derived from a seed by both sides). The route corpora answer that route
with a stub on both sides, so there only who may ask is compared. The release route's corpus is `../../releases/testdata/releases.jsonl.gz`:
`scripts/oracle/adminsystem-releases.vec.ts`, seed 33, n 10, with made-up policies whose twins are in releases_test.go.
Random values (cookies, session tokens, enrolment state and challenge, the verifier) are hidden alike in the generator and in the Go test
(`HIDE` and `hidden`), and every cookie of an answer is one `Set-Cookie` header joined by ", ".
Requests that the TypeScript engine fails on with a 500 are not recorded. A device token registered in another store moves to the store that registers it.
