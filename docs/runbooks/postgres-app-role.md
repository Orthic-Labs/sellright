# Postgres application-role hardening

Apply these settings as a Postgres operator. They are deliberately not a
migration: the database owner used by migrations may not own the runtime role,
and role policy belongs to deployment operations.

## Runtime identities

Set a distinct application name in each deployment:

```dotenv
# SellRight
PGAPPNAME=sellright-api

# RightSites production API
PGAPPNAME=rightsites-api
```

The API passes this value to Postgres as `application_name`, so activity and
slow-query views identify the correct service.

## Query observability

Run this once per Postgres cluster as an administrator, before making further
query or memory tuning decisions:

```sql
SHOW shared_preload_libraries;
ALTER SYSTEM SET shared_preload_libraries = 'pg_stat_statements';
ALTER SYSTEM SET log_min_duration_statement = '1000ms';
```

`ALTER SYSTEM SET shared_preload_libraries` replaces the whole list. If `SHOW`
returns other modules, preserve them in the comma-separated value alongside
`pg_stat_statements`. Restart Postgres after changing
`shared_preload_libraries`, then enable the extension in each application
database:

```sql
CREATE EXTENSION IF NOT EXISTS pg_stat_statements;
```

Verify after the restart, once per database:

```sql
SHOW log_min_duration_statement;
SELECT count(*) FROM pg_stat_statements;

SELECT query, calls, total_exec_time, mean_exec_time, rows
FROM pg_stat_statements
ORDER BY total_exec_time DESC
LIMIT 20;
```

The first result must be `1s`; the count and top-query query must execute
without an extension/preload error. The cluster on port 5433 is shared, so do
not change `shared_buffers`, `work_mem`, or `effective_cache_size` without
measuring this data first.

## Role settings

> Production on the Hetzner host (2026-10-21): the runtime role is per brand — `rs_app` (rightsites), `rh_app`
> (rh_sellright), `dd_app` (dd_sellright) — and `sellright_app` is retired (NOLOGIN). Read `sellright_app` below as
> "the brand's runtime role"; `~/sites/ops/db-roles/brand-role.sh` applies these settings per brand.


Run as a Postgres administrator for each database used by the application. The
15-second idle-in-transaction timeout is safe only after the external-I/O
transaction-boundary regression test is present and green.

```sql
ALTER ROLE sellright_app IN DATABASE rightsites
  SET statement_timeout = '30s';
ALTER ROLE sellright_app IN DATABASE rightsites
  SET idle_in_transaction_session_timeout = '15s';
ALTER ROLE sellright_app IN DATABASE rightsites
  SET lock_timeout = '5s';

ALTER ROLE sellright_app IN DATABASE sellright_dev
  SET statement_timeout = '30s';
ALTER ROLE sellright_app IN DATABASE sellright_dev
  SET idle_in_transaction_session_timeout = '15s';
ALTER ROLE sellright_app IN DATABASE sellright_dev
  SET lock_timeout = '5s';
```

If a separate test database is provisioned, repeat the same `IN DATABASE`
statements for it. New sessions are required before the settings take effect.

