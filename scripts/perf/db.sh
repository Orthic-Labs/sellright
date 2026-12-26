#!/usr/bin/env bash
# The only place scripts/perf talks to PostgreSQL. It makes a cluster of its own in a new directory and reaches it through the
# socket in that directory: no TCP port, no other server. Every command but init checks first that PERF_CLUSTER holds the
# marker init wrote and that the server behind its socket keeps its data there.
#
#   PERF_CLUSTER=$(db.sh init)                   new directory, initdb, server start
#   db.sh check                                  only the check
#   db.sh stop                                   stop that data directory, delete that directory
#   db.sh template <engine binary>               sr_template_test, and the role settings the installer makes
#   db.sh url <role> <database>                  the connection address, for the engine
#   db.sh create|drop|seed|reset|dump|sample|app|pids|q <database> ...
#   db.sh autoexplain <ms> | settings
set -euo pipefail
PG_BIN=${PG_BIN:-/usr/lib/postgresql/17/bin}
HERE=$(cd "$(dirname "$0")" && pwd)
MARKER=.sellright-perf-cluster
ADMIN=perfadmin
unset PGDATABASE PGPASSWORD PGSERVICE PGSERVICEFILE PGOPTIONS PGHOSTADDR PGHOST PGPORT PGUSER PGDATA
export PSQLRC=/dev/null # a psqlrc can \connect elsewhere
refuse() { echo "db.sh: refusing: $*" >&2; exit 3; }
P() { psql -X -q -v ON_ERROR_STOP=1 "$@"; }

if [ "${1:-}" = init ]; then
  dir=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/srperf.XXXXXXXX")" && pwd -P)
  trap 'rm -rf -- "$dir"' EXIT
  [[ $dir =~ ^[A-Za-z0-9/._-]+$ && ${#dir} -le 85 ]] || refuse "'$dir' cannot hold a socket; set TMPDIR to a short plain path"
  printf 'sellright-perf %s\n' "$dir" > "$dir/$MARKER"
  mkdir -m 700 "$dir/sock"
  "$PG_BIN/initdb" -D "$dir/data" -U "$ADMIN" --auth=trust --encoding=UTF8 --locale=C.UTF-8 --no-instructions > "$dir/initdb.log"
  cat >> "$dir/data/postgresql.conf" <<CONF

listen_addresses = ''
port = 5432
unix_socket_directories = '$dir/sock'
unix_socket_permissions = 0700
# as pg_createcluster leaves a new cluster, which is what the installer gives a store server
max_connections = 100
shared_buffers = 128MB
dynamic_shared_memory_type = posix
max_wal_size = 1GB
min_wal_size = 80MB
# not on a store server: the statement statistics these scripts read
shared_preload_libraries = 'pg_stat_statements'
include_if_exists = 'perf-explain.conf'
CONF
  "$PG_BIN/pg_ctl" -D "$dir/data" -l "$dir/server.log" -w start > /dev/null
  trap - EXIT
  echo "$dir"
  exit 0
fi

# the directory, before anything is asked of a server
dir=${PERF_CLUSTER:-}
[ -n "$dir" ] && [ -d "$dir" ] || refuse "PERF_CLUSTER names no directory (db.sh init makes one)"
dir=$(cd "$dir" && pwd -P)
[ -f "$dir/$MARKER" ] && [ ! -L "$dir/$MARKER" ] || refuse "$dir has no marker of these scripts"
[ "$(cat "$dir/$MARKER")" = "sellright-perf $dir" ] || refuse "the marker in $dir was written for another directory"

# neither may lead outside the directory
for sub in data sock; do [ -d "$dir/$sub" ] && [ ! -L "$dir/$sub" ] || refuse "$dir/$sub is not a directory of this cluster"; done

export PGHOST=$dir/sock PGPORT=5432 PGUSER=$ADMIN
check_served() {
  served=$(P -d postgres -At -c 'SHOW data_directory') || refuse "no server answers on the socket in $dir"
  [ "$served" = "$dir/data" ] || refuse "the server on the socket has data_directory $served, not $dir/data"
}

# A running server is stopped only if postmaster.pid names a process working in this data directory, with its socket here,
# and the server behind that socket keeps its data here. A dead one is told by postmaster.pid alone.
if [ "${1:-}" = stop ]; then
  pidfile=$dir/data/postmaster.pid
  [ ! -L "$pidfile" ] || refuse "$pidfile is a symbolic link"
  if [ -e "$pidfile" ]; then
    mapfile -t pm < "$pidfile"
    [[ ${pm[0]:-} =~ ^[1-9][0-9]*$ ]] && [ "${pm[1]:-}" = "$dir/data" ] || refuse "$pidfile was not written for $dir/data"
    if kill -0 "${pm[0]}" 2> /dev/null || [ -e "/proc/${pm[0]}" ]; then
      [ "$(readlink "/proc/${pm[0]}/cwd")" = "$dir/data" ] || refuse "process ${pm[0]} of postmaster.pid does not work in $dir/data"
      [ "${pm[4]:-}" = "$dir/sock" ] || refuse "the server's socket directory is '${pm[4]:-}', not $dir/sock"
      check_served
      "$PG_BIN/pg_ctl" -D "$dir/data" -m fast -w stop > /dev/null
    fi
  elif [ -e "$dir/sock/.s.PGSQL.5432" ] || [ -L "$dir/sock/.s.PGSQL.5432" ]; then
    refuse "there is a socket in $dir/sock but no postmaster.pid"
  fi
  rm -rf -- "$dir"
  exit 0
fi

check_served

cmd=${1:-}
case $cmd in
  check) exit 0 ;;
  template)
    "$HERE/../../engine/scripts/ci/template.sh" "$2" sr_template_test >&2
    # the role settings the installer makes (engine/internal/dbroles)
    P -d postgres -c "ALTER ROLE sellright_app SET statement_timeout = '30s'" -c "ALTER ROLE sellright_app SET lock_timeout = '5s'" \
      -c "ALTER ROLE sellright_app SET idle_in_transaction_session_timeout = '15s'"
    exit 0 ;;
  autoexplain) # plans, with buffers, of every statement over $2 ms run by sessions opened from now on; to the server log
    printf '%s\n' "session_preload_libraries = 'auto_explain'" "auto_explain.log_min_duration = $((${2}))" "auto_explain.log_analyze = on" \
      "auto_explain.log_buffers = on" "auto_explain.log_timing = off" > "$dir/data/perf-explain.conf"
    P -d postgres -At -c "SELECT pg_reload_conf()" > /dev/null
    exit 0 ;;
  settings)
    P -d postgres -At -F '=' -c "SELECT name, current_setting(name) FROM pg_settings WHERE name IN ('server_version','shared_buffers','work_mem','effective_cache_size',
      'max_connections','listen_addresses','fsync','synchronous_commit','full_page_writes','random_page_cost','jit','max_parallel_workers_per_gather','max_wal_size')
      ORDER BY name"
    exit 0 ;;
