# Backend baseline: Go engine and PostgreSQL, 2026-12-24

Revision `4ff45df9`, synthetic data, loopback only. That run changed no product code. Proposals 1 and 3 have been applied since and measured in a 1 vCPU / 2 GiB virtual machine ("Full requests in a 1 vCPU / 2 GiB VM"); the other proposals are not applied.

## Summary

- At 20,000 orders and the rates below, every journey finished without errors. The requests pool filled (10 of 10) only in the two mixed windows.
- In the quiet mix, admin order views took most SQL time (15.1 s of 27.5 s, from 72 of 1,266 requests). Catalog listing and its count took 10.0 s.
- One query shape, `exists (...)` in a select list, makes PostgreSQL hash a whole child table to return one page. **The figures of 7 to 240 times are execution times of one SQL statement on its own. They are not storefront or page speedups, and not request speedups.** What a whole request gains is far smaller: on 1 vCPU and 2 GiB, request p95 improved by at most 4.9 times, and in one case (the base shop list on its own) not at all.
- The tracking-import order lookup scans every order in the store. It was 85 % of the SQL time of a 1,000-row import.
- At 100,000 orders the admin order views take 0.2 to 2.2 s.

## Full requests in a 1 vCPU / 2 GiB VM

Proposals 1 and 3 only. KVM guest with exactly 1 vCPU and 2048 MiB (Debian 13 cloud image, kernel 6.12, PostgreSQL 17.12 from the installer's package source) on a GitHub `ubuntu-24.04` runner with 4 vCPUs.

| Item | Value |
|---|---|
| Inside the VM | engine (`worker`) and PostgreSQL, over the Unix socket, in a cluster made by `db.sh` |
| Outside the VM | load generator and provider stand-ins, pinned to host CPUs 2-3; QEMU pinned to 0-1 |
| Network | QEMU user-mode forwarding, plain HTTP |
| PostgreSQL settings | compared in the VM with the cluster the package makes (what the installer uses): they differ in paths, socket, `listen_addresses`, `ssl`, `log_line_prefix` and the added `pg_stat_statements` |
| Builds | one source; "before" has `catalog.go`, `status_sql.go` and `order_list.go` as they were |
| Order | before, after, before, after, each on a fresh copy of the same database |
| Load | fixed arrival rate; latency is counted from the time a request was due |
| Same answers | 25 fixed list, search and admin reads were identical in all four runs of each VM |

Arrivals per second, each journey alone: base shop list 8, collection 6, search 4, admin order list 2; scale 5, 4, 2.5, 1; deep pages offset 936 at 2 and offset 4968 at 1. Mix for 180 s (base) or 200 s (scale): shop list 3 or 2, collection 1, search 1, admin list 1 or 0.8, product 4 or 3, stock 5 or 3, cart 1 or 0.5, order 0.5 or 0.25. The admin tabs, tab counts and admin search are not in this mix.

Milliseconds, p50 / p95 / max, both runs of a build together. No request failed.

| Data | Load | Request | n per build | Before | After |
|---|---|---|---|---|---|
| base | alone | shop list | 400 | 8.0 / 22.8 / 29 | 4.1 / 23.0 / 35 |
| base | alone | collection | 400 | 7.8 / 9.2 / 19 | 3.5 / 5.1 / 7 |
| base | alone | search | 400 | 19.7 / 21.7 / 36 | 16.1 / 19.1 / 37 |
| base | alone | admin order list | 400 | 30.9 / 35.0 / 114 | 17.0 / 20.3 / 44 |
| base | mix | shop list | 1080 | 11.4 / 71.9 / 111 | 6.4 / 53.5 / 94 |
| base | mix | collection | 360 | 39.4 / 51.8 / 81 | 15.6 / 23.8 / 50 |
| base | mix | search | 360 | 70.1 / 87.8 / 123 | 51.5 / 68.2 / 96 |
| base | mix | admin order list | 360 | 69.2 / 102.7 / 141 | 53.6 / 71.0 / 109 |
| base | mix | product | 1440 | 2.3 / 20.8 / 60 | 2.1 / 17.8 / 60 |
| base | mix | stock | 1800 | 1.6 / 15.6 / 40 | 1.6 / 13.1 / 45 |
| base | mix | checkout | 180 | 51.8 / 76.3 / 108 | 41.1 / 62.9 / 102 |
| scale | alone | shop list | 320 | 36.0 / 60.5 / 74 | 8.1 / 38.1 / 126 |
| scale | alone | collection | 320 | 34.0 / 37.2 / 49 | 6.7 / 7.9 / 14 |
| scale | alone | search | 320 | 119.6 / 127.8 / 187 | 93.4 / 100.3 / 188 |
| scale | alone | admin order list | 320 | 260.9 / 276.3 / 289 | 138.1 / 143.2 / 173 |
| scale | mix | shop list | 800 | 109.3 / 225.6 / 268 | 25.0 / 65.9 / 121 |
| scale | mix | collection | 400 | 124.6 / 238.2 / 305 | 27.7 / 48.8 / 93 |
| scale | mix | search | 400 | 211.4 / 423.0 / 551 | 127.0 / 270.0 / 326 |
| scale | mix | admin order list | 320 | 284.9 / 491.3 / 624 | 143.9 / 232.9 / 268 |
| scale | mix | product | 1200 | 3.7 / 23.1 / 75 | 3.5 / 21.1 / 68 |
| scale | mix | stock | 1200 | 2.5 / 16.7 / 46 | 2.5 / 15.6 / 48 |
| scale | mix | checkout | 100 | 65.7 / 133.0 / 205 | 51.3 / 172.1 / 221 |
| scale | deep | shop list, offset 936 | 320 | 73.2 / 82.2 / 148 | 46.6 / 50.0 / 57 |
| scale | deep | shop list, offset 4968 | 320 | 219.3 / 230.2 / 426 | 210.3 / 220.8 / 388 |

| Resource | Base | Scale | Deep |
|---|---|---|---|
| Guest CPU busy, alone, before / after | 5-9 % / 3-7 % | 14-31 % / 3-25 % | 16-23 % / 10-22 % |
| Guest CPU busy, mix, before / after | 12 % / 9-10 % | 43-45 % / 26-27 % | not run |
| CPU steal, guest and host | at most 0.03 % | at most 0.02 % | at most 0.01 % |
| Smallest `MemAvailable` | 1,325 MiB | 1,247 MiB | 1,383 MiB |
| Swap | none configured, none used | the same | the same |
| Engine RSS | 47-62 MiB | 56-61 MiB | 59-84 MiB |
| Out-of-memory kills | 0 | 0 | 0 |

Runs: [base and scale](https://github.com/Orthic-Labs/sellright/actions/runs/51530993464), [deep pages](https://github.com/Orthic-Labs/sellright/actions/runs/51536265836).

Limits:

- The CPU was never near full (45 % at most), so this is latency under light to moderate load, not capacity.
- A shared runner and nested hardware: compare before with after, not with a particular server. The data fitted in memory, so disk latency is not measured.
- No TLS, proxy or storefront. These are API request times, not page load times.
- The base shop list p95 on its own did not move (22.8 to 23.0 ms). That load asks for a page up to offset 936 in 3 of 10 requests, which is the likely tail, but the offsets of single samples were not recorded.
- Scale mix checkout p95 looked worse after in that run (133 to 172 ms, 100 samples a build). It was measured again with four times the orders: the scale mix with 1 order a second, six 200 s runs in the order before, after, after, before, before, after, on two machines ([run](https://github.com/Orthic-Labs/sellright/actions/runs/51543254139)). Checkout p95, 600 samples a build on each: 117.9 to 94.4 ms and 112.3 to 84.9 ms, lower in every single run. The first figure was noise.
- The per-row check runs for every row an `offset` skips. One `EXPLAIN` of a simplified copy of the listing query at scale read more buffers after than before from offset 240 up (offset 4976: 82,213 against 51,846; offset 0: 396 against 1,155). The request times above at offsets 936 and 4968 were not worse.
- Still `exists` in a select list, and not measured here: the collection page (`collections.go`), the order export, and the shipment and backorder checks of the admin order list.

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

### Reproduce

The figures above were taken with an earlier version of the scripts, on a shared test cluster with the settings in the table. The scripts now make their own cluster with the settings of a new store server (128 MB `shared_buffers`, 100 connections, durability on), so a rerun does not give the same numbers.

`scripts/perf/db.sh` runs `initdb` in a new directory, listens on a socket inside it and on no TCP port, checks its marker and `SHOW data_directory` before every call, and stops and deletes that directory at the end. It needs the PostgreSQL 17 server programs (`PG_BIN`), Go and Node, and a user other than root. `scripts/perf/db.test.sh` proves the refusals.

```sh
(cd engine && go build -o /tmp/sr-perf/engine-bin ./cmd/sellright-engine)
scripts/perf/db.test.sh
taskset -c 0-2 node scripts/perf/run.mjs --engine /tmp/sr-perf/engine-bin --out /tmp/sr-perf/out
node scripts/perf/candidates.mjs --engine /tmp/sr-perf/engine-bin --out /tmp/sr-perf/out
```

`candidates.mjs` compares rewrites of the statements the engine under test sends, so on a build that already holds proposals 1 and 3 it cannot reproduce their "now" column.

The VM measurement needs `/dev/kvm`, `qemu-system-x86`, `qemu-utils` and `cloud-image-utils`, and two builds: the current source, and the same with `catalog.go`, `status_sql.go` and `order_list.go` from before the rewrite.

```sh
scripts/perf/vm/boot.sh /tmp/sr-vm <engine before> <engine after> 0,1
taskset -c 2,3 node scripts/perf/vm/measure.mjs --work /tmp/sr-vm --size base --out /tmp/sr-vm/results
kill "$(cat /tmp/sr-vm/qemu.pid)"   # before booting again for --size scale, deep or checkout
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

### 1. Catalog listing: run the `inStock` check per row (applied)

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

### 3. Admin order list: run the payment-status check per row (applied)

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
