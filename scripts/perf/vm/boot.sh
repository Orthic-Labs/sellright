#!/usr/bin/env bash
# Boots a Debian 13 cloud image under KVM with exactly 1 vCPU and 2048 MiB and leaves it running, for measure.mjs. The guest
# gets the engine builds, scripts/perf and PostgreSQL 17 from the source the installer uses. Needs /dev/kvm, qemu-system-x86,
# qemu-utils and cloud-image-utils. Run from the repository root.
#   scripts/perf/vm/boot.sh <work directory> <engine before> <engine after> <host CPUs for the VM, e.g. 0,1>
set -euo pipefail
work=$1 before=$(realpath "$2") after=$(realpath "$3") cpus=$4
[ -w /dev/kvm ] || { echo "no usable /dev/kvm"; exit 1; }
mkdir -p "$work" && cd "$work" && work=$(pwd) && cd - > /dev/null
image=debian-13-genericcloud-amd64.qcow2
url=https://cloud.debian.org/images/cloud/trixie/latest
curl -fsSL --retry 3 -o "$work/$image" "$url/$image"
curl -fsSL --retry 3 -o "$work/SHA512SUMS" "$url/SHA512SUMS"
(cd "$work" && grep " $image\$" SHA512SUMS | sha512sum -c -)
qemu-img create -q -f qcow2 -b "$work/$image" -F qcow2 "$work/disk.qcow2" 12G
ssh-keygen -q -t ed25519 -N '' -f "$work/key"
cat > "$work/user-data" <<CLOUD
#cloud-config
users:
  - name: perf
    sudo: 'ALL=(ALL) NOPASSWD:ALL'
    shell: /bin/bash
    ssh_authorized_keys: ['$(cat "$work/key.pub")']
write_files: # guest.sh runs only where this is
  - path: /etc/sellright-perf-vm
    content: "sellright-perf-vm\\n"
    permissions: '0644'
CLOUD
printf 'instance-id: perf\nlocal-hostname: perfvm\n' > "$work/meta-data"
cloud-localds "$work/seed.img" "$work/user-data" "$work/meta-data"
taskset -c "$cpus" qemu-system-x86_64 -enable-kvm -cpu host -smp 1 -m 2048 -display none -daemonize -pidfile "$work/qemu.pid" \
  -serial "file:$work/console.log" \
  -drive "file=$work/disk.qcow2,if=virtio,cache=none,aio=native" -drive "file=$work/seed.img,if=virtio,format=raw" \
  -netdev user,id=n0,hostfwd=tcp:127.0.0.1:2222-:22,hostfwd=tcp:127.0.0.1:18080-:8080 -device virtio-net-pci,netdev=n0

SSH=(ssh -i "$work/key" -p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR -o ConnectTimeout=5 perf@127.0.0.1)
for i in $(seq 90); do "${SSH[@]}" true 2> /dev/null && break; [ "$i" -lt 90 ] || { tail -50 "$work/console.log"; exit 1; }; sleep 2; done
"${SSH[@]}" 'cloud-init status --wait > /dev/null || true'
"${SSH[@]}" 'set -e
  sudo systemctl stop apt-daily.timer apt-daily-upgrade.timer
  export DEBIAN_FRONTEND=noninteractive
  sudo -E apt-get -qq update
  sudo -E apt-get -qq install -y postgresql-common ca-certificates socat > /dev/null
  sudo -E /usr/share/postgresql-common/pgdg/apt.postgresql.org.sh -y > /dev/null
  sudo -E apt-get -qq install -y postgresql-17 > /dev/null
  mkdir -p perf/bin perf/repo'
tar -c scripts/perf engine/scripts/ci | "${SSH[@]}" 'tar -x -C perf/repo'
"${SSH[@]}" 'cat > perf/bin/engine-before && chmod +x perf/bin/engine-before' < "$before"
"${SSH[@]}" 'cat > perf/bin/engine-after && chmod +x perf/bin/engine-after' < "$after"
echo "VM ready: $(nproc) host CPUs; guest $("${SSH[@]}" 'echo "$(nproc) vCPU, $(grep MemTotal /proc/meminfo), $(uname -r), $(/usr/lib/postgresql/17/bin/postgres --version)"')"
