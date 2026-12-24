#!/usr/bin/env bash
# The only place scripts/perf talks to PostgreSQL. It reaches the disposable sandbox cluster on 127.0.0.1:55432 and nothing
# else, and only databases named perf_*_test.
#   db.sh create|drop|seed|reset|dump|sample|autoexplain|app|pids|q|durability-on|durability-off|settings <database> ...
set -euo pipefail
export PGHOST=127.0.0.1 PGPORT=55432 PGUSER=phase0
unset PGDATABASE PGPASSWORD PGSERVICE PGOPTIONS PGHOSTADDR
HERE=$(cd "$(dirname "$0")" && pwd)
cmd=$1; DB=${2:-}
[[ $DB =~ ^perf_[a-z0-9_]+_test$ ]] || { echo "refusing database name '$DB' (want perf_*_test)" >&2; exit 2; }
P() { psql -X -q -v ON_ERROR_STOP=1 "$@"; }
case $cmd in
  create)
    P -d postgres -c "CREATE DATABASE $DB TEMPLATE sr_template_test OWNER sellright" \
      -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" >/dev/null
    # the three role settings the installer makes (internal/dbroles), for this database only
    P -d postgres -c "ALTER ROLE sellright_app IN DATABASE $DB SET statement_timeout = '30s'" \
      -c "ALTER ROLE sellright_app IN DATABASE $DB SET lock_timeout = '5s'" \
      -c "ALTER ROLE sellright_app IN DATABASE $DB SET idle_in_transaction_session_timeout = '15s'"
    P -d "$DB" -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" ;;
  drop) P -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" ;;
  seed) P -d "$DB" -v products="$3" -v per="$4" -v customers="$5" -v orders="$6" -At -F ' ' -f "$HERE/seed.sql" ;;
  reset) P -d "$DB" -At -c "SELECT pg_stat_statements_reset(0, (SELECT oid FROM pg_database WHERE datname = current_database()), 0)" >/dev/null ;;
  dump) # statements of the runtime role in this database since the last reset
    P -d "$DB" -At <<'SQL'
WITH s AS (SELECT * FROM pg_stat_statements WHERE dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND userid = (SELECT oid FROM pg_roles WHERE rolname = 'sellright_app'))
SELECT json_build_object(
  'total', (SELECT json_build_object('calls', coalesce(sum(calls), 0), 'ms', round(coalesce(sum(total_exec_time), 0)::numeric, 1), 'rows', coalesce(sum(rows), 0),
    'hit', coalesce(sum(shared_blks_hit), 0), 'read', coalesce(sum(shared_blks_read), 0), 'temp', coalesce(sum(temp_blks_read + temp_blks_written), 0),
    'walBytes', coalesce(sum(wal_bytes), 0)) FROM s),
  'top', (SELECT coalesce(json_agg(t), '[]') FROM (SELECT calls, round(total_exec_time::numeric, 1) AS ms, round(mean_exec_time::numeric, 3) AS mean_ms,
    round(max_exec_time::numeric, 1) AS max_ms, rows, shared_blks_hit AS hit, shared_blks_read AS read, temp_blks_read + temp_blks_written AS temp,
    left(regexp_replace(query, '\s+', ' ', 'g'), 220) AS query FROM s ORDER BY total_exec_time DESC LIMIT 8) t))
SQL
    ;;
  sample) # one line per backend of this database every 200 ms, until killed; the sampler itself is left out
    exec psql -X -q -v ON_ERROR_STOP=1 -d "$DB" -At -F '|' <<'SQL' # exec: the caller's child is psql itself
SELECT extract(epoch from clock_timestamp())::numeric(17,3), pid, usename, application_name, state, coalesce(wait_event_type, ''), coalesce(wait_event, ''),
  coalesce(extract(epoch from clock_timestamp() - xact_start)::numeric(10,3), 0), cardinality(pg_blocking_pids(pid)),
  left(regexp_replace(query, '\s+', ' ', 'g'), 100),
  (SELECT count(*) FROM email_outbox WHERE status IN ('pending', 'processing')),
  (SELECT coalesce(extract(epoch from now() - min(created_at))::int, 0) FROM email_outbox WHERE status IN ('pending', 'processing'))
FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() \watch 0.2
SQL
    ;;
  autoexplain) # plans, with buffers, of every statement over $3 ms run by sessions opened from now on; to the server log
    P -d postgres -c "ALTER DATABASE $DB SET session_preload_libraries = 'auto_explain'" \
      -c "ALTER DATABASE $DB SET auto_explain.log_min_duration = $3" -c "ALTER DATABASE $DB SET auto_explain.log_analyze = on" \
      -c "ALTER DATABASE $DB SET auto_explain.log_buffers = on" -c "ALTER DATABASE $DB SET auto_explain.log_timing = off" ;;
  app) P -U sellright_app -d "$DB" -At -f "$3" ;; # a script as the runtime role, so row-level security plans as it does live
  pids) P -d postgres -At -c "SELECT pid FROM pg_stat_activity WHERE datname = '$DB'" ;;
  q) P -d "$DB" -At -c "$3" ;;
  settings)
    P -d postgres -At -F '=' -c "SELECT name, current_setting(name) FROM pg_settings WHERE name IN ('server_version','shared_buffers','work_mem','effective_cache_size',
      'max_connections','superuser_reserved_connections','fsync','synchronous_commit','full_page_writes','random_page_cost','jit','max_parallel_workers_per_gather','max_wal_size')
      ORDER BY name" ;;
  durability-on) # prints the names it changed; durability-off takes exactly those back
    for s in fsync synchronous_commit full_page_writes; do
      if [ "$(P -d postgres -At -c "SHOW $s")" = off ]; then P -d postgres -c "ALTER SYSTEM SET $s = on"; echo "$s"; fi
    done
    P -d postgres -At -c "SELECT pg_reload_conf()" >/dev/null ;;
  durability-off)
    shift 2; for s in "$@"; do P -d postgres -c "ALTER SYSTEM RESET $s"; done
    P -d postgres -At -c "SELECT pg_reload_conf()" >/dev/null ;;
  *) sed -n '2,5p' "$0" >&2; exit 2 ;;
esac
