#!/usr/bin/env bash
# End-to-end proof of the deployer on the local Docker. Independent scenario groups run in parallel, each with
# its own deploy repository, state directory, stack prefix and loopback ports.
# Needs docker + compose, git, jq, go, sops, age-keygen, curl, mise (for cosign and uv).
# GROUPS_ONLY="web srv" runs a subset. Group functions run through "group_$g" and assertions use `a && b || fail`:
# shellcheck disable=SC2329,SC2015
set -euo pipefail
NODE=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
ID="dp$$"
T=$(mktemp -d "/tmp/aitown-$ID.XXXXXX")
REG_PORT=${REG_PORT:-25000}
REG=127.0.0.1:$REG_PORT
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d

cleanup() {
  local p
  for p in $(docker ps -aq --filter "name=^$ID"); do docker rm -f -v "$p" >/dev/null; done
  docker volume ls -q | grep "^$ID" | xargs -r docker volume rm >/dev/null || true
  docker network ls --format '{{.Name}}' | grep "^$ID" | xargs -r docker network rm >/dev/null || true
  docker images --format '{{.Repository}}@{{.Digest}}' | grep "^$REG/" | xargs -r docker rmi >/dev/null 2>&1 || true
  rm -rf -- "$T"
}
trap cleanup EXIT

PATH="$(dirname "$(mise x cosign@3.1.7 -- sh -c 'command -v cosign')"):$PATH"
# Real binaries: mise shims do not resolve inside a release directory.
PATH="$(dirname "$(mise which sops)"):$PATH"
export PATH
REAL_DOCKER=$(command -v docker)
# Throwaway registry login: the registry demands it, and the deployer reads it from a 0600 file only.
REG_PASSWORD="test-only-$ID-registry"
mkdir -p "$T/docker" "$T/auth"
REG_AUTH=$(printf 'deployer:%s' "$REG_PASSWORD" | base64 -w0)
printf '{"auths":{"%s":{"auth":"%s"}}}' "$REG" "$REG_AUTH" >"$T/docker/config.json"
chmod 0600 "$T/docker/config.json"
(cd "$NODE/deployer" && go build -o "$T/deployer" .)
age-keygen -o "$T/age.key" 2>/dev/null
PUB=$(age-keygen -y "$T/age.key")

