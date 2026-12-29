#!/usr/bin/env bash
# Source this file. Inputs are decimal counts, never shell expressions.
shard_parameters() {
  if [[ $# != 3 || ! $1 =~ ^[1-9][0-9]{0,7}$ || ! $2 =~ ^[1-9][0-9]{0,7}$ || ! $3 =~ ^[1-9][0-9]{0,7}$ ]] || (( $1 > $2 )); then
    echo "expected positive shard, shard count and concurrency, with shard within range" >&2
    return 2
  fi
}

select_packages() {
  shard_parameters "$1" "$2" 1 || return 2
  # Read only after the producer has exited successfully. A failed or empty
  # discovery must never start a partial matrix.
  LC_ALL=C awk -v shard="$1" -v shards="$2" '
    /^$/ { next }
    /[[:space:]]/ || seen[$0]++ { bad=1; next }
    (n++ % shards) == shard - 1 { selected[++count]=$0 }
    END {
      if (bad || !count) exit 1
      for (i=1;i<=count;i++) print selected[i]
    }
  ' || { echo "invalid package list or empty shard $1 of $2" >&2; return 1; }
}

final_status() {
  if [[ $1 != 0 ]]; then printf "%s\n" "$1"; else printf "%s\n" "$2"; fi
}
