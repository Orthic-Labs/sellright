#!/usr/bin/env bash
# Rehearses the Docker way: the example compose file behind a proxy of one's own, a claim, an open shop, a change of version. The images are built from the releases.
#   rehearse-docker.sh RELEASES OLD NEW     RELEASES as rehearse.sh makes them
set -euo pipefail
releases=$1 old=$2 new=$3; root=$(cd "$(dirname "$0")/../.." && pwd); work=$(mktemp -d)
ADMIN=admin.sellright.test SHOP=shop.sellright.test
fail() { echo "FAILED: $*" >&2; exit 1; }
. "$root/scripts/release/public-routes.sh"
arch=$(uname -m); arch=${arch/x86_64/amd64}; arch=${arch/aarch64/arm64}
for version in "$old" "$new"; do
  "$root/scripts/release/docker-context.sh" "$releases/download/v$version" "$version" "$work/context-$version" "$arch"
  for image in sellright sellright-storefront; do
    docker build -q -f "$root/deploy/docker/Dockerfile" --target $image -t "ghcr.io/orthic-labs/$image:$version" "$work/context-$version"
  done
done
docker images --format '{{.Repository}}:{{.Tag}} {{.Size}}' | grep orthic-labs
docker run --rm --user "$(id -u):$(id -g)" -v "$work:/out" "ghcr.io/orthic-labs/sellright:$old" container init --domain "$ADMIN" --storefront "$SHOP"
echo "AASA_APP_IDS=$APPLE_APP" >> "$work/sellright.env"
cd "$work"; trap 'docker compose logs --tail 40; docker compose down -v --timeout 5' EXIT
docker compose up -d --wait --wait-timeout 120
ask() { curl -sS -H "Host: $1" -H 'X-Forwarded-Proto: https' -H 'X-Real-IP: 203.0.113.9' "http://127.0.0.1:3300$2" "${@:3}"; } # as the proxy does
db() { docker compose exec -T postgres psql -U postgres -d sellright -qXAt -c "$1"; }
[ "$(ask "$ADMIN" /v1/health | jq -r .version)" = "$old" ]
grep -qi '<div id="root"' <<<"$(ask "$ADMIN" /)"
public_routes; shell_is 404 "Not open yet"
token=$(docker compose exec -T sellright sellright-engine setup-link)
session=$(ask "$ADMIN" /v1/setup/claim -f -H 'content-type: application/json' -d "$(jq -n --arg t "$token" '{token: $t, email: "owner@sellright.test", name: "Owner", password: "rehearsal-password"}')")
shell_is 404 "Not open yet"
create() { ask "$ADMIN" "/v1/admin/$1" -f -H 'content-type: application/json' -H "authorization: Bearer $(jq -r .token <<<"$session")" -H "x-store-slug: $(jq -r .storeSlug <<<"$session")" -d "$2"; }
product=$(create products '{"name": "Mug", "slug": "mug", "status": "active"}' | jq -r .id)
create "products/$product/variants" '{"sku": "MUG", "name": "Mug", "price": 1200, "onHand": 5}' >/dev/null
# The admin opens a shop once payments and mail work, and this one has neither.
db "UPDATE store SET config = config || '{\"published\": true}'"; docker compose restart sellright; docker compose up -d --wait --wait-timeout 120
shop_is_open
sed -i "s/^SELLRIGHT_VERSION=.*/SELLRIGHT_VERSION=$new/" .env
docker compose up -d --wait --wait-timeout 120
[ "$(ask "$ADMIN" /v1/health | jq -r .version)" = "$new" ]
ask "$ADMIN" /v1/admin/login -f -o /dev/null -H 'content-type: application/json' -d '{"email":"owner@sellright.test","password":"rehearsal-password"}'
public_routes; shop_is_open
# The compose file of the new release, put in as docs/runbooks/installation.md says: the storefront can write the folder for page files (#734).
mkdir fresh; docker run --rm --user "$(id -u):$(id -g)" -v "$work/fresh:/out" "ghcr.io/orthic-labs/sellright:$new" container init --domain "$ADMIN"; cp fresh/compose.yaml compose.yaml
docker compose up -d --wait --wait-timeout 120; shop_is_open
for i in $(seq 30); do docker compose exec -T storefront /app/node -e "require('fs').statSync('/var/lib/sellright-storefront/.build.json')" 2>/dev/null && break; [ "$i" -lt 30 ] || { echo "no page files are kept" >&2; exit 1; }; sleep 1; done
trap - EXIT; docker compose down -v --timeout 5
echo "REHEARSED: Docker Compose, $old to $new"
