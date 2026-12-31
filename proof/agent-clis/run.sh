#!/usr/bin/env bash
# Runs every fake-model check of the proof and cleans up after itself.
#
#   proof/agent-clis/run.sh                 # every check
#   proof/agent-clis/run.sh probe canary    # only these checks
#
# Environment:
#   PREFIX        unique prefix for containers, networks and results (default:
#                 agentcli-proof-<pid>-<timestamp>)
#   SKIP_BUILD=1  do not rebuild the images
#   RESULTS       directory of the JSON reports (default: proof/agent-clis/results)
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
prefix="${PREFIX:-agentcli-proof-$$-$(date +%s)}"
results="${RESULTS:-$here/results}"
mkdir -p "$results"

cleanup() {
  docker ps -a --filter "name=^${prefix}-" --format '{{.Names}}' | while read -r name; do
    [ -n "$name" ] && docker rm -f "$name" >/dev/null 2>&1 || true
  done
  for net in "${prefix}-cli" "${prefix}-drv" "${prefix}-net"; do
    docker network rm "$net" >/dev/null 2>&1 || true
  done
  docker volume ls --filter "name=^${prefix}" --format '{{.Name}}' | while read -r vol; do
    [ -n "$vol" ] && docker volume rm "$vol" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

checks=("$@")
if [ ${#checks[@]} -eq 0 ]; then
  checks=(probe canary takeover watchdog measure control)
fi

if [ "${SKIP_BUILD:-0}" != "1" ]; then
  "$here/build-images.sh"
fi

(cd "$here/driver" && go build -trimpath -o "$here/build/driver" .)

for check in "${checks[@]}"; do
  echo "== check: $check"
  "$here/build/driver" "$check" -prefix "$prefix" | tee "$results/$check.json"
done

echo "== results in $results"
