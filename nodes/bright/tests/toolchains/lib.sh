#!/usr/bin/env bash
# Shared helpers for the toolchain tests (nodes/bright/tests/toolchains/run.sh).
# shellcheck disable=SC2034,SC2155
set -euo pipefail

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../../.." && pwd)
SYNC=${TOOLCHAINS_SYNC:-$REPO/nodes/bright/images/sandbox-base/aitown-toolchains-sync}
HELPER=$REPO/nodes/bright/images/sandbox-base/aitown-toolchains-list
TASKS=$REPO/nodes/bright/ansible/tasks/toolchains.yml

PASSED=0
FAILED=0

ok() { PASSED=$((PASSED + 1)); printf 'ok   %s\n' "$*"; }
no() { FAILED=$((FAILED + 1)); printf 'FAIL %s\n' "$*"; }

check() { # description, command...
  local what=$1
  shift
  if "$@" >/dev/null 2>&1; then ok "$what"; else no "$what"; fi
}

equals() { # description, expected, actual
  if [[ $2 == "$3" ]]; then ok "$1"; else no "$1 (esperado '$2', veio '$3')"; fi
}

contains() { # description, needle, haystack
  if [[ $3 == *"$2"* ]]; then ok "$1"; else no "$1 (não achou '$2' em: $(printf '%s' "$3" | tail -c 600))"; fi
}

not_contains() { # description, needle, haystack
  if [[ $3 != *"$2"* ]]; then ok "$1"; else no "$1 (achou '$2' indevidamente)"; fi
}

finish() {
  printf '\n%s passed, %s failed\n' "$PASSED" "$FAILED"
  [[ $FAILED -eq 0 ]]
}
