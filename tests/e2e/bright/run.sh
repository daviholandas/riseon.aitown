#!/usr/bin/env bash
# Bright end-to-end run: real broker + egress proxy + gVisor (runsc) sandboxes. See tests/e2e/bright/README.md.
#
#   tests/e2e/bright/run.sh              build images, start the stack, sync the minimal toolchains, run the suites
#   E2E_KEEP=1 tests/e2e/bright/run.sh   leave the stack running afterwards (debugging); remove with E2E_DOWN=1
#   E2E_SKIP_BUILD=1 ...              reuse images from a previous run
#
# Requires: docker (compose v2, Engine API >= 1.45), the `runsc` runtime registered in the Docker daemon,
# a Go toolchain (or mise), and outbound internet (image builds, Go toolchain sync, registry egress checks).
# The script never modifies the Docker daemon and never relaxes the broker's runsc-only policy: without a
# registered `runsc` runtime it stops before starting anything (exit 3).
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)"
cd "$ROOT_DIR"

export E2E_PROJECT="${E2E_PROJECT:-aitown-e2e}"
export SANDBOX_BASE_IMAGE="aitown/sandbox-base:dev"
export BROKER_SOCKET_GID="${BROKER_SOCKET_GID:-10001}"
SANDBOX_NET="aitown-e2e-sandbox-net"

compose() {
  docker compose -p "$E2E_PROJECT" --env-file nodes/bright/.env.example \
    -f nodes/bright/compose.yaml -f nodes/bright/compose.factory.yaml -f nodes/bright/compose.build.yaml -f nodes/bright/compose.e2e.yaml "$@"
}

teardown() {
  # Sandboxes are created by the broker (not by compose): remove any leftover before the network goes away.
  local ids
  ids="$(docker ps -aq --filter "label=aitown.io/managed-by=sandbox-broker" --filter "network=${SANDBOX_NET}" || true)"
  # shellcheck disable=SC2086
  [[ -z "$ids" ]] || docker rm -f $ids >/dev/null 2>&1 || true
  compose --profile init --profile e2e down --volumes --remove-orphans >/dev/null 2>&1 || true
}

if [[ "${E2E_DOWN:-0}" == "1" ]]; then
  teardown
  exit 0
fi

command -v docker >/dev/null || { echo "ERROR: docker is required" >&2; exit 2; }
runtimes="$(docker info --format '{{json .Runtimes}}' 2>/dev/null || true)"
if [[ "$runtimes" != *'"runsc"'* ]]; then
  echo "ERROR: the gVisor runtime 'runsc' is not registered in the Docker daemon." >&2
  echo "       Install gVisor and run 'sudo runsc install && sudo systemctl restart docker' (CI does this in" >&2
  echo "       .github/workflows/e2e.yml). The Bright e2e suite proves the runsc path and has no runc fallback." >&2
  exit 3
fi

if command -v go >/dev/null; then GO=(go); elif command -v mise >/dev/null; then GO=(mise x go -- go); else
  echo "ERROR: go (or mise) is required to build the test binary" >&2; exit 2
fi

DOCKER_SOCK="${DOCKER_HOST:-unix:///var/run/docker.sock}"
DOCKER_SOCK="${DOCKER_SOCK#unix://}"
DOCKER_GID="$(stat -c '%g' "$DOCKER_SOCK")"
export DOCKER_GID

[[ "${E2E_KEEP:-0}" == "1" ]] || trap teardown EXIT
teardown

echo "==> building the e2e test binary (static, uid-1000 runner image has no Go)"
mkdir -p bin/e2e
CGO_ENABLED=0 "${GO[@]}" test -c -tags e2e -o bin/e2e/bright.test ./tests/e2e/bright

if [[ "${E2E_SKIP_BUILD:-0}" != "1" ]]; then
  echo "==> building Bright images from source (nodes/bright/compose.build.yaml)"
  compose --profile init build sandbox-egress-proxy sandbox-broker sandbox-toolchains-init
fi

echo "==> starting egress proxy and sandbox broker"
compose up -d sandbox-egress-proxy sandbox-broker

echo "==> syncing the minimal toolchain set (Go only) into the read-only /toolchains volume"
compose --profile init run --rm sandbox-toolchains-init

echo "==> running the Go e2e suite as uid 1000 in the broker socket group"
status=0
compose --profile e2e run --rm -T e2e-runner || status=$?
if [[ "$status" -ne 0 ]]; then
  echo "==> e2e FAILED (exit $status); broker and proxy logs follow" >&2
  compose logs --no-color --tail 80 sandbox-broker sandbox-egress-proxy >&2 || true
fi
exit "$status"
