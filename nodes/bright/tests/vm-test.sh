#!/usr/bin/env bash
# Full rehearsal of the reinstallation of VPS 1 as the bright, on two local KVM guests.
#
# A fictitious V1 (Headscale 0.29.9, nodes hub, handover, workstation, phone) is built first; the handover guest is
# installed with its real playbook and serves a public site. The V1 state is exported, V1 is destroyed, and a fresh
# Ubuntu guest takes its address and is installed with the bright playbook. Everything is disposable and rootless.
#
# Phase 2 uses locally signed images and runs the Bright broker e2e suite inside the runsc-enabled guest.
# Deviations from production: a lab CA instead of ACME (Headscale and Caddy), public DNS replaced by /etc/hosts and a
# restic REST server instead of S3.
#
# Usage:  vm-test.sh            everything, then clean up
#         KEEP=1 vm-test.sh     keep the lab for debugging
#         vm-test.sh run <lab> <step...>   run steps again against a kept lab
#         vm-test.sh down <lab>            remove a kept lab
# Needs: podman, /dev/kvm, /dev/net/tun, curl, jq, openssl, go (with this module downloaded), sops, age-keygen; ~14 GB of RAM.
# shellcheck disable=SC2016,SC2029,SC2034
set -euo pipefail
BHERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
NODE=$(dirname "$BHERE")
REPO=$(cd "$NODE/../.." && pwd)
# The image, tool and SSH helpers are shared with the handover rehearsal.
HERE=$REPO/nodes/handover/tests
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
IMAGE_URL=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img
IMAGE_SHA256=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
HS_IMAGE=docker.io/headscale/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8
REST_IMAGE=docker.io/restic/rest-server:0.14.0@sha256:d2aff06f47eb38637dff580c3e6bce4af98f386c396a25d32eb6727ec96214a5

if [[ ${1:-} == run || ${1:-} == down ]]; then
  MODE=$1 ID=$2
  shift 2
else
  MODE=all ID=aitbr$$
fi
LAB=$CACHE/$ID

fail() { echo "FAIL: $*" >&2; exit 1; }
ctl() { podman exec -i "$ID-ctl" "$@"; }
cleanup() {
  podman rm -f -t 2 "$ID-bright" "$ID-handover" "$ID-ctl" "$ID-hub" "$ID-phone" "$ID-v1" "$ID-rest" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
}
if [[ $MODE == down ]]; then
  cleanup
  exit 0
fi

step() {
  local id=$1 fn=$2 start=$SECONDS rc status
  set +e
  (set -Eeuo pipefail; trap 'echo "FAIL: command failed: ${BASH_COMMAND:0:200}"' ERR; "$fn") >"$LAB/logs/$id.log" 2>&1
  rc=$?
  set -e
  case $rc in 0) status=PASS ;; *) status=FAIL ;; esac
  printf '%s\t%s\t%ss\n' "$id" "$status" "$((SECONDS - start))" >>"$LAB/results.tsv"
  echo "== $status $id ($((SECONDS - start))s)"
  grep -E '^(ok|note|FAIL):( |$)' "$LAB/logs/$id.log" || true
  [[ $status != FAIL ]] || tail -n 30 "$LAB/logs/$id.log" | sed 's/^/   | /'
}

# shellcheck source=../../handover/tests/vm/lab.sh
. "$HERE/vm/lab.sh"
# shellcheck source=vm/lab.sh
. "$BHERE/vm/lab.sh"
# shellcheck source=vm/checks.sh
. "$BHERE/vm/checks.sh"
# shellcheck source=vm/factory.sh
. "$BHERE/vm/factory.sh"

# The order matters: each step builds on the state the previous ones left.
STEPS=(v1 export outage handover-reboot bad-archive install reconnect metrics backup reboot second-run factory-images factory factory-e2e disaster final)
# VM_STEPS runs only these in a new lab. install needs outage, handover-reboot and bad-archive before it.
[[ -z ${VM_STEPS:-} ]] || read -ra STEPS <<<"$VM_STEPS"

if [[ $MODE == run ]]; then
  [[ -d $LAB ]] || fail "no kept lab $ID"
  load_lab
  lab_sync_bright
  for s in "$@"; do
    step "$s" "check_${s//-/_}"
    load_lab
    [[ $(tail -n 1 "$LAB/results.tsv" | cut -f2) == PASS ]] || exit 1
  done
  exit 0
fi

if [[ ${KEEP:-0} == 1 ]]; then
  trap 'echo "lab kept: '"$ID"' ($LAB)"' EXIT
else
  trap cleanup EXIT
fi
T0=$SECONDS
bright_lab_up
for s in "${STEPS[@]}"; do
  step "$s" "check_${s//-/_}"
  load_lab
  # Without the V1 fixture or an installed bright nothing after can be judged.
  case $s in v1 | export | install | factory-images) grep -q "^$s"$'\tFAIL' "$LAB/results.tsv" && break ;; esac
done
echo
echo "== summary (total $((SECONDS - T0))s)"
column -t "$LAB/results.tsv"
! grep -q $'\tFAIL\t' "$LAB/results.tsv"
