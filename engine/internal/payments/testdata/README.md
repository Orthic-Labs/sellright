# Recorded runs

`payments.jsonl.gz` here, and the file of the same name as its package in `refunds/testdata`, `webhooks/testdata`,
`disputes/testdata` and `sezzle/testdata`, hold one normalised transcript per scenario of `internal/payments/paytest`: every HTTP answer, every
row of every store table, every provider call, and what those calls did. They were made by the TypeScript engine's real
`createApp` (`scripts/oracle/payments-server.vec.ts`) against the fake Stripe, NMI and Sezzle in `paytest`. All keys are
synthetic. There is no random input, so there is no seed.

`vectors.json` holds the phase 0 digests captured from the TypeScript engine.

`PAY_TS=<directory with payments-server.vec.ts and settlement-lib.ts beside a copy of packages/api/src>` runs both
engines side by side, and two more arms that alternate them on one database, request by request. `PAY_RECORD=1` also
writes the file, and only when nothing differs. `PAY_ONLY=<text>|<text>` selects scenarios by name.

A new scenario goes at the end of its list: scenario numbers name the rows, so inserting one means recording all
files again. The Sezzle stories have numbers of their own (`firstSezzle`), so they and the others do not disturb each other.
