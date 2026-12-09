#!/usr/bin/env bash
set -euo pipefail

HERMES_HOME="${HERMES_HOME:-/var/lib/aitown/hermes-home}"
mkdir -p "${HERMES_HOME}/memory"

if [[ "${AITOWN_SKIP_FACTORY_BOOTSTRAP:-0}" != "1" && -f /opt/aitown/factory/scripts/install_profiles.py ]]; then
  python3 /opt/aitown/factory/scripts/install_profiles.py apply --hermes-home "${HERMES_HOME}"
fi

exec "$@"
