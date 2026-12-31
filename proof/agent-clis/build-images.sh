#!/usr/bin/env bash
# Builds the two binaries and the images of the proof, with the factory's own egress proxy and credential gateway.
# Usage: proof/agent-clis/build-images.sh
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
prefix="agentcli-proof"

mkdir -p "$here/build"
(cd "$here/driver" && CGO_ENABLED=0 go build -trimpath -o "$here/build/mcp-bridge" ./cmd/mcpbridge)
(cd "$here/driver" && CGO_ENABLED=0 go build -trimpath -o "$here/build/proof-server" ./cmd/proofserver)

for name in sandbox claude codex omp agy server; do
  docker build -q \
    -f "$here/docker/$name/Dockerfile" \
    -t "$prefix-$name" \
    "$here" >/dev/null
  echo "built $prefix-$name"
done

for pair in "sandbox-egress-proxy egress-proxy" "credential-gateway credential-gateway"; do
  read -r source name <<<"$pair"
  docker build -q \
    -f "$here/../../nodes/bright/images/$source/Dockerfile" \
    -t "$prefix-$name" \
    "$here/../.." >/dev/null
  echo "built $prefix-$name"
done
