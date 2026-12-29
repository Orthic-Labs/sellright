#!/usr/bin/env bash
# Makes the database every engine test is cloned from: the schema, one store with its owner, and a small catalog. Synthetic
# identities only. PGHOST/PGPORT/PGUSER must name a superuser of a disposable PostgreSQL 17, over TCP on this machine or (PGHOST a
# directory) its socket; the name must end in _test.
#   template.sh <engine binary> [database]
set -euo pipefail
ENGINE=$(realpath "$1"); DB=${2:-sr_template_test}; HERE=$(cd "$(dirname "$0")" && pwd)
[[ $DB =~ ^[a-z0-9_]+_test$ ]] || { echo "refusing a database name that does not end in _test"; exit 2; }
psql -X -q -v ON_ERROR_STOP=1 -d postgres <<SQL
SET client_min_messages = warning;
DO \$\$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright') THEN CREATE ROLE sellright LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS; END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_app') THEN CREATE ROLE sellright_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS; END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_resolver') THEN CREATE ROLE sellright_resolver NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT BYPASSRLS; END IF;
  IF EXISTS (SELECT FROM pg_database WHERE datname = '$DB') THEN ALTER DATABASE $DB WITH IS_TEMPLATE false; END IF;
END \$\$;
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
DROP DATABASE IF EXISTS $DB;
CREATE DATABASE $DB OWNER sellright TEMPLATE template0 ENCODING 'UTF8' LOCALE 'C.UTF-8';
SQL
psql -X -q -v ON_ERROR_STOP=1 -U sellright -d "$DB" <<SQL
GRANT CONNECT ON DATABASE $DB TO sellright_app;
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;
SQL
if [[ ${PGHOST:-} == /* ]]; then url="postgres://sellright@localhost/$DB?host=$PGHOST&port=${PGPORT:-5432}"; else url="postgres://sellright@127.0.0.1:${PGPORT:-5432}/$DB"; fi
export NODE_ENV=test DATABASE_URL="$url"
"$ENGINE" migrate | tail -1
BOOTSTRAP_STORE_SLUG=phase0-shop BOOTSTRAP_STORE_NAME='Phase0 Synthetic Shop' BOOTSTRAP_STORE_CURRENCY=USD BOOTSTRAP_STORE_URL=http://localhost:4300 \
  BOOTSTRAP_STORE_HOSTNAMES=phase0-shop.localhost ADMIN_EMAIL=admin@phase0.invalid ADMIN_PASSWORD="$(head -c 24 /dev/urandom | base64 | tr -d '/+=')" "$ENGINE" bootstrap | tail -1
shop=$(psql -X -At -d "$DB" -c "SELECT id FROM store WHERE slug = 'phase0-shop'")
PGOPTIONS="-c app.current_store=$shop" psql -X -q -v ON_ERROR_STOP=1 -U sellright -d "$DB" -f "$HERE/seed-catalog.sql"
psql -X -q -d postgres -c "ALTER DATABASE $DB WITH IS_TEMPLATE true ALLOW_CONNECTIONS false"
echo "template $DB ready"
