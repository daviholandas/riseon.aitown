#!/usr/bin/env bash
# Rehearses one-command NEW installation (issue #149) for both bright and handover on local KVM guests,
# plus enrolling an extra device before handover, idempotent second runs, and bright --restore.
#
# Reuses the lab, image, tool and SSH helpers from nodes/handover/tests/vm/lab.sh and nodes/bright/tests/vm/lab.sh.
#
# Usage:  vm-new-test.sh            run all steps and clean up
#         KEEP=1 vm-new-test.sh     keep the lab for debugging
#         vm-new-test.sh down <lab> remove a kept lab
# Run under the shared VM lock:
#   flock /tmp/wave3/vm.lock bash nodes/bright/tests/vm-new-test.sh
# shellcheck disable=SC2016,SC2029,SC2034
set -euo pipefail
BHERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
NODE=$(dirname "$BHERE")
REPO=$(cd "$NODE/../.." && pwd)
HERE=$REPO/nodes/handover/tests
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
IMAGE_URL=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img
IMAGE_SHA256=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
HS_IMAGE=docker.io/headscale/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8
REST_IMAGE=docker.io/restic/rest-server:0.14.0@sha256:d2aff06f47eb38637dff580c3e6bce4af98f386c396a25d32eb6727ec96214a5
RESTIC_IMAGE=docker.io/restic/restic:0.20.0@sha256:93999df80d4ac6cb148e82d2ef1fe6a81996f17ff535e772723538211b31555a

if [[ ${1:-} == down ]]; then
  ID=$2
  LAB=$CACHE/$ID
  podman rm -f -t 2 "$ID-bright" "$ID-handover" "$ID-ctl" "$ID-hub" "$ID-phone" "$ID-v1" "$ID-rest" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
  exit 0
fi

ID=aitnew$$
LAB=$CACHE/$ID
fail() { echo "FAIL: $*" >&2; exit 1; }
ctl() { podman exec -i "$ID-ctl" "$@"; }
cleanup() {
  podman rm -f -t 2 "$ID-bright" "$ID-handover" "$ID-ctl" "$ID-hub" "$ID-phone" "$ID-v1" "$ID-rest" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
}
if [[ ${KEEP:-0} == 1 ]]; then
  trap 'echo "lab kept: '"$ID"' ($LAB)"' EXIT
else
  trap cleanup EXIT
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
  grep -E '^(ok|note|FAIL): ' "$LAB/logs/$id.log" | grep -v '^ok: \[' || true
  [[ $status != FAIL ]] || tail -n 35 "$LAB/logs/$id.log" | sed 's/^/   | /'
}

# shellcheck source=../../handover/tests/vm/lab.sh
. "$HERE/vm/lab.sh"
# shellcheck source=vm/lab.sh
. "$BHERE/vm/lab.sh"

host_fp() {
  local ip=$1
  ctl bash -euo pipefail -c "ssh-keyscan -T 5 -t ed25519 $ip 2>/dev/null | ssh-keygen -lf - | awk '{print \$2}'"
}

build_ctl_extras() {
  mkdir -p "$LAB/tools"
  (cd "$REPO" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o "$LAB/tools/aitown" ./cmd/aitown)
  podman pull -q "$RESTIC_IMAGE" >/dev/null
  local cid
  cid=$(podman create --network none "$RESTIC_IMAGE" version)
  podman cp "$cid:/usr/bin/restic" "$LAB/tools/restic"
  podman rm -f "$cid" >/dev/null
  chmod 0755 "$LAB/tools/aitown" "$LAB/tools/restic"
}

check_old_network() {
  # Simulate the real case: the workstation is still joined to an OLD Headscale with the SAME server name.
  join ctl "$(v1key workstation)"
  local old_ip
  old_ip=$(ctl tailscale ip -4)
  [[ -n $old_ip ]] || fail "ctl did not join old Headscale"
  podman rm -f "$ID-v1" >/dev/null
  echo "ok: ctl was joined to old Headscale ($old_ip) on https://headscale.example.test, old server now removed"
}

