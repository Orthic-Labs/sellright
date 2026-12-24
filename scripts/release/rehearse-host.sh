#!/usr/bin/env bash
# Rehearses an installation's whole life on a disposable machine: install, claim, back up, refuse a bad release, go back from a
# broken one, update, restore on "another" server. Runs as root in the machine of machine.Dockerfile. /releases holds what
# rehearse.sh prepared: download/v<version>/ and latest/download/VERSION, and pebble, a certificate authority for tests.
#   rehearse-host.sh OLD NEW BROKEN TAMPERED
set -euo pipefail
OLD=$1 NEW=$2 BROKEN=$3 TAMPERED=$4
[ -e /releases/disposable ] && [ ! -e /etc/sellright ] || { echo "this is not a disposable machine" >&2; exit 2; }
ADMIN=admin.sellright.test SHOP=shop.sellright.test
export SELLRIGHT_RELEASES_URL=http://127.0.0.1:8099 SELLRIGHT_ACME_DIRECTORY=https://localhost:14000/dir
step() { printf '\n=== %s\n' "$*"; }
fail() { echo "FAILED: $*" >&2; sellright status || true; journalctl -u sellright -u sellright-storefront -n 60 --no-pager || true; tail -n 20 /var/log/pebble.log || true; exit 1; }
refuses() { if "$@"; then fail "should have been refused: $*"; fi; }
version_is() { [ "$(curl -fsS "https://$ADMIN/v1/health" | jq -r .version)" = "$1" ] || fail "version $1 is not what answers"; }
open_shop() { [ "$(sellright maintenance status | jq -r .maintenance)" = false ] || fail "the shop was left closed"; }
ask() { curl -sS "https://$1$2" "${@:3}"; }
db() { runuser -u postgres -- psql -p "$(pg_lsclusters -h | awk '$1 == 17 { print $3 }')" -qXAt -d sellright -c "$1"; }
. /scripts/public-routes.sh
sign_in() { curl -fsS -o /dev/null -H 'content-type: application/json' -d "$(jq -n --arg e "$1" --arg p "$2" '{email: $e, password: $p}')" "https://$ADMIN/v1/admin/login"; }

step "Releases on a local web server, and a certificate authority for tests"
grep -v sellright.test /etc/hosts > /tmp/hosts; echo "127.0.0.1 $ADMIN $SHOP" >> /tmp/hosts; cat /tmp/hosts > /etc/hosts
(cd /releases && exec python3 -m http.server 8099 --bind 127.0.0.1 >/dev/null 2>&1) &
curl -fsS --retry 30 --retry-delay 1 --retry-connrefused -o /dev/null http://127.0.0.1:8099/
mkdir -p /opt/pebble && cd /opt/pebble
openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout key.pem -out /usr/local/share/ca-certificates/pebble-api.crt -subj /CN=localhost -addext subjectAltName=DNS:localhost 2>/dev/null
cat > config.json <<'J'
{"pebble": {"listenAddress": "127.0.0.1:14000", "managementListenAddress": "127.0.0.1:15000", "certificate": "/usr/local/share/ca-certificates/pebble-api.crt",
 "privateKey": "/opt/pebble/key.pem", "httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false}}
J
install -m 755 /releases/pebble pebble
PEBBLE_VA_NOSLEEP=1 ./pebble -config config.json >/var/log/pebble.log 2>&1 &
for _ in $(seq 50); do curl -fsk https://localhost:15000/roots/0 -o /usr/local/share/ca-certificates/pebble-root.crt && break; sleep 0.2; done
update-ca-certificates >/dev/null 2>&1

if [ "$(. /etc/os-release; echo "$ID$VERSION_ID")" = ubuntu24.04 ]; then
  step "This server has another PostgreSQL already, and makes no clusters by itself"
  export DEBIAN_FRONTEND=noninteractive; apt-get -qq install -y postgresql >/dev/null
  sed -i 's/^#\?create_main_cluster.*/create_main_cluster = false/' /etc/postgresql-common/createcluster.conf
  grep -qx 'create_main_cluster = false' /etc/postgresql-common/createcluster.conf; pg_lsclusters
fi

step "Install $OLD"
sh "/releases/download/v$OLD/install.sh" --domain $ADMIN --storefront $SHOP | tee /tmp/installed
version_is "$OLD"; sellright status
curl -fsS "https://$ADMIN/" | grep -qi '<div id="root"' || fail "the admin does not answer"
code=$(curl -sS -o /dev/null -w '%{http_code}' "https://$SHOP/"); [ "$code" -lt 500 ] || fail "the shop answers $code"
[ "$(curl -sS -o /dev/null -w '%{redirect_url}' "http://$ADMIN/x")" = "https://$ADMIN/x" ] || fail "no redirect to https"
[ "$(stat -c %a /etc/sellright/sellright.env /etc/sellright/database.env /etc/sellright/recovery-kit.json | xargs)" = "640 600 600" ] || fail "file permissions"
systemctl is-enabled sellright sellright-storefront sellright-backup.timer
[ "$(stat -c %U "/proc/$(systemctl show -p MainPID --value sellright)")" = sellright ] || fail "the service does not run as its own user"
listening=$(ss -Hltn | awk '{print $4}')
grep -qE ':3300$' <<<"$listening" || fail "nothing to look at: port 3300 is not among the listening ones"
if grep -E ':(3300|4100|5432)$' <<<"$listening" | grep -vE '^(127\.0\.0\.1|\[::1\]):'; then fail "an inner port is public"; fi

shell_is 404 "Not open yet" # nobody has claimed it, let alone opened it

step "Claim it in the browser's way"
token=$(sed -n 's/.*setup?token=//p' /tmp/installed); password=rehearsal-$(openssl rand -hex 8)
session=$(curl -fsS -H 'content-type: application/json' -d "$(jq -n --arg t "$token" --arg p "$password" '{token: $t, email: "owner@sellright.test", name: "Owner", password: $p}')" "https://$ADMIN/v1/setup/claim")
sign_in owner@sellright.test "$password" || fail "the owner cannot sign in"
refuses sellright setup-link
echo first > /var/lib/sellright/assets/marker.txt; chown sellright: /var/lib/sellright/assets/marker.txt
[ "$(curl -fsS "https://$ADMIN/assets/marker.txt")" = first ] || fail "a picture does not answer"

step "The public addresses of the installed server, before the shop is open"
echo "AASA_APP_IDS=$APPLE_APP" >> /etc/sellright/sellright.env; sellright restart
public_routes; shell_is 404 "Not open yet"
[ "$(curl -sS -o /dev/null -w '%{http_code}' -H 'Host: elsewhere.example' "https://$ADMIN/")" = 421 ] || fail "another name is served"
refuses curl -sSk -o /dev/null --resolve elsewhere.example:443:127.0.0.1 https://elsewhere.example/
forged_sign_in; [ "$(db "$COUNTED")" = 127.0.0.1 ] || fail "the engine believed a visitor about its address: $(db "$COUNTED")"

step "Open the shop with something to sell"
sh "/releases/download/v$OLD/install.sh" >/dev/null || fail "a claimed shop that is not open yet cannot be installed over"
create() { curl -fsS -H 'content-type: application/json' -H "authorization: Bearer $(jq -r .token <<<"$session")" -H "x-store-slug: $(jq -r .storeSlug <<<"$session")" -d "$2" "https://$ADMIN/v1/admin/$1"; }
product=$(create products '{"name": "Mug", "slug": "mug", "status": "active"}' | jq -r .id)
create "products/$product/variants" '{"sku": "MUG", "name": "Mug", "price": 1200, "onHand": 5}' >/dev/null
# The admin opens a shop once payments and mail work, and this machine has neither.
db "UPDATE store SET config = config || '{\"published\": true}'"
sellright restart
sells() { [ "$(curl -fsS "https://$SHOP/v1/shop/catalog/products" | jq -r '.items[].slug')" = mug ] || fail "the shop does not show its product"; }
sells; shop_is_open; public_routes
sellright maintenance on; shell_is 503 "Back soon"; sellright maintenance off; shop_is_open

step "Installing again changes nothing"
sum=$(sha256sum /etc/sellright/*.env); sh "/releases/download/v$OLD/install.sh" >/dev/null; [ "$sum" = "$(sha256sum /etc/sellright/*.env)" ] || fail "settings changed"
sign_in owner@sellright.test "$password"

step "Back up, also off-site"
sed -i 's|^SELLRIGHT_OFFSITE_REMOTE=.*|SELLRIGHT_OFFSITE_REMOTE=/var/tmp/offsite|' /etc/sellright/sellright.env
set_dir=$(sellright backup --offsite); offsite=/var/tmp/offsite/$(basename "$set_dir"); ls -l "$set_dir" "$offsite"
systemctl start sellright-backup.service; compgen -G "/var/backups/sellright/*-nightly"
cp /etc/sellright/recovery-kit.json /root/kit.json

step "A release that was changed after signing is refused"
refuses sellright update "$TAMPERED"; version_is "$OLD"; open_shop

step "A release that does not work: back on $OLD by itself"
refuses sellright update "$BROKEN"; version_is "$OLD"; open_shop; sign_in owner@sellright.test "$password"
[ "$(readlink /opt/sellright/current)" = "releases/$OLD" ] || fail "the link"

step "Update to $NEW"
sellright update --check | grep "$NEW"; sellright update; version_is "$NEW"; open_shop; sellright status; public_routes; shop_is_open
sign_in owner@sellright.test "$password"; sells; refuses sellright update "$OLD"
[ "$(curl -fsS "https://$ADMIN/assets/marker.txt")" = first ] || fail "a picture is gone"

step "Restore the off-site copy as on another server: other keys, other data"
other=$(openssl rand -hex 32); sed -i "s/^SELLRIGHT_MASTER_KEY=.*/SELLRIGHT_MASTER_KEY=$other/; s/^RECOVERY_KIT_ID=.*/RECOVERY_KIT_ID=other/" /etc/sellright/sellright.env; sellright restart
echo second > /var/lib/sellright/assets/marker.txt; echo extra > /var/lib/sellright/assets/extra.txt; chown sellright: /var/lib/sellright/assets/*
later=$(sellright reset-admin owner@sellright.test | tail -1 | xargs); sign_in owner@sellright.test "$later"
cp -R "$offsite" /var/tmp/changed; printf x >> /var/tmp/changed/assets.tar.gz.enc
refuses sellright restore --kit /root/kit.json --set /var/tmp/changed --yes
[ "$(curl -fsS "https://$ADMIN/assets/marker.txt")" = second ] || fail "a refused set changed something"
sellright restore --kit /root/kit.json --set "$offsite" --yes
version_is "$NEW"; open_shop
[ "$(curl -fsS "https://$ADMIN/assets/marker.txt")" = first ] || fail "the picture was not restored"
[ "$(curl -s -o /dev/null -w '%{http_code}' "https://$ADMIN/assets/extra.txt")" = 404 ] || fail "a later picture stayed"
sign_in owner@sellright.test "$password" || fail "the restored owner cannot sign in"
sells
refuses sign_in owner@sellright.test "$later"
grep -q "^SELLRIGHT_MASTER_KEY=$(jq -r .masterKey /root/kit.json)$" /etc/sellright/sellright.env || fail "the old server's key was not taken over"

step "Answers for programs"
# one FILE CONDITION: the file holds exactly one document of schema 1, and it meets the condition.
one() { jq -es "length == 1 and .[0].schema == 1 and (.[0] | $2)" "$1" >/dev/null || fail "$1: $(cat "$1")"; }
sellright status --json > /tmp/status.json 2> /tmp/status.err || fail "status --json: $(cat /tmp/status.json /tmp/status.err)"
one /tmp/status.json '.healthy and .version == "'"$NEW"'" and .services.sellright == "active"'
sellright update --check --json > /tmp/check.json 2> /tmp/check.err || fail "update --check --json: $(cat /tmp/check.json /tmp/check.err)"
one /tmp/check.json '.updateAvailable == false and .installed == "'"$NEW"'"'
sellright preflight --json > /tmp/preflight.json 2> /tmp/preflight.err || fail "preflight --json: $(cat /tmp/preflight.json /tmp/preflight.err)"
one /tmp/preflight.json '.ok'
cat /tmp/{status,check,preflight}.{json,err} > /tmp/answers.json
settings=$(grep -hE '^[A-Z_]*(SECRET|KEY|URL)=' /etc/sellright/sellright.env /etc/sellright/database.env) || fail "no secrets to compare the answers with"
compared=0 passwords=0
while IFS='=' read -r _ value; do
  password=$(sed -n 's|^postgres://[^:/@]*:\([^@]*\)@.*|\1|p' <<<"$value")
  [ -z "$password" ] || passwords=$((passwords + 1))
  for secret in "$value" "$password"; do
    [ ${#secret} -ge 32 ] || continue
    compared=$((compared + 1))
    ! grep -qF -- "$secret" /tmp/answers.json || fail "an answer holds a secret"
  done
done <<<"$settings"
[ "$compared" -gt 0 ] && [ "$passwords" = 2 ] || fail "compared $compared secrets and found $passwords database passwords"
systemctl stop sellright; if sellright status --json > /tmp/stopped.json; then fail "a stopped service counts as healthy"; fi
one /tmp/stopped.json '.healthy == false and (.problem | length > 0)'
mv /etc/sellright/sellright.env /tmp/away.env; mkdir /etc/sellright/sellright.env # there, and nothing that can be read
answer() { sellright "$@" --json > /tmp/answer.json 2>/tmp/answer.err && code=0 || code=$?; jq -es 'length == 1 and .[0].schema == 1' /tmp/answer.json >/dev/null || fail "$* --json: exit $code, $(cat /tmp/answer.json /tmp/answer.err)"; }
for command in status preflight; do
  answer $command; [ "$code" = 1 ] && jq -e '.problem | length > 0' /tmp/answer.json >/dev/null || fail "$command without readable settings: exit $code, $(cat /tmp/answer.json)"
done
answer update --check; [ "$code" = 0 ] || fail "looking for an update needs no settings: exit $code, $(cat /tmp/answer.json)"
rmdir /etc/sellright/sellright.env; mv /tmp/away.env /etc/sellright/sellright.env
systemctl start sellright; for _ in $(seq 60); do sellright status >/dev/null 2>&1 && break; sleep 1; done; sellright status

step "Settings that do not work are refused while the shop runs"
cp /etc/sellright/sellright.env /tmp/good; sed -i 's/^PORT=.*/PORT=none/' /etc/sellright/sellright.env; refuses sellright restart; version_is "$NEW"
cat /tmp/good > /etc/sellright/sellright.env; sellright restart; version_is "$NEW"
[ "$(sellright version)" = "$NEW" ]

echo; echo "REHEARSED: install, claim, backup, refusal, roll-back, update, restore on $(. /etc/os-release; echo "$PRETTY_NAME") $(uname -m)"
