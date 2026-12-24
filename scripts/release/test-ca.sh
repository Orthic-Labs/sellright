#!/usr/bin/env bash
# shellcheck disable=SC2034
# A certificate authority for tests (pebble) on this machine, trusted by it. Sourced by the rehearsals; needs root or sudo.
#   test_ca RELEASES [sudo]      RELEASES holds pebble, from rehearse.sh. The directory is then $TEST_CA.
TEST_CA=https://localhost:14000/dir
test_ca() {
  local as=${2:-} dir; dir=$(mktemp -d); chmod 755 "$dir"
  openssl req -x509 -newkey rsa:2048 -nodes -days 2 -keyout "$dir/key.pem" -out "$dir/api.crt" -subj /CN=localhost -addext subjectAltName=DNS:localhost 2>/dev/null
  cat > "$dir/config.json" <<J
{"pebble": {"listenAddress": "127.0.0.1:14000", "managementListenAddress": "127.0.0.1:15000", "certificate": "$dir/api.crt",
 "privateKey": "$dir/key.pem", "httpPort": 80, "tlsPort": 443, "ocspResponderURL": "", "externalAccountBindingRequired": false}}
J
  install -m 755 "$1/pebble" "$dir/pebble"
  TEST_CA_LOG=$dir/log
  PEBBLE_VA_NOSLEEP=1 "$dir/pebble" -config "$dir/config.json" >"$TEST_CA_LOG" 2>&1 &
  for _ in $(seq 50); do curl -fsk https://localhost:15000/roots/0 -o "$dir/root.crt" && break; sleep 0.2; done
  $as cp "$dir/api.crt" /usr/local/share/ca-certificates/pebble-api.crt
  $as cp "$dir/root.crt" /usr/local/share/ca-certificates/pebble-root.crt
  $as update-ca-certificates >/dev/null 2>&1
}
