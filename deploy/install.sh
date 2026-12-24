#!/bin/sh
# Installs SellRight on this server (Ubuntu 22.04, 24.04, 26.04 or Debian 12, 13; x86-64 or ARM64).
#
#   curl -fsSL https://github.com/Orthic-Labs/sellright/releases/latest/download/install.sh | sudo sh -s -- --domain admin.example.com
#
#   --domain NAME      the admin's domain
#   --storefront NAME  also install the storefront, on this domain
#   --email ADDRESS    where the certificate authority may write to you (optional)
#   --no-tls           a proxy in front does HTTPS and passes requests to 127.0.0.1:3300
#
# This script proves one file, the SellRight program, and starts it; the program does the rest. The proof: the checksums of
# the release are signed by the release workflow of this repository, for this version, and the file has that checksum.
set -eu

VERSION=@VERSION@ # written by the release
COSIGN_VERSION=3.1.7
RELEASES="${SELLRIGHT_RELEASES_URL:-https://github.com/Orthic-Labs/sellright/releases}"

die() { printf 'SellRight: %s\n' "$*" >&2; exit 1; }

# Everything is in a function that the last line calls: a download cut off half way does nothing.
main() {
  [ "$(id -u)" -eq 0 ] || die "run this as root: put sudo before sh"
  case "$(uname -s)/$(uname -m)" in
    Linux/x86_64) arch=amd64 cosign_sum=51c91de4d1a42872db0067b48518175e8cb08f6c1d53c21bdc8cb1c552f53afe ;;
    Linux/aarch64) arch=arm64 cosign_sum=c84ae4e7cf6e53144927a255cc74f160d737d916332d2e78eec681ec33b90977 ;;
    *) die "this machine ($(uname -s) $(uname -m)) is not supported" ;;
  esac
  command -v curl >/dev/null || die "curl is needed: apt-get install -y curl"
  umask 077
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  trap 'exit 1' HUP INT TERM

  archive="sellright_${VERSION}_linux_${arch}.tar.gz"
  cosign="cosign-linux-${arch}"
  printf 'Downloading SellRight %s...\n' "$VERSION" >&2
  fetch "https://github.com/sigstore/cosign/releases/download/v${COSIGN_VERSION}/${cosign}" "$cosign"
  printf '%s  %s\n' "$cosign_sum" "${work}/${cosign}" | sha256sum -c --quiet - || die "the signature checker is not the expected file; nothing was installed"
  chmod 700 "${work}/${cosign}"
  for file in SHA256SUMS SHA256SUMS.sigstore.json "$archive"; do
    fetch "${RELEASES}/download/v${VERSION}/${file}" "$file"
  done
  verify || die "the signature does not check out; nothing was installed"
  (cd "$work" && grep -F "  ${archive}" SHA256SUMS | sha256sum -c --quiet -) || die "the download is damaged; nothing was installed"
  mkdir "${work}/program"
  tar -xzf "${work}/${archive}" -C "${work}/program" --no-same-owner
  "${work}/program/sellright-engine" host install --files "$work" "$@"
}

fetch() { curl -fsSL --retry 3 -o "${work}/$2" "$1" || die "cannot download $1"; }

verify() {
  "${work}/${cosign}" verify-blob --bundle "${work}/SHA256SUMS.sigstore.json" \
    --certificate-identity "https://github.com/Orthic-Labs/sellright/.github/workflows/release.yml@refs/tags/v${VERSION}" \
    --certificate-oidc-issuer https://token.actions.githubusercontent.com \
    "${work}/SHA256SUMS" >/dev/null
}

main "$@"
