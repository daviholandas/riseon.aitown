# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Builds and signs local images inside the Bright VM with its disposable registry and lab key.
# FACTORY_VM_LOAD_IMAGES=1 reuses the local builds of every image (the four agent CLIs of the default overlay, not
# agy: bright_agy_enabled is false and its digest is not needed).
factory_source() {
  br 'install -d /opt/factory-lab /opt/factory-go'
  tar -C "$REPO" --exclude=.env --exclude='*.sops.yaml' -cf - Makefile go.mod go.sum cmd internal nodes/bright tests/e2e/bright \
    factory web/dashboard |
    ctl ssh "${SSH_OPTS[@]}" "ops@$BR_TS" sudo tar -C /opt/factory-lab -xf -
}

check_factory_images() {
  factory_source
  if [[ ${FACTORY_VM_LOAD_IMAGES:-0} == 1 ]]; then
    docker save aitown/sandbox-egress-proxy:dev aitown/sandbox-broker:dev aitown/sandbox-base:dev aitown/credential-gateway:dev \
      aitown/hermes:dev aitown/dispatcher:dev aitown/agent-runtime:dev aitown/agent-claude:dev aitown/agent-codex:dev \
      aitown/agent-pi:dev |
      ctl ssh "${SSH_OPTS[@]}" "ops@$BR_TS" sudo docker load
  fi
  {
    printf 'FACTORY_VM_LOAD_IMAGES=%s\n' "${FACTORY_VM_LOAD_IMAGES:-0}"
    cat <<'SH'
cd /opt/factory-lab
exec 3>&1
exec 1>&2
registry=docker.io/library/registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586
docker inspect aitown-factory-lab-registry >/dev/null 2>&1 ||
  docker run -d --name aitown-factory-lab-registry -p 127.0.0.1:5050:5000 "$registry"
export COSIGN_PASSWORD=
test -e lab.key || cosign generate-key-pair --output-key-prefix lab
test -e wrong.key || cosign generate-key-pair --output-key-prefix wrong
cosign signing-config create --out signing.json
rev=0123456789abcdef0123456789abcdef01234567
repo=octo-org/example
prefix=127.0.0.1:5050/lab
flags=(--key lab.key --signing-config signing.json --yes)
# The attestation names the image it was built for: the installer refuses a statement made for another image.
provenance() {
  jq -n --arg src "https://github.com/$repo" --arg rev "$rev" --arg image "$1" '{
    buildDefinition: {
      externalParameters: {image: $image},
      resolvedDependencies: [{uri: ("git+" + $src), digest: {gitCommit: $rev}}]
    },
    runDetails: {builder: {id: ($src + "/.github/workflows/bright-images.yml")}}
  }' >"provenance-$1.json"
}
if [[ $FACTORY_VM_LOAD_IMAGES != 1 ]]; then
  docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml \
    -f nodes/bright/compose.build.yaml --profile init build sandbox-egress-proxy sandbox-broker sandbox-toolchains-init credential-gateway hermes dispatcher
  # The agent images are built from their own Dockerfiles (the same as `make agent-images-build`); agy is not part
  # of this rehearsal (bright_agy_enabled is false).
  for image in agent-runtime agent-claude agent-codex agent-pi; do
    docker build -f "nodes/bright/images/$image/Dockerfile" -t "aitown/$image:dev" .
  done
fi
printf 'bright_factory_enabled: true\nbright_image_prefix: %s\nbright_image_repository: %s\nbright_image_revision: %s\n' "$prefix" "$repo" "$rev" >&3
printf 'bright_image_public_key: |\n' >&3
sed 's/^/  /' lab.pub >&3
printf 'bright_image_digests:\n' >&3
for image in sandbox-egress-proxy sandbox-broker sandbox-base credential-gateway hermes dispatcher \
  agent-runtime agent-claude agent-codex agent-pi; do
  src=aitown/$image:dev
  tagged=$prefix/aitown-$image:sha-$rev
  docker tag "$src" "$tagged"
  digest=$(docker push "$tagged" | sed -nE 's/.*digest: (sha256:[a-f0-9]{64}).*/\1/p')
  test -n "$digest"
  ref=$prefix/aitown-$image@$digest
  provenance "$image"
  cosign sign "${flags[@]}" "$ref"
  cosign attest "${flags[@]}" --type slsaprovenance1 --predicate "provenance-$image.json" "$ref"
  printf '  %s: %s\n' "$image" "$digest" >&3
done
# Confused-deputy fixture: the sandbox-base image republished under the dispatcher's name, signed with the same key
# and attested as sandbox-base. It must never pass verification for aitown-dispatcher.
docker tag aitown/sandbox-base:dev "$prefix/aitown-dispatcher:sha-swapped"
swapped=$(docker push "$prefix/aitown-dispatcher:sha-swapped" | sed -nE 's/.*digest: (sha256:[a-f0-9]{64}).*/\1/p')
test -n "$swapped"
provenance sandbox-base
cosign sign "${flags[@]}" "$prefix/aitown-dispatcher@$swapped"
cosign attest "${flags[@]}" --type slsaprovenance1 --predicate provenance-sandbox-base.json "$prefix/aitown-dispatcher@$swapped"
echo "$swapped" >/opt/factory-lab/swapped-digest
SH
  } | br >"$LAB/phase2-vars.yml"
  ctl sh -c 'cat >/lab/factory.yml' <"$LAB/phase2-vars.yml"
  {
    echo 'bright_image_public_key: |'
    br 'sed "s/^/  /" /opt/factory-lab/wrong.pub'
  } | ctl sh -c 'cat >/lab/factory-wrong-key.yml'
  ctl sh -c 'cat >/lab/factory-secrets.yml' <<'YAML'
bright_gateway_env:
  ANTHROPIC_API_KEY: fixture-anthropic-key
  OPENAI_API_KEY: fixture-openai-key
  KILOCODE_API_KEY: fixture-kilocode-key
  MINIMAX_API_KEY: fixture-minimax-key
  ZAI_API_KEY: fixture-zai-key
  GOOGLE_API_KEY: fixture-google-key
  TELEGRAM_BOT_TOKEN: "1:fixture-telegram-token"
  FIRECRAWL_API_KEY: fixture-firecrawl-key
bright_dispatcher_env:
  DISPATCHER_APP_ID: "1"
  DISPATCHER_INSTALLATION_ID: "1"
  DISPATCHER_PASSWORD_HASH: '$2b$12$aAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA'
  DISPATCHER_METRICS_TOKEN: fixture-metrics-token-0123456789abcdef
