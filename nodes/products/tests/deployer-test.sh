#!/usr/bin/env bash
# End-to-end proof of the deployer prototype on the local Docker. Independent scenario groups run in parallel, each with
# its own deploy repository, state directory, stack prefix and loopback ports.
# Needs docker + compose, git, jq, go, sops, age-keygen, curl, mise (for cosign).
# Group functions run through "group_$g" and assertions use `a && b || fail`:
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
deploy() { "$D/../deployer" "$D/config.json" >>"$D/run.log" 2>&1; }
page() { curl -fsS --max-time 3 "http://127.0.0.1:$1/"; }

new_group() { # name prod-port staging-port apps...
  G=$1 D="$T/$1" P="$ID$1-"
  local prod=$2 staging=$3 env app
  shift 3
  mkdir -p "$D/repo"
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
      Environments: ["production", "staging"], WaitSeconds: 60, ThirdParty: ["docker.io/library/"],
      Signed: [{Prefix: $reg, VerifyArgs: ["--key", $pub, "--insecure-ignore-tlog=true", "--allow-http-registry"]}],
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
  [[ $(state production-orders Status) == error && $(cid production-orders-worker) == "$before" &&
    $(health production-orders-worker) == healthy ]] || fail "sops failure touched the stack"
  echo "ok 13 - SOPS failure: nothing touched, retried on the next run"
}

# ---- group sig: signatures ----
group_sig() {
  new_group sig 28380 28381 hello
  rm -rf "$D/repo/staging"
  local signed unsigned
  signed=$(push signed) unsigned=$(push unsigned)
  (cd "$T" && COSIGN_PASSWORD="" cosign sign --yes --key cosign.key --use-signing-config=false --tlog-upload=false \
    --allow-http-registry "$REG/own/app@$signed") >>"$D/run.log" 2>&1 || fail "sign"
  sed -i "s#image: .*#image: $REG/own/app@$signed#" "$D/repo/production/hello/compose.yaml"
  commit "signed image"
  deploy || fail "signed image rejected"
  [[ $(state production-hello Status) == ok && $(page 28380) == "hello from production" ]] || fail "signed image"
  echo "ok 14 - own image with a valid signature deployed"
  local before
  before=$(cid production-hello-web)
  sed -i "s#image: .*#image: $REG/own/app@$unsigned#" "$D/repo/production/hello/compose.yaml"
  commit "unsigned image"
  deploy && fail "unsigned image accepted"
  grep -q "signature of .* not verified" <<<"$(state production-hello Cause)" || fail "wrong cause"
  [[ $(cid production-hello-web) == "$before" ]] || fail "touched"
  echo "ok 15 - unsigned own image refused, running release untouched"
  (cd "$T" && COSIGN_PASSWORD="" cosign generate-key-pair --output-key-prefix other >/dev/null 2>&1)
  jq --arg k "$T/other.pub" '.Signed[0].VerifyArgs[1] = $k' "$D/config.json" >"$D/c2" && mv "$D/c2" "$D/config.json"
  sed -i "s#image: .*#image: $REG/own/app@$signed#" "$D/repo/production/hello/compose.yaml"
  echo changed >"$D/repo/production/hello/www/index.html"
  commit "signed by someone else"
  deploy && fail "foreign signature accepted"
  [[ $(cid production-hello-web) == "$before" ]] || fail "touched by foreign signature"
  echo "ok 16 - image signed by a key this node does not trust: refused"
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

push() { # tag -> digest of a distinct image in the local registry
  printf 'FROM %s\nLABEL variant=%s\n' "$BB" "$1" | docker build -q -t "$REG/own/app:$1" - >/dev/null
  docker push -q "$REG/own/app:$1" >/dev/null
  docker inspect -f '{{index .RepoDigests 0}}' "$REG/own/app:$1" | sed 's/.*@//'
}

docker run -d --name "$ID-registry" -p "$REG:5000" docker.io/library/registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586 >/dev/null
for _ in $(seq 30); do curl -fs "http://$REG/v2/" >/dev/null && break; sleep 1; done
(cd "$T" && COSIGN_PASSWORD="" cosign generate-key-pair >/dev/null 2>&1)

pids=()
for g in web db sig boot; do
  (group_"$g") >"$T/$g.out" 2>&1 &
  pids+=($!)
done
rc=0
for p in "${pids[@]}"; do wait "$p" || rc=1; done
cat "$T"/{web,db,sig,boot}.out
[[ $rc == 0 ]] && echo PASS
exit $rc