The compose stack applies the same three settings to `sellright_app` in its `db-init` step (#358 / #360). The API
sets its own session limits per connection pool, so each limit bounds only the workload it is meant for:

| Pool | Env | Session settings |
|---|---|---|
| requests | `PGPOOL_MAX` (10) | role defaults above |
| jobs (every background pass) | `PGJOBS_POOL_MAX` (8; **2 on a process with `JOBS_ENABLED` not `1`** unless `PGJOBS_POOL_MAX` is set explicitly) | `statement_timeout = 120s` (a job may scan a whole store); client-side query ceiling 125 s |
| locks (scheduler lease, readiness probe) | `PGLOCKS_POOL_MAX` (4) | role defaults above; client-side query ceiling 3 s |
| advisory (payment/refund workflow locks) | `PGADVISORY_POOL_MAX` (1-16), default `min(4, ceil(PGPOOL_MAX/4))`; **at least 2 with `JOBS_ENABLED=1`**, whatever is set | `statement_timeout = 30s`, `lock_timeout = PGADVISORY_LOCK_WAIT_MS` (5 s) |

Every pool uses TCP keepalive with the first probe after 10 s idle, so a half-open connection (peer gone without a
FIN) is detected after the kernel's `tcp_keepalive_intvl × tcp_keepalive_probes` (Linux default 75 s × 9) instead of
the 2-hour default idle; queries already in flight on it are bounded sooner by the client-side ceilings above. A workflow that
still holds its advisory locks after `PGADVISORY_WORKFLOW_ALARM_MS` (120 s) is logged as an error;
its locks are never released early, because its gateway call may still be in flight.

The minimum of 2 (#515): the `gateway-events` job holds the lock of one event while it takes the order's payment or refund
lock, so with a single connection it would wait for itself and no event would ever finish. It is the only workflow that
holds two; a request holds one at most. `m` such passes at the same moment in one process need `m + 1` connections. Both
engines raise a smaller value by themselves.

## Connection budget (#360 N7)

One API process can open at most

    PGPOOL_MAX + PGJOBS_POOL_MAX + PGLOCKS_POOL_MAX + min(4, ceil(PGPOOL_MAX/4)) + 2 (tenant resolver) + 2 (webhook pass) + 1 (LISTEN)

which is **30 at `PGPOOL_MAX=10`** and **41 at `PGPOOL_MAX=20`** for a process that runs the scheduler (`JOBS_ENABLED=1`).
A request-only process (`JOBS_ENABLED` unset or `0`) does not run the scheduler, so its jobs pool is capped at 2 (it is
used only by stock-triggered manifest regeneration and the email waker, one pass at a time) unless `PGJOBS_POOL_MAX` is set
explicitly: **24 at `PGPOOL_MAX=10`** (DB-M4). `PGADVISORY_POOL_MAX` replaces the advisory term when set (DB-M5; it caps
concurrent in-flight gateway calls that hold a payment/refund lock, 3 at the default), but never below the minimum of 2
of a process with `JOBS_ENABLED=1`. At boot the API logs this maximum
(`db connection budget`) and warns when it exceeds `PG_CONNECTION_BUDGET`, the runtime role's connection limit, or
`max_connections` minus `superuser_reserved_connections`. The sum over every process sharing the cluster must stay
under `max_connections` with room for operations. On the Hetzner cluster (`max_connections = 100`) five processes draw
on it:

| Process | Runs scheduler | Typical `PGPOOL_MAX` | Ceiling |
|---|---|---|---|
| Damned API | no | 10 | 24 |
| Damned jobs | yes | 3 | 22 (3 + 8 + 4 + 2 + 2 + 2 + 1) |
| Rotten API | no | 10 | 24 |
| Rotten jobs | yes | 3 | 22 |
| RightSites runtime (composed) | per its env | per its env | up to 30 at the defaults; pool settings of the composed runtime were not measured |

The four brand processes sum to **92** (they were 102 before the request-only jobs pool was capped, over the limit of
100), leaving 8 for the RightSites runtime, the demo and operations. That is a ceiling: live use was 17 connections in
the 2026-11-09 audit. Set `PG_CONNECTION_BUDGET` in each process's env to its row above so a raised pool is flagged at
boot (`PG_CONNECTION_BUDGET_ENFORCE=1` refuses to start instead of warning). Record any change to a pool size here, and
re-add the table when a sixth process is introduced.

**Pool errors (DB-L5):** an idle client that errors (network blip, server kill) is logged as a structured `pg pool error`
line with the pool name and counted per pool (`poolErrorCounts()` in `db/client.ts`).

**Store transactions (DB-L4):** outside a job pass every `withStore` transaction has a 35 s client-side deadline, just past
the cluster's 30 s `statement_timeout`; a longer one is aborted and its connection discarded. A caller that legitimately
needs longer passes `{ timeoutMs }` (0 disables). Webhook delivery keeps its own deadline.

**Release note (#358):** Rotten's API env carries `PGPOOL_MAX=20` as the 2026-10-24 stopgap for the hourly job
crowding. When the release with #358 deploys, reset it to 10 (delete the line): jobs no longer draw from the
request pool.

## Scheduler leadership rollout (#360 N11)

Release 0112 moves job leadership from session advisory locks to `scheduler_lease` rows. The two protocols do not
see each other, except that a new runner refuses to claim a job while an old runner holds that job's advisory lock.
An old runner never sees leases, so:

1. Apply migration 0112 (additive) first.
2. Stop the old API process (with its scheduler) before starting the new one. `switch.sh` already replaces the
   brand's single pm2 process; never run two API processes of one brand with `JOBS_ENABLED=1` across the switch.
3. Rollback is the mirror image: stop the new process, then start the old one. Leave the table in place; leases
   expire on their own after 60 s.
4. Release check, per brand database, as the owner after migrating (the API also logs an error at boot when it
   fails): `SELECT bool_and(has_table_privilege('<brand>_app', 'scheduler_lease', p)) FROM unnest(ARRAY['SELECT','INSERT','UPDATE','DELETE']) AS p;`
   must be `t` for `rh_app`, `dd_app` and `rs_app` (a comma list in one has_table_privilege call means ANY of them). Grants come from the owner's default privileges, so migrate as the owner.

## Resolver role bootstrap (SR-01/SR-02 follow-up)

`resolve_store_for_gateway_event` (0053/0060) and `resolve_store_for_storekit_bundle`
(0066) are SECURITY DEFINER functions that MUST see across every tenant's rows
regardless of FORCE ROW LEVEL SECURITY — that's their entire purpose: a
webhook arrives before any `app.current_store` exists. They have always been
owned by the migration role (`sellright`), whose header comments say
"requires the migration role to be superuser/BYPASSRLS" — but `sellright` is
deliberately NOSUPERUSER/NOBYPASSRLS (same SR-01 reasoning as the runtime
role), so as owner these functions have been silently returning NULL for
every cross-tenant lookup. Do NOT fix this by granting BYPASSRLS to
`sellright` or to `sellright_app` — that would let ordinary migration or
runtime queries bypass FORCE RLS everywhere, not just inside these two
functions.

Run this once per Postgres cluster/database as a superuser. It is idempotent
— safe to re-run on every deploy alongside the `sellright_app` block above.

```sql
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_resolver') THEN
    CREATE ROLE sellright_resolver
      NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT BYPASSRLS;
  END IF;
END
$$;

-- Lets `sellright` (the migration role) both ALTER FUNCTION ... OWNER TO
-- sellright_resolver once, and CREATE OR REPLACE these two functions in every
-- future migration afterward, without ever being superuser or BYPASSRLS
-- itself — has_privs_of_role() treats a role as "owning" what a role it has
-- the privileges of owns. Requires Postgres 16+ for the WITH INHERIT clause;
-- on 15 and earlier use plain `GRANT sellright_resolver TO sellright;` (the
-- default is equivalent to INHERIT TRUE there).
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
```

Then apply `packages/api/drizzle/0069_resolver_role_ownership.sql` to move
ownership and grant the narrow SELECT privileges the two function bodies
need, run as `sellright`:

```bash
psql "$DATABASE_URL_MIGRATE" -v ON_ERROR_STOP=1 \
  -f packages/api/drizzle/0069_resolver_role_ownership.sql
```

On a **fresh** deployment (compose `up` from empty), `deploy/compose.yaml`'s
`db-init` already runs this bootstrap before the API's migrate step, so
0069 takes effect the first time it's ever applied — no extra step needed.

On an **already-migrated** deployment, 0069 has already run as its no-op
branch and Drizzle's migration ledger records it as applied — restarting the
API or re-running `db:migrate` will NOT re-execute it (Drizzle skips
already-applied migrations by hash, regardless of what the file's own logic
would now do differently). Run the `psql -f` command above by hand, once,
immediately after creating `sellright_resolver` and granting membership. This
is the only migration in this repo that requires a manual replay after an
environment-level bootstrap; note it in the deploy log for that environment.

Verify ownership and grants landed:

```sql
SELECT p.proname, r.rolname AS owner
FROM pg_proc p JOIN pg_roles r ON r.oid = p.proowner
WHERE p.proname IN ('resolve_store_for_gateway_event', 'resolve_store_for_storekit_bundle');
-- both rows must show owner = sellright_resolver

SELECT table_name, privilege_type
FROM information_schema.role_table_grants
WHERE grantee = 'sellright_resolver'
ORDER BY table_name;
-- exactly: gateway_event, payment, payment_attempt, storekit_app, subscription — all SELECT only
```

Then re-run the `tenant resolution seam (SR-01)` and `storekit-webhooks`
DB test suites (`payments/tenant-resolution.db.test.ts`,
`routes/storekit-webhooks.db.test.ts`, `routes/payment-webhooks.route.test.ts`,
`routes/gateway-payments.webhook.test.ts`) — they self-skip against a
non-`_test` database but exercise this exact seam under the nonowner role.

## Verify

Connect to each database as `sellright_app` in a fresh session:

```sql
SHOW statement_timeout;
SHOW idle_in_transaction_session_timeout;
SHOW lock_timeout;
SHOW application_name;
```

Expected timeout values are `30s`, `15s`, and `5s`. `application_name` must
match the deployment identity above.

After migration `0040_outbox_autovacuum`, verify the queue-table settings:

```sql
SELECT relname, reloptions
FROM pg_class
WHERE relname IN ('email_outbox', 'push_outbox')
ORDER BY relname;
```

Both rows must include `autovacuum_vacuum_scale_factor=0.02` and
`autovacuum_vacuum_threshold=50`.
