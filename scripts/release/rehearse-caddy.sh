#!/usr/bin/env bash
# Rehearses the Docker way with the example's own Caddy doing HTTPS, turned on as docs/runbooks/installation.md says: certificates
# from a certificate authority for tests, the public addresses, the visitor's address, restarts, a change of version, wrong names.
# For a disposable machine with ports 80 and 443 free, sudo, and the images rehearse-docker.sh built.
#   rehearse-caddy.sh RELEASES OLD NEW
set -euo pipefail
releases=$(cd "$1" && pwd) old=$2 new=$3; here=$(cd "$(dirname "$0")" && pwd); work=$(mktemp -d)/shop; mkdir "$work"
[ -e "$releases/disposable" ] || { echo "no releases made by rehearse.sh" >&2; exit 2; }
ADMIN=admin.sellright.test SHOP=shop.sellright.test GONE=gone.sellright.test
step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAILED: $*" >&2; exit 1; }
. "$here/public-routes.sh"; . "$here/test-ca.sh"
visitor=$(ip -4 route get 192.0.2.1 | sed -n 's/.* src \([0-9.]*\).*/\1/p') # an address of this machine that is not loopback
ask() { curl -sS --resolve "$1:443:$visitor" "https://$1$2" "${@:3}"; }
db() { docker compose exec -T postgres psql -U postgres -d sellright -qXAt -c "$1"; }
serial() { openssl s_client -connect "$visitor:443" -servername "$1" </dev/null 2>/dev/null | openssl x509 -noout -serial; }
up() { docker compose up -d --wait --wait-timeout 120; }
says() { docker compose logs caddy 2>&1 | grep -E "$1"; }
answers() {
  for _ in $(seq 60); do
    if ask "$ADMIN" /v1/health -f -o /dev/null 2>/dev/null && ask "$SHOP" /v1/health -f -o /dev/null 2>/dev/null; then return; fi
    sleep 1
  done
  fail "no HTTPS after a minute"
}

step "Names of this machine, and a certificate authority"
# elsewhere.example leads here too: a Caddy that asked for certificates for any name would then get one, and be seen.
echo "127.0.0.1 $ADMIN $SHOP elsewhere.example" | sudo tee -a /etc/hosts >/dev/null
listening=$(ss -Hltn | awk '{print $4}'); [ -n "$listening" ] || fail "nothing to look at: no listening ports at all"
# Some of GitHub's machines run a program of their own on 127.0.0.2:443. Caddy, which takes every address, cannot start beside it;
# there it gets the two addresses this rehearsal uses, and no other difference.
beside=$(grep -xF 127.0.0.2:443 <<<"$listening" || true)
if grep -vxF 127.0.0.2:443 <<<"$listening" | grep -E ':(80|443)$'; then sudo ss -Hltnp '( sport = :80 or sport = :443 )'; fail "ports 80 and 443 are not free"; fi
test_ca "$releases" sudo

step "The folder, with Caddy turned on"
docker run --rm --user "$(id -u):$(id -g)" -v "$work:/out" "ghcr.io/orthic-labs/sellright:$old" container init --domain "$ADMIN" --storefront "$SHOP"
cd "$work"; trap 'docker compose logs --tail 60; tail -n 20 "$TEST_CA_LOG"; docker compose down -v --timeout 5' EXIT
echo "AASA_APP_IDS=$APPLE_APP" >> sellright.env
grep -E '^SELLRIGHT_(DOMAIN|STOREFRONT_DOMAINS)=' sellright.env >> .env
if grep -q '^COMPOSE_PROFILES=' .env; then sed -i 's/^COMPOSE_PROFILES=storefront$/COMPOSE_PROFILES=storefront,caddy/' .env; else echo 'COMPOSE_PROFILES=caddy' >> .env; fi
# Read whole, here and below: with pipefail, a grep -q that stops at its match fails the program that is still writing.
grep -qx caddy <<<"$(docker compose config --services)" || fail "the documented lines did not turn Caddy on"
# The rehearsal's own: which certificate authority, and that Caddy trusts it.
echo "SELLRIGHT_ACME_DIRECTORY=$TEST_CA" >> .env
printf 'services:\n  caddy:\n    volumes: ["/etc/ssl/certs/ca-certificates.crt:/etc/ssl/certs/ca-certificates.crt:ro"%s]\n' "${beside:+, \"$work/caddy:/usr/local/bin/caddy:ro\"}" > compose.override.yaml
if [ -n "$beside" ]; then
  echo "Caddy listens on 127.0.0.1 and $visitor only: $beside is taken"
  cat > caddy <<END
#!/bin/sh
sed -i 's/^\tadmin off\$/&\n\tdefault_bind 127.0.0.1 $visitor/' /tmp/Caddyfile && grep -q default_bind /tmp/Caddyfile || exit 1
exec /usr/bin/caddy "\$@"
END
  chmod 755 caddy
fi
up; answers; docker compose ps

