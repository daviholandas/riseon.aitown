# shellcheck shell=bash
# Executed inside the disposable Bright guest: the phase 2 boundaries, proved against the running containers.
set -euo pipefail
dispatcher=$(docker ps -q --filter label=com.docker.compose.project=aitown-bright --filter label=com.docker.compose.service=dispatcher)
test -n "$dispatcher"
gateway=$(docker network inspect aitown-bright_dispatcher-web --format '{{(index .IPAM.Config 0).Gateway}}')
# The Hermes network carries an explicit name in compose.factory.yaml (aitown-hermes-net, not project-prefixed).
hermes_gateway=$(docker network inspect aitown-hermes-net --format '{{(index .IPAM.Config 0).Gateway}}')

docker exec -i aitown-hermes python3 - "$hermes_gateway" <<'PY'
import os
import socket
import sys
import urllib.error
import urllib.request

placeholder = "aitown-credential-gateway"
gateway = f"http://{placeholder}:8080"
expected = {
    "ANTHROPIC_BASE_URL": f"{gateway}/anthropic",
    "OPENAI_BASE_URL": f"{gateway}/openai/v1",
    "KILOCODE_BASE_URL": f"{gateway}/kilocode",
    "MINIMAX_BASE_URL": f"{gateway}/minimax/anthropic",
    "GLM_BASE_URL": f"{gateway}/zai/api/coding/paas/v4",
    "GEMINI_BASE_URL": f"{gateway}/google",
    "FIRECRAWL_API_URL": "http://aitown-firecrawl:8080",
    "TELEGRAM_BOT_TOKEN": "0:" + placeholder,
    "AITOWN_DISPATCH_RUNNER": "1",
}
for name in ("ANTHROPIC", "OPENAI", "KILOCODE", "MINIMAX", "ZAI", "GLM", "GOOGLE", "GEMINI", "FIRECRAWL"):
    expected[name + "_API_KEY"] = placeholder
assert all(os.environ[k] == v for k, v in expected.items()), "Hermes environment differs from the gateway placeholders"
assert not any("fixture-" in value for value in os.environ.values()), "a real credential reached Hermes"
assert not any(key.startswith("HERMES_DASHBOARD") for key in os.environ), "Hermes still has dashboard settings"
assert "GITHUB_TOKEN" not in os.environ and not os.path.exists("/var/run/docker.sock")
# Hermes is on hermes-net only: no Caddy, no dispatcher, no dispatcher proxy, no internet.
for target in (("1.1.1.1", 443), ("caddy", 443), ("dispatcher", 8080), ("dispatcher-egress-proxy", 3128)):
    try:
        socket.create_connection(target, timeout=3).close()
    except OSError:
        continue
    raise AssertionError(f"Hermes reached {target}")
# The host metrics route is reachable from a bridge and must refuse anything that is not the dispatcher's token.
# Direct connection: the container has HTTP_PROXY set, and the allowlisted proxy would answer its own 403.
direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))
try:
    with direct.open(f"http://{sys.argv[1]}:8431/api/v1/query?query=up", timeout=3) as response:
        raise AssertionError(f"the metrics route answered Hermes with {response.status}")
except urllib.error.HTTPError as error:
    assert error.code in (401, 403), f"the metrics route answered Hermes with {error.code}"
except OSError:
    pass
PY
docker exec aitown-credential-gateway sh -c '[ "$OPENAI_API_KEY" = fixture-openai-key ] && [ -z "${GITHUB_TOKEN:-}" ]'

# The dispatcher: its key file, the shared runner socket, no Docker socket, no host path for the front-end, and a
# metrics route that answers only with its own token and only for /api/v1/query.
mounts=$(docker inspect -f '{{range .Mounts}}{{.Destination}}{{"\n"}}{{end}}' "$dispatcher")
grep -qx /srv/dashboard <<<"$mounts" && { echo 'FAIL: the dashboard front-end is mounted from the host'; exit 1; }
# The dispatcher image has no Python: the probe is the Hermes image inside the dispatcher's own network namespace, with
# its volumes and its environment.
probe_env=$(mktemp)
docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' "$dispatcher" | grep '^DISPATCHER_' >"$probe_env"
docker run --rm -i --pull never --user 1000:1000 --network "container:$dispatcher" --volumes-from "$dispatcher:ro" \
  --env-file "$probe_env" --entrypoint python3 "$(docker inspect -f '{{.Image}}' aitown-hermes)" - "$gateway" <<'PY'
import http.client
import os
import socket
import sys
import urllib.error
import urllib.request
from pathlib import Path

gateway = sys.argv[1]
assert Path(os.environ["DISPATCHER_APP_KEY"]).is_file()
assert not Path("/var/run/docker.sock").exists()
with socket.socket(socket.AF_UNIX) as sock:
    sock.connect(os.environ["DISPATCHER_RUNNER_SOCKET"])
    sock.sendall(b"GET /runs/ HTTP/1.0\r\n\r\n")
    with http.client.HTTPResponse(sock) as response:
        response.begin()
        assert response.status == 404, f"unexpected runner answer {response.status}"


# Direct connection: the dispatcher has HTTP_PROXY set and its metrics client does not use a proxy.
direct = urllib.request.build_opener(urllib.request.ProxyHandler({}))


