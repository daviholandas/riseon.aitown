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

if ! docker volume inspect "$volume" >/dev/null 2>&1; then
  echo "== $cli: no volume $volume, nothing to remove"
  exit 0
fi

echo "This removes the volume $volume, with the login of $cli in it."
echo "The login cannot be recovered without signing in again."
printf 'Type REMOVE to confirm: '
read -r answer
if [ "$answer" != "REMOVE" ]; then
  echo "not confirmed, nothing was removed"
  exit 1
fi

docker volume rm "$volume" >/dev/null
echo "== $cli: the volume $volume was removed"
