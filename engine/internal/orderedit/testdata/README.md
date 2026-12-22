# Order-edit recordings

`edits.jsonl.gz` holds one scenario per line: every row of a store with one order in it, and what the TypeScript engine
answered and left behind when that order was edited at random. The requests are not stored: `newShop` and `player.play`
make them again from the seed and the scenario number, so a change to either needs a new recording.

- Orders come from the TypeScript checkout, paid through a fake Stripe or not, with coupons, a store credit, points,
  shipped units, and with their saved prices removed. A quarter are imported orders with retained source rows.
- New ids, digests and times are named, not compared. The hash of a preview made before anything was written is compared
  as it is.
- Lines that share a position on disk only, such as the item rows of a mail, are sorted before they are compared. The
  text of every mail is compared.

To compare against the running TypeScript engine, and to record:

    EDIT_TS=<directory with payments-server.vec.ts and settlement-lib.ts, next to a copy of packages/api/src>
    EDIT_SEED=4 EDIT_N=45 EDIT_RECORD=1 go test -run MatchesTypeScript ./internal/orderedit

That run has a third side on which both engines take turns on one database, so that each has to accept what the other
previewed, prepared and stored. `EDIT_TS` also makes the races run on both engines at once.
