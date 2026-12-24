# Backend baseline: Go engine and PostgreSQL, 2026-12-24

Revision `4ff45df9`, synthetic data, loopback only. No product code was changed; the proposals below are not applied.

## Summary

- At 20,000 orders and the rates below, every journey finished without errors. The requests pool filled (10 of 10) only in the two mixed windows.
- In the quiet mix, admin order views took most SQL time (15.1 s of 27.5 s, from 72 of 1,266 requests). Catalog listing and its count took 10.0 s.
- One query shape, `exists (...)` in a select list, makes PostgreSQL hash a whole child table to return one page. Rewriting it was 7 to 32 times faster for the shop and collection lists, 2 to 4 times for search and 30 to 240 times for the admin order list.
- The tracking-import order lookup scans every order in the store. It was 85 % of the SQL time of a 1,000-row import.
- At 100,000 orders the admin order views take 0.2 to 2.2 s.

## Method and limits

| Item | Value |
|---|---|
| Host | 4 vCPU KVM guest (2 cores, 4 threads), 15.6 GiB, shared with other work |
| Engine | `sellright-engine worker` (API and jobs, one process), pinned to 1 CPU |
| PostgreSQL | 17.11, same host, **not pinned**, up to 2 parallel workers per gather |
| Settings | `shared_buffers` 256 MB, `max_connections` 300, `work_mem` 4 MB, `jit` on; `fsync`, `synchronous_commit`, `full_page_writes` on during the run |
| Priority | `nice 19`, idle I/O class |
| Fakes | payment provider answers in 150 ms, SMTP relay in 100 ms |
| Data, base | 1,000 products, 6,000 variants, 8,000 customers, 20,000 orders (80 MB) |
| Data, scale | 5,000 products, 30,000 variants, 30,000 customers, 100,000 orders (326 MB) |

Differences from a 1 vCPU / 2 GiB server:

- The database had its own CPUs. On the target, its CPU time competes with the engine's.
- The installer creates a stock cluster (128 MB `shared_buffers`, 100 connections).
- The data fitted in memory: zero blocks were read from disk, so disk latency is not measured. The PostgreSQL cache was warm.
- No TLS, proxy or storefront.

So treat latencies as optimistic for CPU contention, and compare them with each other rather than with production.

Load during the runs (UTC):

| Run | Time | Outside load |
|---|---|---|
| Journeys and EXPLAIN | 05:07 to 05:22 | 1-minute load 1.57 at 05:10 and 3.15 at 05:20 (includes this run). CPU pressure per window is in the tables. |
| Candidate queries, run A | about 05:23 to 05:28 | Load per case not recorded; 1-minute load 2.64 at 05:30. |
| Candidate queries, run B | 05:30 to 05:35 | **Scale figures were taken under outside load**: another session's headless Chrome was running from 05:32; 1-minute load up to 2.92. |

Reproduce from the repository root inside the sandbox shell (Go and Node on the path, cluster on `127.0.0.1:55432`):

```sh
(cd engine && go build -p 2 -o /tmp/sr-perf/engine-bin ./cmd/sellright-engine)
export PGDATA=...   # the data directory of that cluster
taskset -c 0-2 nice -n 19 node scripts/perf/run.mjs --engine /tmp/sr-perf/engine-bin --out /tmp/sr-perf/out
nice -n 19 node scripts/perf/candidates.mjs --out /tmp/sr-perf/out
```

## Journeys, one at a time (base data)

Fixed arrival rate. CPU, SQL time and blocks are per request (per completed order for the order row) and include the background jobs running in the window.

