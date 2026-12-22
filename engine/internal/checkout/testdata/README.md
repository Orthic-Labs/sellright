Produced by the TypeScript engine, never by hand and never by Go. `scenarios.jsonl.gz`: `scripts/oracle/checkout.vec.ts`, seed 1, n 40 (the
named cases and 40 random shops). `races.json`: `scripts/oracle/checkout-races.vec.ts`, n 6. Set `ENGINE_CHECKOUT_CORPUS` to test a larger file,
plain or gzipped.

Copy both with `checkout-lib.ts` and `fuzz-lib.ts` beside a copy of `packages/api/src` in the sandbox and run with `NODE_ENV=test`,
`RATE_LIMIT_BACKEND=memory`, `DATABASE_URL` (runtime role) and `OWNER_DATABASE_URL` of a clone of the template, `FUZZ_SEED`, `FUZZ_N`, `FUZZ_OUT`
(`FUZZ_NAMED=0` leaves out the named cases), and the mail identity `checkouttest` uses: `STOREFRONT_URL=https://default.example.com`,
`SMTP_FROM=orders@default.example.com`, `ADMIN_SESSION_IDLE_HOURS=12`.

Compared: status, content type, cache policy, retry-after, request id, body bytes, stock announcements, and every row of every table with a
`store_id`. Made-up values (ids, tokens, times of the run) are replaced on both sides first. Not compared: the order of an order's lines and
of the items in a mail, which neither engine fixes, and the text of the points mail, whose renderer is not ported.