esac

# url takes a role first; every other command takes the database
if [ "$cmd" = url ]; then role=${2:-}; DB=${3:-}; else DB=${2:-}; fi
[[ $DB =~ ^perf_[a-z0-9_]+_test$ ]] || refuse "database name '$DB' (want perf_*_test)"
case $cmd in
  url)
    [[ $role =~ ^(sellright|sellright_app)$ ]] || refuse "role '$role'"
    echo "postgres://$role@localhost/$DB?host=$dir/sock&port=5432" ;;
  create) # create <database> [database to copy]
    from=${3:-sr_template_test}
    [[ $from =~ ^(sr_template_test|perf_[a-z0-9_]+_test)$ ]] || refuse "source database '$from'"
    P -d postgres -c "CREATE DATABASE $DB TEMPLATE $from OWNER sellright"
    P -d "$DB" -c "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" ;;
  drop) P -d postgres -c "DROP DATABASE IF EXISTS $DB" ;; # never forced: a database in use stays
  seed) P -d "$DB" -v products="$3" -v per="$4" -v customers="$5" -v orders="$6" -v worst="${7:-0}" -At -F ' ' -f "$HERE/seed.sql" ;;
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
  app) P -U sellright_app -d "$DB" -At -f "$3" ;; # a script as the runtime role, so row-level security plans as it does live
  pids) P -d postgres -At -c "SELECT pid FROM pg_stat_activity WHERE datname = '$DB'" ;;
  q) P -d "$DB" -At -c "$3" ;;
  *) sed -n '2,12p' "$0" >&2; exit 2 ;;
esac
