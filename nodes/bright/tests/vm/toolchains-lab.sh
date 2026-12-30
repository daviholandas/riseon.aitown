#!/usr/bin/env bash
# Disposable 2 vCPU / 8 GB guest with Docker and gVisor that proves the sandbox toolchains with real builds.
#
#   nodes/bright/tests/vm/toolchains-lab.sh up      boot the guest, install Docker + gVisor, load the images, start broker and proxy
#   nodes/bright/tests/vm/toolchains-lab.sh sync    provision /toolchains with the production list (long download)
#   nodes/bright/tests/vm/toolchains-lab.sh proof [stack ...]   restore, build and test inside broker sandboxes
#   nodes/bright/tests/vm/toolchains-lab.sh report  print the measurements recorded so far
#   nodes/bright/tests/vm/toolchains-lab.sh ssh     a root shell on the guest
#   nodes/bright/tests/vm/toolchains-lab.sh down    remove the guest and everything this script created
#
# Needs podman, /dev/kvm, /dev/net/tun and the locally built images (`make bright-images-build`, or the
# sandbox-broker, sandbox-egress-proxy and sandbox-base builds of nodes/bright/compose.build.yaml).
# Every step is separate and repeatable; the state lives in ~/.cache/aitown-vm-test/<id> and in the guest, never
# in /tmp. Nothing outside this lab is touched: no production host, no registry, no real credential.
# shellcheck disable=SC2016,SC2029,SC2034,SC2154
set -euo pipefail
BHERE=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
NODE=$(dirname "$BHERE")
REPO=$(cd "$NODE/../.." && pwd)
HERE=$REPO/nodes/handover/tests
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
IMAGE_URL=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img
IMAGE_SHA256=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
ID=${TOOLCHAINS_LAB_ID:-aitown-toolchains}
LAB=$CACHE/$ID
GUEST=toolchains
MEMORY_MB=8192

fail() { echo "FAIL: $*" >&2; exit 1; }
ctl() { podman exec -i "$ID-ctl" "$@"; }
# shellcheck source=../../../handover/tests/vm/lab.sh
. "$HERE/vm/lab.sh"
# shellcheck source=vm/lab.sh
. "$BHERE/vm/lab.sh"

guest() { as_root root "$GUEST_IP" "$@"; }
guest_script() { guest "/opt/aitown/repo/nodes/bright/tests/vm/toolchains-guest.sh" "$@"; }
save_state() { declare -p NET4 BR_IP CTL_IP GUEST_IP >"$LAB/lab-state.sh"; }
load_state() {
  [[ -f $LAB/lab-state.sh ]] || fail "no lab at $LAB: run '$0 up' first"
  # declare inside a function would make the variables local: force them global.
  . <(sed 's/^declare -- /declare -g /' "$LAB/lab-state.sh")
}

