#!/usr/bin/env bash
# Run as a user with access to the fixture container's host /proc and cgroup v2.
set -euo pipefail

container="$1"
printf 'time\tcgroup_pid\trole\trun\tcurrent\tlimit\tanon\tfile\tevents\n'
while true; do
  pid="$(docker inspect --format '{{.State.Pid}}' "$container" 2>/dev/null || true)"
  if [[ "$pid" =~ ^[1-9][0-9]*$ ]] && [[ -r "/proc/$pid/cgroup" ]]; then
    group="$(awk -F: '$1 == "0" {print $3}' "/proc/$pid/cgroup" 2>/dev/null || true)"
    dir="/sys/fs/cgroup$group"
    if [[ -n "$group" && -r "$dir/memory.stat" && -r "$dir/memory.events" ]]; then
      role=idle
      run=-
      while IFS= read -r proc; do
        args=()
        mapfile -d '' -t args < "/proc/$proc/cmdline" 2>/dev/null || continue
        for ((i = 0; i + 2 < ${#args[@]}; i++)); do
          if [[ "${args[i]}" == /usr/local/bin/aitown-hermes-role &&
            "${args[i+1]}" =~ ^(architect-lead|engineer|reviewer)$ &&
            "${args[i+2]}" =~ ^[a-z0-9]{26}$ ]]; then
            role="${args[i+1]}"
            run="${args[i+2]}"
            break 2
          fi
        done
      done < "$dir/cgroup.procs"
      current="$(cat "$dir/memory.current" 2>/dev/null)" || continue
      limit="$(cat "$dir/memory.max" 2>/dev/null)" || continue
      counters="$(awk '$1 == "anon" {a=$2} $1 == "file" {f=$2} END {if (a != "" && f != "") printf "%s\t%s",a,f; else exit 1}' "$dir/memory.stat" 2>/dev/null)" || continue
      events="$(awk '{printf "%s%s=%s", sep, $1, $2; sep=","}' "$dir/memory.events" 2>/dev/null)" || continue
      [[ -n "$events" ]] || continue
      printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$(date --iso-8601=ns)" "$pid" "$role" "$run" "$current" "$limit" "$counters" "$events"
    fi
  fi
  sleep 0.25
done
