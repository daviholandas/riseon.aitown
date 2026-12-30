#!/usr/bin/env bash
# Run the watchdog behavior proof on the guest after role.sh has installed it.
# Start test/vm-receiver.js and an SSH reverse tunnel to guest TCP/443 first.
set -euo pipefail
lab=$1
case ${2:-} in
  setup | pause | recovery | exhausted | isolation | disk | oom) mode=$2 ;;
  *) exit 2 ;;
esac
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
"$here/lab.sh" ssh "$lab" bash -s -- "$mode" <"$here/proof-guest.sh"