| Journey | Rate /s | n | p50 ms | p95 ms | Engine CPU ms | DB CPU ms | SQL ms | SQL calls | Buffers | CPU pressure % |
|---|---|---|---|---|---|---|---|---|---|---|
| Shop list | 10 | 150 | 11.2 | 38.7 | 1.2 | 12.9 | 12.2 | 5.6 | 2,249 | 7.1 |
| Collection | 8 | 96 | 9.1 | 24.6 | 1.1 | 8.2 | 8.2 | 6.2 | 1,126 | 6.4 |
| Product | 10 | 150 | 2.2 | 23.7 | 1.1 | 1.0 | 0.4 | 8.7 | 181 | 6.8 |
| Search | 5 | 60 | 27.3 | 70.2 | 1.7 | 23.8 | 24.6 | 11 | 1,221 | 6.9 |
| Search, in-stock facet | 5 | 60 | 9.1 | 15.7 | 1.8 | 7.2 | 7.3 | 23 | 1,291 | 6.5 |
| Live stock | 10 | 120 | 1.3 | 27.8 | 0.8 | 0.7 | 0.1 | 5.5 | 24 | 5.7 |
| Cart estimate | 3 | 42 | 3.6 | 9.2 | 1.8 (a) | 2.4 (a) | 0.6 (a) | 22 (a) | 126 (a) | 6.4 |
| Cart create | 3 | 42 | 3.5 | 6.6 | | | | | | |
| Cart quote read | 3 | 42 | 3.8 | 9.1 | | | | | | |
| Checkout | 1 | 40 | 8.3 | 17.7 | 19 (b) | 20 (b) | 5.4 (b) | 285 (b) | 1,008 (b) | 7.6 |
| Payment intent (fake, 150 ms) | 1 | 40 | 156 | 160 | | | | | | |
| Pay verify (fake, 150 ms) | 1 | 40 | 167 | 213 | | | | | | |
| Admin order list | 2 | 40 | 23.2 | 73.6 | 2.5 | 26 | 28.5 | 13 | 2,783 | 8.6 |
| Admin tab "to fulfil" | 1 | 32 | 77 | 163 | 4.1 | 80 | 79 | 36 | 5,890 | 6.5 |
| Admin tab counts | 1 | 32 | 99 | 356 | 2.8 | 98 | 131 | 15 | 5,722 | 15.2 |
| Admin order search | 1 | 32 | 176 | 445 | 4.1 | 158 | 194 | 36 | 65,270 | 11.2 |

(a) per request over the three cart steps. (b) per order over its three steps.

No errors in any window. No blocks read from disk, no temporary blocks, no blocked sessions (sampled at 5 Hz).

## Mix, and mix with import and email (60 s each)

About 21 requests per second. 1,266 and 1,268 requests, no errors. CPU pressure 25.7 % and 25.3 %.

| Journey | Quiet p50 / p95 ms | With 2 x 300-row imports and email p50 / p95 ms |
|---|---|---|
| Shop list | 21 / 152 | 24 / 153 |
| Collection | 23 / 295 | 23 / 172 |
| Product | 7 / 105 | 6 / 89 |
| Search | 67 / 365 | 67 / 318 |
| Live stock | 2 / 100 | 3 / 91 |
| Cart estimate | 18 / 196 | 17 / 104 |
| Checkout | 43 / 380 | 30 / 282 |
| Admin order list | 108 / 390 | 67 / 290 |
| Admin tab "to fulfil" | 272 / 670 | 212 / 671 |
| Admin tab counts | 298 / 813 | 285 / 581 |

- The import did not make the tails measurably worse than the quiet mix.
- The tails are not clean: the engine waited about 18 s for its CPU in each 60 s window, at `nice 19`, and every journey started at once.
- Database CPU was 14.6 s and 17.8 s against 2.6 s and 3.8 s for the engine.
- SQL time in the quiet mix, 27.5 s: listing and its count 10.0 s, admin tab counts 7.1 s, tab "to fulfil" 5.9 s, admin list 2.2 s. The admin rate here is high for a small store.

## Connections, pools, locks

- Idle: 1 API, 2 lease, 1 listener, 1 jobs connection; 821 statements a minute; engine 0.04 CPU-s and backends 0.07 CPU-s in 60 s.
- Peak: API 10 of 10, jobs 2 of 8, lease 2, locks 1, listener 1.
- Requests pool waiting: at most 9 (quiet mix, 3 of 227 samples) and 3 (mix with import, 1 of 227). None in single-journey windows.
- Waits seen: `IO:WalSync`, `LWLock:WALWrite`, one `LWLock:MultiXactGen`. No blocked sessions.
- Longest transaction: about 2 s in an import alone, 3.5 s in the mix with import (one chunk of up to 100 rows).

