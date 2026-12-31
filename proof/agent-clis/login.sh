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
uplink="agentcli-${cli}-uplink"
proxy="agentcli-${cli}-egress"
login_ctr="agentcli-${cli}-login"
status_ctr="agentcli-${cli}-status"
image="agentcli-proof-${cli}"

print_refused_hosts() {
  local refused
  refused="$(docker logs "$proxy" 2>&1 | grep '"action":"deny"' | sed -n 's/.*"host":"\([^"]*\)".*/\1/p' | sort -u || true)"
  if [ -n "$refused" ]; then
    echo "proxy refused hosts:" >&2
    while IFS= read -r host; do
      [ -n "$host" ] && echo "  $host" >&2
    done <<< "$refused"
  fi
}

cleanup() {
  docker rm -f "$login_ctr" "$status_ctr" "$proxy" >/dev/null 2>&1 || true
  docker network rm "$network" "$uplink" >/dev/null 2>&1 || true
}
trap cleanup EXIT INT TERM

# The provider of the CLI and the hosts it may reach. Only these hosts leave
# the machine, and only through the egress proxy. omp never uses the Claude
# login: it runs GLM on Z.AI through the factory's credential gateway.
case "$cli" in
  claude) provider="api.anthropic.com" ;;
  codex)  provider="chatgpt.com" ;;
  omp)
    secret_dir="${XDG_CONFIG_HOME:-$HOME/.config}/aitown"
    secret_file="${secret_dir}/omp-gateway.env"
    mkdir -p "$secret_dir"
    chmod 700 "$secret_dir"
    printf 'Z.AI API key (hidden): ' >&2
    if [ -t 0 ]; then
      IFS= read -rs zai_key
      echo >&2
    else
      IFS= read -r zai_key
    fi
    case "$zai_key" in
      *[[:space:]]*|*[$'\r\n']*)
        echo "invalid Z.AI API key: must not contain whitespace or control characters" >&2
        unset zai_key
        exit 1
        ;;
    esac
    if [ "${#zai_key}" -lt 8 ]; then
      echo "invalid Z.AI API key: must be at least 8 characters" >&2
      unset zai_key
      exit 1
    fi
    tmp_file="$(mktemp "${secret_dir}/.omp-gateway.env.XXXXXX")"
    chmod 600 "$tmp_file"
    printf 'ZAI_API_KEY=%s\n' "$zai_key" > "$tmp_file"
    unset zai_key
    mv -f "$tmp_file" "$secret_file"
    chmod 600 "$secret_file"
    if [ -s "$secret_file" ] && grep -q '^ZAI_API_KEY=.\{8,\}$' "$secret_file"; then
      echo "== omp: signed in (Z.AI key stored for credential gateway at $secret_file)"
      exit 0
    fi
    echo "== omp: not signed in"
    exit 1
    ;;
  agy)    provider="daily-cloudcode-pa.googleapis.com" ;;
  *) echo "unknown cli: $cli" >&2; exit 2 ;;
esac

allowlist="$here/allowlist/${cli}.yaml"
if [ ! -f "$allowlist" ]; then
  echo "missing allowlist: $allowlist" >&2
  exit 1
fi

docker volume create "$volume" >/dev/null
docker network rm "$network" "$uplink" >/dev/null 2>&1 || true
docker network create --driver bridge --internal "$network" >/dev/null
docker network create --driver bridge "$uplink" >/dev/null

# The egress proxy connects to both the internal network (CLI only) and the
# uplink network (internet). The CLI container joins only the internal network.
docker rm -f "$proxy" >/dev/null 2>&1 || true
docker create --name "$proxy" --network "$uplink" \
  -v "$allowlist:/etc/aitown/egress-allowlist.yaml:ro" \
  -e EGRESS_PROXY_LISTEN=":3128" \
  -e EGRESS_ALLOWLIST_PATH="/etc/aitown/egress-allowlist.yaml" \
  agentcli-proof-egress-proxy >/dev/null
docker network connect "$network" "$proxy"
docker start "$proxy" >/dev/null

proxy_ready=0
for _ in $(seq 1 50); do
  if docker exec "$proxy" wget -Y off -q -O /dev/null http://127.0.0.1:3128/healthz 2>/dev/null; then
    proxy_ready=1
    break
  fi
  sleep 0.2
done
if [ "$proxy_ready" -ne 1 ]; then
  echo "egress proxy did not become ready" >&2
  exit 1
fi

proxy_ip=$(docker inspect -f '{{with index .NetworkSettings.Networks "'"$network"'"}}{{.IPAddress}}{{end}}' "$proxy")

# The command that signs the CLI in. Each vendor has its own.
case "$cli" in
  claude) signin="claude auth login" ;;
  codex)  signin="codex login --device-auth" ;;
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

signin_rc=0
docker run --rm -it --name "$login_ctr" \
  --network "$network" \
  -v "$volume:/home/agent" \
  -e HTTPS_PROXY="http://${proxy_ip}:3128" \
  -e HTTP_PROXY="http://${proxy_ip}:3128" \
  "$image" sh -c "$signin" || signin_rc=$?

# The state of the login, without the credential. Each vendor has its own
# command for that.
case "$cli" in
  claude) status="claude auth status" ;;
  codex)  status="codex login status" ;;
  agy)    status="agy login --status" ;;
esac

# The state of the login, without the credential. The output is not printed:
# only the state is.
docker run --rm --name "$status_ctr" \
  --network "$network" \
  -v "$volume:/home/agent" \
  -e HTTPS_PROXY="http://${proxy_ip}:3128" \
  -e HTTP_PROXY="http://${proxy_ip}:3128" \
  "$image" sh -c "$status" >/dev/null 2>&1 && rc=0 || rc=$?

# Only the state is shown. The credential is never printed.
if [ "$rc" -eq 0 ] && [ "$signin_rc" -eq 0 ]; then
  echo
  echo "== $cli: signed in"
else
  echo
  echo "== $cli: not signed in"
  print_refused_hosts
  exit 1
fi
