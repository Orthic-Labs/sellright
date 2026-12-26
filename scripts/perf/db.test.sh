#!/usr/bin/env bash
# Proves db.sh refuses a directory without its marker and a server that keeps its data elsewhere. Makes its own cluster and
# removes it. Run as any user but root: scripts/perf/db.test.sh
set -euo pipefail
DB=$(cd "$(dirname "$0")" && pwd)/db.sh
own=$("$DB" init); other=; linked=
cleanup() {
  [ -z "$other" ] || rm -rf -- "$other"
  [ -z "$linked" ] || rm -rf -- "$linked"
  [ ! -d "$own" ] || PERF_CLUSTER=$own "$DB" stop
}
trap cleanup EXIT
other=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/srperf-test.XXXXXXXX")" && pwd -P)
mkdir "$other/data" "$other/sock"
ln -s "$own/sock/.s.PGSQL.5432" "$other/sock/" # a socket that does reach a server, so that only the checks stand in the way

expect_refusal() { # <what the message must say> <db.sh arguments>
  local want=$1 out code=0; shift
  out=$(PERF_CLUSTER=${target:-$other} "$DB" "$@" 2>&1) || code=$?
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

# stop, with a marker that names the directory: nothing is stopped or deleted
untouched() { [ -d "$1" ] && PERF_CLUSTER=$own "$DB" check || { echo "FAIL: stop touched something"; exit 1; }; }
expect_refusal "no postmaster.pid" stop
untouched "$other"
cp "$own/data/postmaster.pid" "$other/data/"
expect_refusal "was not written for" stop
untouched "$other"
sed "2s|.*|$other/data|" "$own/data/postmaster.pid" > "$other/data/postmaster.pid"
expect_refusal "does not work in" stop
untouched "$other"
linked=$(cd "$(mktemp -d "${TMPDIR:-/tmp}/srperf-test.XXXXXXXX")" && pwd -P)
printf 'sellright-perf %s\n' "$linked" > "$linked/.sellright-perf-cluster"
mkdir "$linked/sock"; ln -s "$own/data" "$linked/data"
target=$linked expect_refusal "not a directory of this cluster" stop
untouched "$linked"
rm "$linked/data" "$linked/.sellright-perf-cluster"; mkdir "$linked/data"; rmdir "$linked/sock"; ln -s "$own/sock" "$linked/sock"
printf 'sellright-perf %s\n' "$linked" > "$linked/.sellright-perf-cluster"
target=$linked expect_refusal "not a directory of this cluster" stop
untouched "$linked"

# a dead server: its postmaster.pid names a process that is gone
true & gone=$!; wait "$gone"
rm "$other/sock/.s.PGSQL.5432"
sed -e "1s|.*|$gone|" -e "2s|.*|$other/data|" "$own/data/postmaster.pid" > "$other/data/postmaster.pid"
PERF_CLUSTER=$other "$DB" stop
[ ! -e "$other" ] || { echo "FAIL: stop left the dead cluster $other"; exit 1; }
untouched "$own"
echo "ok: stop removed a dead cluster and nothing else"

PERF_CLUSTER=$own "$DB" stop
[ ! -e "$own" ] || { echo "FAIL: stop left $own"; exit 1; }
echo "ok: stop removed the cluster"
