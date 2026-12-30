#!/usr/bin/env bash
# The toolchain tasks against a fake node: first run, unchanged second run, wiped volume, failed sync and a
# sandbox that is still running. Everything the tasks touch (docker, the compose project, the volume) is a stub
# that records what happened, so the assertions are about the decisions the tasks make.
# shellcheck source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

E=$(mktemp -d)
trap 'rm -rf "$E"' EXIT

mkdir -p "$E/bin" "$E/stack/sandbox" "$E/state/services" "$E/state/volume"
printf '[tools]\ngo = "1.27.5"\n' >"$E/stack/sandbox/mise.toml"
printf '# lock\n' >"$E/stack/sandbox/mise.lock"
printf '[tools]\n' >"$E/stack/sandbox/toolchains-extra.toml"
printf '# pins\n' >"$E/stack/sandbox/dotnet-sdk.sha512"
printf '# pins\n' >"$E/stack/sandbox/rust.sha256"

cat >"$E/bin/docker" <<'SH'
#!/usr/bin/env bash
# Fake docker: only what the toolchain tasks call.
set -euo pipefail
state=$FAKE_STATE
printf 'docker %s\n' "$*" >>"$state/log"
case ${1:-} in
  ps)
    shift
    filter=""
    for a in "$@"; do [[ $a == label=* ]] && filter=${a#label=}; done
    if [[ $filter == "aitown.io/managed-by=sandbox-broker" && -s $state/sandboxes ]]; then cat "$state/sandboxes"; fi
    ;;
  volume)
    # docker volume inspect -f '{{.Mountpoint}}' <name>
    for a in "$@"; do
      if [[ $a == *Mountpoint* ]]; then echo "$state/volume"; break; fi
    done
    ;;
esac
SH
chmod +x "$E/bin/docker"

