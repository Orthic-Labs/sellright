#!/usr/bin/env bash
# Builds the storefront the way a shop with its own pages, data or settings does, and runs the specs that need that build. The
# default build skips them, and a skip is missing coverage, so here a skipped test FAILS the run (#669).
#
#   bash e2e/support/run-variants.sh views|shop|licence|stock|stock-views ...
#
# Leaves the last build in dist-e2e and server-e2e; run `pnpm run e2e:build` before any other spec. PLAYWRIGHT_CONFIG: another config.
set -uo pipefail
cd "$(dirname "$0")/../.."
export VITE_SELLRIGHT_STORE_SLUG=${VITE_SELLRIGHT_STORE_SLUG:-e2e}
FIXTURES=src/components/slots/__fixtures__
VIEWS=(SELLRIGHT_BRAND_SLOTS_DIR=$FIXTURES/brand-views SELLRIGHT_BRAND_DATA_DIR=$FIXTURES/brand-views-data)
SHOP=(SELLRIGHT_BRAND_SLOTS_DIR=$FIXTURES/brand-views-pr2 SELLRIGHT_BRAND_DATA_DIR=$FIXTURES/brand-views-pr2-data)
STOCK=(VITE_SR_PDP_STOCK_TRIGGER=qinit VITE_SR_SHOP_STOCK_ON_LOAD=live VITE_SR_PDP_BFCACHE_REFRESH=true)

LOG=$(mktemp); trap 'rm -f "$LOG"' EXIT
failed=()
variant() { # NAME, the settings of the build, --, the settings of the run, --, the specs
  local name=$1 build=() run=(); shift
  while [ "$1" != -- ]; do build+=("$1"); shift; done; shift
  while [ "$1" != -- ]; do run+=("$1"); shift; done; shift
  echo "== $name"
  (export "${build[@]}"; pnpm run e2e:build) > "$LOG" 2>&1 || { tail -40 "$LOG"; failed+=("$name (build)"); return; }
  (export "${run[@]}"; pnpm exec playwright test ${PLAYWRIGHT_CONFIG:+-c "$PLAYWRIGHT_CONFIG"} "$@") 2>&1 | tee "$LOG"
  [ "${PIPESTATUS[0]}" = 0 ] || failed+=("$name")
  ! grep -Eq '^[[:space:]]*[0-9]+ (skipped|did not run)' "$LOG" || failed+=("$name (skipped tests)")
}
[ $# -gt 0 ] || { echo "which variants? see the top of $0" >&2; exit 2; }
for v in "$@"; do
  case $v in
    views) variant views "${VIEWS[@]}" -- E2E_BRAND_VIEWS=1 E2E_API_TAP=1 -- brand-views.spec slots.spec ;;
    shop) variant shop "${SHOP[@]}" -- E2E_BRAND_VIEWS_PR2=1 E2E_API_TAP=1 -- brand-views-shop.spec ;;
    licence) variant licence VITE_SR_COMMERCE_FLOW=license SELLRIGHT_BRAND_DATA_DIR=src/platform/license/__fixtures__/brand-data -- \
      E2E_LICENSE_FLOW=1 E2E_STORE_READY_PATH=/account/ -- license-flow.spec ;;
    # The base shop has no link that changes only the query: that test runs with the brand's shop, in stock-views.
    stock) variant stock "${STOCK[@]}" -- E2E_STOCK_SETTINGS=1 E2E_API_TAP=1 -- stock-settings.spec --grep-invert 'query only' ;;
    stock-views) variant stock-views "${STOCK[@]}" "${SHOP[@]}" -- E2E_STOCK_SETTINGS=1 E2E_API_TAP=1 -- stock-settings.spec ;;
    *) echo "unknown variant $v" >&2; exit 2 ;;
  esac
done
[ ${#failed[@]} = 0 ] || { printf 'FAILED %s\n' "${failed[@]}" >&2; exit 1; }
