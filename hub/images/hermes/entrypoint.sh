#!/usr/bin/env bash
set -euo pipefail

HERMES_HOME="${HERMES_HOME:-/var/lib/aitown/hermes-home}"
mkdir -p "${HERMES_HOME}/memory"

if [[ "${AITOWN_SKIP_FACTORY_BOOTSTRAP:-0}" != "1" && -f /opt/aitown/factory/scripts/install_profiles.py ]]; then
  python3 /opt/aitown/factory/scripts/install_profiles.py apply --hermes-home "${HERMES_HOME}"
elif [[ -f /opt/aitown/factory/scripts/install_profiles.py ]]; then
  python3 /opt/aitown/factory/scripts/install_profiles.py sync-gateway-env --hermes-home "${HERMES_HOME}"
fi

if [[ -n "${HERMES_DASHBOARD_PASSWORD:-}" && -z "${HERMES_DASHBOARD_BASIC_AUTH_PASSWORD:-}" && -z "${HERMES_DASHBOARD_BASIC_AUTH_PASSWORD_HASH:-}" ]]; then
  export HERMES_DASHBOARD_BASIC_AUTH_USERNAME="${HERMES_DASHBOARD_BASIC_AUTH_USERNAME:-${HERMES_DASHBOARD_USERNAME:-admin}}"
  export HERMES_DASHBOARD_BASIC_AUTH_PASSWORD="${HERMES_DASHBOARD_PASSWORD}"
fi

if [[ -z "${HERMES_DASHBOARD_BASIC_AUTH_SECRET:-}" && ( -n "${HERMES_DASHBOARD_BASIC_AUTH_PASSWORD:-}" || -n "${HERMES_DASHBOARD_BASIC_AUTH_PASSWORD_HASH:-}" ) ]]; then
  auth_dir="${HERMES_HOME}/dashboard_auth"
  secret_file="${auth_dir}/basic-signing-secret"
  mkdir -p "${auth_dir}"
  chmod 0700 "${auth_dir}"
  if [[ ! -s "${secret_file}" ]]; then
    (umask 077 && openssl rand -base64 32 > "${secret_file}")
  fi
  chmod 0600 "${secret_file}"
  HERMES_DASHBOARD_BASIC_AUTH_SECRET="$(tr -d '\r\n' < "${secret_file}")"
  export HERMES_DASHBOARD_BASIC_AUTH_SECRET
fi

exec "$@"
