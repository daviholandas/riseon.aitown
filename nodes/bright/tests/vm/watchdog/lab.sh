#!/usr/bin/env bash
# Start one disposable, uniquely named Ubuntu guest using the Bright lab's pinned base.
# Usage: lab.sh up | lab.sh ssh <lab-directory> [command...] | lab.sh down <lab-directory>
set -euo pipefail
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../../.." && pwd)
cache=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
sha=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
url=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img

case ${1:-} in
  up)
    lab=$(mktemp -d /tmp/aitown-watchdog-vm.XXXXXXXX)
    id=$(basename "$lab")
    id=${id,,}
    trap '"$0" down "$lab"' ERR
    printf 'Lab: %s\n' "$lab"
    image="$cache/images/$sha.img"
    if [[ ! -f $image ]]; then
      image="$lab/base.img"
      curl --fail --silent --show-error --output "$image" "$url"
    fi
    printf '%s  %s\n' "$sha" "$image" | sha256sum -c --quiet
    ssh-keygen -q -t ed25519 -N '' -f "$lab/ssh"
    printf '#cloud-config\ndisable_root: false\nssh_pwauth: false\nssh_authorized_keys: ["%s"]\n' "$(cat "$lab/ssh.pub")" >"$lab/user-data"
    printf 'instance-id: %s\nlocal-hostname: watchdog-lab\n' "$id" >"$lab/meta-data"
    podman build -q -t "localhost/$id-qemu" -f "$repo/nodes/handover/tests/vm/Containerfile.qemu" "$lab"
    podman run -d --name "$id" -p 127.0.0.1::2222 --device /dev/kvm \
      -v "$lab:/lab" -v "$image:/cache/base.img:ro" "localhost/$id-qemu" bash -ec '
        genisoimage -quiet -output /lab/seed.iso -volid cidata -joliet -rock /lab/user-data /lab/meta-data
        qemu-img create -q -f qcow2 -b /cache/base.img -F qcow2 /lab/disk.qcow2 24G
        exec qemu-system-x86_64 -machine q35,accel=kvm -cpu host -smp 2 -m 2048 \
          -drive file=/lab/disk.qcow2,if=virtio,format=qcow2 -drive file=/lab/seed.iso,if=virtio,format=raw,readonly=on \
          -netdev user,id=n0,hostfwd=tcp::2222-:22 -device virtio-net-pci,netdev=n0 \
          -device virtio-rng-pci -display none -serial file:/lab/console.log -monitor none' >/dev/null
    podman port "$id" 2222/tcp | cut -d: -f2 >"$lab/port"
    for _ in $(seq 45); do
      if "$0" ssh "$lab" true 2>/dev/null; then
        "$0" ssh "$lab" cloud-init status --wait
        exit 0
      fi
      sleep 2
    done
    tail -n 30 "$lab/console.log"
    false
    ;;
  ssh)
    lab=$2
    shift 2
    ssh -i "$lab/ssh" -p "$(cat "$lab/port")" -o BatchMode=yes -o ConnectTimeout=3 \
      -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o "UserKnownHostsFile=$lab/known_hosts" root@127.0.0.1 "$@"
    ;;
  down)
    lab=$2
    [[ $lab == /tmp/aitown-watchdog-vm.* && -d $lab ]]
    id=$(basename "$lab")
    id=${id,,}
    podman rm -f -t 2 "$id" >/dev/null 2>&1 || true
    podman rmi "localhost/$id-qemu" >/dev/null 2>&1 || true
    rm -rf -- "$lab"
    ;;
  *) exit 2 ;;
esac
