#!/usr/bin/env bash
# Builds four small-numbered releases of this commit, signed with a key made here, for rehearse-host.sh and rehearse-docker.sh:
# 0.0.1, 0.0.2 (the newest), 0.0.3 (answers as another version, so it never becomes ready), 0.0.4 (changed after signing).
#   rehearse.sh OUT      needs build.sh web first, and cosign
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); mkdir -p "$1"; out=$(cd "$1" && pwd)
arch=$(uname -m); arch=${arch/x86_64/amd64}; arch=${arch/aarch64/arm64}
export COSIGN_PASSWORD=''
(cd "$out" && cosign generate-key-pair >/dev/null 2>&1)
export SELLRIGHT_TEST_TRUST="--key /releases/cosign.pub --insecure-ignore-tlog=true"
make() { # VERSION: build, sign, and give install.sh the test key
  local dir=$out/download/v$1
  "$here/build.sh" pack "$1" "$dir" "$arch"
  (cd "$dir" && cosign sign-blob --yes --key "$out/cosign.key" --use-signing-config=false --tlog-upload=false --bundle SHA256SUMS.sigstore.json SHA256SUMS >/dev/null)
  python3 - "$dir/install.sh" <<'P'
import re, sys
path = sys.argv[1]; text = open(path).read()
text, n = re.subn(r'--certificate-identity .*?\\\n\s*--certificate-oidc-issuer \S+ \\\n', '--key /releases/cosign.pub --insecure-ignore-tlog=true \\\\\n', text)
assert n == 1; open(path, 'w').write(text)
P
}
make 0.0.1; make 0.0.2
ENGINE_VERSION=0.0.0 make 0.0.3
make 0.0.4; printf x >> "$out/download/v0.0.4/sellright_0.0.4_linux_$arch.tar.gz"
mkdir -p "$out/latest/download" "$out/docker"; echo 0.0.2 > "$out/latest/download/VERSION"
for v in 0.0.1 0.0.2; do mv "$out/download/v$v.docker" "$out/docker/v$v.docker"; done
rm -rf "$out"/download/*.docker "$out/cosign.key"
declare -A pebble=([amd64]=7e33cf3e426b67e9e647c44e8cc91683caa8ab331f7a99e5e27fcee291c4c7e2 [arm64]=1dc8fa9b1dd68529eb62fe685d3a40d5929cea8a17fefbff0940aed0901a1a47)
curl -fsSL --retry 3 -o "$out/pebble.tar.gz" "https://github.com/letsencrypt/pebble/releases/download/v2.10.3/pebble-linux-$arch.tar.gz"
echo "${pebble[$arch]}  $out/pebble.tar.gz" | sha256sum -c --quiet -
tar -xzf "$out/pebble.tar.gz" -C "$out" --strip-components 3 "pebble-linux-$arch/linux/$arch/pebble"; rm "$out/pebble.tar.gz"
touch "$out/disposable"; ls -lh "$out"/download/*