# ---- helpers (run inside one group: G is its name, D its directory, P its stack prefix) ----
fail() {
  echo "FAIL[$G]: $*" >&2
  tail -20 "$D/run.log" >&2 || true
  cat "$D"/state/apps/*/state.json >&2 || true
  exit 1
}
git_() { git -C "$D/repo" -c user.name=test -c user.email=test@example.invalid "$@"; }
commit() { git_ add -A && git_ commit -qm "$1"; }
state() { jq -r ".$2" "$D/state/apps/$P$1/state.json"; }
cid() { docker ps -aq --filter "name=^$P$1-1\$"; }
health() { docker inspect -f '{{.State.Health.Status}}' "$P$1-1" 2>/dev/null; }
# umask 077 on purpose: release files must stay readable to non-root containers. The docker wrapper records argv and
# injects failures.
deploy() { (umask 077 && PATH="$D/bin:$PATH" "$T/deployer" "$D/config.json") >>"$D/run.log" 2>&1; }
set_config() { jq "$1" "$D/config.json" >"$D/config.new" && mv "$D/config.new" "$D/config.json"; }
running() { [[ $(docker inspect -f '{{.State.Running}}' "$P$1-1" 2>/dev/null) == true ]]; }
docker_wrapper() {
  mkdir -p "$D/bin"
  cat >"$D/bin/docker" <<EOF
#!/bin/sh
echo "\$*" >>"$D/argv.log"
if [ -f "$D/daemon-down" ]; then echo "Cannot connect to the Docker daemon" >&2; exit 1; fi
if [ -f "$D/break-up" ]; then
  case "\$*" in *"\$(cat "$D/break-up")"*" up "*) echo "injected failure" >&2; exit 1 ;; esac
fi
exec "$REAL_DOCKER" "\$@"
EOF
  chmod 0755 "$D/bin/docker"
}
page() { curl -fsS --max-time 3 "http://127.0.0.1:$1/"; }

new_group() { # name prod-port staging-port apps...
  G=$1 D="$T/$1" P="$ID$1-"
  local prod=$2 staging=$3 env app
  shift 3
  mkdir -p "$D/repo"
  docker_wrapper
  for env in production staging; do
    for app in "$@"; do mkdir -p "$D/repo/$env" && cp -a "$NODE/deploy-example/$env/$app" "$D/repo/$env/"; done
  done
  sed -i "s/HELLO_PORT:-18080/HELLO_PORT:-$prod/" "$D"/repo/production/hello/compose.yaml 2>/dev/null || true
  sed -i "s/HELLO_PORT:-18081/HELLO_PORT:-$staging/" "$D"/repo/staging/hello/compose.yaml 2>/dev/null || true
  for env in production staging; do
    [[ -d $D/repo/$env/orders ]] || continue
    printf 'POSTGRES_PASSWORD=test-only-%s\n' "$env" >"$D/repo/$env/orders/.env"
    sops encrypt --age "$PUB" --input-type dotenv --output-type dotenv -i "$D/repo/$env/orders/.env"
  done
  git -C "$D/repo" init -q -b main
  commit "good release"
  jq -n --arg repo "$D/repo" --arg state "$D/state" --arg key "$T/age.key" --arg p "$P" --arg m "$D/metrics.prom" \
    --argjson prod "$prod" --argjson staging "$staging" --arg reg "$REG/own/" --arg pub "$T/cosign.pub" '{
      Repo: $repo, Branch: "main", AgeKeyFile: $key, StateDir: $state, MetricsFile: $m, StackPrefix: $p,
      Environments: ["production", "staging"], WaitSeconds: 60, StabilitySeconds: 3, RetrySeconds: 2, MinFreeMB: 1, ThirdParty: ["docker.io/library/"],
      Signed: [{Prefix: $reg, Keys: [$pub]}],
      Apps: {"production/hello": {Ports: [$prod]}, "staging/hello": {Ports: [$staging]}}}' >"$D/config.json"
}

# ---- group web: the rollback scenarios ----
group_web() {
  new_group web 28180 28181 hello
  deploy || fail "first run"
  [[ $(page 28180) == "hello from production" && $(page 28181) == "hello from staging" ]] || fail pages
  echo "ok 1 - good release deployed to staging and production"
  [[ $(state production-hello Status) == ok ]] && grep -q "status=\"ok\"} 1" "$D/metrics.prom" || fail state
  echo "ok 2 - per-app state and textfile metric written"
  local staging_cid good
  staging_cid=$(cid staging-hello-web)
  good=$(state production-hello Applied)
  sed -i 's#"/www"\]#"/nowhere"]#' "$D/repo/production/hello/compose.yaml"
  commit "bad release"
  deploy || fail "run with the bad release"
  [[ $(state production-hello Status) == rolled_back && $(state production-hello Applied) == "$good" ]] || fail "not rolled back"
  echo "ok 4 - bad release rejected by up --wait, cause recorded: $(state production-hello Cause | tr '\n' ' ' | cut -c1-90)"
  [[ $(page 28180) == "hello from production" && $(cid staging-hello-web) == "$staging_cid" ]] || fail "production or staging"
  echo "ok 5 - good release restored in the same run; staging untouched"
  local restored
  restored=$(cid production-hello-web)
  deploy && deploy && deploy || fail reruns
  [[ $(cid production-hello-web) == "$restored" ]] || fail "rejected revision re-applied"
  echo "ok 6 - later runs do not re-apply the rejected content"
  # the deployer is a one-shot process: every run is a restart, state is on disk
  echo "ok 7 - restart safe: rejection is stored on disk"
  echo "hello from staging v2" >"$D/repo/staging/hello/www/index.html"
  commit "unrelated staging change"
  deploy || fail "unrelated"
  [[ $(cid production-hello-web) == "$restored" && $(page 28181) == "hello from staging v2" ]] || fail "unrelated commit"
  echo "ok 8 - unrelated commit: staging updated, production not touched (same container)"
  mv "$D/repo" "$D/repo.gone"
  deploy && fail "fetch should fail"
  [[ $(page 28180) == "hello from production" ]] && grep -q "fetch_success 0" "$D/metrics.prom" || fail "git outage"
  mv "$D/repo.gone" "$D/repo"
  echo "ok 11 - git unreachable: what runs stays up, metric says so"
  sed -i 's#    pids_limit: 64#    pids_limit: 64\n    privileged: true#' "$D/repo/production/hello/compose.yaml"
  commit "privileged"
  deploy || fail "refusal run"
  [[ $(state production-hello Status) == refused && $(cid production-hello-web) == "$restored" ]] || fail "refusal"
  echo "ok 12 - policy refusal leaves the running containers alone"
  sed -i 's#"/nowhere"\]#"/www"]#; /privileged: true/d' "$D/repo/production/hello/compose.yaml"
  echo "hello from production v2" >"$D/repo/production/hello/www/index.html"
  commit "fixed release"
  deploy || fail fix
  [[ $(page 28180) == "hello from production v2" && $(state production-hello Status) == ok ]] || fail "fix not applied"
  echo "ok 9 - fixed release deployed and becomes the last good one"
}

# ---- group db: stateful rollback ----
group_db() {
  new_group db 28280 28281 orders
  deploy || fail "first run"
  local db="${P}production-orders-db-1"
  docker exec "$db" psql -U postgres -qc "create table proof(v int); insert into proof values (42)" >/dev/null
  sed -i 's#do date > /tmp/heartbeat; sleep 5; done#do sleep 5; done#' "$D/repo/production/orders/compose.yaml"
  commit "bad worker"
  deploy || fail "bad run"
  [[ $(state production-orders Status) == rolled_back && $(health production-orders-worker) == healthy ]] || fail "not restored"
  [[ $(docker exec "$db" psql -U postgres -tAc "select v from proof") == 42 ]] || fail "data"
  [[ $(docker exec "$db" printenv POSTGRES_PASSWORD) == test-only-production ]] || fail "secret"
  echo "ok 10 - database stack restored: previous worker, same data, same SOPS secret"
  printf 'POSTGRES_PASSWORD=changed\n' >"$D/repo/production/orders/.env"
  sops encrypt --age "$(age-keygen 2>/dev/null | age-keygen -y)" --input-type dotenv --output-type dotenv -i "$D/repo/production/orders/.env"
  commit "secret for another key"
  local before
  before=$(cid production-orders-worker)
  deploy && fail "sops should fail"
  [[ $(state production-orders Status) == retrying && $(cid production-orders-worker) == "$before" &&
    $(health production-orders-worker) == healthy ]] || fail "sops failure touched the stack"
  echo "ok 13 - SOPS failure: nothing touched, retried on the next run"
}

# ---- group sig: signatures with our own keys ----
group_sig() {
  new_group sig 28380 28381 hello
  rm -rf "$D/repo/staging"
  local signed unsigned other compose="$D/repo/production/hello/compose.yaml"
  signed=$(push signed) unsigned=$(push unsigned) other=$(push other)
  # Signed exactly as project-kit/workflows/sign-images.yml does it: a signing configuration with no public service.
  (cd "$T" && cosign signing-config create --out "$D/signing-config.json")
  sign() { (cd "$T" && DOCKER_CONFIG="$T/docker" COSIGN_PASSWORD="" cosign sign --yes --key "$1.key" \
    --signing-config "$D/signing-config.json" "$REG/own/app@$2") >>"$D/run.log" 2>&1 || fail "sign with $1"; }
  (cd "$T" && COSIGN_PASSWORD="" cosign generate-key-pair --output-key-prefix other >/dev/null 2>&1)
  sign cosign "$signed"
  sign other "$other"
  release() { # image-digest message
    sed -i "s#image: .*#image: $REG/own/app@$1#" "$compose"
    echo "$2" >"$D/repo/production/hello/www/index.html"
    commit "$2"
  }
  keys() { set_config ".Signed[0].Keys = [$1]"; }

  release "$signed" "first signed"
  deploy && fail "private registry reached without a login"
  [[ $(state production-hello Status) == retrying && $(state production-hello Rejected) == null && -z $(cid production-hello-web) ]] ||
    fail "a registry failure must be retried: $(state production-hello Status)"
  set_config ".DockerConfig = \"$T/docker\""
  sleep 3
  deploy || fail "signed image rejected"
  [[ $(state production-hello Status) == ok && $(page 28380) == "first signed" ]] || fail "signed image"
  echo "ok 14 - private own image: retried without the registry login, verified with our key and pulled with it"
  ! grep -rqF -e "$REG_PASSWORD" -e "$REG_AUTH" "$D/run.log" "$D/argv.log" "$D/state" ||
    fail "registry credential leaked into argv, log or state"
  echo "ok 15a - the registry credential is in no argv, log or state file"

  local before
  before=$(cid production-hello-web)
  release "$unsigned" "unsigned"
  deploy || fail "a refusal is not an error"
  [[ $(state production-hello Status) == refused && $(cid production-hello-web) == "$before" ]] || fail "unsigned accepted"
  echo "ok 15 - unsigned own image refused for good, running release untouched"
  release "$other" "signed by the other key"
  deploy || fail "a refusal is not an error"
  [[ $(state production-hello Status) == refused && $(cid production-hello-web) == "$before" ]] || fail "foreign signature accepted"
  echo "ok 16 - image signed with a key this node does not hold: refused"
  keys "\"$T/cosign.pub\", \"$T/other.pub\""
  deploy || fail "both keys"
  [[ $(state production-hello Status) == ok && $(page 28380) == "signed by the other key" ]] || fail "rotation: not re-evaluated"
  release "$signed" "old key while both are trusted"
  deploy || fail "old key"
  [[ $(page 28380) == "old key while both are trusted" ]] || fail "old key during rotation"
  keys "\"$T/other.pub\""
  release "$signed" "old key after the rotation"
  deploy || fail "retired key refusal"
  [[ $(state production-hello Status) == refused && $(page 28380) == "old key while both are trusted" ]] || fail "retired key"
  echo "ok 29 - key rotation: two keys accepted together; the retired key is refused"
  keys ""
  release "$other" "no key at all"
  deploy || fail "no key refusal"
  [[ $(state production-hello Status) == refused && $(page 28380) == "old key while both are trusted" ]] || fail "accepted with no key"
  grep -q "no signing key" <<<"$(state production-hello Cause)" || fail "cause"
  echo "ok 30 - own image with no key configured: refused, never accepted"
}

# ---- group boot: the host restarts in the middle of a deploy ----
interrupted_deploy() { # kill the deployer and its compose process while it waits, then restart the containers
  setsid "$T/deployer" "$D/config.json" >>"$D/run.log" 2>&1 &
  local pid=$! before=$1
  for _ in $(seq 100); do
    [[ -f $D/state/apps/${P}production-hello/state.json && $(state production-hello Status) == deploying &&
      $(cid production-hello-web) != "$before" && -n $(cid production-hello-web) ]] && break
    sleep 0.2
  done
  kill -KILL -- "-$pid" 2>/dev/null || fail "deploy finished before it could be interrupted"
  wait "$pid" 2>/dev/null || true
  [[ $(state production-hello Status) == deploying ]] || fail "state not left as deploying"
  docker restart -t 1 "${P}production-hello-web-1" >/dev/null
}
group_boot() {
  new_group boot 28480 28481 hello
  deploy || fail "first run"
  local good
  good=$(state production-hello Applied)
  rm "$D/repo/production/hello/www/health" # healthcheck fails slowly: a window to interrupt
  commit "bad release"
  interrupted_deploy "$(cid production-hello-web)"
  deploy || fail "run after restart"
  [[ $(state production-hello Status) == rolled_back && $(state production-hello Applied) == "$good" &&
    $(health production-hello-web) == healthy ]] || fail "bad release after restart"
  echo "ok 17 - restart during a bad deploy: next run finishes it, rolls back"
  echo ok >"$D/repo/production/hello/www/health"
  echo v3 >"$D/repo/production/hello/www/index.html"
  commit "good release"
  interrupted_deploy "$(cid production-hello-web)"
  deploy || fail "run after restart (good)"
  [[ $(state production-hello Status) == ok && $(page 28480) == v3 ]] || fail "good release after restart"
  echo "ok 18 - restart during a good deploy: next run completes it"
}

# ---- group stab: a release must stay healthy, with no restart, before it is accepted ----
group_stab() {
  new_group stab 28580 28581 hello
  rm -rf "$D/repo/staging"
  local compose="$D/repo/production/hello/compose.yaml"
  # A one-shot the web service waits for: it ends, and that must not count as a failure or as drift.
  sed -i 's#^services:#services:\n  init:\n    image: '"$BB"'\n    user: "65534:65534"\n    command: ["true"]\n    healthcheck: {test: ["CMD", "true"]}\n    cap_drop: [ALL]\n    mem_limit: 32m\n    cpus: 0.25\n    pids_limit: 32#' "$compose"
  sed -i 's#^  web:#  web:\n    depends_on: {init: {condition: service_completed_successfully}}#' "$compose"
  commit "with a one-shot"
  set_config '.StabilitySeconds = 20'
  local t0=$SECONDS
  deploy || fail "first run"
  ((SECONDS - t0 >= 20)) && [[ $(state production-hello Status) == ok ]] || fail "accepted before the window ended"
  local good init_cid
  good=$(state production-hello Applied) init_cid=$(cid production-hello-init)
  deploy || fail rerun
  [[ $(cid production-hello-init) == "$init_cid" && $(state production-hello Drift.Count) == 0 ]] || fail "one-shot taken for drift"
  echo "ok 19 - accepted only after the stability window; a finished one-shot is neither failure nor drift"
  sed -i 's#command: \["httpd".*#command: ["sh", "-c", "httpd -p 8080 -h /www; sleep 12; exit 1"]#' "$compose"
  commit "dies after becoming healthy"
  deploy || fail "bad run"
  [[ $(state production-hello Status) == rolled_back && $(state production-hello Applied) == "$good" ]] || fail "not rolled back"
  grep -q "not stable" <<<"$(state production-hello Cause)" || fail "wrong cause: $(state production-hello Cause)"
  [[ $(state production-hello 'Rejected|length') == 1 && $(page 28580) == "hello from production" ]] ||
    fail "not rejected or not restored"
  echo "ok 20 - healthy at --wait, dead within the window: rolled back in the same run and rejected"
}

# ---- group srv: failures of the server are retried; a failed rollback is retried until it works ----
# Makes the pending retry due now, instead of sleeping through the backoff.
set_attempt_due() {
  local f="$D/state/apps/${P}production-hello/state.json"
  jq '.Attempt.Next = "2000-01-01T00:00:00Z"' "$f" >"$f.new" && mv "$f.new" "$f"
}
group_srv() {
  new_group srv 28680 28681 hello
  rm -rf "$D/repo/staging"
  commit "production only"
  set_config '.MaxAttempts = 3 | .RetrySeconds = 30'
  local compose="$D/repo/production/hello/compose.yaml"
  docker run -d --name "${P}blocker" -p 127.0.0.1:28680:80 "$BB" sleep 600 >/dev/null
  deploy && fail "port is taken"
  [[ $(state production-hello Status) == retrying && $(state production-hello Rejected) == null ]] || fail "port: rejected"
  deploy || fail "waiting for the retry is not an error"
  [[ $(state production-hello Attempt.Count) == 1 ]] || fail "no backoff"
  docker rm -f "${P}blocker" >/dev/null
  set_attempt_due
  deploy || fail "retry after the port was freed"
  [[ $(state production-hello Status) == ok && $(page 28680) == "hello from production" ]] || fail "port retry"
  echo "ok 21 - port taken: not rejected, waits out the backoff, deploys once the port is free"

  local before
  before=$(cid production-hello-web)
  touch "$D/daemon-down"
  echo v2 >"$D/repo/production/hello/www/index.html"
  commit "while the daemon is down"
  deploy && fail "daemon down"
  [[ $(state production-hello Attempt.Count) == 0 && $(cid production-hello-web) == "$before" ]] &&
    grep -q "docker_success 0" "$D/metrics.prom" || fail "daemon down spent an attempt"
  rm "$D/daemon-down"
  deploy || fail "daemon back"
  [[ $(page 28680) == v2 ]] || fail "not deployed after the daemon came back"
  echo "ok 22 - daemon unavailable: no attempt spent, deployed when it returns"

  set_config '.MinFreeMB = 100000000' # "disk full": nothing is blamed on the app
  sed -i 's#"/www"\]#"/nowhere"]#' "$compose"
  commit "crashes while the disk is full"
  local good i ups
  good=$(state production-hello Applied)
  deploy && fail "bad run"
  [[ $(state production-hello Status) == retrying && $(page 28680) == v2 ]] || fail "disk full: rejected at once"
  for i in 2 3; do
    set_attempt_due
    deploy && fail "attempt $i"
    [[ $(state production-hello Attempt.Count) == "$i" ]] || fail "attempt count $i"
  done
  [[ $(state production-hello Status) == rolled_back && $(state production-hello Applied) == "$good" ]] || fail "limit not reached"
  ups=$(grep -c " up " "$D/argv.log")
  set_attempt_due
  deploy || fail "after the limit"
  [[ $(grep -c " up " "$D/argv.log") == "$ups" ]] || fail "attempted after the limit"
  echo "ok 23 - disk nearly full: retried, previous release restored each time, rejected after 3 attempts"

  set_config '.MinFreeMB = 1'
  local release
  release=$(state production-hello Release)
  echo "$release" >"$D/break-up" # the rollback itself will fail
  sed -i 's#"/nowhere"\]#"/elsewhere"]#' "$compose"
  commit "bad release, rollback fails"
  deploy && fail "broken run must fail"
  [[ $(state production-hello Status) == broken ]] || fail "not broken"
  ups=$(grep -c "$release.* up " "$D/argv.log")
  deploy && fail "still broken must fail"
  deploy && fail "still broken must fail"
  [[ $(grep -c "$release.* up " "$D/argv.log") == $((ups + 2)) && $(state production-hello Status) == broken ]] ||
    fail "restore not retried on every run"
  rm "$D/break-up"
  deploy || fail "restore"
  [[ $(state production-hello Status) == rolled_back && $(page 28680) == v2 ]] || fail "not restored"
  echo "ok 24 - failed rollback: every run retries the accepted release and fails until it works"
}

# ---- group life: drift and removed apps ----
group_life() {
  new_group life 28780 28781 hello orders
  rm -rf "$D/repo/staging/orders"
  cp -a "$D/repo/production/hello" "$D/repo/production/extra"
  sed -i 's/HELLO_PORT:-28780/HELLO_PORT:-28782/' "$D/repo/production/extra/compose.yaml"
  commit "three production apps"
  set_config '.Apps["production/extra"] = {Ports: [28782]} | .MaxRemovals = 1 | .MaxAttempts = 3 | .RetrySeconds = 1'
  deploy || fail "first run"
  local db="${P}production-orders-db-1"
  docker exec "$db" psql -U postgres -qc "create table proof(v int); insert into proof values (7)" >/dev/null

  docker stop -t 1 "${P}production-hello-web-1" >/dev/null
  docker rm -f "${P}production-extra-web-1" >/dev/null
  deploy || fail "drift run"
  running production-hello-web && running production-extra-web || fail "drift not repaired"
  [[ $(state production-hello Status) == ok ]] || fail "status after drift"
  echo "ok 25 - stopped and removed containers are re-applied"

  sleep 3
  deploy || fail "settle"
  local release i ups before
  release=$(state production-hello Release)
  before=$(grep -c "$release.* up " "$D/argv.log")
  echo "$release" >"$D/break-up"
  docker stop -t 1 "${P}production-hello-web-1" >/dev/null
  for i in 1 2 3 4 5 6; do
    deploy || true
    sleep "$i"
  done
  ups=$(($(grep -c "$release.* up " "$D/argv.log") - before))
  [[ $(state production-hello Status) == drifted && $ups == 3 ]] || fail "drift attempts not bounded: $ups"
  rm "$D/break-up"
  docker start "${P}production-hello-web-1" >/dev/null
  deploy || fail "back"
  [[ $(state production-hello Status) == ok ]] || fail "status after manual start"
  echo "ok 26 - drift that cannot be repaired: 3 attempts with backoff, then reported, no loop"

  mkdir "$D/aside"
  mv "$D/repo/production/hello" "$D/repo/production/extra" "$D/aside/"
  commit "two apps gone at once"
  deploy && fail "mass removal must be an error"
  running production-hello-web && running production-extra-web || fail "mass removal"
  mv "$D/aside/hello" "$D/aside/extra" "$D/repo/production/"
  mv "$D/repo/staging" "$D/aside/"
  commit "staging environment gone"
  deploy && fail "an absent environment must be an error"
  running staging-hello-web || fail "empty environment stopped everything"
  echo "ok 27 - too many apps gone, or a whole environment absent: nothing is stopped"

  mv "$D/aside/staging" "$D/repo/"
  mv "$D/repo/production/orders" "$D/aside/"
  commit "orders removed"
  deploy || fail "removal"
  [[ -z $(cid production-orders-db) && -z $(cid production-orders-worker) ]] || fail "removed app still there"
  docker volume inspect "${P}production-orders_db" >/dev/null || fail "volume deleted"
  grep -q "aitown_deploy_removed{stack=\"${P}production-orders\"} 1" "$D/metrics.prom" || fail "removal metric"
  mv "$D/aside/orders" "$D/repo/production/"
  commit "orders back"
  deploy || fail "back again"
  [[ $(docker exec "$db" psql -U postgres -tAc "select v from proof") == 7 ]] || fail "data after re-adding"
  echo "ok 28 - removed app: stack down, volume kept, metric; re-added app finds its data"
}

# ---- group mem: memory budget across apps ----
group_mem() {
  new_group mem 28880 28881 hello
  # 2240 MiB node - 2048 MiB reserve = 192 MiB available for apps.
  set_config '.NodeMemoryMB = 2240 | .ReserveMB = 2048 | .MaxAttempts = 2'
  sed -i 's/mem_limit: 64m/mem_limit: 96m/' "$D/repo/production/hello/compose.yaml" "$D/repo/staging/hello/compose.yaml"
  commit "two 96m apps"
  deploy || fail "first run"
  [[ $(state production-hello Status) == ok && $(state production-hello MemMB) == 96 ]] || fail "prod initial"
  [[ $(state staging-hello Status) == ok && $(state staging-hello MemMB) == 96 ]] || fail "staging initial"
  local before
  before=$(cid staging-hello-web)
  sed -i 's/mem_limit: 96m/mem_limit: 128m/' "$D/repo/staging/hello/compose.yaml"
  commit "staging grows over budget"
  deploy || fail "over-budget refusal is not an error"
  [[ $(state staging-hello Status) == refused && $(state staging-hello Rejected) == null &&
    $(state staging-hello Attempt.Count) == 0 && $(cid staging-hello-web) == "$before" ]] || fail "over-budget state"
  grep -q '128 MiB' <<<"$(state staging-hello Cause)" &&
    grep -q '96 MiB used' <<<"$(state staging-hello Cause)" &&
    grep -q '192 MiB available' <<<"$(state staging-hello Cause)" || fail "over-budget cause: $(state staging-hello Cause)"
  echo "ok 31 - over budget: refused without rejection or attempt, old release kept running"
  sed -i 's/mem_limit: 96m/mem_limit: 64m/' "$D/repo/production/hello/compose.yaml"
  commit "production shrinks"
  deploy || fail "retry after shrink"
  [[ $(state production-hello Status) == ok && $(state production-hello MemMB) == 64 &&
    $(state staging-hello Status) == ok && $(state staging-hello MemMB) == 128 ]] || fail "not accepted after shrink"
  echo "ok 32 - after another app shrinks, over-budget release is retried and accepted without a new commit"
}

push() { # tag -> digest of a distinct image in the local registry
  printf 'FROM %s\nLABEL variant=%s\n' "$BB" "$1" | docker build -q -t "$REG/own/app:$1" - >/dev/null
  DOCKER_CONFIG="$T/docker" docker push -q "$REG/own/app:$1" >/dev/null
  docker inspect -f '{{index .RepoDigests 0}}' "$REG/own/app:$1" | sed 's/.*@//'
  docker rmi "$REG/own/app:$1" >/dev/null # the deployer has to pull it, with the login
}

mise x uv -- uv run -q --with bcrypt python -I -c \
  'import bcrypt, sys; print("deployer:" + bcrypt.hashpw(sys.argv[1].encode(), bcrypt.gensalt(5)).decode())' \
  "$REG_PASSWORD" >"$T/auth/htpasswd"
docker run -d --name "$ID-registry" -p "$REG:5000" -v "$T/auth:/auth:ro" -e REGISTRY_AUTH=htpasswd \
  -e REGISTRY_AUTH_HTPASSWD_REALM=test -e REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd docker.io/library/registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586 >/dev/null
for _ in $(seq 30); do curl -fs -u "deployer:$REG_PASSWORD" "http://$REG/v2/" >/dev/null && break; sleep 1; done
(cd "$T" && COSIGN_PASSWORD="" cosign generate-key-pair >/dev/null 2>&1)

pids=()
read -ra groups <<<"${GROUPS_ONLY:-web db sig boot stab srv life mem}"
for g in "${groups[@]}"; do
  (group_"$g") >"$T/$g.out" 2>&1 &
  pids+=($!)
done
rc=0
for p in "${pids[@]}"; do wait "$p" || rc=1; done
for g in "${groups[@]}"; do cat "$T/$g.out"; done
[[ $rc == 0 ]] && echo PASS
exit $rc
