#!/usr/bin/env bash
# Signs one CLI in, by hand, inside its own container.
#
#   proof/agent-clis/login.sh <cli>
#
# The script opens the sign-in of the vendor in the terminal. There is no
# browser in the container, so the flow that prints a URL and asks for a code
# is used: the owner opens the URL on their own machine, signs in, and types
# the code back into the terminal.
#
# The credential is never read, printed or copied by this script: it stays in
# the volume of the CLI, which only that CLI can mount.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
cli="${1:-}"
if [ -z "$cli" ]; then
  echo "usage: login.sh <claude|codex|omp|agy>" >&2
  exit 2
fi

volume="agentcli-${cli}-home"
network="agentcli-${cli}-net"
proxy="agentcli-${cli}-egress"
image="agentcli-proof-${cli}"

# The provider of the CLI and the hosts it may reach. Only these hosts leave
# the machine, and only through the egress proxy.
case "$cli" in
  claude) provider="api.anthropic.com" ;;
  codex)  provider="chatgpt.com" ;;
  omp)    provider="api.anthropic.com" ;;
  agy)    provider="daily-cloudcode-pa.googleapis.com" ;;
  *) echo "unknown cli: $cli" >&2; exit 2 ;;
esac

allowlist="$here/allowlist/${cli}.yaml"
if [ ! -f "$allowlist" ]; then
  echo "missing allowlist: $allowlist" >&2
  exit 1
fi

docker volume create "$volume" >/dev/null
docker network create "$network" >/dev/null 2>&1 || true

# The egress proxy of the factory, with the allowlist of this CLI. The
# container of the CLI only reaches the proxy.
docker rm -f "$proxy" >/dev/null 2>&1 || true
docker run -d --name "$proxy" --network "$network" \
  -v "$allowlist:/etc/aitown/egress-allowlist.yaml:ro" \
  -e EGRESS_PROXY_LISTEN=":3128" \
  -e EGRESS_ALLOWLIST_PATH="/etc/aitown/egress-allowlist.yaml" \
  agentcli-proof-egress-proxy >/dev/null

proxy_ip=$(docker inspect -f '{{with index .NetworkSettings.Networks "'"$network"'"}}{{.IPAddress}}{{end}}' "$proxy")

# The command that signs the CLI in. Each vendor has its own.
case "$cli" in
  claude) signin="claude auth login" ;;
  codex)  signin="codex login --device-auth" ;;
  omp)    signin="omp login anthropic" ;;
  agy)    signin="agy login --no-browser" ;;
esac

if [ ! -t 0 ]; then
  echo "the sign-in needs a terminal: run this command in the terminal of the owner" >&2
  exit 2
fi

echo "== signing in $cli"
echo "   provider: $provider (through the egress proxy of the factory)"
echo "   the credential stays in the volume $volume"
echo

docker run --rm -it --name "agentcli-${cli}-login" \
  --network "$network" \
  -v "$volume:/home/agent" \
  -e HTTPS_PROXY="http://${proxy_ip}:3128" \
  -e HTTP_PROXY="http://${proxy_ip}:3128" \
  "$image" sh -c "$signin"

# The state of the login, without the credential. Each vendor has its own
# command for that.
case "$cli" in
  claude) status="claude auth status" ;;
  codex)  status="codex login status" ;;
  omp)    status="omp auth" ;;
  agy)    status="agy login --status" ;;
esac

# The state of the login, without the credential. The output is not printed:
# only the state is.
docker run --rm --name "agentcli-${cli}-status" \
  --network "$network" \
  -v "$volume:/home/agent" \
  -e HTTPS_PROXY="http://${proxy_ip}:3128" \
  -e HTTP_PROXY="http://${proxy_ip}:3128" \
  "$image" sh -c "$status" >/dev/null 2>&1 && rc=0 || rc=$?

# Only the state is shown. The credential is never printed.
if [ "$rc" -eq 0 ]; then
  echo
  echo "== $cli: signed in"
else
  echo
  echo "== $cli: not signed in"
fi

docker rm -f "$proxy" >/dev/null 2>&1 || true
