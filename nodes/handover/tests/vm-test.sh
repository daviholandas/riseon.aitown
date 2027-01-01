#!/usr/bin/env bash
# Full installation rehearsal of the handover node (VPS 2) on a local KVM virtual machine.
#
# Everything is disposable and runs in rootless podman: qemu (with /dev/kvm), a Headscale using the repository ACL,
# and a controller that plays the operator's workstation (ansible, SSH, Tailscale, a git server with a throwaway
# deploy repository made from deploy-example). Nothing is installed on this machine, its firewall and network are
# not touched, and no real key, secret or server is used.
#
# The only deviation from production: Caddy uses its internal CA instead of ACME (TLS-ALPN / DNS-01).
#
# Usage:  vm-test.sh            everything, then clean up
#         KEEP=1 vm-test.sh     keep the lab for debugging
#         vm-test.sh run <lab> <step...>   run steps again against a kept lab (see STEPS below)
#         vm-test.sh down <lab>            remove a kept lab
# Needs: podman, /dev/kvm, /dev/net/tun, curl, jq, go (with this module downloaded), sops, age-keygen.
# SC2016,SC2029: remote commands expand on the far side. SC2034: the sourced vm/*.sh files use these variables.
# shellcheck disable=SC2016,SC2029,SC2034
set -euo pipefail
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
NODE=$(dirname "$HERE")
REPO=$(cd "$NODE/../.." && pwd)
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
IMAGE_URL=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img
IMAGE_SHA256=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
HS_IMAGE=docker.io/headscale/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8
VM_CPUS=2 VM_MEM_MB=8192 VM_MAC=52:54:00:77:00:10

if [[ ${1:-} == run || ${1:-} == down ]]; then
  MODE=$1 ID=$2
  shift 2
else
  MODE=all ID=aitvm$$
fi
LAB=$CACHE/$ID

fail() { echo "FAIL: $*" >&2; exit 1; }
ctl() { podman exec -i "$ID-ctl" "$@"; }

cleanup() {
  podman rm -f -t 2 "$ID-vm" "$ID-ctl" "$ID-hs" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  rm -rf -- "$LAB"
}
if [[ $MODE == down ]]; then
  cleanup
  exit 0
fi

# ---- results -----------------------------------------------------------------------------------------------------
# step <id> <function>: run it with errexit in a subshell, keep its log, record PASS/FAIL/SKIP and the time.
step() {
  local id=$1 fn=$2 start=$SECONDS rc status
  set +e
  (set -Eeuo pipefail; trap 'echo "FAIL: command failed: ${BASH_COMMAND:0:200}"' ERR; "$fn") >"$LAB/logs/$id.log" 2>&1
  rc=$?
  set -e
  case $rc in 0) status=PASS ;; 75) status=SKIP ;; *) status=FAIL ;; esac
  printf '%s\t%s\t%ss\n' "$id" "$status" "$((SECONDS - start))" >>"$LAB/results.tsv"
  echo "== $status $id ($((SECONDS - start))s)"
  grep -E '^(ok|note|FAIL|SKIP):' "$LAB/logs/$id.log" || true
  [[ $status != FAIL ]] || tail -n 25 "$LAB/logs/$id.log" | sed 's/^/   | /'
}

# shellcheck source=vm/lab.sh
. "$HERE/vm/lab.sh"
# shellcheck source=vm/checks.sh
. "$HERE/vm/checks.sh"
# shellcheck source=vm/apps.sh
. "$HERE/vm/apps.sh"

# STEPS in order. The order matters: the reboot proof comes after the applications are running.
STEPS=(playbook a-lockdown e-updates f-second-run legacy-guard b-ingress
  boot-window c-docker-nftables
  d-reboot-bare g-apps g-signed
  h-rollback i-policy g-removed g-drift j-backup
  d-reboot b-ingress-after-reboot c-after-reboot)
# ONLY="playbook boot-window" runs a subset on a new lab (debugging).
[[ -z ${ONLY:-} ]] || read -ra STEPS <<<"$ONLY"
fn_of() {
  case $1 in
    playbook) echo check_playbook ;;
    a-lockdown) echo check_lockdown ;;
    legacy-guard) echo check_legacy_guard ;;
    boot-window) echo check_boot_window ;;
    b-ingress*) echo check_ingress ;;
    c-*) echo check_docker ;;
    d-reboot*) echo check_reboot ;;
    e-updates) echo check_updates ;;
    f-second-run) echo check_idempotent ;;
    g-apps) echo app_deploy ;;
    g-signed) echo app_signed ;;
    g-removed) echo app_removed ;;
    g-drift) echo app_drift ;;
    h-rollback) echo app_rollback ;;
    i-policy) echo app_policy ;;
    j-backup) echo app_backup ;;
    *) fail "unknown step $1" ;;
  esac
}

if [[ $MODE == run ]]; then
  [[ -d $LAB ]] || fail "no kept lab $ID"
  load_state
  build_tools
  lab_sync
  for s in "$@"; do step "$s" "$(fn_of "$s")"; done
  exit 0
fi

# Not for `run`: a kept lab stays until `down`.
if [[ ${KEEP:-0} == 1 ]]; then
  trap 'echo "lab kept: '"$ID"' ($LAB)"' EXIT
else
  trap cleanup EXIT
fi
T0=$SECONDS
lab_up
for s in "${STEPS[@]}"; do
  step "$s" "$(fn_of "$s")"
  # Without a converged host nothing after this can be judged.
  if [[ $s == playbook ]] && grep -q $'^playbook\tFAIL' "$LAB/results.tsv"; then break; fi
  load_state
done
echo
echo "== summary (total $((SECONDS - T0))s)"
column -t "$LAB/results.tsv"
! grep -q $'\tFAIL\t' "$LAB/results.tsv"
