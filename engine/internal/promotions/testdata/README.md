Produced by the TypeScript engine, never by hand and never by Go. `scenarios.jsonl.gz`: `scripts/oracle/promotions.vec.ts`,
seed 1, n 150. Set
`ENGINE_PROMOTIONS_CORPUS` to test a larger file, plain or gzipped. Run by copying it with `cart-lib.ts` and `fuzz-lib.ts` to the
sandbox (see engine/README.md) with `FUZZ_SEED`, `FUZZ_N` and `FUZZ_OUT` set; the generator needs a fresh clone of the template
database and the owner role `phase0`, because row ids are made predictable for the comparison.
