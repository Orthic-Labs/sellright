#!/usr/bin/env bash
# Engine tests with the race detector. Every package gets its own clone of the template database (template.sh), so none sees
# rows another left. PGHOST/PGPORT/PGUSER as for template.sh. Run from engine/.
#   test.sh <shard> <shards> [go test arguments] [packages]      shard counts from 1; default: every package
set -uo pipefail
SHARD=$1; SHARDS=$2; shift 2
DB=engine_${SHARD}_$$_test; TEMPLATE=${TEMPLATE:-sr_template_test}; HOST=127.0.0.1:${PGPORT:-5432}
packages=(); arguments=(); for a in "$@"; do [[ $a == ./* ]] && packages+=("$a") || arguments+=("$a"); done
[ ${#packages[@]} -gt 0 ] || packages=(./...)
drop() { psql -q -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" 2>/dev/null; }
clone() {
  drop
  psql -q -v ON_ERROR_STOP=1 -d postgres -c "CREATE DATABASE $DB TEMPLATE $TEMPLATE OWNER sellright" -c "GRANT CONNECT ON DATABASE $DB TO sellright_app" \
    -c "ALTER ROLE sellright_app IN DATABASE $DB SET statement_timeout = '30s'" -c "ALTER ROLE sellright_app IN DATABASE $DB SET lock_timeout = '5s'"
}
trap drop EXIT
export CGO_ENABLED=1 ENGINE_TEST_DATABASE_URL="postgres://sellright_app@$HOST/$DB" ENGINE_TEST_OWNER_DATABASE_URL="postgres://${PGUSER:?}@$HOST/$DB"
mapfile -t all < <(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' "${packages[@]}")
[ ${#all[@]} -gt 0 ] || { echo "no packages with tests"; exit 1; }
failed=(); ran=0
for i in "${!all[@]}"; do
  [ $((i % SHARDS)) = $((SHARD - 1)) ] || continue
  clone || { echo "no database for ${all[$i]}"; exit 1; }
  ran=$((ran + 1)); go test -race -count=1 "${arguments[@]}" "${all[$i]}" || failed+=("${all[$i]}")
done
echo "shard $SHARD of $SHARDS: $ran packages, ${#failed[@]} failed"
[ ${#failed[@]} = 0 ] || { printf 'FAILED %s\n' "${failed[@]}"; exit 1; }
