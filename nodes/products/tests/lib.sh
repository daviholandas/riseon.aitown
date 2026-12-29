# shellcheck shell=bash
# Shared setup for the local tests: a throwaway platform (socket proxy + doco-cd) on this machine's Docker,
# polling a local git copy of deploy-example. Everything is prefixed with $ID and removed by cleanup().
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
NODE=$(dirname "$HERE")
ID="${TEST_ID:-pn$$}"
T=$(mktemp -d "/tmp/aitown-$ID.XXXXXX")
chmod 0755 "$T"
API_PORT=${API_PORT:-29080}
METRICS_PORT=${METRICS_PORT:-29120}
READ_KEY="read-$ID-not-a-real-key"

compose() {
  DOCO_UID=$(id -u) DOCO_DATA_DIR="$T/data" SECRETS_DIR="$T/secrets" TAILNET_IP=127.0.0.1 HUB_TAILNET_IP=127.0.0.1 \
    DOCO_API_PORT=$API_PORT DOCO_METRICS_PORT=$METRICS_PORT DEPLOY_REPO_URL=file:///repo TEST_REPO="$T/repo" \
    POLL_INTERVAL=10s docker compose -p "$ID-platform" -f "$NODE/platform/compose.yaml" -f "$HERE/compose.test.yaml" "$@"
}

git_repo() { git -C "$T/repo" -c user.name=test -c user.email=test@example.invalid "$@"; }

commit() { git_repo add -A && git_repo commit -qm "$1" && git_repo rev-parse HEAD; }

setup() {
  mkdir -p "$T/repo" "$T/data" "$T/secrets"
  cp -a "$NODE/deploy-example/." "$T/repo/"
  # Unique stack names and high loopback ports, so nothing on this machine is touched.
  sed -i "s/^name: /name: $ID-/; s/^reconciliation: false/reconciliation: false\nprune_images: false/" \
    "$T"/repo/.doco-cd.*.yaml
  sed -i 's/HELLO_PORT:-18080/HELLO_PORT:-28080/' "$T/repo/production/hello/compose.yaml"
  sed -i 's/HELLO_PORT:-18081/HELLO_PORT:-28081/' "$T/repo/staging/hello/compose.yaml"
  age-keygen -o "$T/secrets/sops_age_key" 2>/dev/null
  local pub
  pub=$(age-keygen -y "$T/secrets/sops_age_key")
  for env in staging production; do
    printf 'POSTGRES_PASSWORD=test-only-%s\n' "$env" >"$T/repo/$env/orders/.env"
    sops encrypt --age "$pub" --input-type dotenv --output-type dotenv -i "$T/repo/$env/orders/.env"
  done
  rm "$T/repo/.sops.yaml"
  : >"$T/secrets/git_access_token"
  : >"$T/secrets/metrics_token"
  printf -- '- key: %s\n  role: read\n' "$READ_KEY" >"$T/secrets/api_keys"
  git -C "$T/repo" init -q -b main
  commit "good release" >/dev/null
}

stacks() { for e in staging production; do for a in hello orders; do echo "$ID-$e-$a"; done; done; }

cleanup() {
  local p
  compose down -v --remove-orphans >/dev/null 2>&1 || true
  for p in $(stacks); do
    docker ps -aq --filter "label=com.docker.compose.project=$p" | xargs -r docker rm -f >/dev/null
    docker volume ls -q --filter "label=com.docker.compose.project=$p" | xargs -r docker volume rm >/dev/null
    docker network ls -q --filter "label=com.docker.compose.project=$p" | xargs -r docker network rm >/dev/null
  done
  rm -rf -- "$T"
}

# wait_for <seconds> <command...>
wait_for() {
  local end=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < end)) || return 1
    sleep 3
  done
}

health() { docker inspect -f '{{.State.Health.Status}}' "$1-$2-1" 2>/dev/null; }
is_healthy() { [[ $(health "$1" "$2") == healthy ]]; }
page() { curl -fsS --max-time 3 "http://127.0.0.1:$1/"; }