step "What the outside reaches"
[ "$(ask "$ADMIN" /v1/health | jq -r .version)" = "$old" ] || fail "version"
grep -qi '<div id="root"' <<<"$(ask "$ADMIN" /)" || fail "the admin does not answer"
public_routes; shell_is 404 "Not open yet"
[ "$(curl -sS --resolve "$ADMIN:80:$visitor" -o /dev/null -w '%{http_code} %{redirect_url}' "http://$ADMIN/x")" = "308 https://$ADMIN/x" ] || fail "no redirect to https"
[ "$(ask "$ADMIN" / -o /dev/null -w '%{http_code}' -H 'Host: elsewhere.example')" = 421 ] || fail "another name is served"
[ "$(curl -sS -o /dev/null -w '%{http_code}' -H 'Host: elsewhere.example' "http://$visitor/")" = 421 ] || fail "another name is served without https"
if curl -sSk -o /dev/null --resolve "elsewhere.example:443:$visitor" https://elsewhere.example/; then fail "a certificate for another name"; fi
listening=$(ss -Hltn | awk '{print $4}')
grep -qE ':3300$' <<<"$listening" || fail "nothing to look at: port 3300 is not among the listening ones"
if grep -E ':(2019|3300|4100|5432)$' <<<"$listening" | grep -vE '^(127\.0\.0\.1|\[::1\]):'; then fail "an inner port is public"; fi
forged_sign_in; [ "$(db "$COUNTED")" = "$visitor" ] || fail "the visitor is $visitor, the engine counted: $(db "$COUNTED")"

step "An open shop"
token=$(docker compose exec -T sellright sellright-engine setup-link)
session=$(ask "$ADMIN" /v1/setup/claim -f -H 'content-type: application/json' -d "$(jq -n --arg t "$token" '{token: $t, email: "owner@sellright.test", name: "Owner", password: "rehearsal-password"}')")
create() { ask "$ADMIN" "/v1/admin/$1" -f -H 'content-type: application/json' -H "authorization: Bearer $(jq -r .token <<<"$session")" -H "x-store-slug: $(jq -r .storeSlug <<<"$session")" -d "$2"; }
product=$(create products '{"name": "Mug", "slug": "mug", "status": "active"}' | jq -r .id)
create "products/$product/variants" '{"sku": "MUG", "name": "Mug", "price": 1200, "onHand": 5}' >/dev/null
# The admin opens a shop once payments and mail work, and this one has neither.
db "UPDATE store SET config = config || '{\"published\": true}'"; docker compose restart sellright; up; answers; shop_is_open

step "What a visitor claims about host and protocol is not believed"
claims=(-H 'X-Forwarded-Host: elsewhere.example' -H 'X-Forwarded-Proto: http')
[ "$(ask "$SHOP" /v1/shop/catalog/products -f "${claims[@]}" | jq -r '.items[].slug')" = mug ] || fail "a claimed host chose the store"
[ "$(ask "$SHOP" /products/mug/ -o /tmp/page -w '%{http_code}' "${claims[@]}")" = 200 ] || fail "the shop page does not answer"
grep -q Mug /tmp/page || fail "the shop page does not show the product"
# The storefront answers 403 to a form from another origin than its own, so it tells which protocol and host it was given. The
# empty address is refused with 400 and nothing is stored.
form() { ask "$SHOP" /newsletter-signup/ -o /dev/null -w '%{http_code}' -H 'content-type: text/plain' -H "Origin: $1" -d '{"email":""}' "${claims[@]}"; }
[ "$(form "http://$SHOP")" = 403 ] || fail "the storefront takes a form from the http origin: it believed a claimed protocol, or does not check"
[ "$(form "https://$SHOP")" = 400 ] || fail "the storefront refuses its own https origin: it believed a claimed protocol or host"

step "Certificates outlive a restart, a new container and a change of version"
first=$(serial "$ADMIN" || true) shop=$(serial "$SHOP" || true); [ -n "$first" ] && [ -n "$shop" ] || fail "no certificate"
docker compose restart caddy; answers; [ "$(serial "$ADMIN")" = "$first" ] || fail "a restart made a new certificate"
docker compose up -d --force-recreate --no-deps caddy; answers; [ "$(serial "$ADMIN")" = "$first" ] || fail "a new container made a new certificate"
sed -i "s/^SELLRIGHT_VERSION=.*/SELLRIGHT_VERSION=$new/" .env; up; answers
[ "$(ask "$ADMIN" /v1/health | jq -r .version)" = "$new" ] || fail "version $new does not answer"
[ "$(serial "$ADMIN") $(serial "$SHOP")" = "$first $shop" ] || fail "the change of version made new certificates"
public_routes; shop_is_open

step "A name without DNS leaves the others working"
cp .env /tmp/good.env; sed -i "s/^SELLRIGHT_STOREFRONT_DOMAINS=.*/&,$GONE/" .env; docker compose up -d caddy; answers; shop_is_open
for _ in $(seq 30); do if says "$GONE.*(error|could not)|(error|could not).*$GONE" >/dev/null; then break; fi; sleep 1; done
says "$GONE.*(error|could not)|(error|could not).*$GONE" | tail -n 1 || fail "the log does not say which name has no certificate"

step "A name that is none: Caddy says so, and the rest keeps running"
sed -i "s/^SELLRIGHT_STOREFRONT_DOMAINS=.*/SELLRIGHT_STOREFRONT_DOMAINS=localhost/" .env; docker compose up -d caddy || true; sleep 3
says "'localhost' is not a public domain name" | tail -n 1 || fail "the log does not name the wrong domain"
[ "$(curl -fsS -H "Host: $ADMIN" http://127.0.0.1:3300/v1/health | jq -r .version)" = "$new" ] || fail "the application stopped too"
cp /tmp/good.env .env; docker compose up -d caddy; answers; shop_is_open

trap - EXIT; docker compose down -v --timeout 5
echo; echo "REHEARSED: Docker Compose with Caddy, $old to $new, on $(. /etc/os-release; echo "$PRETTY_NAME") $(uname -m), $(docker --version)"
