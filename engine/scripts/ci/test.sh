#!/usr/bin/env bash
# Engine tests with the race detector. Every package gets its own clone of the template database (template.sh), so none sees
# rows another left. PGHOST/PGPORT/PGUSER as for template.sh. PACKAGES_AT_ONCE (default 1) run side by side. Run from engine/.
#   test.sh <shard> <shards> [go test arguments] [packages]      shard counts from 1; use 1 1 for every package
set -uo pipefail
# shellcheck source=shard.sh
source "$(dirname "$0")/shard.sh" || exit 1
shard_parameters "${1:-}" "${2:-}" "${PACKAGES_AT_ONCE:-1}" || exit 2
SHARD=$1; SHARDS=$2; shift 2
TEMPLATE=${TEMPLATE:-sr_template_test}; HOST=127.0.0.1:${PGPORT:-5432}
if [[ ! $TEMPLATE =~ ^[a-z0-9_]+_test$ || ! ${PGUSER:-} =~ ^[a-z_][a-z0-9_]*$ ||
      ! ${PGPORT:-5432} =~ ^[1-9][0-9]{0,4}$ || ${PGPORT:-5432} -gt 65535 ||
      ( ${PGHOST:-} != 127.0.0.1 && ${PGHOST:-} != localhost && ${PGHOST:-} != /* ) ]]; then
  echo "expected a local PostgreSQL test instance and a *_test template" >&2
  exit 2
fi
packages=(); arguments=(); for a in "$@"; do [[ $a == ./* ]] && packages+=("$a") || arguments+=("$a"); done
[ ${#packages[@]} -gt 0 ] || packages=(./...)
sql() { psql -X -q -v ON_ERROR_STOP=1 -d postgres "$@"; }
drop() {
  local body=$? cleanup=0
  trap - EXIT
  sql -c "DROP DATABASE $DB WITH (FORCE)" || { echo "cleanup failed for $DB" >&2; cleanup=1; }
  exit "$(final_status "$body" "$cleanup")"
}
clone() {
  # A name collision is a failure. Register cleanup only after creating our own clone.
  sql -c "CREATE DATABASE $DB TEMPLATE $TEMPLATE OWNER sellright" || return 1
  trap drop EXIT
  sql -c "GRANT CONNECT ON DATABASE $DB TO sellright_app" \
    -c "ALTER ROLE sellright_app IN DATABASE $DB SET statement_timeout = '30s'" -c "ALTER ROLE sellright_app IN DATABASE $DB SET lock_timeout = '5s'"
}
one() ( # NUMBER PACKAGE: its own database; the output is printed in one piece
  DB=engine_${SHARD}_${$}_$1_test
  clone || { echo "no database for $2"; exit 1; }
  export ENGINE_TEST_DATABASE_URL="postgres://sellright_app@$HOST/$DB" ENGINE_TEST_OWNER_DATABASE_URL="postgres://$PGUSER@$HOST/$DB"
  go test -race -count=1 "${arguments[@]}" "$2" > "$LOGS/$1" 2>&1; code=$?
  cat "$LOGS/$1" || exit 1; exit "$code"
)
export CGO_ENABLED=1
LOGS=$(mktemp -d) || exit 1
trap 'rm -rf -- "$LOGS" || exit 1' EXIT
go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' "${packages[@]}" >"$LOGS/all" || exit 1
select_packages "$SHARD" "$SHARDS" <"$LOGS/all" >"$LOGS/shard" || exit 1
mapfile -t all < "$LOGS/shard" || exit 1
failed=(); ran=0; declare -A running=()
finish() { local pid code=0; wait -n -p pid "${!running[@]}" || code=$?; [ $code = 0 ] || failed+=("${running[$pid]}"); unset "running[$pid]"; }
for i in "${!all[@]}"; do
  [ ${#running[@]} -lt "${PACKAGES_AT_ONCE:-1}" ] || finish
  ran=$((ran + 1)); one "$i" "${all[$i]}" & running[$!]=${all[$i]}
done
while [ ${#running[@]} -gt 0 ]; do finish; done
echo "shard $SHARD of $SHARDS: $ran packages, ${#failed[@]} failed"
[ ${#failed[@]} = 0 ] || { printf 'FAILED %s\n' "${failed[@]}"; exit 1; }
