#!/usr/bin/env bash
# End-to-end proof of the dispatcher flow with the real images (see README.md).
#
#   tests/e2e/dispatch/run.sh                     build, start, run, tear down
#   E2E_KEEP=1 tests/e2e/dispatch/run.sh          keep the stack for debugging; E2E_DOWN=1 removes it
#   E2E_AGENTS=1 tests/e2e/dispatch/run.sh        the flow with the agent runtime configured (a fake runtime)
#
# Requires docker (compose v2), a Go toolchain and openssl. It never touches a
# real GitHub, a real model provider or a production host: the GitHub API, the
# git remote and the LLM are fakes inside the test container.
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT_DIR"

E2E_PROJECT=aitown-e2e-dispatch
E2E_RUNTIME="${E2E_RUNTIME:-runsc}"
# bcrypt (cost 10) of the test-only password "e2e-dispatcher-password".
# shellcheck disable=SC2016
E2E_PASSWORD_HASH='$2a$10$T9.EbtdGs.aO/Dp6xi2RdumaOPcafmSB5RFj5AxjanTxQvUcsgrre'
DOCKER_SOCK="${DOCKER_HOST:-unix:///var/run/docker.sock}"
DOCKER_SOCK="${DOCKER_SOCK#unix://}"
export E2E_PASSWORD_HASH
DOCKER_GID="$(stat -c '%g' "$DOCKER_SOCK")"
export DOCKER_GID
if [[ "${E2E_AGENTS:-0}" == "1" ]]; then
  export E2E_AGENTS_SOCKET=/run/agent-runtime/runtime.sock
  export E2E_TEST_RUN="${E2E_TEST_RUN:-^TestAgentRuntime}"
fi

compose() {
  docker compose -p "$E2E_PROJECT" -f tests/e2e/dispatch/compose.e2e.yaml "$@"
}

build_images() {
  docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml \
    -f nodes/bright/compose.factory.yaml -f nodes/bright/compose.build.yaml \
    build hermes dispatcher sandbox-broker sandbox-egress-proxy credential-gateway
  # Always built, from cache when nothing changed: an image left by another checkout would prove the wrong code.
  docker compose --env-file nodes/bright/.env.example -f nodes/bright/compose.yaml \
    -f nodes/bright/compose.factory.yaml -f nodes/bright/compose.build.yaml --profile init \
    build sandbox-toolchains-init
}

teardown() {
  local ids
  ids="$(docker ps -aq --filter "label=aitown.io/managed-by=sandbox-broker" \
    --filter "network=aitown-e2e-dispatch-sandbox-net" || true)"
  # shellcheck disable=SC2086
  [[ -z "$ids" ]] || docker rm -f $ids >/dev/null 2>&1 || true
  compose down --volumes --remove-orphans >/dev/null 2>&1 || true
  # The broker creates this empty volume on its first sandbox without Compose labels.
  docker volume rm "${E2E_PROJECT}_sandbox-toolchains" >/dev/null 2>&1 || true
  if [[ "${E2E_KEEP:-0}" != "1" && -f "$E2E_DIR/.dispatch-fixtures" ]]; then
    rm -rf -- "$E2E_DIR"
  fi
}

memory_sampler=
# shellcheck disable=SC2329
finish() {
  if [[ -n "$memory_sampler" ]]; then
    kill "$memory_sampler" 2>/dev/null || true
    wait "$memory_sampler" 2>/dev/null || true
  fi
  if [[ "${E2E_KEEP:-0}" != "1" ]]; then
    teardown
  fi
}

command -v docker >/dev/null || { echo "ERROR: docker is required" >&2; exit 2; }
command -v openssl >/dev/null || { echo "ERROR: openssl is required" >&2; exit 2; }
runtimes="$(docker info --format '{{json .Runtimes}}' 2>/dev/null || true)"
if [[ "${E2E_DOWN:-0}" != "1" && ( "$E2E_RUNTIME" != "runsc" || "$runtimes" != *'"runsc"'* ) ]]; then
  echo "ERROR: the test requires the registered gVisor runtime runsc." >&2
  exit 3
fi
E2E_DIR="${E2E_DIR:-$(mktemp -d /tmp/aitown-e2e-dispatch.XXXXXX)}"
export E2E_DIR

if [[ "${E2E_DOWN:-0}" == "1" ]]; then
  teardown
  exit 0
fi

if [[ -L "$E2E_DIR" || ( -d "$E2E_DIR" && ! -f "$E2E_DIR/.dispatch-fixtures" && -n "$(ls -A -- "$E2E_DIR")" ) ]]; then
  echo "ERROR: E2E_DIR must be empty or a previous dispatch fixture directory." >&2
  exit 2
