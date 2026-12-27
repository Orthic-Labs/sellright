Produced by the TypeScript engine, never by hand and never by Go. One rule differs on purpose (#250): an e-mail address alone
does not tie a cart to the account that has it, so `customerId` and what follows from it were changed in the scenarios where one was sent. `scenarios.jsonl.gz`: `scripts/oracle/cart.vec.ts`,
seed 1, n 80. `input.jsonl.gz`: `scripts/oracle/cart-input.vec.ts`, seed 1, n 40. `races.json`: `scripts/oracle/cart-races.vec.ts`. Set
`ENGINE_CART_CORPUS` or `ENGINE_CART_INPUT_CORPUS` to test a larger file, plain or gzipped. Run by copying it with `cart-lib.ts` and `fuzz-lib.ts` to the
sandbox (see engine/README.md) with `FUZZ_SEED`, `FUZZ_N` and `FUZZ_OUT` set; the generator needs a fresh clone of the template
database and the owner role `phase0`, because row ids are made predictable for the comparison.
