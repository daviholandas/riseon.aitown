#!/usr/bin/env bash
# Toolchain tests: the sync script, the toolchain tasks, the inventory additions and the dispatcher configuration
# check. Every test states what it proves; run one with `run.sh <name>` (for example `run.sh t_sync`).
set -euo pipefail
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

tests=(t_sync t_ansible t_names t_dispatcher)
if (($# > 0)); then tests=("$@"); fi

status=0
for test in "${tests[@]}"; do
  printf '\n== %s\n' "$test"
  if bash "$HERE/$test.sh"; then
    printf '== %s ok\n' "$test"
  else
    printf '== %s FAILED\n' "$test"
    status=1
  fi
done
exit "$status"
