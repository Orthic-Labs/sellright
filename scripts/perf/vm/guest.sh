#!/usr/bin/env bash
# What measure.mjs runs inside the VM: the cluster (../db.sh), the data, and the engine under test.
#   guest.sh setup <products> <customers> <orders> [worst: 0|1]    ADMIN_PASSWORD in the environment
#   guest.sh start before|after                       a fresh copy of the same data, then that engine
#   guest.sh stop | data <what> | mark | memory <since> | settings | end
set -euo pipefail
# Every command runs sudo, a database server or kill: only inside the VM boot.sh made, which its cloud-init marks.
VM=/etc/sellright-perf-vm
[ -f "$VM" ] && [ ! -L "$VM" ] && [ "$(stat -c %u "$VM")" = 0 ] && [ "$(cat "$VM")" = sellright-perf-vm ] ||
  { echo "guest.sh: refusing: this is not the VM boot.sh made ($VM)" >&2; exit 3; }
HERE=$(cd "$(dirname "$0")/.." && pwd) # scripts/perf
S=$HOME/perf/state
BIN=$HOME/perf/bin
db() { PERF_CLUSTER=$(cat "$S/cluster") "$HERE/db.sh" "$@"; }

case $1 in
  setup)
    mkdir -p "$S/assets" "$S/downloads"
    TMPDIR=$S "$HERE/db.sh" init > "$S/cluster" # on disk: Debian keeps /tmp in memory
    db template "$BIN/engine-after" # both builds hold the same migrations
    db create perf_seed_test
    db seed perf_seed_test "$2" 6 "$3" "$4" "${5:-0}"
    env NODE_ENV=test DATABASE_URL="$(db url sellright perf_seed_test)" BOOTSTRAP_STORE_SLUG=phase0-shop ADMIN_EMAIL=perf@phase0.invalid \
      ADMIN_PASSWORD="$ADMIN_PASSWORD" STOREFRONT_URL=http://localhost:4300 "$BIN/engine-after" bootstrap > /dev/null
    # stand-ins run beside the load generator; the engine takes a fake provider on loopback only
    for port in 4444 4425; do nohup socat "TCP-LISTEN:$port,bind=127.0.0.1,fork,reuseaddr" "TCP:10.0.2.2:$port" > /dev/null 2>&1 < /dev/null & done
    nohup bash -c "while :; do
        rss=\$(awk '/^VmRSS/ {print \$2}' /proc/\$(cat $S/engine.pid 2>/dev/null || echo none)/status 2>/dev/null)
        awk -v t=\$(date +%s) -v rss=\${rss:-0} '/^MemAvailable/ {a=\$2} /^SwapTotal/ {st=\$2} /^SwapFree/ {sf=\$2} END {print t, a, st, st-sf, rss}' /proc/meminfo
        sleep 1
      done" > "$S/memory.log" 2> /dev/null < /dev/null & ;;
  data)
    case $2 in
      slugs) db q perf_seed_test 'SELECT slug FROM product ORDER BY slug' ;;
      skus) db q perf_seed_test 'SELECT v.sku FROM product_variant v JOIN stock s ON s.variant_id = v.id WHERE s.on_hand > 1000 ORDER BY v.sku' ;;
    esac ;;
  start)
    db drop perf_arm_test
    db create perf_arm_test perf_seed_test
    url=$(db url sellright_app perf_arm_test)
    cd "$S"
    nohup env -i PATH=/usr/bin:/bin HOME="$S" NODE_ENV=test HOST=0.0.0.0 PORT=8080 JOBS_ENABLED=1 DATABASE_URL="$url" \
      STOREFRONT_URL=http://localhost:4300 METRICS_ACCESS=loopback RATE_LIMIT_BACKEND=postgres TRUSTED_PROXY_CIDRS=10.0.2.2/32 \
      STRIPE_SECRET_KEY_TEST=sk_test_perf_fake STRIPE_PUBLISHABLE_KEY_TEST=pk_test_perf_fake STRIPE_WEBHOOK_SECRET_TEST=whsec_perf_fake \
      HARNESS_FAKE_PROVIDER=http://127.0.0.1:4444 SMTP_ENABLED=true SMTP_HOST=127.0.0.1 SMTP_PORT=4425 SMTP_FROM=shop@perf.invalid \
      ASSET_DIR="$S/assets" DOWNLOAD_DIR="$S/downloads" DOWNLOAD_URL_SECRET="$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')" \
      "$BIN/engine-$2" worker >> "$S/engine-$2.log" 2>&1 < /dev/null &
    echo $! > "$S/engine.pid"
    for i in $(seq 600); do curl -fs -o /dev/null http://127.0.0.1:8080/v1/readyz 2> /dev/null && exit 0; sleep 0.1; done
    tail -20 "$S/engine-$2.log" >&2; exit 1 ;;
  stop)
    pid=$(cat "$S/engine.pid")
    kill "$pid"
    for i in $(seq 300); do kill -0 "$pid" 2> /dev/null || break; sleep 0.1; done
    ! kill -0 "$pid" 2> /dev/null || kill -9 "$pid"
    rm "$S/engine.pid" ;;
  mark) echo "$(date +%s) $(head -1 /proc/stat)" ;;
  memory) # smallest MemAvailable, swap size, most swap used, largest engine RSS since a mark, in KiB
    awk -v since="$2" 'BEGIN {min = 1e12} $1 >= since { if ($2 < min) min = $2; st = $3; if ($4 > su) su = $4; if ($5 > rss) rss = $5 } END {print min, st, su + 0, rss + 0}' "$S/memory.log" ;;
  settings) # what differs between the cluster the package made, which the installer uses, and the one under test
    q="SELECT name || ' = ' || setting FROM pg_settings ORDER BY name"
    diff <(sudo -u postgres psql -X -At -d postgres -c "$q") <(db q perf_seed_test "$q") || true
    sudo systemctl stop postgresql 'postgresql@17-main' ;;
  end)
    echo "out-of-memory kills: $(sudo dmesg | grep -ci 'out of memory' || true)"
    db stop ;;
  *) sed -n '2,5p' "$0" >&2; exit 2 ;;
esac
