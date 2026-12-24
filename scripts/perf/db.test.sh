#!/usr/bin/env bash
# Proves db.sh refuses a directory without its marker and a server that keeps its data elsewhere. Makes its own cluster and
# removes it. Run as any user but root: scripts/perf/db.test.sh
set -euo pipefail
DB=$(cd "$(dirname "$0")" && pwd)/db.sh
own=$("$DB" init); other=
cleanup() {
  [ -z "$other" ] || rm -rf -- "$other"
  [ ! -d "$own" ] || PERF_CLUSTER=$own "$DB" stop
}
trap cleanup EXIT
other=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/srperf-test.XXXXXXXX")" && pwd -P)
ln -s "$own/sock" "$other/sock" # a socket that does reach a server, so that only the checks stand in the way

expect_refusal() { # <what the message must say> <db.sh arguments>
  local want=$1 out code=0; shift
  out=$(PERF_CLUSTER=$other "$DB" "$@" 2>&1) || code=$?
  [ $code = 3 ] && [[ $out == *"$want"* ]] || { echo "FAIL: '$*' exit $code: $out"; exit 1; }
  echo "ok: refused '$1' ($want)"
}
PERF_CLUSTER=$own "$DB" check
echo "ok: its own cluster passes"
for command in check "url sellright_app perf_x_test" "create perf_x_test" stop; do
  # shellcheck disable=SC2086
  expect_refusal "no marker" $command
done
cp "$own/.sellright-perf-cluster" "$other/"
expect_refusal "written for another directory" check
printf 'sellright-perf %s\n' "$other" > "$other/.sellright-perf-cluster"
for command in check "url sellright_app perf_x_test" "create perf_x_test" "q perf_x_test select"; do
  # shellcheck disable=SC2086
  expect_refusal "data_directory" $command
done
PERF_CLUSTER=$own "$DB" check
PERF_CLUSTER=$own "$DB" stop
[ ! -e "$own" ] || { echo "FAIL: stop left $own"; exit 1; }
echo "ok: stop removed the cluster"
