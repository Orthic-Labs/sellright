#!/usr/bin/env bash
# Rehearses the Docker way: the example compose file, a claim, a change of version. The images are built from the releases.
#   rehearse-docker.sh RELEASES OLD NEW     RELEASES as rehearse.sh makes them
set -euo pipefail
releases=$1 old=$2 new=$3; root=$(cd "$(dirname "$0")/../.." && pwd); work=$(mktemp -d)
arch=$(uname -m); arch=${arch/x86_64/amd64}; arch=${arch/aarch64/arm64}
for version in "$old" "$new"; do
  "$root/scripts/release/docker-context.sh" "$releases/download/v$version" "$version" "$work/context-$version" "$arch"
  for image in sellright sellright-storefront; do
    docker build -q -f "$root/deploy/docker/Dockerfile" --target $image -t "ghcr.io/orthic-labs/$image:$version" "$work/context-$version"
  done
done
docker images --format '{{.Repository}}:{{.Tag}} {{.Size}}' | grep orthic-labs
docker run --rm --user "$(id -u):$(id -g)" -v "$work:/out" "ghcr.io/orthic-labs/sellright:$old" container init --domain admin.sellright.test --storefront shop.sellright.test
cd "$work"; trap 'docker compose logs --tail 40; docker compose down -v --timeout 5' EXIT
docker compose up -d --wait --wait-timeout 120
get() { curl -sS -H "Host: $1" -H 'X-Forwarded-Proto: https' -H 'X-Real-IP: 203.0.113.9' "http://127.0.0.1:3300$2" "${@:3}"; }
[ "$(get admin.sellright.test /v1/health | jq -r .version)" = "$old" ]
get admin.sellright.test / | grep -qi '<div id="root"'
code=$(get shop.sellright.test / -o /dev/null -w '%{http_code}'); [ "$code" -lt 500 ]
token=$(docker compose exec -T sellright sellright-engine setup-link)
get admin.sellright.test /v1/setup/claim -f -o /dev/null -H 'content-type: application/json' -d "$(jq -n --arg t "$token" '{token: $t, email: "owner@sellright.test", name: "Owner", password: "rehearsal-password"}')"
sed -i "s/^SELLRIGHT_VERSION=.*/SELLRIGHT_VERSION=$new/" .env
docker compose up -d --wait --wait-timeout 120
[ "$(get admin.sellright.test /v1/health | jq -r .version)" = "$new" ]
get admin.sellright.test /v1/admin/login -f -o /dev/null -H 'content-type: application/json' -d '{"email":"owner@sellright.test","password":"rehearsal-password"}'
trap - EXIT; docker compose down -v --timeout 5
echo "REHEARSED: Docker Compose, $old to $new"
