# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Builds and signs local images inside the Bright VM with its disposable registry and lab key.
# FACTORY_VM_LOAD_IMAGES=1 reuses the local Compose builds of every image.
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
      aitown/hermes:dev aitown/dispatcher:dev |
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
fi
printf 'bright_factory_enabled: true\nbright_image_prefix: %s\nbright_image_repository: %s\nbright_image_revision: %s\n' "$prefix" "$repo" "$rev" >&3
printf 'bright_image_public_key: |\n' >&3
sed 's/^/  /' lab.pub >&3
printf 'bright_image_digests:\n' >&3
for image in sandbox-egress-proxy sandbox-broker sandbox-base credential-gateway hermes dispatcher; do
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
    - repo: octo-org/example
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
assert status == 200 and b"/quadro" in body, (status, body[:200])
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

# Verify projects.json and preparations.json survive dispatcher restart, installer rerun (without
# resurrecting YAML seed or dropping dashboard-connected repos), backup, and restore drill.
check_factory_projects_persistence() {
  local log=$LAB/logs/factory-projects-persistence.log
  br <<'SH'
set -euo pipefail
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
pfile=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/projects.json
prepfile=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/preparations.json
test -f "$pfile"
jq -e '.version == 1 and .imported == true and ([.projects[].repo] == ["octo-org/example"])' "$pfile" >/dev/null
cp "$pfile" /tmp/projects.orig.json
if [ -f "$prepfile" ]; then cp "$prepfile" /tmp/preparations.orig.json; else rm -f /tmp/preparations.orig.json; fi
now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
jq -n --arg now "$now" '{version:1,imported:true,updated_at:$now,projects:[{repo:"octo-org/extra",checks:["verify / verify","security / security"],check_app:"github-actions",connected_at:$now,updated_at:$now,source:"dashboard",default_branch:"main"}]}' >"$pfile.tmp"
chown 1000:1000 "$pfile.tmp"
chmod 600 "$pfile.tmp"
mv "$pfile.tmp" "$pfile"
jq -n --arg now "$now" '{version:1,updated_at:$now,records:[{id:"drill-prep-1",repo:"octo-org/drill-prep",default_branch:"main",state:"choices",created_at:$now,updated_at:$now}]}' >"$prepfile.tmp"
chown 1000:1000 "$prepfile.tmp"
chmod 600 "$prepfile.tmp"
mv "$prepfile.tmp" "$prepfile"
docker restart "$dispatcher" >/dev/null
for _ in $(seq 1 30); do
  docker inspect -f '{{.State.Health.Status}}' "$dispatcher" 2>/dev/null | grep -q healthy && break
  sleep 1
done
jq -e '([.projects[].repo] == ["octo-org/extra"])' "$pfile" >/dev/null
jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' "$prepfile" >/dev/null
SH
  # Re-run the installer while YAML still lists only octo-org/example.
  factory_playbook >"$log" 2>&1 || { tail -60 "$log"; return 1; }
  br <<'SH'
set -euo pipefail
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
pfile=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/projects.json
prepfile=/var/lib/docker/volumes/aitown-bright_dispatcher-state/_data/preparations.json
jq -e '([.projects[].repo] == ["octo-org/extra"])' "$pfile" >/dev/null
jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' "$prepfile" >/dev/null
systemctl start aitown-bright-backup.service || { journalctl -u aitown-bright-backup -n 30 --no-pager; exit 1; }
grep -q 'aitown_backup_last_run_success{backup="bright"} 1' /var/lib/aitown/textfile/aitown_backup_bright.prom
KEEP=1 /usr/local/sbin/aitown-bright-restore-drill
r=/var/lib/aitown/restore-drill/staging/volumes/dispatcher-state/projects.json
rp=/var/lib/aitown/restore-drill/staging/volumes/dispatcher-state/preparations.json
test -f "$r"
test -f "$rp"
cmp "$r" "$pfile"
cmp "$rp" "$prepfile"
jq -e '([.projects[].repo] == ["octo-org/extra"])' "$r" >/dev/null
jq -e '.version == 1 and ([.records[].repo] == ["octo-org/drill-prep"])' "$rp" >/dev/null
rm -rf /var/lib/aitown/restore-drill/*
mv /tmp/projects.orig.json "$pfile"
chown 1000:1000 "$pfile"
chmod 600 "$pfile"
if [ -f /tmp/preparations.orig.json ]; then
  mv /tmp/preparations.orig.json "$prepfile"
  chown 1000:1000 "$prepfile"
  chmod 600 "$prepfile"
else
  rm -f "$prepfile"
fi
docker restart "$dispatcher" >/dev/null
for _ in $(seq 1 30); do
  docker inspect -f '{{.State.Health.Status}}' "$dispatcher" 2>/dev/null | grep -q healthy && break
  sleep 1
done
SH
  echo "ok: projects.json and preparations.json survived restart, installer rerun without resurrecting YAML seed, backup, and restore drill"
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
