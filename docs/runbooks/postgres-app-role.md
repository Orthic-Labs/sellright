# Postgres application-role hardening

The installer and `sellright-engine container` set up the roles themselves (`engine/internal/dbroles`). Use this page when you prepare PostgreSQL by hand. Run these as a Postgres administrator.

## Roles

| Role | Use |
|---|---|
| `sellright` | schema owner; migrations. `NOSUPERUSER NOBYPASSRLS` |
| `sellright_app` | runtime. `NOSUPERUSER NOBYPASSRLS NOINHERIT` |
| `sellright_resolver` | owns two cross-store functions. `NOLOGIN BYPASSRLS` |

The engine refuses to serve as a superuser or `BYPASSRLS` role. In the SellRight database, as the administrator:

```sql
GRANT CONNECT ON DATABASE sellright TO sellright_app;
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;

ALTER ROLE sellright_app SET statement_timeout = '30s';
ALTER ROLE sellright_app SET lock_timeout = '5s';
ALTER ROLE sellright_app SET idle_in_transaction_session_timeout = '15s';
```

New sessions are needed before role settings apply.

## Resolver role

`resolve_store_for_gateway_event` and `resolve_store_for_storekit_bundle` are SECURITY DEFINER functions that must see every store, because a webhook arrives before any store is chosen. Without this role they return NULL. Do not give `BYPASSRLS` to `sellright` or `sellright_app` instead.

```sql
DO $$
BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_resolver') THEN
    CREATE ROLE sellright_resolver
      NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT BYPASSRLS;
  END IF;
END
$$;
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
```

`WITH INHERIT` needs PostgreSQL 16 or later. Create the role before the first `migrate`; migration `0069` then moves ownership. If `0069` already ran without the role, it will not run again, so replay it once as `sellright`:

```bash
psql "<owner connection>" -v ON_ERROR_STOP=1 \
  -f engine/internal/migrations/sql/0069_resolver_role_ownership.sql
```

Verify:

```sql
SELECT p.proname, r.rolname AS owner
FROM pg_proc p JOIN pg_roles r ON r.oid = p.proowner
WHERE p.proname IN ('resolve_store_for_gateway_event', 'resolve_store_for_storekit_bundle');
-- both rows must show owner = sellright_resolver
```

## Connection pools

Set `PGAPPNAME` per deployment (default `sellright-api`); the pools append `-jobs`, `-lease` and `-locks`, and the listener `-listen`.

| Pool | Size | Session settings |
|---|---|---|
| requests | `PGPOOL_MAX` (10) | role defaults; a store transaction has a 35 s deadline |
| jobs | `PGJOBS_POOL_MAX` (8; capped at 2 without `JOBS_ENABLED=1` unless set) | `statement_timeout = 120s` |
| locks (job leases, readiness) | `PGLOCKS_POOL_MAX` (4) | role defaults |
| advisory (payment and refund locks) | `PGADVISORY_POOL_MAX` (1 to 16; default `min(4, ceil(PGPOOL_MAX/4))`; at least 2 with `JOBS_ENABLED=1`) | `statement_timeout = 30s`, `lock_timeout = PGADVISORY_LOCK_WAIT_MS` (5 s) |

The minimum of 2 exists because the `gateway-events` job holds an event's lock while it takes the order's lock.

## Connection budget

One process opens at most the four pool sizes plus 1 listener: 26 with jobs and 20 without, at `PGPOOL_MAX=10` and the other defaults. The sum over all processes must stay under `max_connections` with room for operations. The engine logs `db connection budget` at start and warns when the total exceeds `PG_CONNECTION_BUDGET`, the role's connection limit, or `max_connections` minus the reserved connections. `PG_CONNECTION_BUDGET_ENFORCE=1` refuses to start instead, and needs `PG_CONNECTION_BUDGET`.

Job leadership uses rows in `scheduler_lease`, so the runtime role needs `SELECT, INSERT, UPDATE, DELETE` there. The default privileges above give them when the owner runs `migrate`.

## Query observability

```sql
SHOW shared_preload_libraries;
ALTER SYSTEM SET shared_preload_libraries = 'pg_stat_statements';
ALTER SYSTEM SET log_min_duration_statement = '1000ms';
```

`ALTER SYSTEM SET shared_preload_libraries` replaces the whole list, so keep any modules `SHOW` returned. Restart Postgres, then run `CREATE EXTENSION IF NOT EXISTS pg_stat_statements;` in the database.

## Verify

As `sellright_app` in a fresh session, `SHOW statement_timeout;`, `SHOW idle_in_transaction_session_timeout;` and `SHOW lock_timeout;` give `30s`, `15s` and `5s`.

```sql
SELECT relname, reloptions FROM pg_class
WHERE relname IN ('email_outbox', 'push_outbox') ORDER BY relname;
```

Both rows include `autovacuum_vacuum_scale_factor=0.02` and `autovacuum_vacuum_threshold=50`.