up() {
  [[ -e /dev/kvm && -e /dev/net/tun ]] || fail "needs /dev/kvm and /dev/net/tun"
  mkdir -p "$LAB/logs" "$LAB/empty"
  local pids=() p
  fetch_image >"$LAB/logs/image.log" 2>&1 &
  pids+=($!)
  build_images >"$LAB/logs/build.log" 2>&1 &
  pids+=($!)
  for p in "${pids[@]}"; do wait "$p" || { tail -n 20 "$LAB"/logs/*.log; fail "lab setup"; }; done

  local n
  for n in $(shuf -i 20-250 -n 20); do
    NET4=10.214.$n
    podman network create --subnet "$NET4.0/24" "$ID" >/dev/null 2>&1 && break
    NET4=
  done
  [[ -n $NET4 ]] || fail "no free test subnet"
  BR_IP=$NET4.10 CTL_IP=$NET4.3 GUEST_IP=$NET4.20
  save_state
  lab_certs
  podman run -d --name "$ID-ctl" --hostname workstation --network "$ID" --ip "$CTL_IP" \
    "localhost/$ID-ctl" sleep infinity >/dev/null
  ctl sh -c 'mkdir -p /lab /root/.ssh && ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519'
  vm_boot "$GUEST" "$BR_IP" "$GUEST_IP" "$MEMORY_MB" 52:54:00:77:00:21

  provision
}

# Refreshes the code under test on the guest.
code() {
  guest 'install -d /opt/aitown/repo'
  tar -C "$REPO" --exclude=.git --exclude='*.sops.yaml' -cf - . |
    ctl ssh "${SSH_OPTS[@]}" "root@$GUEST_IP" 'tar -C /opt/aitown/repo -xf -'
}

# Repeatable: refreshes the code, converges Docker and gVisor, reloads the local images and restarts broker and proxy.
provision() {
  code

  # Docker and gVisor from the repository's own role, so the guest runs the production daemon configuration.
  guest 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq &&
    apt-get install -y -qq --no-install-recommends ansible-core jq'
  guest 'cd /opt/aitown/repo && ANSIBLE_ROLES_PATH=ansible/roles \
    ansible-playbook -i localhost, -c local nodes/bright/tests/vm/toolchains-docker.yml'
  guest 'docker info --format "{{json .Runtimes}}" | grep -q runsc' || fail "the guest has no runsc runtime"

  docker save aitown/sandbox-broker:dev aitown/sandbox-egress-proxy:dev aitown/sandbox-base:dev |
    ctl ssh "${SSH_OPTS[@]}" "root@$GUEST_IP" 'docker load'
  guest_script start
  echo "== guest ready at $GUEST_IP"
}

down() {
  podman rm -f -t 2 "$ID-$GUEST" "$ID-ctl" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
}

# Writes the inventory and the playbook that run nodes/bright/ansible/tasks/toolchains.yml against the guest.
prepare_tasks() {
  code
  tar -C "$REPO" -cf - nodes/bright/ansible | ctl sh -c 'mkdir -p /lab/src && tar -C /lab/src -xf -'
  ctl sh -c 'cat >/lab/tc-inv.yml' <<YAML
all:
  hosts:
    bright-node:
      ansible_host: $GUEST_IP
      ansible_user: root
YAML
  local gid
  gid=$(guest 'getent group docker | cut -d: -f3')
  ctl sh -c 'cat >/lab/tc-playbook.yml' <<YAML
---
- name: Toolchain tasks on the disposable guest
  hosts: bright-node
  gather_facts: false
  vars:
    bright_stack_dir: /opt/aitown/repo/nodes/bright
    bright_toolchains_volume: aitown-bright_sandbox-toolchains
    bright_toolchains_min_free_mb: 1024
    bright_image_digests:
      sandbox-base: sha256:0000000000000000000000000000000000000000000000000000000000000000
    bright_factory_compose: >-
      env -i HOME=/root PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
      DOCKER_GID=$gid SANDBOX_BASE_IMAGE=aitown/sandbox-base:dev
      docker compose -p aitown-bright --project-directory /opt/aitown/repo/nodes/bright
      --env-file /opt/aitown/repo/nodes/bright/.env.example
      -f /opt/aitown/repo/nodes/bright/compose.yaml
      -f /opt/aitown/repo/nodes/bright/compose.factory.yaml
      -f /opt/aitown/repo/nodes/bright/compose.build.yaml
      {{ ('-f ' + tc_compose_extra_file) if tc_compose_extra_file is defined else '' }}
    bright_sandbox_tools:
      node: 24.5.0
  tasks:
    - name: Write the inventory additions
      ansible.builtin.include_tasks: /lab/src/nodes/bright/ansible/tasks/toolchains-extra.yml
    - name: Run the toolchain tasks
      ansible.builtin.include_tasks: /lab/src/nodes/bright/ansible/tasks/toolchains.yml
YAML

}

run_tasks() { # extra vars
  set +e
  TASKS_OUT=$(ctl sh -c "cd /lab && ansible-playbook -i /lab/tc-inv.yml /lab/tc-playbook.yml $1" 2>&1)
  TASKS_RC=$?
  set -e
  printf '%s\n' "$TASKS_OUT" >"$LAB/tasks-last.log"
}

# Runs the toolchain tasks once and prints what happened (debugging and ad-hoc runs).
ansible() {
  prepare_tasks
  run_tasks "${1:-}"
  printf '%s\n' "$TASKS_OUT"
  return "$TASKS_RC"
}

# Runs nodes/bright/ansible/tasks/toolchains.yml against the guest, scenario by scenario, and says what happened.
tasks() {
  prepare_tasks
  stamp() { guest 'cat /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/.aitown-stamp 2>/dev/null || echo none'; }
  broker_up() { guest 'docker ps -q --filter name=^aitown-sandbox-broker$ --filter status=running | wc -l'; }

  echo "== 1. primeira execução (volume vazio)"
  guest 'docker volume rm -f aitown-bright_sandbox-toolchains >/dev/null 2>&1 || true'
  run_tasks ""
  [[ $TASKS_RC -eq 0 ]] && echo "ok   primeira execução termina bem" || { echo "FAIL primeira execução (rc=$TASKS_RC)"; tail -n 20 "$LAB/tasks-last.log"; }
  [[ $(stamp) != none ]] && echo "ok   o carimbo ficou no volume" || echo "FAIL o carimbo ficou no volume"
  guest 'test -f /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/mise.toml' &&
    echo "ok   a lista efetiva existe" || echo "FAIL a lista efetiva existe"

  echo "== 2. segunda execução, nada mudou"
  local stamp_before
  stamp_before=$(guest 'stat -c %Y /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/.aitown-stamp')
  run_tasks ""
  [[ $TASKS_RC -eq 0 ]] && echo "ok   segunda execução termina bem" || echo "FAIL segunda execução (rc=$TASKS_RC)"
  grep -qE 'changed=0' <<<"$TASKS_OUT" && echo "ok   segunda execução com changed=0" ||
    { echo "FAIL segunda execução com changed=0"; grep -E 'PLAY RECAP' -A3 <<<"$TASKS_OUT"; }
  [[ $(guest 'stat -c %Y /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/.aitown-stamp') == "$stamp_before" ]] &&
    echo "ok   a segunda execução não rodou o sync" || echo "FAIL a segunda execução não rodou o sync"

  echo "== 3. volume apagado"
  guest 'docker volume rm -f aitown-bright_sandbox-toolchains'
  run_tasks ""
  [[ $TASKS_RC -eq 0 ]] && echo "ok   volume apagado termina bem" || { echo "FAIL volume apagado (rc=$TASKS_RC)"; tail -n 25 "$LAB/tasks-last.log"; }
  [[ $(stamp) != none ]] && echo "ok   volume apagado sincroniza de novo" || echo "FAIL volume apagado sincroniza de novo"

  echo "== 4. falha de rede no sync"
  # The inputs did not change, so the sync only runs when the stamp is gone.
  guest 'rm -f /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/.aitown-stamp'
  guest 'printf "services:\n  sandbox-toolchains-init:\n    dns: [192.0.2.1]\n" > /opt/aitown/repo/nodes/bright/no-dns.yaml'
  run_tasks "-e tc_compose_extra_file=/opt/aitown/repo/nodes/bright/no-dns.yaml"
  [[ $TASKS_RC -ne 0 ]] && echo "ok   a falha de rede falha o playbook" || echo "FAIL a falha de rede falha o playbook"
  grep -q 'the sandbox toolchain sync failed' <<<"$TASKS_OUT" && echo "ok   a mensagem diz que o sync falhou" ||
    echo "FAIL a mensagem diz que o sync falhou"
  grep -q 'a sandbox is running' <<<"$TASKS_OUT" && echo "FAIL a mensagem fala de sandbox" || echo "ok   a mensagem não fala de sandbox"
  [[ $(broker_up) == 1 ]] && echo "ok   o broker que estava no ar voltou" || echo "FAIL o broker que estava no ar voltou"
  guest 'rm -f /opt/aitown/repo/nodes/bright/no-dns.yaml'

  echo "== 5. sandbox ativo"
  guest 'rm -f /var/lib/docker/volumes/aitown-bright_sandbox-toolchains/_data/.aitown-stamp'
  local sandbox
  sandbox=$(guest 'S=$(docker volume inspect -f "{{.Mountpoint}}" aitown-bright_broker-sock)/broker.sock; curl -sS --unix-socket $S -H "Content-Type: application/json" -d "{\"task_id\":\"tc-busy\",\"memory_mb\":256,\"cpus\":0.5,\"ttl_seconds\":600}" http://broker/v1/sandboxes | jq -r .id')
  run_tasks ""
  [[ $TASKS_RC -ne 0 ]] && echo "ok   sandbox ativo falha o playbook" || echo "FAIL sandbox ativo falha o playbook"
  grep -q 'sandbox' <<<"$TASKS_OUT" && echo "ok   a mensagem fala do sandbox" || echo "FAIL a mensagem fala do sandbox"
  grep -q 'Run the toolchain sync' <<<"$TASKS_OUT" && echo "FAIL o sync rodou com sandbox ativo" ||
    echo "ok   o sync não rodou com sandbox ativo"
  [[ $(broker_up) == 1 ]] && echo "ok   o broker voltou" || echo "FAIL o broker voltou"
  guest "S=\$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock; curl -sS -X DELETE --unix-socket \$S http://broker/v1/sandboxes/$sandbox >/dev/null; docker rm -f $sandbox >/dev/null 2>&1 || true"
  echo "== tasks concluídas"
}

case ${1:-} in
  up) up ;;
  provision) load_state; provision ;;
  down) down ;;
  tasks) load_state; tasks ;;
  ansible) shift; load_state; ansible "$@" ;;
  sync|proof|report) command=$1; shift; load_state; guest_script "$command" "$@" ;;
  ssh) load_state; ctl ssh "${SSH_OPTS[@]}" "root@$GUEST_IP" ;;
  run) shift; load_state; guest "$@" ;;
  code) load_state; code ;;
  *) echo "usage: $0 up | provision | tasks | ansible | sync | proof [stack ...] | report | ssh | run <command> | down" >&2; exit 2 ;;
esac
