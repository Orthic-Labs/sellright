Produced by the TypeScript engine, never by hand and never by Go. One value differs on purpose (#250): in `walk 2` the licence
of a refunded order is `revoked`; the TypeScript engine left it active. `scenarios.jsonl`: `scripts/oracle/settlement.vec.ts`, seed 1, n 8
(the named cases and 8 random ones). The order-edit activation and the credit redemption are scripted stand-ins on both sides, because
their ports live in other packages; everything else is the real engine. Set `ENGINE_SETTLEMENT_CORPUS` to test a larger file.

Copy `scripts/oracle/settlement-lib.ts`, `settlement.vec.ts` and `policy.vec.ts` beside a copy of `packages/api/src` in the sandbox and run
with `NODE_ENV=test`, `DATABASE_URL` (runtime role) and `OWNER_DATABASE_URL` of a clone of the template, `FUZZ_SEED`, `FUZZ_N`, `FUZZ_OUT`
(`FUZZ_NAMED=0` leaves out the named cases), and the mail identity `settletest.New` uses: `STOREFRONT_URL`, `SMTP_FROM`, `EMAIL_FROM_BY_APP`,
`EMAIL_NAME_BY_APP`, `STOREFRONT_URL_BY_APP`.
