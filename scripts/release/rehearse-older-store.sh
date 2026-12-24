#!/usr/bin/env bash
# Rehearses taking over a store of the TypeScript engine: its schema as git history has it, made-up rows and files, then the
# Go migrations, a backup, and a restore on another installation. Order counts and totals, and every file, must stay the same.
#   rehearse-older-store.sh [REVISION]     default: 3a649bbd, 99 migrations. Needs the full git history.
# PGHOST/PGPORT/PGUSER name a superuser of a disposable PostgreSQL 17 on this machine that template.sh has prepared. The
# receipt goes to stdout.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd); rev=${1:-3a649bbd}; fixture=$root/engine/internal/host/testdata/older-store
case "${PGHOST:?}" in 127.0.0.1|localhost|/*) ;; *) echo "refusing a server that is not on this machine" >&2; exit 2 ;; esac
[ "${PGPORT:?}" != 5432 ] || [ -n "${CI:-}" ] || { echo "refusing the default port outside CI" >&2; exit 2; }
db=older_$$_store_test work=$(mktemp -d)
sql() { psql -X -q -At -v ON_ERROR_STOP=1 -d "$db" "$@" </dev/null; }
trap 'psql -q -d postgres -c "DROP DATABASE IF EXISTS $db WITH (FORCE)" 2>/dev/null; rm -rf "$work"' EXIT
export PGOPTIONS='-c client_min_messages=warning'

psql -q -v ON_ERROR_STOP=1 -d postgres -c "CREATE DATABASE $db OWNER sellright TEMPLATE template0 ENCODING 'UTF8' LOCALE 'C.UTF-8'" -c "GRANT CONNECT ON DATABASE $db TO sellright_app"
sql -U sellright -c 'GRANT USAGE ON SCHEMA public TO sellright_app' \
  -c 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app' \
  -c 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app' \
  -c 'ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app' \
  -c 'CREATE SCHEMA drizzle' -c 'CREATE TABLE drizzle.__drizzle_migrations (id SERIAL PRIMARY KEY, hash text NOT NULL, created_at bigint)'
git -C "$root" show "$rev:packages/api/drizzle/meta/_journal.json" > "$work/journal.json"
jq -r '.entries[] | "\(.tag) \(.when)"' "$work/journal.json" > "$work/list"
while read -r tag when; do
  git -C "$root" show "$rev:packages/api/drizzle/$tag.sql" > "$work/$tag.sql"
  sql -1 -U sellright -f "$work/$tag.sql" >/dev/null
  sql -U sellright -c "INSERT INTO drizzle.__drizzle_migrations (hash, created_at) VALUES ('$(sha256sum "$work/$tag.sql" | cut -d' ' -f1)', $when)"
done < "$work/list"
old=$(sql -c 'SELECT count(*) FROM drizzle.__drizzle_migrations')
sql -U sellright -f "$fixture/rows.sql" >/dev/null
sql -f "$fixture/facts.sql" > "$work/facts"
mkdir -p "$work/data/assets" "$work/data/downloads"
sql -c "SELECT 'assets/' || path FROM asset UNION ALL SELECT 'downloads/' || path FROM download_artifact" > "$work/files"
while read -r name; do mkdir -p "$work/data/$(dirname "$name")"; head -c $((RANDOM + 1000)) /dev/urandom > "$work/data/$name"; done < "$work/files"

(cd "$root/engine" && go build -o "$work/engine" ./cmd/sellright-engine)
key=$(openssl rand -hex 32) owner=postgres://sellright@127.0.0.1:$PGPORT/$db
export NODE_ENV=test
DATABASE_URL=$owner "$work/engine" migrate | tail -1
DATABASE_URL=$owner SELLRIGHT_MASTER_KEY=$key "$work/engine" totp-secrets
new=$(sql -c 'SELECT count(*) FROM drizzle.__drizzle_migrations')
export OLDER_STORE_DATABASE=$db OLDER_STORE_DATA=$work/data OLDER_STORE_ENGINE=$work/engine OLDER_STORE_KEY=$key OLDER_STORE_FACTS=$work/facts
(cd "$root/engine" && PGHOST=127.0.0.1 scripts/ci/test.sh 1 1 -v -run '^TestOlderStoreRestores$' ./internal/host) > "$work/log" 2>&1 || { cat "$work/log"; exit 1; }
grep -q -- '--- PASS: TestOlderStoreRestores' "$work/log" || { cat "$work/log"; echo "the restore did not run" >&2; exit 1; }
sed -n '/^FACTS/,/^--- PASS/p' "$work/log" | grep -v '^{' # without the engine's request log
echo "REHEARSED: schema of $rev ($old migrations) to $new, backup, restore on another installation; engine $(git -C "$root" rev-parse --short HEAD)$(git -C "$root" diff --quiet HEAD -- engine || echo ' with local changes'), PostgreSQL $(sql -c 'SHOW server_version')"
