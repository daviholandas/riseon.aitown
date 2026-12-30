#!/usr/bin/env bash
set -euo pipefail
fixture=docker.io/library/alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf
check() {
  systemctl reset-failed aitown-watchdog-check.service
  systemctl start aitown-watchdog-check.service
}
report() {
  systemctl reset-failed aitown-watchdog-report@report.service
  systemctl start aitown-watchdog-report@report.service
}
watchdog=/usr/local/sbin/aitown-watchdog
state=/var/lib/aitown-watchdog/state.json
status=/var/lib/aitown-watchdog/status.json
window=31

[[ $(hostname) == watchdog-lab ]]
case "$1" in
  setup)
    systemctl stop aitown-watchdog-check.timer aitown-watchdog-report.timer
    docker pull --quiet "$fixture" >/dev/null
    for service in headscale caddy node-exporter vmagent vmauth victoriametrics; do
      case "$service" in
        headscale | caddy) name="aitown-$service" ;;
        *) name="aitown-bright-$service" ;;
      esac
      mkdir -p "/tmp/watchdog-modes/$service"
      docker run -d --name "$name" --label com.docker.compose.project=aitown-bright \
        --label "com.docker.compose.service=$service" -v "/tmp/watchdog-modes/$service:/mode:ro" \
        --health-cmd 'test -r /proc/1/status' --health-interval 1s \
        "$fixture" sh -c 'test ! -f /mode/fail && exec sleep infinity' >/dev/null
    done
    check
    report
    systemctl start aitown-watchdog-report@test.service
    echo 'Phase 1 fixtures and real HTTPS test heartbeat accepted by the local Worker.'
    ;;
  pause)
    "$watchdog" pause 3s
    docker kill aitown-caddy >/dev/null
    check
    jq -e '.paused == true' "$status" >/dev/null
    test "$(docker inspect -f '{{.State.Running}}' aitown-caddy)" = false
    report
    sleep 4
    check
    jq -e '.paused == false' "$status" >/dev/null
    test "$(docker inspect -f '{{.State.Running}}' aitown-caddy)" = true
    echo 'Paused heartbeat accepted; caddy stayed stopped until the pause expired and then restarted.'
    ;;
  recovery)
    for _ in $(seq 8); do
      check
      if jq -e '(.Problems["container/caddy"].HealthySince // "") | startswith("20")' "$state" >/dev/null; then
        break
      fi
      if jq -e '.Events[] | select(.target == "caddy" and .kind == "resolved" and .attempts == 1)' "$state" >/dev/null; then
        break
      fi
      sleep 1
    done
    sleep "$window"
    check
    docker inspect -f '{{.State.Health.Status}}' aitown-caddy
    jq -ec '[.Events[] | select(.target == "caddy" and .kind == "resolved" and .attempts == 1)] | select(length == 1)' "$state"
    report
    report
    ;;
  exhausted)
    start=$(date +%s)
    docker events --since "$start" --filter container=aitown-bright-vmagent --filter event=restart \
      --format '{{.Action}}' >/tmp/watchdog-restarts.log &
    events_pid=$!
    trap 'kill "$events_pid" 2>/dev/null || true' EXIT
    touch /tmp/watchdog-modes/vmagent/fail
    docker kill aitown-bright-vmagent >/dev/null
    check
    jq -e '.Problems["container/vmagent"].Attempts == 1' "$state" >/dev/null
    sleep "$window"
    check
    jq -e '.Problems["container/vmagent"].Attempts == 2' "$state" >/dev/null
    # Every execution is already a fresh process; also stop/restart the systemd unit.
    systemctl restart aitown-watchdog-check.service
    check
    check
    jq -ec '[.Events[] | select(.target == "vmagent" and .kind == "owner" and .attempts == 2)] | select(length == 1)' "$state"
    count=$(wc -l </tmp/watchdog-restarts.log)
    test "$count" = 2
    echo "Docker restart events: $count"
    report
    report
    ;;
  isolation)
    mkdir -p /etc/systemd/system/{aitown-watchdog-check.service,aitown-watchdog-report@report.service}.d
    check_dropin=/etc/systemd/system/aitown-watchdog-check.service.d/proof.conf
    report_dropin=/etc/systemd/system/aitown-watchdog-report@report.service.d/proof.conf
    trap 'rm -f "$check_dropin" "$report_dropin" /run/watchdog-proof-{check,report}.py; systemctl daemon-reload' EXIT
    printf '%s\n' 'import errno, socket' 'try:' '    socket.socket(socket.AF_INET)' \
      'except OSError as err:' '    assert err.errno in (errno.EPERM, errno.EAFNOSUPPORT)' \
      '    print("CHECK_INET_BLOCKED", err.errno)' 'else:' '    raise SystemExit(1)' >/run/watchdog-proof-check.py
    printf '%s\n' 'import errno, socket' 'try:' '    socket.socket(socket.AF_UNIX).connect("/run/docker.sock")' \
      'except OSError as err:' '    assert err.errno in (errno.EACCES, errno.ENOENT, errno.ECONNREFUSED)' \
      '    print("REPORT_DOCKER_BLOCKED", err.errno)' 'else:' '    raise SystemExit(1)' >/run/watchdog-proof-report.py
    printf '[Service]\nExecStartPost=/usr/bin/python3 /run/watchdog-proof-check.py\n' >"$check_dropin"
    printf '[Service]\nExecStartPost=/usr/bin/python3 /run/watchdog-proof-report.py\n' >"$report_dropin"
    systemctl daemon-reload
    check
    report
    journalctl -b -u aitown-watchdog-check.service -u aitown-watchdog-report@report.service --no-pager -o cat | grep -E '^(CHECK_INET_BLOCKED|REPORT_DOCKER_BLOCKED) ' | tail -2
    ;;
  oom)
    name=aitown-bright-node-exporter
    docker update --memory=32m --memory-swap=32m "$name" >/dev/null
    format='running={{.State.Running}} oom={{.State.OOMKilled}} health={{.State.Health.Status}} pid={{.State.Pid}}'
    pid=$(docker inspect -f '{{.State.Pid}}' "$name")
    cgroup=$(cut -d: -f3 "/proc/$pid/cgroup")
    printf 'before: '; docker inspect -f "$format" "$name"
    rc=0
    timeout 20s docker exec "$name" awk 'BEGIN { for (i=0;;i++) a[i]=i }' || rc=$?
    test "$rc" -eq 137
    printf 'child exit=%s\n' "$rc"
    printf 'after:  '; docker inspect -f "$format" "$name"
    grep -E '^oom(_[a-z_]+)? ' "/sys/fs/cgroup$cgroup/memory.events"
    check
    test "$(docker inspect -f '{{.State.Pid}}' "$name")" = "$pid"
    test "$(docker inspect -f '{{.State.Health.Status}}' "$name")" = healthy
    printf 'check:  '; docker inspect -f "$format" "$name"
    ;;
  disk)
    # Keep the filesystem small and dedicated to this test. The base remains disposable.
    systemctl stop docker.service docker.socket
    mkdir -p /mnt/watchdog-disk
    truncate -s 256M /tmp/watchdog-disk.img
    mkfs.ext4 -q /tmp/watchdog-disk.img
    mount -o loop /tmp/watchdog-disk.img /mnt/watchdog-disk
    mkdir -p /etc/docker
    printf '{"data-root":"/mnt/watchdog-disk","features":{"containerd-snapshotter":false}}\n' >/etc/docker/daemon.json
    systemctl start docker.service
    docker pull -q "$fixture" >/dev/null
    docker volume create watchdog-volume >/dev/null
    docker run -d --name watchdog-keep -v watchdog-volume:/data "$fixture" \
      sh -c 'echo kept >/data/evidence; exec sleep infinity' >/dev/null
    mkdir -p /tmp/watchdog-build
    cd /tmp/watchdog-build
    printf 'FROM scratch\nLABEL io.aitown.watchdog.disposable=true\n' >Dockerfile
    docker build --quiet --build-arg SOURCE_DATE_EPOCH=1640995200 -t watchdog-disposable:lab . >/dev/null
    old=$(docker image inspect -f '{{.Id}}' watchdog-disposable:lab)
    printf 'FROM scratch\nLABEL rollback=protected\n' >Dockerfile
    docker build --quiet --build-arg SOURCE_DATE_EPOCH=1640995200 -t watchdog-rollback:lab . >/dev/null
    rollback=$(docker image inspect -f '{{.Id}}' watchdog-rollback:lab)
    # Moving the tags leaves both old images dangling in Docker's legacy store.
    docker tag "$fixture" watchdog-disposable:lab
    docker tag "$fixture" watchdog-rollback:lab
    docker image inspect -f '{{.Created}}' "$old"
    fallocate -l "$(($(stat -f -c '%a * %S' /mnt/watchdog-disk) - 20 * 1024 * 1024))" /mnt/watchdog-disk/fill
    check
    jq -e '.Problems.disk.Attempts == 1' "$state" >/dev/null
    if docker image inspect "$old" >/dev/null 2>&1; then
      echo 'old disposable image was not pruned' >&2
      exit 1
    fi
    docker image inspect "$rollback" >/dev/null
    docker image inspect "$fixture" >/dev/null
    test "$(docker exec watchdog-keep cat /data/evidence)" = kept
    echo 'Old disposable image pruned; rollback image, running image and volume contents survived.'
    ;;
esac
