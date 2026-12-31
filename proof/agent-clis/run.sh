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
#
# With --real the checks run against the real provider of the CLI, with the
# login of the owner in the volume of that CLI. The driver never reads the
# login: it only mounts the volume.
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

real=0
all_signed_in=0
checks=()
extra=()
for arg in "$@"; do
  case "$arg" in
    --real) real=1 ;;
    --all-signed-in) all_signed_in=1 ;;
    -*) extra+=("$arg") ;;
    *) checks+=("$arg") ;;
  esac
done

summarize_real_results() {
  local summary="$results/real-summary.txt"
  python3 - "$results" "$summary" <<'PY'
import json, os, sys
results_dir, out_path = sys.argv[1], sys.argv[2]
lines = []
for name in sorted(os.listdir(results_dir)):
    if not name.startswith("real-") or not name.endswith(".json") or name == "real-summary.txt":
        continue
    path = os.path.join(results_dir, name)
    raw = open(path, encoding="utf-8", errors="replace").read().strip()
    if not raw:
        lines.append(f"{name}: NOT_RUN")
        continue
    try:
        doc = json.loads(raw)
    except Exception:
        lines.append(f"{name}: PARSE_ERROR")
        continue
    d = doc.get("detail") or {}
    failed = ",".join(d.get("failed_checks") or []) or "-"
    refused = ",".join(d.get("egress_refused_hosts") or []) or "-"
    metric = d.get("call_metric") or "calls"
    lines.append(
        f"{doc.get('check')}/{doc.get('cli')}: ok={doc.get('ok')} "
        f"failed=[{failed}] {metric}={d.get('calls_used', 0)}/{d.get('calls_limit', 0)} "
        f"time_s={d.get('time_used_s', 0)}/{d.get('time_limit_s', 0)} "
        f"gateway_set={d.get('gateway_set', False)} refused_hosts=[{refused}]"
    )
    for sub in ("session", "message", "cancel", "fix"):
        if sub in d and isinstance(d[sub], dict):
            sd = d[sub]
            lines.append(f"  {sub}: ok={sd.get('ok')} stop={sd.get('stop_reason', '')} reasons={sd.get('reasons', [])}")
    gw = d.get("gateway")
    if isinstance(gw, dict):
        lines.append(f"  gateway: healthy={gw.get('healthy')} routes={gw.get('routes')} key_in_cli_env={gw.get('key_in_cli_env')}")
open(out_path, "w", encoding="utf-8").write("\n".join(lines) + ("\n" if lines else "no checks ran\n"))
PY
  echo "== summary in $summary"
}

if [ "$real" -eq 1 ]; then
  # A real run needs the egress proxy and (for omp) the credential gateway
  # images built from this repository.
  if [ "${SKIP_BUILD:-0}" != "1" ]; then
    (cd "$here/../.." && docker build -q -f nodes/bright/images/sandbox-egress-proxy/Dockerfile \
      -t agentcli-proof-egress-proxy .)
    (cd "$here/../.." && docker build -q -f nodes/bright/images/credential-gateway/Dockerfile \
      -t agentcli-proof-credential-gateway .)
  fi
  (cd "$here/driver" && go build -trimpath -o "$here/build/driver" .)
  if [ "$all_signed_in" -eq 1 ]; then
    checks=()
    docker volume inspect agentcli-claude-home >/dev/null 2>&1 && checks+=(claude)
    docker volume inspect agentcli-codex-home >/dev/null 2>&1 && checks+=(codex)
    [ -s "${XDG_CONFIG_HOME:-$HOME/.config}/aitown/omp-gateway.env" ] && checks+=(omp)
    docker volume inspect agentcli-agy-home >/dev/null 2>&1 && checks+=(agy)
    if [ ${#checks[@]} -eq 0 ]; then
      echo "no CLI is signed in" >&2
      exit 1
    fi
  elif [ ${#checks[@]} -eq 0 ]; then
    checks=(claude codex omp)
  fi
  rc=0
  for cli in "${checks[@]}"; do
    echo "== real check: $cli"
    if ! AGENT_CLI_ALLOWLIST_DIR="$here/allowlist" AGENT_CLI_GATEWAY_DIR="$here/gateway" \
      "$here/build/driver" real "$cli" -prefix "$prefix" "${extra[@]+"${extra[@]}"}" |
      tee "$results/real-$cli.json"; then
      rc=1
    fi
  done
  if [ "$all_signed_in" -eq 1 ]; then
    if docker volume inspect agentcli-claude-home >/dev/null 2>&1 && docker volume inspect agentcli-codex-home >/dev/null 2>&1; then
      echo "== real check: takeover (claude -> codex)"
      if ! AGENT_CLI_ALLOWLIST_DIR="$here/allowlist" AGENT_CLI_GATEWAY_DIR="$here/gateway" \
        "$here/build/driver" real claude -takeover -prefix "$prefix" "${extra[@]+"${extra[@]}"}" |
        tee "$results/real-takeover.json"; then
        rc=1
      fi
    fi
    summarize_real_results
  fi
  echo "== results in $results"
  exit "$rc"
fi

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
