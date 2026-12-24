#!/usr/bin/env bash
# Unpacks a release's archives the way deploy/docker/Dockerfile expects them, so the images hold the very files of the release.
#   docker-context.sh RELEASE VERSION OUT ARCH...
set -euo pipefail
release=$1 version=$2 out=$3; shift 3
for arch; do
  mkdir -p "$out/$arch/engine" "$out/$arch/web"
  tar -xzf "$release/sellright_${version}_linux_$arch.tar.gz" -C "$out/$arch/engine"
  tar -xzf "$release/sellright-storefront_${version}_linux_$arch.tar.gz" -C "$out/$arch/web"
done
mkdir -p "$out"/data/{assets,downloads,state,catalog}
