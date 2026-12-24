#!/usr/bin/env bash
# The last look at a release before it is published: the signed files, installed on a clean machine by the very script people
# will run, and the newest published release updated to it. Runs as root in the machine of machine.Dockerfile.
#   rehearse-release.sh VERSION [PUBLISHED]
set -euo pipefail
new=$1 before=${2:-}
[ -e /releases/disposable ] && [ ! -e /etc/sellright ] || { echo "this is not a disposable machine" >&2; exit 2; }
(cd /releases && exec python3 -m http.server 8099 --bind 127.0.0.1 >/dev/null 2>&1) &
curl -fsS --retry 30 --retry-delay 1 --retry-connrefused -o /dev/null http://127.0.0.1:8099/
answers() { [ "$(curl -fsS -H 'Host: admin.sellright.test' http://127.0.0.1:3300/v1/health | jq -r .version)" = "$1" ]; }
options=(--domain admin.sellright.test --storefront shop.sellright.test --no-tls)
if [ -n "$before" ]; then
  echo "=== Install $before as published, then update to $new"
  curl -fsSL "https://github.com/Orthic-Labs/sellright/releases/download/v$before/install.sh" | sh -s -- "${options[@]}"
  answers "$before"
  SELLRIGHT_RELEASES_URL=http://127.0.0.1:8099 sellright update "$new"
else
  echo "=== Install $new"
  curl -fsSL "http://127.0.0.1:8099/download/v$new/install.sh" | SELLRIGHT_RELEASES_URL=http://127.0.0.1:8099 sh -s -- "${options[@]}"
fi
answers "$new"; sellright status; sellright backup
echo "REHEARSED: SellRight $new ${before:+from $before }on $(. /etc/os-release; echo "$PRETTY_NAME") $(uname -m)"