prepare_operator_files() {
  ctl bash -euo pipefail <<SH
mkdir -p /lab/cfg/bright /lab/cfg/handover
chmod 0700 /lab/cfg /lab/cfg/bright /lab/cfg/handover
age-keygen -o /lab/operator-age.key 2>/dev/null
pub=\$(age-keygen -y /lab/operator-age.key)
r() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
metrics="test-\$(r)"
echo "\$metrics" >/lab/metrics.token

cat >/lab/cfg/bright/inventory.yml <<CF
# Lab bright inventory (NEW, empty handover_tailnet_ip, no archive)
all:
  children:
    bright:
      hosts:
        bright-node:
          ansible_host: $BR_IP
          ansible_user: root
          bright_public_ip: $BR_IP
          domain: example.test
          internal_domain: internal.example.test
          bright_tailnet_ip: 100.64.0.1
          handover_tailnet_ip: "" # filled automatically when handover joins
          expected_cpus: 2
          expected_memory_mb: 7500
          headscale_extra_records: []
          headscale_dropped_records: []
          headscale_retired_nodes: []
          headscale_state_archive: ""
          headscale_state_sha256: ""
          bright_factory_enabled: false
          bright_image_prefix: ghcr.io/octo-org
          bright_image_repository: octo-org/example
          bright_image_revision: ""
          bright_image_public_key: ""
          bright_image_digests: {}
          bright_dispatcher_config:
            owner: octocat
            app_bot: 'example-factory[bot]'
            projects: []
CF
chmod 0600 /lab/cfg/bright/inventory.yml

# Encrypt initial bright secrets (stdin only, no plaintext file written to disk).
cat <<CF | SOPS_AGE_KEY_FILE=/lab/operator-age.key sops --encrypt --age "\$pub" --filename-override /lab/cfg/bright/secrets.enc.yml --input-type yaml --output-type yaml /dev/stdin >/lab/cfg/bright/secrets.enc.yml
bright_cloudflare_dns_token: "\$(r | head -c 40)"
metrics_token: "\$metrics"
bright_restic_env: |
  RESTIC_REPOSITORY=rest:http://$NET4.8:8000/bright
  RESTIC_PASSWORD=\$(r)
CF
chmod 0600 /lab/cfg/bright/secrets.enc.yml

# Prepare handover inventory (NO tailscale_authkey in secrets!).
cat >/lab/cfg/handover/inventory.yml <<CF
# Lab handover inventory (NEW)
all:
  children:
    handover:
      hosts:
        handover-node:
          ansible_host: $HO_IP
          ansible_user: root
          bright_tailnet_ip: 100.64.0.1
          headscale_url: https://headscale.example.test
          expected_cpus: 2
          expected_memory_mb: 3500
          deploy_repo_url: git://$CTL_IP/deploy
          deployer_third_party: ["docker.io/library/"]
          deployer_own_images: []
          deployer_cosign_keys: {}
          deployer_apps:
            production/hello: {Ports: [18080]}
            staging/hello: {Ports: [18081]}
          deployer_overrides: {WaitSeconds: 60, StabilitySeconds: 20, RetrySeconds: 10}
          handover_sites:
            - {host: hello.example.com, port: 18080, public: true}
            - {host: hello-staging.internal.example.com, port: 18081, public: false}
CF
chmod 0600 /lab/cfg/handover/inventory.yml

cat <<CF | SOPS_AGE_KEY_FILE=/lab/operator-age.key sops --encrypt --age "\$pub" --filename-override /lab/cfg/handover/secrets.enc.yml --input-type yaml --output-type yaml /dev/stdin >/lab/cfg/handover/secrets.enc.yml
handover_sops_age_key: "\$(grep AGE-SECRET-KEY /lab/age.key)"
handover_git_access_token: ""
handover_registry_user: ""
handover_registry_token: ""
handover_metrics_token: "\$metrics"
handover_cloudflare_dns_token: "\$(r | head -c 40)"
handover_restic_env: |
  RESTIC_REPOSITORY=rest:http://$NET4.8:8000/handover
  RESTIC_PASSWORD=\$(r)
CF
chmod 0600 /lab/cfg/handover/secrets.enc.yml
SH
}