## Memory and cold start

| Measure | Value |
|---|---|
| Engine RSS, idle / peak | 81 MB / 83 MB (44 to 57 MB in most windows) |
| PostgreSQL shared memory (PSS), peak | 268 MB |
| This run's backends (PSS), idle / peak | 99 MB / 353 MB (15 backends) |
| Engine start to ready, 7 runs | 58 to 74 ms |
| First / second shop list after start | 14 to 27 ms / 8 to 11 ms |

PostgreSQL was not restarted, so its cold start is not measured.

## Imports and email

- Imports alone: 100 rows 1.1 s, 500 rows 6.8 s, 1,000 rows 11.4 s. All rows updated and all emails queued.
- The email job claims at most 50 messages per store per pass. In a 45 s window after the imports it sent 100 while up to 1,500 waited. Order traffic wakes extra passes (about 555 sent a minute in the mix).
- At the end of the run 981 messages were still pending, the oldest 170 s.

## Scale: 20,000 to 100,000 orders

30 sequential requests each, nothing else running from this test. p50 / p95 ms.

| Journey | Base | Scale |
|---|---|---|
| Shop list | 12 / 32 | 34 / 64 |
| Collection | 10 / 13 | 30 / 90 |
| Product | 1.5 / 2.9 | 1.7 / 5.5 |
| Search | 26 / 32 | 98 / 199 |
| Search, facet | 11 / 28 | 39 / 91 |
| Live stock | 0.9 / 2.1 | 1.1 / 2.4 |
| Cart estimate | 2.9 / 5.9 | 3.3 / 6.6 |
| Admin order list | 22 / 46 | 246 / 389 |
| Admin tab "to fulfil" | 81 / 143 | 407 / 803 |
| Admin tab counts | 96 / 189 | 1,451 / 2,167 |
| Admin order search | 166 / 503 | 949 / 1,439 |
| Import, 5 rows | 68 | 292 |

## Why (EXPLAIN ANALYZE BUFFERS, scale data)

- Listing (shop, collection, search): the `inStock` `exists` is planned as a hashed subplan. It reads all 30,002 variants and 30,002 stock rows to show 24 products (942 of 1,194 buffers for the shop list).
- Admin order list: the payment-status `exists` is hashed the same way, with sequential scans of `payment` (85,000 rows) for a 25-row page.
- Tab counts: sequential scans of orders, lines, payments and variants; 2 parallel workers; a 3.5 MB sort spills to disk in each. Each worker builds its own hashed subplans.
- Admin search: the page query walks all 100,000 orders with a customer lookup per row, and a second query scans them again to count.
- Import lookup: `WHERE upper(code) = $1` is a sequential scan of `order`. Under row-level security an index on `(store_id, upper(code))` is not used, because `upper()` is not leakproof. I created it and the buffer count did not change.
- By the same rule a trigram index would probably not serve the `ILIKE` searches. That was not tested.

## Proposed changes, ranked by measured effect

The order weighs the size of the measured gain and how much traffic it touches. Figures are median server execution time of one captured statement with its captured parameters, as the runtime role with row-level security, run A / run B. Each rewrite returned the same rows as the original. These are query measurements, not end-to-end ones.

### 1. Catalog listing: run the `inStock` check per row

Replace `exists (select 1 ... )` in the select list with `coalesce((select true ... limit 1), false)` (`engine/internal/catalog/catalog.go`, `list`).

| Query | Base ms, now to changed | Scale ms, now to changed | Scale buffers |
|---|---|---|---|
| Shop list | 6.9 / 5.7 to 0.73 / 0.72 | 21 / 31 to 0.71 / 0.98 | 1,194 to 396 |
| Collection | 12 / 6.0 to 1.4 / 0.89 | 24 / 36 to 2.1 / 2.4 | 3,598 to 2,800 |
| Search | 16 / 9.9 to 7.4 / 4.8 | 38 / 88 to 18 / 23 | 2,124 to 1,326 |

