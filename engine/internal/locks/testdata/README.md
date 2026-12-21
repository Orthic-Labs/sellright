Produced by the TypeScript engine, never by hand and never by Go. `plans.jsonl`: the `plan` rows of
`scripts/oracle/reservation-stock.vec.ts`, seed 1, n 120. `races.json`: `scripts/oracle/reservation-races.vec.ts`. Set
`ENGINE_LOCKS_CORPUS` to test a larger file. Run by copying it to the sandbox (see engine/README.md) with `FUZZ_SEED`, `FUZZ_N` and `FUZZ_OUT` set.