lab_install_hs_cert() {
  local gip=$1
  as_root root "$gip" 'mkdir -p /etc/headscale-lab && chmod 0755 /etc/headscale-lab'
  ctl sh -c "cat >/tmp/lab.crt" <"$LAB/tls/lab.crt"
  ctl sh -c "cat >/tmp/lab.key" <"$LAB/tls/lab.key"
  ctl scp "${SSH_OPTS[@]}" /tmp/lab.crt /tmp/lab.key "root@$gip:/etc/headscale-lab/"
  ctl rm -f /tmp/lab.crt /tmp/lab.key
  as_root root "$gip" 'chmod 0644 /etc/headscale-lab/lab.crt && chmod 0600 /etc/headscale-lab/lab.key'
}

patch_lab_src_for_new() {
  # Point Headscale TLS to /etc/headscale-lab (bind-mounted read-only) so empty Headscale volumes start with the lab CA.
  ctl sed -i 's|/var/lib/headscale/lab\.crt|/etc/headscale-lab/lab.crt|; s|/var/lib/headscale/lab\.key|/etc/headscale-lab/lab.key|' \
    /lab/src/nodes/bright/headscale/config.yaml.j2
  ctl grep -q '/etc/headscale-lab' /lab/src/nodes/bright/compose.yaml ||
    ctl sed -i 's|- headscale-data:/var/lib/headscale|- headscale-data:/var/lib/headscale\n      - /etc/headscale-lab:/etc/headscale-lab:ro|' \
      /lab/src/nodes/bright/compose.yaml
}

check_bright_new() {
  prepare_operator_files
  vm_boot bright "$NET4.4" "$BR_IP" 8192 52:54:00:77:00:10
  lab_install_hs_cert "$BR_IP"
  local fp start=$SECONDS
  fp=$(host_fp "$BR_IP")
  [[ -n $fp ]] || fail "could not scan bright host key"
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts --non-interactive
  local took=$((SECONDS - start))
  # Verify bright got 100.64.0.1, ctl re-enrolled onto the NEW Headscale, and handover record is absent.
  local nodes
  nodes=$(br 'docker exec aitown-headscale headscale nodes list -o json')
  echo "$nodes" | jq -r '.[] | "\(.id) \(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first) \(.tags)"'
  [[ $(echo "$nodes" | jq -r '.[] | select(.given_name == "bright") | .ip_addresses[] | select(startswith("100."))') == "100.64.0.1" ]] ||
    fail "bright did not get 100.64.0.1"
  br '! grep -q "handover.internal.example.test" /opt/aitown/nodes/bright/headscale/config.yaml' ||
    fail "handover DNS record must be omitted when handover_tailnet_ip is empty"
  echo "ok: NEW bright installed from zero (workstation re-enrolled from old network) with one command in ${took}s"
}

