#!/usr/bin/env bash
set -euo pipefail

HERMES_HOME="${HERMES_HOME:-/var/lib/aitown/hermes-home}"
export HERMES_HOME
mkdir -p "${HERMES_HOME}/memory"
if [[ "${AITOWN_AGENTS_ENABLED:-0}" == 1 ]]; then
  unset CLAUDE_CONFIG_DIR CLAUDE_SUBSCRIPTION_DIRECTSDK_CONFIG_DIR CLAUDE_CODE_OAUTH_TOKEN ANTHROPIC_TOKEN ANTHROPIC_API_KEY ANTHROPIC_BASE_URL
fi

sweep_roles() {
  # Clear profiles abandoned by a previous runner before starting its replacement.
  /opt/venv/bin/python3 /usr/local/bin/aitown-hermes-role --sweep-abandoned \
    || echo "aitown-hermes-entrypoint: could not sweep abandoned run homes" >&2
}

if [[ "${1:-}" == dispatcher-runner ]]; then
  sweep_roles
  exec /opt/venv/bin/python3 /usr/local/lib/aitown/dispatcher-runner.py
fi

if [[ "${1:-}" == hermes && "${2:-}" == gateway && "${3:-}" == run ]]; then
  # The Lead's gateway. Its tools run in the sandbox through the plugin (terminal.backend in the
  # image's Lead config); without a task ID each session gets its own scratch workspace.
  python3 /usr/local/lib/aitown/configure-runtime.py "${HERMES_HOME}"
  export AITOWN_SANDBOX_ROLE=architect-lead HERMES_ENABLE_PROJECT_PLUGINS=0
  unset AITOWN_SANDBOX_TASK_ID
  cd /
  if [[ "${AITOWN_DISPATCH_RUNNER:-0}" == 1 ]]; then
    sweep_roles
    python3 /usr/local/lib/aitown/dispatcher-runner.py &
    runner=$!
    "$@" &
    gateway=$!
    # Invoked by the EXIT trap.
    # shellcheck disable=SC2329
    shutdown() {
      trap '' INT TERM
      kill "$runner" "$gateway" 2>/dev/null || true
      wait "$runner" "$gateway" 2>/dev/null || true
    }
    trap shutdown EXIT
    trap 'exit 143' INT TERM
    result=0
    wait -n "$runner" "$gateway" || result=$?
    exit "$result"
  fi
fi

exec "$@"
