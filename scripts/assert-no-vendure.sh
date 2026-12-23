#!/usr/bin/env bash
# Guard: the storefront and its typed client speak the native REST API. This fails the build if GraphQL or the Vendure
# API creeps back into them:
#   - packages/storefront-client
#   - packages/storefront/src
#
# Two kinds of hit:
#   1. Real coupling signals (`graphql`, a `` gql` `` tagged template, `@vendure` imports, `__typename`) always fail.
#   2. The bare word "vendure" (any case) fails too, except for the exact, reviewed names of data that stores migrated
#      from Vendure still carry (COMPATIBILITY in assert-no-gql-tags.mjs).
set -euo pipefail
cd "$(dirname "$0")/.."

FAIL=0

# --- kind 1: hard-fail signals, everywhere in scope, no exceptions ---------
HARD_PATTERNS='graphql|gql`|@vendure|__typename'

check_scope() {
  local scope="$1" label="$2"
  [ -d "$scope" ] || return 0

  # kind 1 — hard signals, always fail.
  local hits
  hits=$(grep -rnEI "$HARD_PATTERNS" "$scope" \
    --include='*.ts' --include='*.tsx' --include='*.js' --include='*.mjs' \
    2>/dev/null | grep -v '/node_modules/' || true)
  if [ -n "$hits" ]; then
    echo "assert-no-vendure: [$label] GraphQL/Vendure coupling signal found:"
    echo "$hits"
    FAIL=1
  fi

  # kind 1b — syntax-aware: a tagged template whose tag is gql/graphql however the tag expression is wrapped,
  # e.g. (gql)`…`, (0, gql)`…`, (gql as T)`…`, gql!`…`, ns.gql`…`. The grep above only sees a literal gql`.
  local ast_hits
  local ast_rc=0
  ast_hits=$(node scripts/assert-no-gql-tags.mjs "$scope") || ast_rc=$?
  # A non-zero exit WITHOUT hit lines on stdout is the scanner itself failing (crash, missing module, bad path —
  # node exits 1 on an uncaught error just like a real hit), which must never read as a pass.
  if [ "$ast_rc" -ne 0 ] && [ -z "$ast_hits" ]; then
    echo "assert-no-vendure: [$label] AST scanner failed (exit $ast_rc) — guard cannot vouch for this scope"
    FAIL=1
  fi
  if [ -n "$ast_hits" ]; then
    echo "assert-no-vendure: [$label] GraphQL tagged template found:"
    echo "$ast_hits"
    FAIL=1
  fi

  # kind 2 — bare word, exact compatibility syntax only.
  local word_hits
  word_hits=$(grep -rlniE 'vendure' "$scope" \
    --include='*.ts' --include='*.tsx' --include='*.js' --include='*.mjs' \
    2>/dev/null | grep -v '/node_modules/' || true)
  while IFS= read -r f; do
    [ -n "$f" ] || continue
    local compatibility_hits compatibility_rc=0
    compatibility_hits=$(node scripts/assert-no-gql-tags.mjs --words "$f") || compatibility_rc=$?
    if [ "$compatibility_rc" -eq 0 ] && [ -z "$compatibility_hits" ]; then
      continue
    fi
    if [ "$compatibility_rc" -ne 0 ] && [ -z "$compatibility_hits" ]; then
      echo "assert-no-vendure: [$label] compatibility scanner failed (exit $compatibility_rc) for $f"
      FAIL=1
      continue
    fi
    echo "assert-no-vendure: [$label] unexpected 'vendure' mention in $f"
    echo "$compatibility_hits"
    FAIL=1
  done <<<"$word_hits"
}

check_scope "packages/storefront-client" "storefront-client"
check_scope "packages/storefront/src" "storefront"

if [ "$FAIL" -ne 0 ]; then
  echo "assert-no-vendure: FAILED (see above)"
  exit 1
fi
echo "assert-no-vendure: OK"