Verify: the plan shows a subplan run 24 times and no sequential scan of `stock`; listing results match on sold-out, unlimited and backorder products; rerun `run.mjs`. Stock stays uncached.

### 2. Tracking import: match the exact code first

Look up `code = $1` (uses the `order_store_code` unique index), and fall back to `upper(code) = $1` only when nothing matches (`engine/internal/fulfilment/import.go`, `row`).

| Scale | Now | Exact code |
|---|---|---|
| Base | 5.4 / 4.0 ms, 1,342 buffers | 0.01 ms, 5 buffers |
| Scale | 95 / 35 ms, 6,860 buffers | 0.02 ms, 6 buffers |

The fallback was not measured; a row that matches no order still scans. Imported orders may have mixed-case codes, so the fallback must stay. Verify: import tests with lower-case and unknown codes; rerun the 1,000-row import and compare the statement's mean in `pg_stat_statements` (5.2 ms now).

### 3. Admin order list: run the payment-status check per row

The same rewrite for the `exists` in the payment-status expression.

| Scale | Now to changed | Buffers |
|---|---|---|
| Base | 40 / 31 ms to 1.3 / 1.0 ms | 2,790 to 1,019 |
| Scale | 130 / 201 ms to 0.81 / 0.85 ms | 10,490 to 1,212 |

The expression is shared, so check every query that uses it. Verify: same rows for paid, partly refunded and refunded orders; rerun the admin journeys.

### 4. Admin order search: one pass for page and count, plus the rewrite in 3

Adding `count(*) over ()` to the page query removes the separate count.

| Scale | Page plus count now | Changed | Buffers |
|---|---|---|---|
| Base | 187 / 130 ms | 62 / 39 ms | 65,107 to 1,663 |
| Scale | 1,732 / 782 ms | 332 / 256 ms | 326,019 to 7,875 |

A page past the end returns no rows and so no total; it needs its own count. Run A's scale figures vary widely from run B's. Verify: totals match across first, last and past-the-end pages.

### 5. Admin tab counts: rewrite helps only at scale

| Variant | Base ms | Scale ms |
|---|---|---|
| Now | 76 / 75 | 875 / 1,311 |
| Per-row `exists` | 74 / 77 | 462 / 520 |
| No parallel workers | 76 / 75 | 556 / 555 |
| `work_mem` 16 MB | 76 / 75 | 1,788 / 1,310 |

Do the rewrite; do not raise `work_mem`. At base size it changes nothing, so a real fix there needs a different design (maintained counts, or counting less often). Neither was measured. The "to fulfil" tab had no reliable gain from any variant.

### 6. Email: drain until empty

Let a pass claim further batches until the queue is empty or its time budget is spent. The backlog is measured; the effect of the change is not. Verify: import 1,000 rows with no other traffic and time until `pending` is 0; SMTP rate limits must still hold.

### 7. Keep idle connections longer

A request on a new connection took 14 ms p50 (31 ms p95) for a product against 2.2 ms (4.5 ms) on a reused one; shop list 21 ms against 9.2 ms. Idle connections are closed after `PGPOOL_IDLE_TIMEOUT_MS` (10 s), at a check that runs each minute. A higher value is a setting only. Each held backend keeps memory, and how often shoppers hit this was not measured. Verify: compare `newBackends` and first-request latency after a quiet minute.

Not proposed: larger pools (waiting appeared only in the mix), more `work_mem`, or weaker durability.

## Pool ceilings and timeouts: code against documentation

| Where | Finding |
|---|---|
| `docs/runbooks/postgres-app-role.md` | Matches the code: 26 connections (20 without jobs), pool sizes and role timeouts. It does not mention `PGPOOL_IDLE_TIMEOUT_MS` (10 s) or `PGPOOL_CONNECTION_TIMEOUT_MS` (5 s). |
| `engine/internal/tenancy/db.go`, `JobScope` comment | **Wrong**: says job transactions are bounded by the pass deadline. `engine/internal/jobs/scheduler.go` only reports a long pass. The jobs pool's 120 s statement timeout still applies per statement. |
