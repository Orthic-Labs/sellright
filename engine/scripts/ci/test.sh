#!/usr/bin/env bash
# Engine tests with the race detector. Every package gets its own clone of the template database (template.sh), so none sees
# rows another left. PGHOST/PGPORT/PGUSER as for template.sh. PACKAGES_AT_ONCE (default 1) run side by side. Run from engine/.
#   test.sh <shard> <shards> [go test arguments] [packages]      shard counts from 1; default: every package
set -uo pipefail
SHARD=$1; SHARDS=$2; shift 2
TEMPLATE=${TEMPLATE:-sr_template_test}; HOST=127.0.0.1:${PGPORT:-5432}
packages=(); arguments=(); for a in "$@"; do [[ $a == ./* ]] && packages+=("$a") || arguments+=("$a"); done
[ ${#packages[@]} -gt 0 ] || packages=(./...)
drop() { psql -q -d postgres -c "DROP DATABASE IF EXISTS $DB WITH (FORCE)" 2>/dev/null; }
clone() {
  drop
  psql -q -v ON_ERROR_STOP=1 -d postgres -c "CREATE DATABASE $DB TEMPLATE $TEMPLATE OWNER sellright" -c "GRANT CONNECT ON DATABASE $DB TO sellright_app" \
    -c "ALTER ROLE sellright_app IN DATABASE $DB SET statement_timeout = '30s'" -c "ALTER ROLE sellright_app IN DATABASE $DB SET lock_timeout = '5s'"
}
one() ( # NUMBER PACKAGE: its own database; the output is printed in one piece
  DB=engine_${SHARD}_${$}_$1_test; trap drop EXIT
  clone || { echo "no database for $2"; exit 1; }
  export ENGINE_TEST_DATABASE_URL="postgres://sellright_app@$HOST/$DB" ENGINE_TEST_OWNER_DATABASE_URL="postgres://$PGUSER@$HOST/$DB"
  go test -race -count=1 "${arguments[@]}" "$2" > "$LOGS/$1" 2>&1; code=$?
  cat "$LOGS/$1"; exit $code
)
export CGO_ENABLED=1; : "${PGUSER:?}"; LOGS=$(mktemp -d); trap 'rm -rf "$LOGS"' EXIT
mapfile -t all < <(go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' "${packages[@]}")
[ ${#all[@]} -gt 0 ] || { echo "no packages with tests"; exit 1; }
failed=(); ran=0; declare -A running=()
finish() { local pid code=0; wait -n -p pid "${!running[@]}" || code=$?; [ $code = 0 ] || failed+=("${running[$pid]}"); unset "running[$pid]"; }
for i in "${!all[@]}"; do
  [ $((i % SHARDS)) = $((SHARD - 1)) ] || continue
  [ ${#running[@]} -lt "${PACKAGES_AT_ONCE:-1}" ] || finish
  ran=$((ran + 1)); one "$i" "${all[$i]}" & running[$!]=${all[$i]}
done
while [ ${#running[@]} -gt 0 ]; do finish; done
echo "shard $SHARD of $SHARDS: $ran packages, ${#failed[@]} failed"
[ ${#failed[@]} = 0 ] || { printf 'FAILED %s\n' "${failed[@]}"; exit 1; }