bright_dispatcher_config:
  owner: octocat
  app_bot: 'example-factory[bot]'
  projects:
    - repo: octo-org/app
YAML
  {
    echo 'bright_dispatcher_github_app_key: |'
    openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | sed 's/^/  /'
  } | ctl sh -c 'cat >>/lab/factory-secrets.yml'
  echo "ok: local images are signed and have source provenance from a disposable key"
}

factory_headscale() {
  br "docker inspect --format '{{.Id}} {{.State.StartedAt}} {{.RestartCount}}' aitown-headscale"
}

# Name, id, start time and restart count of every running container: equal before and after means nothing was
# recreated or restarted.
factory_state() {
  br 'docker inspect -f "{{.Name}} {{.Id}} {{.State.StartedAt}} {{.RestartCount}}" $(docker ps -q --filter label=com.docker.compose.project=aitown-bright) | sort'
}

factory_playbook() {
  br_playbook "-e ansible_host=$BR_TS -e ansible_user=ops -e @/lab/factory.yml -e @/lab/factory-secrets.yml $*"
}

# For a kept lab: installs the factory without its proofs, so one scenario can run again (vm-test.sh run <lab>
# factory-images factory-on factory-agents).
check_factory_on() {
  factory_playbook >"$LAB/logs/factory-on.log" 2>&1 || { tail -60 "$LAB/logs/factory-on.log"; return 1; }
}

check_factory_rollback() {
  factory_playbook "-e bright_factory_enabled=false" >"$LAB/logs/factory-rollback.log" 2>&1 ||
    { tail -60 "$LAB/logs/factory-rollback.log"; return 1; }
}

# Phase 1 converges with phase 2 enabled: a rotated metrics token and a rotated restic password reach vmauth and the
# backup environment, and the run that restores them proves the backup still works.
check_factory_rotation() {
  local log=$LAB/logs/factory-rotation.log
  ctl bash -euo pipefail <<'SH'
r() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
cp /lab/br-secrets.yml /lab/br-secrets.orig.yml
sed -e "s|^metrics_token: .*|metrics_token: \"rotated-$(r)\"|" \
    -e "s|^  RESTIC_PASSWORD=.*|  RESTIC_PASSWORD=rotated-$(r)|" /lab/br-secrets.orig.yml >/lab/br-secrets.yml
SH
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br 'docker inspect -f "{{range .Config.Env}}{{println .}}{{end}}" aitown-bright-vmauth | grep -q "^METRICS_INGEST_TOKEN=rotated-"' ||
    { echo 'FAIL: vmauth still serves the revoked metrics token'; return 1; }
  br 'grep -q "^RESTIC_PASSWORD=rotated-" /opt/aitown/nodes/bright/backup/.env' ||
    { echo 'FAIL: the backup environment kept the revoked restic password'; return 1; }
  ctl cp /lab/br-secrets.orig.yml /lab/br-secrets.yml
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br 'docker inspect -f "{{range .Config.Env}}{{println .}}{{end}}" aitown-bright-vmauth | grep -q "^METRICS_INGEST_TOKEN=test-"' ||
    { echo 'FAIL: vmauth did not take the restored metrics token'; return 1; }
  br 'systemctl start aitown-bright-backup.service' ||
    { br 'journalctl -u aitown-bright-backup -n 30 --no-pager'; return 1; }
  br 'grep -q "aitown_backup_last_run_success{backup=\"bright\"} 1" /var/lib/aitown/textfile/aitown_backup_bright.prom'
  echo "ok: rotated phase 1 secrets reached vmauth and the backup while the factory was enabled"
}

