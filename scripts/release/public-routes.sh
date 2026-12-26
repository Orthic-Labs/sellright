#!/usr/bin/env bash
# shellcheck disable=SC2034
# What an installed SellRight must answer to the public, whatever stands in front of it. Sourced by the rehearsals, which define:
#   ADMIN, SHOP            the two names
#   ask HOST PATH [curl options]   one public request; prints the body
#   fail WORDS             ends the rehearsal
# The installation has AASA_APP_IDS=$APPLE_APP.
APPLE_APP=ABCDE12345.com.example.app

status_type() { ask "$1" "$2" -o /dev/null -w '%{http_code} %{content_type}' "${@:3}"; }

# The engine's own addresses outside /v1, on both names: not the admin's page and not the storefront's.
public_routes() {
  local host answer
  for host in "$ADMIN" "$SHOP"; do
    answer=$(status_type "$host" /api/licenses/activate -H 'content-type: application/json' -d '{}')
    [[ $answer == "400 application/json"* ]] || fail "$host licence activation answers $answer"
    answer=$(ask "$host" /api/licenses/activate -H 'content-type: application/json' -d '{}' | jq -r .error.code) || true
    [ -n "$answer" ] && [ "$answer" != null ] || fail "$host licence activation is not the engine's answer"
    answer=$(status_type "$host" /releases/latest.json)
    [[ $answer == 401* && $answer != *html* ]] || fail "$host update feed answers $answer"
    answer=$(ask "$host" /.well-known/apple-app-site-association | jq -r '.webcredentials.apps[0]') || true
    [ "$answer" = "$APPLE_APP" ] || fail "$host Apple file answers $answer"
    answer=$(ask "$host" /v1/health | jq -r .version) || true
    [ -n "$answer" ] && [ "$answer" != null ] || fail "$host has no /v1/health"
  done
  grep -qi '<div id="root"' <<<"$(ask "$ADMIN" /releases/other)" || fail "the admin lost its other pages"
}

# shell_is STATUS TITLE: every page of the shop is that one closed page, and no cache keeps it.
shell_is() {
  local path code body
  for path in / /shop/ /products/mug/ /checkout/ /no-such-page/; do
    code=$(ask "$SHOP" "$path" -D /tmp/head -o /tmp/page -w '%{http_code}'); body=$(cat /tmp/page)
    [ "$code" = "$1" ] || fail "$path of a closed shop answers $code"
    grep -qiE '^cache-control:.*no-store' /tmp/head || fail "$path of a closed shop may be kept by a cache"
    [[ $body == *">$2</title>"* ]] || fail "$path of a closed shop is not \"$2\""
  done
}

# The shop is open: its pages are the storefront's, with the product.
shop_is_open() {
  local path code
  for path in / /shop/ /products/mug/; do
    code=$(ask "$SHOP" "$path" -o /tmp/page -w '%{http_code}'); [ "$code" = 200 ] || fail "$path of the open shop answers $code"
    if grep -qE '>(Not open yet|Back soon)</title>' /tmp/page; then fail "$path of the open shop is closed"; fi
  done
  grep -q Mug /tmp/page || fail "the product page does not show the product"
}

# A refused sign-in with made-up addresses in every header a proxy could use. The caller then looks up whom the engine counted it for.
FORGED=198.51.100.77
forged_sign_in() {
  ask "$ADMIN" /v1/admin/login -o /dev/null -H 'content-type: application/json' -H "X-Real-IP: $FORGED" -H "X-Forwarded-For: $FORGED" -H "CF-Connecting-IP: $FORGED" \
    -H "True-Client-IP: $FORGED" -H "Forwarded: for=$FORGED" -H 'X-Forwarded-Host: elsewhere.example' -d '{"email":"nobody@sellright.test","password":"not-the-password"}'
}
COUNTED="SELECT DISTINCT key FROM rate_limit_attempt WHERE bucket = 'admin-auth-ip'"
