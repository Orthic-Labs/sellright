#!/usr/bin/env bash
# Exercise the runner's own selection & cleanup functions without a server or compiler.
set -euo pipefail
cd "$(dirname "$0")"
source ./shard.sh

reject() {
  if "$@" >/dev/null 2>&1; then
    echo "an invalid $1 call succeeded" >&2
    exit 1
  fi
}

for value in '' 0 01 -1 a 1+1 3000000000000000; do
  reject shard_parameters "$value" 2 1
  reject shard_parameters 1 "$value" 1
  reject shard_parameters 1 2 "$value"
done
reject shard_parameters 3 2 1
reject shard_parameters 1 2
shard_parameters 1 1 1

reject select_packages 1 2 </dev/null
reject select_packages 2 2 <<<"one"
reject select_packages 1 1 <<<"one two"
reject select_packages 1 1 <<<"one
one"

names=$(printf "engine/%s\n" a b c d e f g h i)
for n in 1 2 3 4; do
  actual=$(select_packages "$n" 4 <<<"$names")
  expected=$(printf '%s\n' "$names" | awk -v n="$n" '(NR-1)%4 == n-1')
  [[ $actual == "$expected" ]] || exit 1
done
[[ $(select_packages 1 1 <<<"$names") == "$names" ]]
# A failed cleanup must win over a successful body, and a failed body must
# remain failed when cleanup succeeds.
[[ $(final_status 0 0) == 0 ]]
[[ $(final_status 7 0) == 7 ]]
[[ $(final_status 0 1) == 1 ]]
[[ $(final_status 7 1) == 7 ]]
echo "shard selection and cleanup outcomes passed"
