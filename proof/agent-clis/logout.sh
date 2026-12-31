#!/usr/bin/env bash
# Signs one CLI out: it removes the volume that holds its login.
#
#   proof/agent-clis/logout.sh <cli>
#
# The volume is only removed after the owner types the confirmation, because
# the login of the CLI cannot be recovered without signing in again.
set -euo pipefail

cli="${1:-}"
if [ -z "$cli" ]; then
  echo "usage: logout.sh <claude|codex|omp|agy>" >&2
  exit 2
fi

volume="agentcli-${cli}-home"
secret_file=""
if [ "$cli" = "omp" ]; then
  secret_file="${XDG_CONFIG_HOME:-$HOME/.config}/aitown/omp-gateway.env"
fi

has_volume=0
has_secret=0
if docker volume inspect "$volume" >/dev/null 2>&1; then
  has_volume=1
fi
if [ -n "$secret_file" ] && [ -e "$secret_file" ]; then
  has_secret=1
fi

if [ "$has_volume" -eq 0 ] && [ "$has_secret" -eq 0 ]; then
  echo "== $cli: nothing to remove"
  exit 0
fi

if [ "$has_secret" -eq 1 ]; then
  echo "This removes the omp credential gateway key at $secret_file."
fi
if [ "$has_volume" -eq 1 ]; then
  echo "This removes the volume $volume, with the login of $cli in it."
fi
echo "The credential cannot be recovered without signing in again."
printf 'Type REMOVE to confirm: '
read -r answer
if [ "$answer" != "REMOVE" ]; then
  echo "not confirmed, nothing was removed"
  exit 1
fi

if [ "$has_secret" -eq 1 ]; then
  rm -f "$secret_file"
  echo "== omp: removed $secret_file"
fi
if [ "$has_volume" -eq 1 ]; then
  docker volume rm "$volume" >/dev/null
  echo "== $cli: the volume $volume was removed"
fi
