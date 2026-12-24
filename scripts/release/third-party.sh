#!/usr/bin/env bash
# Writes the licence files of what a release carries from others, as installed on the build machine.
#   third-party.sh engine   the Go modules in the program, the admin's packages and fonts
#   third-party.sh web      the packages compiled into the storefront (those it loads at run time ship with their own files)
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd)

# NAME DIR: the package's own licence and notice files, under a heading
one() {
  local f found=
  printf '\n==================== %s ====================\n' "$1"
  for f in "$2"/{LICENSE,LICENCE,License,license,COPYING,NOTICE,PATENTS}*; do
    [ -f "$f" ] || continue
    printf '\n'; cat "$f"; found=1
  done
  [ -n "$found" ] || printf '\nLicence as declared by the package: %s\n' "${3:-see its source}"
}

# The packages pnpm lists for a project: name, folder and declared licence, one per line
listed() {
  pnpm "$@" licenses list --prod --json | node -e '
    const all = JSON.parse(require("fs").readFileSync(0, "utf8"))
    const rows = Object.values(all).flat().flatMap(p => p.paths.slice(0, 1).map(path => [p.name, path, p.license].join("\t")))
    console.log(rows.sort().join("\n"))'
}

engine() {
  echo "Software by others that is part of this release of SellRight, each under its own licence."
  one "Go (runtime and standard library)" "$(cd "$ROOT/engine" && go env GOROOT)"
  (cd "$ROOT/engine" && CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{"\t"}}{{.Dir}}{{end}}{{end}}' ./cmd/sellright-engine) |
    sort -u | while IFS=$'\t' read -r name dir; do [ -z "$name" ] || one "$name" "$dir"; done
  listed --dir "$ROOT/packages/admin" | while IFS=$'\t' read -r name dir licence; do one "$name" "$dir" "$licence"; done
  local f
  for f in "$ROOT"/packages/admin/src/fonts/OFL-*.txt; do
    printf '\n==================== font: %s ====================\n\n' "$(basename "${f#*OFL-}" .txt)"; cat "$f"
  done
}

web() {
  echo "Software by others compiled into the SellRight storefront, each under its own licence."
  local name
  for name in core router; do
    one "@qwik.dev/$name" "$(readlink -f "$ROOT/packages/storefront/node_modules/@qwik.dev/$name")" MIT
  done
}

case "${1:-}" in
  engine) engine ;;
  web) web ;;
  *) sed -n '2,4p' "$0" >&2; exit 2 ;;
esac
