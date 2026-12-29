#!/usr/bin/env bash
set -euo pipefail

scratch="$(mktemp -d)"
network="factory-${scratch##*/}"
container="$network-api"
cleanup() {
    docker rm -f "$container" >/dev/null 2>&1 || true
    docker network rm "$network" >/dev/null 2>&1 || true
    rmdir "$scratch"
}
trap cleanup EXIT

api_image="$(docker build -q -f services/api/Dockerfile services/api)"
worker_image="$(docker build -q -f services/worker/Dockerfile services/worker)"
docker network create --internal "$network" >/dev/null
docker run -d --name "$container" --network "$network" --network-alias api "$api_image" >/dev/null
for ((attempt = 0; attempt < 40; attempt++)); do
    health="$(docker inspect --format '{{.State.Health.Status}}' "$container")"
    [[ "$health" == healthy || "$health" == unhealthy ]] && break
    sleep 0.25
done
if [[ "$health" != healthy ]]; then
    docker logs "$container" >&2
    exit 1
fi
result="$(docker run --rm --network "$network" "$worker_image")"
if [[ "$result" != "received reindex" ]]; then
    printf 'Unexpected worker result: %s\n' "$result" >&2
    exit 1
fi
printf '%s\n' "$result"