fi

trap finish EXIT
teardown

echo "==> fixtures in $E2E_DIR"
mkdir -p "$E2E_DIR"/{tls,runner,agents,profiles}
touch "$E2E_DIR/.dispatch-fixtures"
chmod 0770 "$E2E_DIR/runner" "$E2E_DIR/agents"
openssl req -x509 -newkey rsa:2048 -nodes -keyout "$E2E_DIR/tls/ca.key" -out "$E2E_DIR/tls/ca.crt" \
  -days 2 -subj "/CN=aitown e2e ca" >/dev/null 2>&1
openssl req -newkey rsa:2048 -nodes -keyout "$E2E_DIR/tls/server.key" -out "$E2E_DIR/tls/server.csr" \
  -subj "/CN=github.com" >/dev/null 2>&1
cat > "$E2E_DIR/tls/ext.cnf" <<'EOF'
subjectAltName=DNS:api.github.com,DNS:github.com,DNS:localhost
extendedKeyUsage=serverAuth
EOF
openssl x509 -req -in "$E2E_DIR/tls/server.csr" -CA "$E2E_DIR/tls/ca.crt" -CAkey "$E2E_DIR/tls/ca.key" \
  -CAcreateserial -out "$E2E_DIR/tls/server.crt" -days 2 -extfile "$E2E_DIR/tls/ext.cnf" >/dev/null 2>&1
chmod 0644 "$E2E_DIR/tls/server.key"
# A throwaway key: the dispatcher only needs a valid RSA PEM to sign its own JWT.
openssl genrsa -out "$E2E_DIR/github-app.pem" 2048 >/dev/null 2>&1
chmod 0644 "$E2E_DIR/github-app.pem" "$E2E_DIR/dispatcher.yaml" 2>/dev/null || true
cat > "$E2E_DIR/dispatcher.yaml" <<'EOF'
owner: owner
app_bot: factory-bot[bot]
authors:
  - owner
projects:
  - repo: octo-org/example
    checks:
      - build
    check_app: github-actions
origin: https://localhost
concurrent: 1
daily_runs: 60
daily_tokens: 20000000
run_token_reserve: 200000
EOF
chmod 0644 "$E2E_DIR/dispatcher.yaml"

echo "==> images"
if [[ "${E2E_SKIP_BUILD:-0}" != "1" ]]; then
  build_images
fi
if [[ "${E2E_SKIP_FAKE_BUILD:-0}" != "1" ]]; then
  compose build fake
fi

echo "==> e2e role profiles (anthropic primary for lead and engineer, zai for the reviewer, production fallbacks)"
docker run --rm --user 0:0 --name aitown-e2e-dispatch-profiles -v "$E2E_DIR:/e2e" --entrypoint /bin/bash \
  aitown/hermes:dev -lc '
set -e
chown 1000:1000 /e2e/runner /e2e/agents
rm -rf /e2e/profiles
cp -r /opt/aitown/factory/profiles /e2e/profiles
chown -R 1000:1000 /e2e/profiles
/opt/venv/bin/python3 - <<PY
import pathlib, yaml
plan = {"architect-lead": ("anthropic", "claude-sonnet-5-6"),
        "engineer": ("anthropic", "claude-sonnet-5-6"),
        "reviewer": ("zai", "glm-5.2")}
for role, (provider, model) in plan.items():
    path = pathlib.Path("/e2e/profiles") / role / "config.yaml"
    config = yaml.safe_load(path.read_text())
    config["model"] = {"provider": provider, "default": model}
    config["models_dev"] = {"url": "http://aitown-e2e-dispatch-fake:8080/models-dev"}
    config.setdefault("agent", {}).update(api_max_retries=1, auto_recovery_cycles=0, offline_wait_minutes=0)
    path.write_text(yaml.safe_dump(config))
PY
'

echo "==> test binary"
mkdir -p bin/e2e
CGO_ENABLED=0 go test -c -tags e2e -o bin/e2e/dispatch.test ./tests/e2e/dispatch

echo "==> running the flow (runtime: runsc)"
compose up -d
if [[ -n "${E2E_MEMORY_LOG:-}" ]]; then
  bash tests/e2e/dispatch/sample-memory.sh aitown-e2e-dispatch-hermes >"$E2E_MEMORY_LOG" &
  memory_sampler=$!
fi
docker logs -f aitown-e2e-dispatch-fake
status="$(docker wait aitown-e2e-dispatch-fake)"
if [[ "$status" -ne 0 ]]; then
  echo "==> e2e FAILED (exit $status); container logs follow" >&2
  compose logs --no-color --tail 120 >&2 || true
fi
exit "$status"
