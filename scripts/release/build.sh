#!/usr/bin/env bash
# Builds the files of a release.
#
#   build.sh web                        the admin and the storefront, once, into .cache/release/
#   build.sh pack VERSION OUT [ARCH]... the archives, install.sh, VERSION and SHA256SUMS into OUT (ARCH: amd64 arm64)
#
# SELLRIGHT_TEST_TRUST is for the rehearsal alone: the cosign arguments the program checks releases with, in place of this
# repository's release identity. release.yml refuses to run with it.
set -euo pipefail
ROOT=$(cd "$(dirname "$0")/../.." && pwd); CACHE=$ROOT/.cache/release
cd "$ROOT"

NODE=26.15.1
declare -A NODE_ARCH=([amd64]=x64 [arm64]=arm64)
declare -A NODE_SUM=([amd64]=382e7f8a496c242fcfa2063d23d7904cb5b0629a6cb059e26548f047511e41ae [arm64]=47740c479c839dec174bfffccda8207540211c4d33031759fa168472f2fa6420)

web() {
  rm -rf "$CACHE/admin" "$CACHE/storefront"; mkdir -p "$CACHE/storefront"
  pnpm --filter @sellright/shared --filter @sellright/storefront-client build
  pnpm --dir packages/admin build & local admin=$!
  pnpm --filter @sellright/storefront build:runtime
  pnpm --filter @sellright/storefront deploy --legacy --prod "$CACHE/deploy"
  # What the server runs, and nothing of the sources.
  cp -R "$CACHE"/deploy/{package.json,node_modules} packages/storefront/{dist,server} "$CACHE/storefront/"
  rm -rf "$CACHE/deploy"
  wait $admin; cp -R packages/admin/dist "$CACHE/admin"
  if find "$CACHE/storefront" -name '*.node' | grep .; then echo "a native module: the storefront archive is no longer the same for every processor" >&2; exit 1; fi
}

node_for() { # ARCH: the folder of that processor's Node, downloaded once and checked
  local name=node-v$NODE-linux-${NODE_ARCH[$1]}
  if [ ! -x "$CACHE/$name/bin/node" ]; then
    curl -fsSL --retry 3 -o "$CACHE/$name.tar.xz" "https://nodejs.org/dist/v$NODE/$name.tar.xz"
    echo "${NODE_SUM[$1]}  $CACHE/$name.tar.xz" | sha256sum -c --quiet - >&2
    tar -xJf "$CACHE/$name.tar.xz" -C "$CACHE" "$name/bin/node" "$name/LICENSE"
  fi
  echo "$CACHE/$name"
}

archive() { # DIR FILE: the same bytes for the same contents
  tar -C "$1" --sort=name --mtime="@$(git log -1 --format=%ct)" --owner=0 --group=0 --numeric-owner -cf - . | gzip -n > "$2"
}

pack() {
  local version=$1 out=$2; shift 2
  [ $# -gt 0 ] || set -- amd64 arm64
  [[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || { echo "not a version: $version" >&2; exit 2; }
  [ -f "$CACHE/admin/index.html" ] && [ -f "$CACHE/storefront/server/entry.express.js" ] || { echo "run build.sh web first" >&2; exit 2; }
  mkdir -p "$out"; out=$(cd "$out" && pwd)
  local pages=engine/internal/edge/adminui/files module=github.com/Orthic-Labs/sellright/engine/internal arch work tree node
  find "$pages" -mindepth 1 ! -name .keep -delete
  cp -R "$CACHE/admin/." "$pages/"
  local flags="-s -w -X $module/version.Engine=${ENGINE_VERSION:-$version}"
  [ -z "${SELLRIGHT_TEST_TRUST:-}" ] || flags="$flags -X '$module/host.trust=$SELLRIGHT_TEST_TRUST'"
  work=$(mktemp -d)
  for arch; do
    tree=$work/$arch; mkdir -p "$tree/engine" "$tree/web/storefront"
    (cd engine && CGO_ENABLED=0 GOARCH=$arch go build -trimpath -ldflags "$flags" -o "$tree/engine/sellright-engine" ./cmd/sellright-engine)
    cp LICENSE NOTICE "$tree/engine/"
    GOARCH=$arch scripts/release/third-party.sh engine > "$tree/engine/THIRD-PARTY-LICENSES"
    archive "$tree/engine" "$out/sellright_${version}_linux_$arch.tar.gz"
    node=$(node_for "$arch")
    cp -R "$CACHE/storefront/." "$tree/web/storefront/"
    cp "$node/bin/node" "$tree/web/storefront/node"; cp "$node/LICENSE" "$tree/web/storefront/NODE-LICENSE"
    cp LICENSE NOTICE "$tree/web/storefront/"; scripts/release/third-party.sh web > "$tree/web/storefront/THIRD-PARTY-LICENSES"
    archive "$tree/web" "$out/sellright-storefront_${version}_linux_$arch.tar.gz"
  done
  find "$pages" -mindepth 1 ! -name .keep -delete
  rm -rf "$work"
  sed "s/^VERSION=@VERSION@.*/VERSION=$version/" deploy/install.sh > "$out/install.sh"
  grep -q "^VERSION=$version$" "$out/install.sh"
  echo "$version" > "$out/VERSION"
  (cd "$out" && sha256sum -- *.tar.gz install.sh > SHA256SUMS)
}

case "${1:-}" in
  web) web ;;
  pack) shift; pack "$@" ;;
  *) sed -n '2,9p' "$0" >&2; exit 2 ;;
esac
