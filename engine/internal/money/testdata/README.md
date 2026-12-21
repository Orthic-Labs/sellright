`corpus.jsonl` is produced by the TypeScript pricing functions, never by hand and never by Go. Each line is one random
input with the exact result or error of `calculatePromotionStack`, `calculateOrderTotals`, `evaluatePromotionConditions`
or `resolveTaxRate`. The checked-in file is a small sample; set `ENGINE_MONEY_CORPUS` to test a larger one.