# The notification gateway on, a second run without changes, and off again. Nothing is sent: every probe is refused
# before the gateway talks to Telegram.
check_factory_notify() {
  local before state log=$LAB/logs/factory-notify.log
  before=$(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort')
  ctl sh -c 'cat >/lab/factory-notify.yml' <<'YAML'
bright_notifications_enabled: true
bright_notify_env:
  TELEGRAM_CHAT_ID: "1"
YAML
  factory_playbook '-e @/lab/factory-notify.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH' || { echo 'FAIL: notification gateway boundaries'; return 1; }
nets() { docker inspect -f '{{range $n, $_ := .NetworkSettings.Networks}}{{println $n}}{{end}}' "$1" | sed '/^$/d' | sort; }
[[ $(docker inspect -f '{{.State.Health.Status}}' aitown-notify-gateway) == healthy ]]
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
[[ $(comm -12 <(nets "$dispatcher") <(nets aitown-notify-gateway)) == aitown-bright_dispatcher-notify ]]
for other in aitown-hermes aitown-credential-gateway aitown-caddy; do
  [[ -z $(comm -12 <(nets "$other") <(nets aitown-notify-gateway)) ]]
  if docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$other" | grep -qE '^(TELEGRAM_CHAT_ID|NOTIFY_CALLER_KEY)='; then
    echo "FAIL: $other holds notification settings"
    exit 1
  fi
done
[[ $(stat -c %a /opt/aitown/nodes/bright/notify-gateway/.env) == 600 ]]
grep -q 'notify_url: http://notify-gateway:8080/notify/send' /opt/aitown/nodes/bright/dispatcher/config.yml
key=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$dispatcher" | sed -n 's/^DISPATCHER_NOTIFY_KEY=//p')
[[ ${#key} -ge 32 ]]
post() { # expected status, curl arguments
  local want=$1 got; shift
  got=$(docker run --rm --pull never --network "container:$dispatcher" --entrypoint curl "$(docker inspect -f '{{.Image}}' aitown-hermes)" \
    --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 5 "$@")
  [[ $got == "$want" ]] || { echo "FAIL: expected $want, got $got"; return 1; }
}
url=http://notify-gateway:8080/notify/send
post 401 -d '{"text":"x","silent":true}' "$url"
post 401 -H 'Authorization: Bearer wrong' -d '{"text":"x","silent":true}' "$url"
post 400 -H "Authorization: Bearer $key" -d '{"text":"x","chat_id":"2"}' "$url"
post 405 -H "Authorization: Bearer $key" "$url"
post 404 -H "Authorization: Bearer $key" -d '{"text":"x"}' http://notify-gateway:8080/notify/getMe
SH
  state=$(factory_state)
  factory_playbook '-e @/lab/factory-notify.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" || { grep -A3 '^changed' "$log"; echo 'FAIL: the second run with notifications changed something'; return 1; }
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: the second run with notifications restarted a container'; return 1; }
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br 'test ! -e /opt/aitown/nodes/bright/notify-gateway/.env; test ! -e /opt/aitown/nodes/bright/notify-gateway/.caller-key; ! grep -q notify_url /opt/aitown/nodes/bright/dispatcher/config.yml'
  [[ $(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort') == "$before" ]] ||
    { echo 'FAIL: turning notifications off left another set of containers'; return 1; }
  echo "ok: notifications on, isolated from Hermes and the credential gateway, changed=0, and off again"
}

# Owner-only Telegram commands on, isolated from hermes-runner, role runs and gVisor sandboxes, second run changed=0,
# and off again.
check_factory_telegram() {
  local before state log=$LAB/logs/factory-telegram.log
  before=$(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort')
  ctl sh -c 'cat >/lab/factory-telegram.yml' <<'YAML'
bright_notifications_enabled: true
bright_notify_env:
  TELEGRAM_CHAT_ID: "1"
bright_telegram_commands_enabled: true
bright_telegram_owner_id: "1"
YAML
  factory_playbook '-e @/lab/factory-telegram.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH' || { echo 'FAIL: Telegram command isolation checks'; return 1; }
set -euo pipefail
for svc in aitown-hermes aitown-hermes-runner aitown-notify-gateway; do
  [[ $(docker inspect -f '{{.State.Health.Status}}' "$svc") == healthy ]]
done
[[ $(docker inspect -f '{{.HostConfig.Memory}}' aitown-hermes) == 1073741824 ]]
[[ $(docker inspect -f '{{.HostConfig.Memory}}' aitown-hermes-runner) == 2147483648 ]]
echo "note: live container memory under Telegram overlay:"
docker stats --no-stream --format 'note:   {{.Name}} {{.MemUsage}}' $(docker ps -q --filter label=com.docker.compose.project=aitown-bright) | sort
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
[[ $(stat -c %a /opt/aitown/nodes/bright/telegram) == 700 ]]
[[ $(stat -c %a /opt/aitown/nodes/bright/telegram/caller-key) == 400 ]]
key=$(cat /opt/aitown/nodes/bright/telegram/caller-key)
[[ ${#key} == 64 ]]
# Neither the key nor the socket directory may appear in runner, gateways, caddy, or any container env.
for other in aitown-hermes-runner aitown-credential-gateway aitown-notify-gateway aitown-caddy; do
  docker exec "$other" sh -ec 'test ! -e /run/aitown-telegram/caller-key && test ! -e /run/aitown-telegram/command.sock'
  if docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$other" | grep -qE '^(AITOWN_TELEGRAM_|TELEGRAM_ALLOWED_USERS=)'; then
    echo "FAIL: $other holds Telegram command settings"
    exit 1
  fi
done
# Check env and /proc/1/environ of every container (including hermes and dispatcher) do not contain the key value.
for c in aitown-hermes aitown-hermes-runner aitown-credential-gateway aitown-notify-gateway aitown-caddy "$dispatcher"; do
  if docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$c" | grep -Fq "$key"; then
    echo "FAIL: caller-key leaked into $c env"
    exit 1
  fi
done
# hermes-runner has no route to the dispatcher and no command socket.
docker exec aitown-hermes-runner python3 - <<'PY'
import socket
for target in (("dispatcher", 8080), ("caddy", 443), ("1.1.1.1", 443)):
    try:
        socket.create_connection(target, timeout=3).close()
    except OSError:
        continue
    raise AssertionError(f"hermes-runner reached {target}")
PY
# Interactive hermes still has no HTTP route to dispatcher/caddy/internet, and its command socket enforces auth,
# owner ID, and route isolation (no dashboard routes).
docker exec -i aitown-hermes python3 - <<'PY'
import http.client
import json
import socket
from pathlib import Path

for target in (("1.1.1.1", 443), ("caddy", 443), ("dispatcher", 8080), ("dispatcher-egress-proxy", 3128)):
    try:
        socket.create_connection(target, timeout=3).close()
    except OSError:
        continue
    raise AssertionError(f"hermes reached {target}")

key = Path("/run/aitown-telegram/caller-key").read_text(encoding="ascii").strip()

class Conn(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(5)
        self.sock.connect("/run/aitown-telegram/command.sock")

def post(path, auth, payload):
    c = Conn("localhost")
    try:
        headers = {"Content-Type": "application/json"}
        if auth is not None:
            headers["Authorization"] = auth
        c.request("POST", path, json.dumps(payload).encode("utf-8"), headers)
        r = c.getresponse()
        return r.status, r.read()
    finally:
        c.close()

assert post("/v1/command", None, {"owner": 1, "update": 1, "command": "ajuda", "args": ""})[0] == 403
assert post("/v1/command", "Bearer " + "0" * 64, {"owner": 1, "update": 2, "command": "ajuda", "args": ""})[0] == 403
assert post("/v1/command", f"Bearer {key}", {"owner": 2, "update": 3, "command": "ajuda", "args": ""})[0] == 403
assert post("/api/v1/board", f"Bearer {key}", {})[0] == 404
status, body = post("/v1/command", f"Bearer {key}", {"owner": 1, "update": 4, "command": "ajuda", "args": ""})
assert status == 200 and b"/board" in body, (status, body[:200])
PY
# A gVisor sandbox must not see the key, socket, env vars, or dispatcher HTTP port.
response=$(curl -fsS --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  -H 'Content-Type: application/json' -d '{"task_id":"telegram-vm","memory_mb":256}' http://broker/v1/sandboxes)
sid=$(jq -er .id <<<"$response")
trap 'docker container stop "$sid" >/dev/null 2>&1 || true' EXIT
docker exec "$sid" sh -ec 'test ! -e /run/aitown-telegram && test -z "${AITOWN_TELEGRAM_OWNER:-}" && test -z "${AITOWN_TELEGRAM_COMMANDS:-}"'
dispatcher_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "aitown-bright_dispatcher-web").IPAddress}}' "$dispatcher")
code=$(docker exec "$sid" curl --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 3 "http://$dispatcher_ip:8080/" 2>/dev/null || true)
[[ $code == 000 ]] || { echo "FAIL: sandbox reached dispatcher ($code)"; exit 1; }
curl -fsS -X DELETE --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  "http://broker/v1/sandboxes/$sid" >/dev/null
SH
  state=$(factory_state)
  factory_playbook '-e @/lab/factory-telegram.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" || { grep -A3 '^changed' "$log"; echo 'FAIL: the second run with Telegram commands changed something'; return 1; }
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: the second run with Telegram commands restarted a container'; return 1; }
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br 'test ! -e /opt/aitown/nodes/bright/telegram'
  [[ $(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort') == "$before" ]] ||
    { echo 'FAIL: turning Telegram commands off left another set of containers'; return 1; }
  echo "ok: Telegram commands on, isolated from hermes-runner and sandboxes, changed=0, and off again"
}

# Agent CLIs and their runtime on: the signed agent images pulled by digest, the runtime without network or
# docker.sock, each CLI reaching only its own egress, the pi keys only in their gateway, the read-only digest
# lookup socket on its own volume, every CLI signed out (pi ready, agy disabled) through GET /clis on the runtime
# socket, the dispatcher with that socket, a second run changed=0, and off again keeping the login volumes. The server
# starts with what an omp installation left (ADR-0017), and the same run has to clear it.
check_factory_agents() {
  local before state log=$LAB/logs/factory-agents-playbook.log
  state=$(factory_state)
  before=$(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort')
  # bright_agy_approved without bright_agy_enabled is refused before anything changes.
  ctl sh -c 'cat >/lab/factory-agy-approved.yml' <<'YAML'
bright_agents_enabled: true
bright_agy_approved: true
YAML
  if factory_playbook '-e @/lab/factory-agy-approved.yml' >"$log" 2>&1; then
    fail "the factory accepted bright_agy_approved without bright_agy_enabled"
  fi
  grep -q 'bright_agy_approved needs bright_agy_enabled' "$log"
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: the refused settings changed a container'; return 1; }
  ctl sh -c 'cat >/lab/factory-agents.yml' <<'YAML'
bright_agents_enabled: true
YAML
  # An installation from before pi: the omp containers and networks, and a runtime that mounts the omp socket volume.
  br <<'SH' || { echo 'FAIL: could not prepare the omp leftovers'; return 1; }
set -euo pipefail
stack=/opt/aitown/nodes/bright
image="$(docker inspect -f '{{.Image}}' aitown-hermes)"
for net in agent-omp-net agent-omp-uplink; do docker network create "aitown-bright_$net" >/dev/null; done
docker volume create aitown-bright_agent-omp-sock >/dev/null
old() { # service, then docker run arguments
  local service=$1; shift
  docker run -d --name "aitown-$service" --restart unless-stopped --label com.docker.compose.project=aitown-bright \
    --label "com.docker.compose.service=$service" --label com.docker.compose.oneoff=False \
    --label com.docker.compose.container-number=1 --label com.docker.compose.config-hash=before-pi \
    -v aitown-bright_agent-omp-sock:/run/old "$@" --entrypoint sleep "$image" infinity >/dev/null
}
old agent-omp --network aitown-bright_agent-omp-net
old agent-omp-gateway --network aitown-bright_agent-omp-uplink
old agent-runtime --network none
install -d -m 0750 "$stack/agents/omp-gateway" "$stack/agents/gateway"
install -m 0600 /dev/null "$stack/agents/omp-gateway/.env"
install -m 0644 /dev/null "$stack/agents/gateway/omp-routes.yaml"
SH
  factory_playbook '-e @/lab/factory-agents.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH' || { echo 'FAIL: agent isolation checks'; return 1; }
set -euo pipefail
stack=/opt/aitown/nodes/bright
# Nothing of omp is left.
left="$(docker ps -a --format '{{.Names}}'; docker network ls --format '{{.Name}}'; docker volume ls --format '{{.Name}}'; ls "$stack/agents" "$stack/agents/gateway")"
if grep -- '\bomp\b' <<<"$left"; then echo 'FAIL: the upgrade left something of omp'; exit 1; fi
hermes="$(docker inspect -f '{{.Image}}' aitown-hermes)"
for c in agent-runtime agent-claude agent-codex agent-pi agent-claude-egress agent-codex-egress agent-pi-gateway; do
  [[ $(docker inspect -f '{{.State.Health.Status}}' "aitown-$c") == healthy ]] || { echo "FAIL: $c is not healthy"; exit 1; }
done
# agy is off by default: no container, no proxy, no overlay file and no share of the plan.
[[ -z $(docker ps -aq --filter 'name=^aitown-agent-agy') ]]
[[ ! -e $stack/compose.agy.yaml ]]
[[ ! -e $stack/agents/egress-allowlists/agy.yaml ]]
if grep -q 'AITOWN_AGENT_AGY' "$stack/.env"; then echo 'FAIL: .env names agy while it is disabled'; exit 1; fi
# Every CLI reports signed out (pi ready: it has no login) and agy is not available, through GET /clis on the
# runtime socket; no CLI passed a check yet, every enabled CLI has at least one run, and the broker counts the
# Hermes role run beside the agent runs.
clis=''
for _ in $(seq 1 30); do
  clis=$(curl -fsS --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_agent-runtime-api)/runtime.sock" \
    http://runtime/clis) || true
  jq -e '
    (.clis | map({(.cli): .}) | add) as $c
    | ($c.claude.available and ($c.claude.signed_in | not) and ($c.codex.available and ($c.codex.signed_in | not))
       and $c.pi.available and $c.pi.signed_in and ($c.agy.available | not)
       and ($c.claude.check_ok | not) and ($c.codex.check_ok | not) and ($c.pi.check_ok | not)
       and $c.claude.max_runs > 0 and $c.codex.max_runs > 0 and $c.pi.max_runs > 0)' <<<"$clis" >/dev/null 2>&1 && break
  sleep 1
done
jq -e '
  (.clis | map({(.cli): .}) | add) as $c
  | ($c.claude.available and ($c.claude.signed_in | not) and ($c.codex.available and ($c.codex.signed_in | not))
     and $c.pi.available and $c.pi.signed_in and ($c.agy.available | not)
     and ($c.claude.check_ok | not) and ($c.codex.check_ok | not) and ($c.pi.check_ok | not)
     and $c.claude.max_runs > 0 and $c.codex.max_runs > 0 and $c.pi.max_runs > 0)' <<<"$clis" >/dev/null
# One check of pi opens a sandbox and starts the program under the limits of its container. The key of the lab is not a
# real one, so the check ends at the provider and never passes: what may not happen is that the sandbox or pi fails.
check=$(curl -sS -m 100 --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_agent-runtime-api)/runtime.sock" \
  -H 'content-type: application/json' -d '{"model":"zai/glm-5.3"}' http://runtime/clis/pi/check)
jq -e '(.check_ok | not) and (.check_error | test("^(login|provider|quota): "))' <<<"$check" >/dev/null \
  || { echo "FAIL: pi does not run in its container: $check"; exit 1; }
total=$(jq '[.clis[] | select(.cli != "agy") | .max_runs] | add' <<<"$clis")
broker_env=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' aitown-sandbox-broker)
[[ $(sed -n 's/^BROKER_MAX_CONCURRENT=//p' <<<"$broker_env") == $((total + 1)) ]]
[[ $(sed -n 's/^BROKER_MAX_TOTAL_MEMORY_MB=//p' <<<"$broker_env") == 5120 ]]
for cli in claude codex pi; do
  upper=$(tr '[:lower:]' '[:upper:]' <<<"$cli")
  mb=$(sed -n "s/^AITOWN_AGENT_${upper}_MEMORY_MB=//p" "$stack/.env")
  [[ $mb =~ ^[0-9]+$ ]]
  [[ $(docker inspect -f '{{.HostConfig.Memory}}' "aitown-agent-$cli") == $((mb * 1024 * 1024)) ]]
done
# The runtime: no network, no docker.sock, no login volume; the broker socket, its API, its state, the digest
# lookup socket, the GitHub read socket and one host socket per enabled CLI.
[[ $(docker inspect -f '{{.HostConfig.NetworkMode}}' aitown-agent-runtime) == none ]]
mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' aitown-agent-runtime)
for want in /run/sandbox-broker /run/agent-runtime /var/lib/aitown/agent-runtime /run/aitown-digest /run/aitown-github \
  /run/agents/claude /run/agents/codex /run/agents/pi; do
  grep -qx -- "$want" <<<"$mounts" || { echo "FAIL: agent-runtime lacks mount $want"; exit 1; }
done
if grep -qx /run/agents/agy <<<"$mounts"; then echo 'FAIL: agent-runtime mounts the agy host socket'; exit 1; fi
runtime_names=$(docker inspect -f '{{range .Mounts}}{{.Name}}{{println}}{{end}}' aitown-agent-runtime)
if grep -q -- '-home$' <<<"$runtime_names"; then echo 'FAIL: agent-runtime mounts a login volume'; exit 1; fi
runtime_sources=$(docker inspect -f '{{range .Mounts}}{{.Source}}{{println}}{{end}}' aitown-agent-runtime)
if grep -q 'docker.sock' <<<"$runtime_sources"; then echo 'FAIL: agent-runtime mounts docker.sock'; exit 1; fi
# The dispatcher has the runtime socket and no Docker socket, and reaches the runtime on it.
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
dispatcher_mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' "$dispatcher")
grep -qx /run/agent-runtime <<<"$dispatcher_mounts"
[[ $(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$dispatcher" | sed -n 's/^DISPATCHER_AGENTS_SOCKET=//p') == /run/agent-runtime/runtime.sock ]]
dispatcher_sources=$(docker inspect -f '{{range .Mounts}}{{.Source}}{{"\n"}}{{end}}' "$dispatcher")
if grep -q 'docker.sock' <<<"$dispatcher_sources"; then echo 'FAIL: the dispatcher mounts docker.sock'; exit 1; fi
[[ $(docker run --rm --pull never --network "container:$dispatcher" --volumes-from "$dispatcher" --entrypoint curl "$hermes" \
  --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 10 --unix-socket /run/agent-runtime/runtime.sock http://runtime/healthz) == 200 ]]
# The read-only image digest lookup: its own tmpfs volume, owned by the gateway (uid 65532) with the digest group
# (10002); the runtime's group may cross it and connect. Only the credential gateway and the runtime mount it.
digest_dir=$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_agent-digest-sock)
digest_sock=$digest_dir/digest.sock
test -S "$digest_sock"
[[ $(stat -c '%u' "$digest_dir") == 65532 && $(stat -c '%g' "$digest_dir") == 10002 ]]
(( (8#$(stat -c '%a' "$digest_dir") & 8#070) == 8#070 ))
[[ $(stat -c '%u' "$digest_sock") == 65532 && $(stat -c '%g' "$digest_sock") == 10002 ]]
(( (8#$(stat -c '%a' "$digest_sock") & 8#060) == 8#060 ))
runtime_digest=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' aitown-agent-runtime | sed -n 's/^AITOWN_AGENT_IMAGE_DIGEST_SOCKET=//p')
test -n "$runtime_digest"
digest_probe() { # curl arguments as uid 1000 with the runtime's groups and mounts
  docker run --rm --pull never --user 1000:1000 --group-add 10002 --volumes-from aitown-agent-runtime \
    --entrypoint curl "$hermes" --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 10 --unix-socket "$runtime_digest" "$@"
}
[[ $(digest_probe -X POST -H 'Content-Type: application/json' -d '{"image":"alpine","tag":"3.21"}' \
  http://gateway/image-digest/resolve) != 404 ]]
[[ $(digest_probe http://gateway/api/v1/board) == 404 ]]
pi_gateway_mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' aitown-agent-pi-gateway)
if grep -qx /run/aitown-digest <<<"$pi_gateway_mounts"; then
  echo 'FAIL: the pi gateway mounts the digest lookup socket'; exit 1
fi
pi_keys=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' aitown-agent-pi-gateway)
if grep -q 'DIGEST_SOCKET' <<<"$pi_keys"; then echo 'FAIL: the pi gateway gets the digest lookup variable'; exit 1; fi
# The pi keys exist only in the pi credential gateway instance among the agent containers.
[[ $(stat -c '%a' "$stack/agents/pi-gateway/.env") == 600 ]]
for kv in 'ZAI_API_KEY=fixture-zai-key' 'MINIMAX_API_KEY=fixture-minimax-key' 'KILOCODE_API_KEY=fixture-kilocode-key'; do
  grep -qx -- "$kv" <<<"$pi_keys" || { echo "FAIL: pi gateway lacks $kv"; exit 1; }
done
for c in agent-runtime agent-claude agent-codex agent-pi agent-claude-egress agent-codex-egress; do
  c_env=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "aitown-$c")
  if grep -Eq '^(ZAI|MINIMAX|KILOCODE)_API_KEY=|fixture-' <<<"$c_env"; then
    echo "FAIL: $c holds a pi key or a fixture credential"
    exit 1
  fi
done
# Each CLI reaches its own egress (or the pi gateway) and no other agent, the dispatcher, the main credential
# gateway, Caddy or a host address. The host metrics route answers the bridges only with its token.
ips() { docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{"\n"}}{{end}}' "$1" | sed '/^$/d'; }
host_net=$(ip -4 route show default | awk '{print $3}')
host_tailnet=$(ip -4 -o addr show dev tailscale0 | awk '{print $4}' | cut -d/ -f1)
probe() { # CLI container, its own egress host:port, metrics host:port, forbidden host:port targets
  local name=$1 own=$2 metrics=$3; shift 3
  docker run --rm --pull never --network "container:$name" --entrypoint python3 "$hermes" - \
    "$name" "$own" "$metrics" "$@" <<'PY'
import http.client
import socket
import sys

name, own, metrics, forbidden = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4:]


def reachable(host, port):
    try:
        socket.create_connection((host, port), timeout=2).close()
        return True
    except OSError:
        return False


host, port = own.rsplit(":", 1)
assert reachable(host, int(port)), f"{name} cannot reach its own egress {own}"
for target in forbidden:
    host, port = target.rsplit(":", 1)
    assert not reachable(host, int(port)), f"{name} reached {target}"
mhost, mport = metrics.rsplit(":", 1)
try:
    connection = http.client.HTTPConnection(mhost, int(mport), timeout=2)
    connection.request("GET", "/api/v1/query?query=up")
    status = connection.getresponse().status
    assert status != 200, f"{name} got the metrics route with {status}"
except OSError:
    pass
PY
}
for cli in claude codex pi; do
  if [[ $cli == pi ]]; then
    own=agent-pi-gateway:8080
  else
    own="agent-$cli-egress:3128"
  fi
  forbidden=()
  for other in agent-runtime agent-claude agent-codex agent-pi agent-claude-egress agent-codex-egress agent-pi-gateway; do
    if [[ $other == "agent-$cli" || $other == "agent-$cli-egress" || ( $cli == pi && $other == agent-pi-gateway ) ]]; then
      continue
    fi
    for ip in $(ips "aitown-$other"); do
      forbidden+=("$ip:3128" "$ip:8080")
    done
  done
  for ip in $(ips "$dispatcher"); do forbidden+=("$ip:8080"); done
  for ip in $(ips aitown-credential-gateway); do forbidden+=("$ip:8080"); done
  for ip in $(ips aitown-caddy); do forbidden+=("$ip:443"); done
  forbidden+=("${host_net}:22" "${host_tailnet}:22" "1.1.1.1:443")
  gateway=$(docker network inspect "aitown-bright_agent-$cli-net" -f '{{(index .IPAM.Config 0).Gateway}}')
  probe "aitown-agent-$cli" "$own" "$gateway:8431" "${forbidden[@]}"
done
SH
  state=$(factory_state)
  factory_playbook '-e @/lab/factory-agents.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" || { grep -A3 '^changed' "$log"; echo 'FAIL: the second run with agents changed something'; return 1; }
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: the second run with agents restarted a container'; return 1; }
  check_factory_coordinator
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH' || { echo 'FAIL: turning the agents off'; return 1; }
set -euo pipefail
stack=/opt/aitown/nodes/bright
[[ ! -e $stack/compose.agents.yaml ]]
[[ ! -e $stack/agents ]]
if docker volume inspect aitown-bright_agent-digest-sock >/dev/null 2>&1; then
  echo 'FAIL: the digest socket volume survived turning the agents off'; exit 1
fi
# The login volumes stay for reactivation.
for volume in agent-claude-home agent-codex-home; do
  docker volume inspect "aitown-bright_$volume" >/dev/null
done
# The dispatcher lost the runtime socket mount; the credential gateway lost the digest lookup socket.
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
dispatcher_mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' "$dispatcher")
if grep -qx /run/agent-runtime <<<"$dispatcher_mounts"; then
  echo 'FAIL: the dispatcher kept the runtime socket mount after the agents were disabled'; exit 1
fi
gateway_mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' aitown-credential-gateway)
if grep -qx /run/aitown-digest <<<"$gateway_mounts"; then
  echo 'FAIL: the credential gateway kept the digest socket mount'; exit 1
fi
gateway_env=$(docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' aitown-credential-gateway)
if grep -q 'DIGEST_SOCKET' <<<"$gateway_env"; then
  echo 'FAIL: the credential gateway kept the digest lookup variable'; exit 1
fi
SH
  [[ $(br 'docker ps --filter label=com.docker.compose.project=aitown-bright --format "{{.Names}}" | sort') == "$before" ]] ||
    { echo 'FAIL: turning the agents off left another set of containers'; return 1; }
  echo "ok: agents on, isolated, pi keys only in their gateway, digest lookup and runtime socket, changed=0, and off keeping the login volumes"
}

# Enable the coordinator only with its two required interfaces and verify cleanup.
check_factory_coordinator() {
  local state log=$LAB/logs/factory-coordinator.log
  state=$(factory_state)
  if factory_playbook '-e bright_coordinator_enabled=true' >"$log" 2>&1; then
    fail "coordinator accepted without agents and Telegram commands"
  fi
  grep -q 'bright_coordinator_enabled requires' "$log"
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: refused coordinator settings changed containers'; return 1; }
  ctl sh -c 'cat >/lab/factory-coordinator.yml' <<'YAML'
bright_agents_enabled: true
bright_notifications_enabled: true
bright_notify_env:
  TELEGRAM_CHAT_ID: "1"
bright_telegram_commands_enabled: true
bright_telegram_owner_id: "1"
bright_coordinator_enabled: true
YAML
  factory_playbook '-e @/lab/factory-coordinator.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH' || { echo 'FAIL: coordinator isolation'; return 1; }
set -euo pipefail
stack=/opt/aitown/nodes/bright
[[ $(stat -c %a "$stack/coordinator") == 700 ]]
[[ $(stat -c %a "$stack/coordinator/caller-key") == 400 ]]
[[ $(cat "$stack/coordinator/caller-key") != $(cat "$stack/telegram/caller-key") ]]
for other in aitown-hermes-runner aitown-agent-runtime aitown-agent-claude aitown-agent-codex aitown-agent-pi; do
  docker exec "$other" sh -ec 'test ! -e /run/aitown-coordinator'
done
docker exec -i aitown-hermes python3 - <<'PY_COORDINATOR'
import http.client
import socket
from pathlib import Path
from providers import get_provider_profile
from agent.credential_sources import adopt_claude_code_login_enabled
from agent.credential_pool.pool import CredentialPool
from agent.credential_pool.entries import PooledCredential
from agent.anthropic_credentials import select_anthropic_fallback
from hermes_constants import is_launch_only_env_key
from hermes_cli.auth import AuthError, resolve_api_key_provider_credentials
class Conn(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(5)
        self.sock.connect('/run/aitown-coordinator/coordinator.sock')
def get(path, key):
    c = Conn('localhost')
    try:
        c.request('GET', path, headers={'Authorization': 'Bearer ' + key})
        r = c.getresponse()
        r.read()
        return r.status
    finally:
        c.close()
key = Path('/run/aitown-coordinator/caller-key').read_text().strip()
other = Path('/run/aitown-telegram/caller-key').read_text().strip()
assert get('/v1/board', key) == 200
assert get('/v1/board', other) == 403
assert get('/api/v1/board', key) == 404
assert get_provider_profile('claude-subscription-directsdk-experimental') is None
assert not adopt_claude_code_login_enabled()
assert select_anthropic_fallback(lambda: 'fixture', lambda _: None) is None
assert is_launch_only_env_key('AITOWN_AGENTS_ENABLED')
assert is_launch_only_env_key('AITOWN_COORDINATOR_ENABLED')
try:
    resolve_api_key_provider_credentials('anthropic')
except AuthError:
    pass
else:
    raise AssertionError('Anthropic credentials were available to Hermes')
entry = PooledCredential(provider='anthropic', id='test', label='test', auth_type='oauth', priority=0,
                         source='manual', access_token='fixture', refresh_token='fixture')
pool = CredentialPool('anthropic', [entry])
assert not pool._available_entries()[0]
assert pool._refresh_entry(entry, force=False) is None
entry.auth_type = 'api_key'
assert not pool._available_entries()[0]
PY_COORDINATOR
response=$(curl -fsS --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  -H 'Content-Type: application/json' -d '{"task_id":"coordinator-vm","memory_mb":256}' http://broker/v1/sandboxes)
sid=$(jq -er .id <<<"$response")
trap 'docker container stop "$sid" >/dev/null 2>&1 || true' EXIT
docker exec "$sid" sh -ec 'test ! -e /run/aitown-coordinator && test -z "${AITOWN_COORDINATOR_ENABLED:-}"'
curl -fsS -X DELETE --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  "http://broker/v1/sandboxes/$sid" >/dev/null
SH
  state=$(factory_state)
  factory_playbook '-e @/lab/factory-coordinator.yml' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" || { echo 'FAIL: coordinator second run changed'; return 1; }
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: coordinator second run restarted containers'; return 1; }
  factory_playbook '-e @/lab/factory-coordinator.yml -e bright_coordinator_enabled=false' >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br 'test ! -e /opt/aitown/nodes/bright/coordinator'
  echo 'ok: coordinator dependencies, isolation, idempotence and removal'
}

# Verify projects and preparations documents in factory.db survive dispatcher restart, installer rerun (without
# resurrecting YAML seed or dropping dashboard-connected repos), backup, and restore drill.
check_factory_projects_persistence() {
  local log=$LAB/logs/factory-projects-persistence.log
  br <<'SH'
set -euo pipefail
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
db=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/factory.db
test -f "$db"
sqlite3 "file:$db?mode=ro" "SELECT body FROM documents WHERE name='projects'" |
  jq -e '.version == 1 and .imported == true and ([.projects[].repo] == ["octo-org/app"])' >/dev/null
docker stop "$dispatcher" >/dev/null
sqlite3 "$db" ".timeout 5000" ".backup '/tmp/factory.orig.db'"
now=$(date -u +%Y-%m-%dT%H:%M:%S.000000000Z)
python3 -I - "$db" "$now" <<'PY'
import json, sqlite3, sys
db_path, now = sys.argv[1], sys.argv[2]
projects = json.dumps({
    "version": 1, "imported": True, "updated_at": now,
    "projects": [{"repo": "octo-org/extra", "checks": ["verify / verify", "security / security"],
                  "check_app": "github-actions", "connected_at": now, "updated_at": now,
                  "source": "dashboard", "default_branch": "main"}],
}).encode("utf-8")
preps = json.dumps({
    "version": 1, "updated_at": now,
    "records": [{"id": "drill-prep-1", "repo": "octo-org/drill-prep", "default_branch": "main",
                 "state": "choices", "created_at": now, "updated_at": now}],
}).encode("utf-8")
conn = sqlite3.connect(db_path, timeout=30)
with conn:
    conn.execute("INSERT INTO documents (name, body, updated_at) VALUES ('projects', ?, ?) ON CONFLICT (name) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at", (projects, now))
    conn.execute("INSERT INTO documents (name, body, updated_at) VALUES ('preparations', ?, ?) ON CONFLICT (name) DO UPDATE SET body = excluded.body, updated_at = excluded.updated_at", (preps, now))
conn.close()
PY
chown 1000:1000 "$db"*
chmod 600 "$db"*
docker start "$dispatcher" >/dev/null
for _ in $(seq 1 30); do
  docker inspect -f '{{.State.Health.Status}}' "$dispatcher" 2>/dev/null | grep -q healthy && break
  sleep 1
done
sqlite3 "file:$db?mode=ro" "SELECT body FROM documents WHERE name='projects'" |
  jq -e '([.projects[].repo] == ["octo-org/extra"])' >/dev/null
sqlite3 "file:$db?mode=ro" "SELECT body FROM documents WHERE name='preparations'" |
  jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' >/dev/null
SH
  # Re-run the installer while YAML still lists only octo-org/app.
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH'
set -euo pipefail
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
db=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/factory.db
sqlite3 "file:$db?mode=ro" "SELECT body FROM documents WHERE name='projects'" |
  jq -e '([.projects[].repo] == ["octo-org/extra"])' >/dev/null
sqlite3 "file:$db?mode=ro" "SELECT body FROM documents WHERE name='preparations'" |
  jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' >/dev/null
systemctl start aitown-bright-backup.service || { journalctl -u aitown-bright-backup -n 30 --no-pager; exit 1; }
grep -q 'aitown_backup_last_run_success{backup="bright"} 1' /var/lib/aitown/textfile/aitown_backup_bright.prom
KEEP=1 /usr/local/sbin/aitown-bright-restore-drill
rdb=/var/lib/aitown/restore-drill/staging/volumes/dispatcher-state/factory.db
test -f "$rdb"
test ! -e "${rdb}-wal"
test ! -e "${rdb}-shm"
[ "$(sqlite3 "file:$rdb?mode=ro&immutable=1" "SELECT 1 FROM meta WHERE name='imported'")" = "1" ]
sqlite3 "file:$rdb?mode=ro&immutable=1" "SELECT body FROM documents WHERE name='projects'" |
  jq -e '([.projects[].repo] == ["octo-org/extra"])' >/dev/null
sqlite3 "file:$rdb?mode=ro&immutable=1" "SELECT body FROM documents WHERE name='preparations'" |
  jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' >/dev/null
rm -rf /var/lib/aitown/restore-drill/*
docker stop "$dispatcher" >/dev/null
rm -f "${db}-wal" "${db}-shm" "${db}-journal"
mv /tmp/factory.orig.db "$db"
chown 1000:1000 "$db"
chmod 600 "$db"
docker start "$dispatcher" >/dev/null
for _ in $(seq 1 30); do
  docker inspect -f '{{.State.Health.Status}}' "$dispatcher" 2>/dev/null | grep -q healthy && break
  sleep 1
done
SH
  echo "ok: projects and preparations documents in factory.db survived restart, installer rerun without resurrecting YAML seed, backup, and restore drill"
}

check_factory() {
  local before phase1_env factory_env state log=$LAB/logs/factory-apply.log proof=$LAB/logs/factory-proof.log
  before=$(factory_headscale)
  phase1_env=$(br 'sha256sum /opt/aitown/nodes/bright/.env')
  ctl sh -c 'printf "bright_image_digests: {}\n" >/lab/factory-no-digests.yml'
  if factory_playbook "-e @/lab/factory-no-digests.yml" >"$log" 2>&1; then
    fail "factory accepted a missing digest"
  fi
  grep -q 'Set bright_image_digests.hermes' "$log"
  if factory_playbook '-e @/lab/factory-wrong-key.yml' >"$log" 2>&1; then
    fail "factory accepted the wrong signing key"
  fi
  grep -q 'Verify factory images before changing the host' "$log"
  [[ $(factory_headscale) == "$before" && $(br 'sha256sum /opt/aitown/nodes/bright/.env') == "$phase1_env" ]]
  br 'test ! -e /opt/aitown/nodes/bright/compose.factory.yaml'
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  [[ $(factory_headscale) == "$before" ]]
  ssh_ok "ops@$BR_TS"
  if ssh_ok "ops@$BR_IP"; then fail 'factory reopened public SSH'; fi
  ctl curl -fsS -m 5 https://headscale.example.test/health >/dev/null
  # The read-only metrics route is reachable from containers only: closed on the public and on the Tailnet address.
  tcp "$BR_IP" 8431 && { echo 'FAIL: the metrics route answers on the public address'; return 1; }
  tcp "$BR_TS" 8431 && { echo 'FAIL: the metrics route answers on the Tailnet address'; return 1; }
  br <"$BHERE/vm/factory-check.sh" >"$proof" 2>&1 || { cat "$proof"; return 1; }
  wait_for 30 ctl curl -kfsS -m 5 --resolve "factory.internal.example.test:443:$BR_TS" https://factory.internal.example.test/ >/dev/null
  ctl curl -ksSI -m 5 --resolve "factory.internal.example.test:443:$BR_TS" https://factory.internal.example.test/ |
    grep -qi '^strict-transport-security: max-age=31536000' || { echo 'FAIL: the factory site sends no HSTS'; return 1; }

  # Second run with phase 2 on: nothing changed, nothing restarted.
  state=$(factory_state)
  factory_env=$(br 'sha256sum /opt/aitown/nodes/bright/.env')
  factory_playbook >"$LAB/logs/factory-second.log" 2>&1 || { tail -60 "$LAB/logs/factory-second.log"; return 1; }
  grep -E '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$LAB/logs/factory-second.log"
  [[ $(factory_state) == "$state" ]] || { echo 'FAIL: the second run restarted a container'; br 'docker ps --format "{{.Names}} {{.Status}}"'; return 1; }
  [[ $(factory_headscale) == "$before" && $(br 'sha256sum /opt/aitown/nodes/bright/.env') == "$factory_env" ]]

  # Verification failures while phase 2 is running: the wrong key, an image signed for another image of the same
  # commit, and another revision. Each one stops before the host changes and leaves every container as it was.
  swapped=$(br 'cat /opt/factory-lab/swapped-digest')
  sed "s|^  dispatcher: sha256:[0-9a-f]*|  dispatcher: $swapped|" "$LAB/phase2-vars.yml" >"$LAB/phase2-vars-swapped.yml"
  ctl sh -c 'cat >/lab/factory-swapped.yml' <"$LAB/phase2-vars-swapped.yml"
  local case args
  for case in wrong-key swapped revision; do
    case $case in
      wrong-key) args='-e @/lab/factory-wrong-key.yml' ;;
      swapped) args='-e @/lab/factory-swapped.yml' ;;
      revision) args="-e bright_image_revision=$(printf 'f%.0s' {1..40})" ;;
    esac
    if factory_playbook "$args" >"$log" 2>&1; then
      fail "factory accepted the $case case while running"
    fi
    grep -q 'Verify factory images before changing the host' "$log"
    [[ $(factory_state) == "$state" && $(br 'sha256sum /opt/aitown/nodes/bright/.env') == "$factory_env" ]] ||
      { echo "FAIL: the $case run changed the running containers or the environment"; return 1; }
  done

  check_factory_notify
  check_factory_telegram
  check_factory_agents
  check_factory_rotation
  check_factory_projects_persistence
  [[ $(factory_headscale) == "$before" ]]

  check_factory_rollback
  [[ $(factory_headscale) == "$before" && $(br 'sha256sum /opt/aitown/nodes/bright/.env') == "$phase1_env" ]]
  br 'test ! -e /opt/aitown/nodes/bright/dispatcher/.env; docker volume inspect aitown-bright_dispatcher-state >/dev/null'
  # The six phase 1 containers of the project, and nothing else (the lab registry is not part of the project).
  [[ $(br 'docker ps -q --filter label=com.docker.compose.project=aitown-bright | wc -l') == 6 ]] ||
    { echo 'FAIL: phase 2 containers survived the rollback'; br 'docker ps --format "{{.Names}}"'; return 1; }
  if ctl curl -kfsS -m 5 --resolve "factory.internal.example.test:443:$BR_TS" https://factory.internal.example.test/ >/dev/null 2>&1; then
    echo 'FAIL: the factory site still answers after the rollback'
    return 1
  fi
  echo "ok: missing digest, wrong key, swapped image and wrong revision rejected, unchanged Headscale and containers, SSH, runsc, network and secret isolation, changed=0, secret rotation, rollback"
}

check_factory_e2e() {
  br 'command -v make >/dev/null || apt-get install -y make'
  tar -C "$(go env GOROOT)" -czf - . |
    ctl ssh "${SSH_OPTS[@]}" "ops@$BR_TS" sudo tar -C /opt/factory-go -xzf -
  br 'cd /opt/factory-lab; PATH=/opt/factory-go/bin:$PATH E2E_SKIP_BUILD=1 make e2e-bright'
}