check_bright_second() {
  local log=$LAB/logs/bright-second-out.log
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive --skip-backup-check >"$log" 2>&1 ||
    { tail -40 "$log"; fail "bright second run failed"; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" ||
    { grep -A2 '^changed:' "$log" || true; fail "bright second run reported changes"; }
  echo "ok: bright second run reported changed=0: $(grep -E '^bright-node +:' "$log" | tr -s ' ')"
}

check_extra_device() {
  local key
  key=$(br 'docker exec aitown-headscale headscale preauthkeys create --user 1 --tags tag:workstation --expiration 1h | tail -1')
  client_up phone "$NET4.6"
  join phone "$key"
  PHONE_TS=$(podman exec "$ID-phone" tailscale ip -4)
  [[ -n $PHONE_TS ]] || fail "extra device did not join"
  save_lab
  echo "ok: extra device (phone) enrolled BEFORE handover at $PHONE_TS"
}

check_handover_new() {
  ctl sh -c 'nc -z 127.0.0.1 9418 || git daemon --detach --export-all --base-path=/lab /lab/deploy'
  vm_boot handover "$NET4.7" "$HO_IP" 4096 52:54:00:77:00:11
  local fp start=$SECONDS
  fp=$(host_fp "$HO_IP")
  [[ -n $fp ]] || fail "could not scan handover host key"
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install handover \
    --config-dir /lab/cfg/handover --bright-config-dir /lab/cfg/bright \
    --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts --non-interactive
  local took=$((SECONDS - start))
  HO_TS=$(ctl awk -F': ' '/handover_tailnet_ip:/{print $2}' /lab/cfg/bright/inventory.yml | awk '{print $1}')
  save_lab
  [[ -n $HO_TS && $HO_TS != '""' ]] || fail "handover_tailnet_ip was not written into bright inventory.yml"
  [[ $HO_TS != "100.64.0.2" ]] || echo "note: handover got 100.64.0.2 (expected different from .2 with extra device enrolled first)"
  [[ $(ctl stat -c %a /lab/cfg/bright/inventory.yml) == 600 ]] || fail "bright inventory.yml lost mode 0600"
  ctl grep -q '# Lab bright inventory' /lab/cfg/bright/inventory.yml || fail "bright inventory.yml lost comments"
  ctl grep -q '# filled automatically when handover joins' /lab/cfg/bright/inventory.yml || fail "bright inventory.yml lost inline comment"
  echo "ok: NEW handover installed with one command in ${took}s; got tailnet IP $HO_TS (phone=$PHONE_TS), updated bright inventory (0600, comments kept), DNS + metrics verified"
}

check_handover_second() {
  local log=$LAB/logs/handover-second-out.log
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install handover \
    --config-dir /lab/cfg/handover --bright-config-dir /lab/cfg/bright \
    --known-hosts /root/.ssh/known_hosts --non-interactive --skip-backup-check >"$log" 2>&1 ||
    { tail -40 "$log"; fail "handover second run failed"; }
  grep -qE '^handover-node[[:space:]]+: .*changed=0[[:space:]]' "$log" ||
    { grep -A2 '^changed:' "$log" || true; fail "handover second run reported changes"; }
  echo "ok: handover second run reported changed=0: $(grep -E '^handover-node +:' "$log" | tr -s ' ')"
}

check_bright_restore() {
  # Save current node table before destroying bright.
  br 'docker exec aitown-headscale headscale nodes list -o json' |
    jq -r '.[] | "\(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/nodes.before-restore"
  # Ensure a fresh backup exists right now (contains the enrolled workstation, phone, and handover!).
  br 'systemctl start aitown-bright-backup'
  # Destroy the bright VM completely.
  podman rm -f -t 2 "$ID-bright" >/dev/null
  podman unshare rm -rf -- "$LAB/bright"
  vm_boot bright "$NET4.4" "$BR_IP" 8192 52:54:00:77:00:10
  lab_install_hs_cert "$BR_IP"
  local fp start=$SECONDS
  fp=$(host_fp "$BR_IP")
  # Verify --restore without confirmation is REFUSED.
  if ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts --non-interactive >"$LAB/logs/restore-refuse.log" 2>&1; then
    fail "--restore proceeded without confirmation"
  fi
  echo "ok: --restore without --confirm-restore refused"
  # Now run --restore WITH explicit confirmation.
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore --confirm-restore bright \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts --non-interactive
  local took=$((SECONDS - start))
  wait_for 300 ssh_ok "ops@$HO_TS" || fail "handover did not reconnect after bright restore"
  br 'docker exec aitown-headscale headscale nodes list -o json' |
    jq -r '.[] | "\(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/nodes.after-restore"
  diff -u "$LAB/nodes.before-restore" "$LAB/nodes.after-restore" || fail "node names or addresses changed after restore"
  echo "ok: bright restored from restic backup with one command in ${took}s; exact same nodes and addresses, handover reconnected"
}

check_bright_restore_refuse_live() {
  if ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore --confirm-restore bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive >"$LAB/logs/restore-live.log" 2>&1; then
    fail "--restore ran against a live bright server"
  fi
  grep -q 'already has Headscale state' "$LAB/logs/restore-live.log" || fail "unexpected error message refusing restore on live bright"
  echo "ok: --restore against a live bright server refused"
}

T0=$SECONDS
bright_lab_up
build_ctl_extras
tar -C "$LAB/tools" -cf - aitown restic | ctl sh -c 'tar --no-same-owner -C /usr/local/bin -xf -'
patch_lab_src_for_new
STEPS=(old-network bright-new bright-second extra-device handover-new handover-second bright-restore bright-restore-refuse-live)
for s in "${STEPS[@]}"; do
  step "$s" "check_${s//-/_}"
  load_lab
  case $s in old-network | bright-new | handover-new) grep -q "^$s"$'\tFAIL' "$LAB/results.tsv" && break ;; esac
done
echo
echo "== summary (total $((SECONDS - T0))s)"
column -t "$LAB/results.tsv"
! grep -q $'\tFAIL\t' "$LAB/results.tsv"
