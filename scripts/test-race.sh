#!/usr/bin/env bash
# Every Go test with the race detector. The dispatcher suite is longer than all the others together, so its tests
# are divided among processes that run at the same time. Used by `make cli-test` and by CI.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."

shards="${TEST_SHARDS:-4}"
export CGO_ENABLED=1
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

go list ./... | grep -v '/internal/dispatch$' | xargs go test -race -count=1

go test -race -c -o "$work/dispatch.test" ./internal/dispatch
cd internal/dispatch
"$work/dispatch.test" -test.list '.*' | grep -E '^(Test|Fuzz|Example)' >"$work/all"
total="$(wc -l <"$work/all")"
awk -v n="$shards" -v d="$work" '{ print > (d "/shard." (NR % n)) }' "$work/all"

pids=()
names=()
for list in "$work"/shard.*; do
  "$work/dispatch.test" -test.v -test.timeout 15m -test.run "^($(paste -sd'|' "$list"))\$" >"$list.log" 2>&1 &
  pids+=("$!")
  names+=("$list")
done
failed=0
for i in "${!pids[@]}"; do
  if ! wait "${pids[$i]}"; then
    failed=1
    grep -E '^\s*--- FAIL|^panic:|DATA RACE' "${names[$i]}.log" || true
    tail -n 200 "${names[$i]}.log"
  fi
done
[ "$failed" -eq 0 ] || exit 1

# A test that was listed and did not run must not look like a pass.
ran="$(cat "$work"/shard.*.log | grep -cE '^--- (PASS|SKIP): ')"
if [ "$ran" -ne "$total" ]; then
  echo "ERROR: $total dispatcher tests listed, $ran ran" >&2
  exit 1
fi
echo "ok  	internal/dispatch	$total tests in $shards processes"