def call(path, token=None, data=None):
    request = urllib.request.Request(f"http://{gateway}:8431{path}", data=data)
    if token:
        request.add_header("Authorization", f"Bearer {token}")
    try:
        with direct.open(request, timeout=5) as response:
            return response.status, response.read()
    except urllib.error.HTTPError as error:
        return error.code, error.read()


token = os.environ["DISPATCHER_METRICS_TOKEN"]
status, body = call("/api/v1/query?query=up", token)
assert status == 200 and b'"status":"success"' in body, (status, body[:200])
assert call("/api/v1/query?query=up")[0] in (401, 403), "the metrics route answered without its token"
assert call("/api/v1/export?match[]=up", token)[0] != 200, "the metrics route allowed an export"
assert call("/api/v1/write", token, b"")[0] != 200, "the metrics route allowed a write"
PY
rm -f "$probe_env"

response=$(curl -fsS --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  -H 'Content-Type: application/json' -d '{"task_id":"factory-vm","memory_mb":256}' http://broker/v1/sandboxes)
id=$(jq -er .id <<<"$response")
trap 'docker container stop "$id" >/dev/null 2>&1 || true' EXIT
test "$(docker inspect "$id" -f '{{.HostConfig.Runtime}} {{.State.Running}}')" = 'runsc true'
docker exec "$id" sh -ec 'test -z "${GITHUB_TOKEN:-}"; test ! -e /run/hermes-runner/runner.sock; test ! -e /var/run/docker.sock'
# Transport level: a sandbox has no route to the dispatcher, and the metrics route never answers it.
dispatcher_ip=$(docker inspect -f '{{(index .NetworkSettings.Networks "aitown-bright_dispatcher-web").IPAddress}}' \
  "$dispatcher")
code=$(docker exec "$id" curl --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 3 "http://$dispatcher_ip:8080/" 2>/dev/null || true)
[[ $code == 000 ]] || { echo "FAIL: sandbox reached the dispatcher directly ($code)"; exit 1; }
code=$(docker exec "$id" curl --noproxy '*' -s -o /dev/null -w '%{http_code}' -m 3 "http://$gateway:8431/api/v1/query?query=up" 2>/dev/null || true)
[[ $code == 000 || $code == 401 || $code == 403 ]] || { echo "FAIL: the metrics route answered a sandbox with $code"; exit 1; }
curl -fsS -X DELETE --unix-socket "$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock" \
  "http://broker/v1/sandboxes/$id" >/dev/null
# A sandbox at its whole production limit (nothing requested: the broker's own memory and swap) leaves the node
# with memory and every other service healthy. The allocation stays under the limit on purpose: this proves the
# budget, while tests/e2e/bright proves the kill. The watchdog raises its memory alert below the greater of 10%
# or 256 MiB of available memory and clears it above 15% (docs/v2/bright-watchdog.md): with the sandbox full the
# node must stay above the first, so the full sandbox is not an alert by itself.
sock="$(docker volume inspect -f '{{.Mountpoint}}' aitown-bright_broker-sock)/broker.sock"
response=$(curl -fsS --unix-socket "$sock" -H 'Content-Type: application/json' \
  -d '{"task_id":"factory-vm-full"}' http://broker/v1/sandboxes)
full=$(jq -er .id <<<"$response")
trap 'docker rm -f "$full" >/dev/null 2>&1 || true' EXIT
test "$(jq -er .memory_mb <<<"$response")" = 8192
test "$(docker inspect "$full" -f '{{.HostConfig.MemorySwap}}')" = "$((9216 * 1024 * 1024))"
# 3.2 GB of real memory in one variable of each of two shells (gVisor streams it in at about 30 MB/s), then held.
for _ in 1 2; do
  docker exec -d "$full" bash -c 'held=$(head -c 3200000000 /dev/zero | tr "\0" x); sleep 120'
done
scope="/sys/fs/cgroup/system.slice/docker-$(docker inspect -f '{{.Id}}' "$full").scope"
used=0
for _ in $(seq 240); do
  used=$(cat "$scope/memory.current" 2>/dev/null || echo 0)
  [[ $used -gt 5800000000 ]] && break
  sleep 1
done
[[ $used -gt 5800000000 ]] || { echo "FAIL: the sandbox only reached $used bytes"; exit 1; }
available=$(awk '/^MemAvailable:/ {print $2}' /proc/meminfo)
total=$(awk '/^MemTotal:/ {print $2}' /proc/meminfo)
floor=$((total * 10 / 100))
[[ $available -gt $floor && $available -gt 262144 ]] ||
  { echo "FAIL: $available kB of $total kB available with a sandbox at its limit (watchdog alert floor $floor kB)"; exit 1; }
unhealthy=$(docker ps --filter label=com.docker.compose.project=aitown-bright --format '{{.Names}} {{.Status}}' | grep -i unhealthy || true)
[[ -z $unhealthy ]] || { echo "FAIL: services unhealthy with a sandbox at its limit: $unhealthy"; exit 1; }
test "$(docker inspect -f '{{.State.Running}}' "$full")" = true
echo "ok: sandbox at $((used / 1048576)) MiB, node available $((available / 1024)) MiB of $((total / 1024)) MiB, all services healthy"
curl -fsS -X DELETE --unix-socket "$sock" "http://broker/v1/sandboxes/$full" >/dev/null
