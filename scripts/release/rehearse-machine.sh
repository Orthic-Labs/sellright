#!/usr/bin/env bash
# Starts a clean machine and runs a script of this folder in it as root.
#   rehearse-machine.sh SYSTEM RELEASES SCRIPT [ARG]...     for example debian:13 out rehearse-host.sh 0.0.1 0.0.2 0.0.3 0.0.4
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd); system=$1 releases=$(cd "$2" && pwd) script=$3; shift 3
docker build -q -t sellright-machine --build-arg SYSTEM="$system" -f "$here/machine.Dockerfile" "$here" >/dev/null
docker run -d --name sellright-machine --privileged --cgroupns private --tmpfs /run --tmpfs /run/lock -v "$releases:/releases:ro" -v "$here:/scripts:ro" sellright-machine >/dev/null
trap 'docker rm -f sellright-machine >/dev/null' EXIT
docker exec sellright-machine sh -c 'for _ in $(seq 100); do state=$(systemctl is-system-running 2>/dev/null); case $state in running|degraded) exit 0;; esac; sleep 0.3; done; systemctl --failed; exit 1'
docker exec sellright-machine bash "/scripts/$script" "$@"