cat >"$E/bin/compose" <<'SH'
#!/usr/bin/env bash
# Fake compose project: ps/stop/up of the services the tasks manage, and the toolchains init run.
set -euo pipefail
state=$FAKE_STATE
printf 'compose %s\n' "$*" >>"$state/log"
args=("$@")
cmd=""
for a in "$@"; do case $a in ps | stop | start | up | run) cmd=$a; break ;; esac; done
svc=${args[-1]}
case $cmd in
  ps) if [[ -f $state/services/$svc ]]; then echo "cid-$svc"; fi ;;
  stop) rm -f "$state/services/$svc" ;;
  start | up) mkdir -p "$state/services"; touch "$state/services/$svc" ;;
  run)
    : >"$state/at-sync"
    for f in "$state"/services/*; do [[ -e $f ]] && basename "$f" >>"$state/at-sync"; done
    : >"$state/sync-ran"
    if [[ -f $state/sync_fails ]]; then
      echo "ERROR: could not download go@1.27.5: checksum mismatch" >&2
      exit 1
    fi
    fingerprint=""
    for a in "$@"; do [[ $a == AITOWN_TOOLCHAINS_FINGERPRINT=* ]] && fingerprint=${a#AITOWN_TOOLCHAINS_FINGERPRINT=}; done
    printf '%s\n' "$fingerprint" >"$state/volume/.aitown-stamp"
    ;;
esac
SH
chmod +x "$E/bin/compose"

cat >"$E/playbook.yml" <<'YAML'
---
- name: Toolchain tasks against a fake node
  hosts: localhost
  connection: local
  gather_facts: false
  vars:
    bright_stack_dir: "{{ lookup('env', 'FAKE_STACK') }}"
    bright_factory_compose: "{{ lookup('env', 'FAKE_COMPOSE') }}"
    bright_toolchains_volume: aitown-bright_sandbox-toolchains
    bright_toolchains_min_free_mb: 1
    bright_image_digests:
      sandbox-base: sha256:1111111111111111111111111111111111111111111111111111111111111111
  tasks:
    - name: Run the toolchain tasks
      ansible.builtin.include_tasks: "{{ lookup('env', 'FAKE_TASKS') }}"
YAML

run_tasks() {
  set +e
  out=$(PATH="$E/bin:$PATH" FAKE_STATE=$E/state FAKE_STACK=$E/stack FAKE_COMPOSE="$E/bin/compose" FAKE_TASKS=$TASKS \
    ansible-playbook -i localhost, "$E/playbook.yml" 2>&1)
  rc=$?
  set -e
  printf "%s" "$out" >"$E/out"
  if [[ $rc -ne 0 && -n ${TOOLCHAINS_TEST_DEBUG:-} ]]; then printf "%s\n" "$out" | tail -n 25 >&2; fi
}

services_running() { ls "$E/state/services" 2>/dev/null | sort | tr '\n' ' '; }

reset_state() {
  rm -rf "$E/state"
  mkdir -p "$E/state/services" "$E/state/volume"
  : >"$E/state/log"
  : >"$E/state/at-sync"
  rm -f "$E/stack/sandbox/.toolchains-stamp"
}

start_service() { mkdir -p "$E/state/services"; touch "$E/state/services/$1"; }

# --- 1. first run: nothing is running, nothing is provisioned --------------------------------------
reset_state
run_tasks
equals "primeira execução termina bem" 0 "$rc"
check "primeira execução roda o sync" test -f "$E/state/sync-ran"
equals "nenhum serviço é iniciado numa instalação nova" "" "$(services_running)"
check "o carimbo fica no volume" test -s "$E/state/volume/.aitown-stamp"
not_contains "nenhum serviço foi parado" "compose stop" "$(cat "$E/state/log")"

# --- 2. second run, nothing changed: no sync, nothing touched ---------------------------------------
run_tasks
equals "segunda execução termina bem" 0 "$rc"
equals "a segunda execução não roda o sync de novo" 1 "$(grep -c -- '--profile init run' "$E/state/log" || true)"
equals "a segunda execução não para nada" 0 "$(grep -c -- 'compose stop' "$E/state/log" || true)"

# --- 3. volume apagado (o carimbo do servidor ficou): tem de sincronizar de novo ---------------------
cp "$E/state/volume/.aitown-stamp" "$E/stack/sandbox/.toolchains-stamp" 2>/dev/null || true
rm -rf "$E/state/volume"
mkdir -p "$E/state/volume"
run_tasks
equals "volume apagado termina bem" 0 "$rc"
check "volume apagado roda o sync de novo" test -f "$E/state/sync-ran"

# --- 4. sync que falha: religue exatamente o que estava no ar, sem inventar serviço -----------------
reset_state
start_service dispatcher
start_service sandbox-broker
touch "$E/state/sync_fails"
run_tasks
[[ $rc -ne 0 ]] && ok "sync com falha falha o playbook" || no "sync com falha falha o playbook"
equals "sync com falha religa o que estava no ar" "dispatcher sandbox-broker " "$(services_running)"
not_contains "sync com falha não recria serviço" "compose up" "$(cat "$E/state/log")"
contains "a mensagem diz o que falhou" "checksum mismatch" "$(cat "$E/out")"
not_contains "a mensagem não fala de sandbox" "sandbox was running" "$(cat "$E/out")"
not_contains "a mensagem não fala de sandbox (2)" "sandbox(es) are running" "$(cat "$E/out")"

# --- 5. sync que falha numa instalação nova: não sobe o despachante ---------------------------------
reset_state
touch "$E/state/sync_fails"
run_tasks
[[ $rc -ne 0 ]] && ok "falha na instalação nova falha o playbook" || no "falha na instalação nova falha o playbook"
equals "falha na instalação nova não sobe nenhum serviço" "" "$(services_running)"

# --- 6. sandbox ativo: nada é sincronizado e tudo volta como estava ---------------------------------
reset_state
start_service dispatcher
start_service sandbox-broker
echo "abc123" >"$E/state/sandboxes"
run_tasks
[[ $rc -ne 0 ]] && ok "sandbox ativo falha o playbook" || no "sandbox ativo falha o playbook"
check "sandbox ativo não roda o sync" test ! -f "$E/state/sync-ran"
equals "sandbox ativo deixa os serviços como estavam" "dispatcher sandbox-broker " "$(services_running)"
not_contains "sandbox ativo não recria serviço" "compose up" "$(cat "$E/state/log")"
contains "a mensagem final diz quantos sandboxes" "1 sandbox(es) are running" "$(grep -A12 'Report that nothing was synced' "$E/out")"
contains "a mensagem fala do sandbox" "sandbox" "$(cat "$E/out")"

# --- 7. durante o sync o broker e o despachante estão fora do ar -------------------------------------
reset_state
start_service dispatcher
start_service sandbox-broker
run_tasks
equals "sync com serviços no ar termina bem" 0 "$rc"
equals "durante o sync nenhum serviço cria sandbox" "" "$(cat "$E/state/at-sync")"
equals "depois do sync os serviços voltam" "dispatcher sandbox-broker " "$(services_running)"

finish
