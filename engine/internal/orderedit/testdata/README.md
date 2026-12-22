# Order-edit recordings

`edits.jsonl.gz` holds one scenario per line: every row of a store with one order in it, and what the TypeScript engine
answered and left behind when that order was edited at random. The requests are not stored: `newShop` and `player.play`
make them again from the seed and the scenario number, so a change to either needs a new recording.

- Orders come from the TypeScript checkout, paid through a fake Stripe or not, with coupons, a store credit, points,
  shipped units, and with their saved prices removed. A quarter are imported orders with retained source rows.
- New ids, digests and times are named, not compared. The hash of a preview made before anything was written is compared
  as it is.
- Some edits are made stuck on purpose, as #513 left them, and an operator finishes them. The store is renamed after some
  edits, because the mail of an edit that takes effect later is branded as the store was when it was accepted.
- Lists that follow new ids are sorted before they are compared. Lines are compared in their order, also in the mails.

The file is the run of seed 4 with 45 scenarios, plus the scenarios of seed 3 (also 45) that queue an `order_balance_due`
mail, which seed 4 does not. Each line carries its own seed.

To compare against the running TypeScript engine, and to record:

    EDIT_TS=<directory with payments-server.vec.ts and settlement-lib.ts, next to a copy of packages/api/src>
    EDIT_SEED=4 EDIT_N=45 EDIT_RECORD=1 go test -run MatchesTypeScript ./internal/orderedit

That run has a third side on which both engines take turns on one database, so that each has to accept what the other
previewed, prepared and stored. `EDIT_TS` also makes the races run on both engines at once.
