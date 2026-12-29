# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Host checks: playbook from zero, lockdown, ingress, Docker with nftables, reboot, updates, idempotency.
PLAYDIR=/lab/src/nodes/handover/ansible

write_inventory() {
  ctl sh -c 'cat >/lab/inventory.yml' <<CF
all:
  children:
    handover:
      hosts:
        handover-node:
          ansible_host: $VM_IP
          ansible_user: root
          bright_tailnet_ip: "$CTL_TS_IP"
          headscale_url: http://$HS_IP:8080
          deploy_repo_url: git://$CTL_IP/deploy
          deployer_third_party: ["docker.io/library/"]
          deployer_own_images: ["127.0.0.1:5000/own/"]
          deployer_apps:
            production/hello: {Ports: [18080]}
            staging/hello: {Ports: [18081]}
          # Shorter than production (180s, 120s, 60s) only to keep the rehearsal short; h-rollback uses 180s and 120s.
          deployer_overrides: {WaitSeconds: 60, StabilitySeconds: 20, RetrySeconds: 10}
          deployer_cosign_keys:
            rehearsal: |
$(ctl sed 's/^/              /' /lab/cosign.pub)
          handover_sites:
            - {host: hello.example.com, port: 18080, public: true}
            - {host: hello-staging.internal.example.com, port: 18081, public: false}
CF
  # Disposable values only. The DNS token merely has the right shape.
  ctl bash -euo pipefail <<'SH'
r() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
cat >/lab/secrets.yml <<CF
handover_sops_age_key: "$(grep AGE-SECRET-KEY /lab/age.key)"
handover_git_access_token: ""
handover_registry_user: ""
handover_registry_token: ""
handover_metrics_token: "test-$(r)"
handover_cloudflare_dns_token: "$(r | head -c 40)"
handover_restic_env: |
  RESTIC_REPOSITORY=/repo
  RESTIC_PASSWORD=$(r)
CF
SH
}

playbook() { ctl sh -c "cd $PLAYDIR && ANSIBLE_FORCE_COLOR=0 ansible-playbook -i /lab/inventory.yml playbook.yml -e @/lab/secrets.yml $*" </dev/null; }

check_playbook() {
  # On a kept lab public SSH is already closed: converge the current code over the tailnet instead.
  if [[ -n $TS_IP ]]; then
    playbook "-e ansible_host=$TS_IP -e ansible_user=ops" || return 1
    echo "ok: converged the current code over the tailnet (kept lab)"
    return 0
  fi
  write_inventory
  local key
  key=$(tskey handover)
  ssh_ok "root@$VM_IP" || { echo "FAIL: no root SSH on the public address"; return 1; }
  local rc=0
  playbook "-e tailscale_authkey=$key" >"$LAB/logs/playbook-first.log" 2>&1 || rc=$?
  sed "s/$key/<authkey>/g" "$LAB/logs/playbook-first.log"
  TS_IP=$(hs nodes list -o json | jq -r '.[] | select(.name == "handover-node") | .ip_addresses[] | select(startswith("100."))' | head -1)
  save_state
  [[ $rc == 0 ]] || { echo "FAIL: first run exited $rc"; return 1; }
  [[ -n $TS_IP ]] || { echo "FAIL: node not in Headscale"; return 1; }
  ctl sh -c "ssh-keyscan -t ed25519 $TS_IP >>/root/.ssh/known_hosts 2>/dev/null"
  echo "ok: whole playbook from zero as root on the public address: $(grep -E '^handover-node +:' "$LAB/logs/playbook-first.log" | tr -s ' ')"
}

check_lockdown() {
  ssh_ok "ops@$VM_IP" && { echo "FAIL: public SSH (IPv4) still open for ops"; return 1; }
  ssh_ok "root@$VM_IP" && { echo "FAIL: public SSH (IPv4) still open for root"; return 1; }
  ssh_ok "ops@$VM_IP6" && { echo "FAIL: public SSH (IPv6) still open"; return 1; }
  echo "ok: public SSH closed on IPv4 and IPv6 (ops and root time out)"
  ssh_ok "ops@$TS_IP" || { echo "FAIL: tailnet SSH closed"; return 1; }
  ssh_ok "root@$TS_IP" && { echo "FAIL: root can log in over the tailnet"; return 1; }
  vm <<'SH'
grep -q aitown-ssh-tailnet /etc/nftables.conf
test ! -e /root/.ssh/authorized_keys
test ! -e /run/aitown-ssh-pending
effective=$(sshd -T)
grep -qx 'permitrootlogin no' <<<"$effective"
grep -qx 'passwordauthentication no' <<<"$effective"
SH
  echo "ok: tailnet SSH open for ops only; root login and passwords disabled; revert timer disarmed"
}

# tcp <address> <port>: can the controller open a connection?
tcp() { ctl timeout 4 bash -c "exec 3<>/dev/tcp/$1/$2" >/dev/null 2>&1; }

check_ingress() {
  local open4 open6 bad=0
  scan() { ctl nmap "$@" -Pn -n -p- --min-rate 3000 --max-retries 2 --open -oG - | { grep -oE '[0-9]+/open' || true; } | tr '\n' ' '; }
  scan "$VM_IP" >"$LAB/scan4" &
  open6=$(scan -6 "$VM_IP6")
  wait $!
  open4=$(<"$LAB/scan4")
  [[ $open4 == "443/open " ]] || { echo "FAIL: public IPv4 open ports: ${open4:-none} (expected 443 only)"; bad=1; }
  [[ -z $open6 || $open6 == "443/open " ]] || { echo "FAIL: public IPv6 open ports: $open6"; bad=1; }
  ((bad)) || echo "ok: full TCP scan from outside: IPv4 ${open4}, IPv6 ${open6:-nothing}"

  # Containers that try to publish to the world: by default bridge, user network, host network, UDP, an IPv6 network,
  # and a published port whose CONTAINER side is 443 (the guard must match the port before DNAT).
  vm <<'SH'
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
docker rm -f p-bridge p-net p-host p-443 p-udp p-v6 >/dev/null 2>&1 || true
docker network create p-net4 >/dev/null 2>&1 || true
docker network create --ipv6 --subnet fd00:dead:beef::/64 p-net6 >/dev/null 2>&1 || true
web='mkdir /tmp/w; echo leak >/tmp/w/index.html; exec httpd -f -p'
docker run -d --name p-bridge -p 0.0.0.0:8801:80 $BB sh -c "$web 80 -h /tmp/w" >/dev/null
docker run -d --name p-net --network p-net4 -p 0.0.0.0:8802:80 $BB sh -c "$web 80 -h /tmp/w" >/dev/null
docker run -d --name p-host --network host $BB sh -c "$web 8803 -h /tmp/w" >/dev/null
docker run -d --name p-443 -p 0.0.0.0:8804:443 $BB sh -c "$web 443 -h /tmp/w" >/dev/null
docker run -d --name p-udp -p 0.0.0.0:8805:8805/udp $BB sh -c 'exec nc -u -l -p 8805 >/tmp/got' >/dev/null
docker run -d --name p-v6 --network p-net6 -p '[::]:8806:80' $BB sh -c "$web 80 -h /tmp/w" >/dev/null
sleep 3
for p in 8801 8802 8803 8804; do curl -fsS -m 3 http://127.0.0.1:$p/ | grep -q leak; done
SH
  local p
  for p in 8801 8802 8803 8804 8806; do
    tcp "$VM_IP" "$p" && { echo "FAIL: container port $p reachable on the public IPv4 address"; bad=1; }
    tcp "$VM_IP6" "$p" && { echo "FAIL: container port $p reachable on the public IPv6 address"; bad=1; }
  done
  ctl sh -c "echo leak | nc -u -w1 $VM_IP 8805" || true
  sleep 1
  vm 'docker exec p-udp sh -c "! grep -q leak /tmp/got"' || { echo "FAIL: UDP reached a published container port"; bad=1; }
  # IPv6 straight to a container address, as for a routed prefix.
  local c6
  c6=$(vm "docker inspect -f '{{range .NetworkSettings.Networks}}{{.GlobalIPv6Address}}{{end}}' p-v6" | tr -d '\r')
  if [[ -n $c6 ]]; then
    ctl ip -6 route replace fd00:dead:beef::/64 via "$VM_IP6"
    tcp "$c6" 80 && { echo "FAIL: container reachable by routed IPv6 (forward chain + no ip6tables guard)"; bad=1; }
    ctl ip -6 route del fd00:dead:beef::/64 || true
  fi
  vm 'docker rm -f p-bridge p-net p-host p-443 p-udp p-v6 >/dev/null; docker network rm p-net4 p-net6 >/dev/null'
  ((bad == 0)) || return 1
  echo "ok: published container ports (bridge, user network, host, container port 443, UDP, IPv6) unreachable from outside"
}

# Docker and nftables together: outbound, name resolution, inter-container traffic, then again after the firewall
# service is reloaded and restarted (an upgrade of the package does the latter).
docker_probe() {
  vm <<'SH'
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
docker rm -f c-web >/dev/null 2>&1 || true
docker network rm c-net >/dev/null 2>&1 || true
docker network create c-net >/dev/null
docker run -d --name c-web --network c-net -p 127.0.0.1:8899:80 $BB sh -c 'echo hi >/tmp/index.html; exec httpd -f -p 80 -h /tmp' >/dev/null
sleep 2
docker run --rm $BB nslookup download.docker.com >/dev/null || { echo "DNS from the default bridge failed"; exit 1; }
docker run --rm $BB wget -q -T 10 -O /dev/null http://connectivity-check.ubuntu.com/ || { echo "outbound from the default bridge failed"; exit 1; }
docker run --rm --network c-net $BB wget -q -T 10 -O - http://c-web/ | grep -q hi || { echo "container to container failed"; exit 1; }
curl -fsS -m 5 http://127.0.0.1:8899/ | grep -q hi || { echo "host loopback publish failed"; exit 1; }
docker rm -f c-web >/dev/null
docker network rm c-net >/dev/null
rules=$(nft list chain inet aitown_filter forward)
grep -q 'ct original proto-dst 443 accept' <<<"$rules" || { echo "forward guard missing"; exit 1; }
SH
}
check_docker() {
  local bad=0
  docker_probe && echo "ok: outbound, DNS, container-to-container and loopback publish work with the ruleset loaded" ||
    { echo "FAIL: Docker traffic with the ruleset loaded"; bad=1; }
  vm 'systemctl reload nftables'
  docker_probe && echo "ok: still works after systemctl reload nftables" || { echo "FAIL: after nftables reload"; bad=1; }
  vm 'systemctl restart nftables'
  docker_probe && echo "ok: still works after systemctl restart nftables" || {
    echo "FAIL: after systemctl restart nftables"
    vm 'systemctl cat nftables | grep -E "^Exec"; systemctl restart docker' || true
    bad=1
  }
  return $bad
}

check_updates() {
  vm <<'SH'
systemctl is-enabled unattended-upgrades apt-daily.timer apt-daily-upgrade.timer
systemctl is-active unattended-upgrades apt-daily.timer apt-daily-upgrade.timer
apt-config dump | grep -E 'APT::Periodic::(Update-Package-Lists|Unattended-Upgrade) "1"'
apt-config dump | grep -E 'Unattended-Upgrade::Automatic-Reboot "true"'
apt-config dump | grep -E 'Unattended-Upgrade::Automatic-Reboot-Time "04:30"'
apt-config dump | grep -E 'Unattended-Upgrade::Allowed-Origins:: .*-security'
unattended-upgrade --dry-run --debug 2>&1 | grep -E 'Allowed origins|Packages that will be upgraded|No packages found' | cut -c1-200
SH
  echo "ok: unattended-upgrades enabled and active; security origins; reboot at 04:30; dry run succeeds"
}

check_idempotent() {
  local log=$LAB/logs/playbook-second.log
  playbook "-e ansible_host=$TS_IP -e ansible_user=ops" >"$log" 2>&1 || { cat "$log"; echo "FAIL: second run failed"; return 1; }
  cat "$log"
  local recap changed
  recap=$(grep -E '^handover-node +:' "$log" | tr -s ' ')
  changed=$(awk '/^TASK \[/{t=$0; sub(/^TASK \[/,"",t); sub(/\].*/,"",t)} /^changed:/{print t}' "$log" | sort -u)
  ssh_ok "ops@$VM_IP" && { echo "FAIL: the second run reopened public SSH"; return 1; }
  if [[ -n $changed ]]; then
    while read -r t; do echo "FAIL: reports changed on the second run: $t"; done <<<"$changed"
    return 1
  fi
  echo "ok: second run over the tailnet: $recap"
}

check_reboot() {
  local before after start=$SECONDS
  before=$(vm 'cat /proc/sys/kernel/random/boot_id')
  vm 'systemctl reboot' || true
  sleep 10
  new_boot() { after=$(vm 'cat /proc/sys/kernel/random/boot_id') && [[ $after != "$before" ]]; }
  wait_for 300 new_boot || { echo "FAIL: did not come back over the tailnet"; return 1; }
  echo "ok: back on the tailnet $((SECONDS - start))s after the reboot"  # includes the shutdown
  ssh_ok "ops@$VM_IP" && { echo "FAIL: public SSH open after reboot"; return 1; }
  vm 'timeout 300 systemctl is-system-running --wait || true' >/dev/null
  vm <<'SH'
failed=$(systemctl --failed --no-legend --plain | awk '{print $1}')
[ -z "$failed" ] || { echo "FAIL: failed units: $failed"; exit 1; }
[ "$(docker info -f '{{.LiveRestoreEnabled}}')" = false ] || { echo "FAIL: live-restore is on"; exit 1; }
for u in ssh nftables docker tailscaled unattended-upgrades fail2ban chrony aitown-deployer.timer; do
  [ "$u" = ssh ] && u=ssh.socket && systemctl is-active --quiet ssh && continue
  systemctl is-active --quiet "$u" || { echo "FAIL: $u not active"; exit 1; }
done
want=$(docker compose --project-directory /opt/aitown/handover config --services | wc -l)
for i in $(seq 40); do
  got=$(docker compose --project-directory /opt/aitown/handover ps --status running --services | wc -l)
  [ "$got" -eq "$want" ] && break
  sleep 3
done
docker compose --project-directory /opt/aitown/handover ps --format '{{.Service}} {{.State}} {{.Status}}'
[ "$got" -eq "$want" ] || { echo "FAIL: platform containers running: $got/$want"; exit 1; }
for i in $(seq 40); do
  unhealthy=$(docker ps --format '{{.Names}} {{.Status}}' | grep -E 'unhealthy|starting|Restarting' || true)
  [ -z "$unhealthy" ] && break
  sleep 3
done
[ -z "$unhealthy" ] || { echo "FAIL: $unhealthy"; exit 1; }
echo "note: running containers: $(docker ps -q | wc -l); timers: $(systemctl list-timers --no-legend 'aitown-*' | grep -o 'aitown-[a-z-]*\.timer' | tr '\n' ' ')"
SH
  echo "ok: no failed units, services active, platform and application containers running"
  if [[ -f $LAB/apps.deployed ]]; then
    # Were the databases stopped cleanly by the reboot, or killed?
    local killed
    killed=$(vm 'for c in $(docker ps -q --filter name=orders-db); do
        docker logs --since "$(uptime -s | tr " " T)" $c 2>&1 | grep -c "was not properly shut down" || true; done' | awk '{s+=$1} END {print s+0}')
    [[ $killed == 0 ]] || { echo "FAIL: $killed database(s) were killed by the reboot (crash recovery on start)"; return 1; }
    echo "ok: databases were shut down cleanly by the reboot"
    wait_for 120 pages_up || { echo "FAIL: sites do not answer after reboot"; return 1; }
    echo "ok: public and private sites answer through Caddy after the reboot"
  fi
}

# Continuous outside probe across a reboot, against containers that publish ports the node must not expose.
probe_start() { # seconds-before-giving-up
  ctl sh -c "rm -f /lab/probe.stop /lab/probe.txt; python3 -I /lab/probe.py $1 $VM_IP:8801 $VM_IP:8804 $VM_IP6:8806 >/lab/probe.txt 2>&1 &" </dev/null
}
probe_stop() {
  ctl touch /lab/probe.stop
  wait_for 20 ctl grep -q '^attempts=' /lab/probe.txt || { echo "FAIL: the probe did not finish"; return 1; }
  ctl cat /lab/probe.txt
}
check_boot_window() {
  ctl sh -c 'cat >/lab/probe.py' <<'PY'
import errno, os, select, socket, sys, time
limit, targets = float(sys.argv[1]), [a.rsplit(":", 1) for a in sys.argv[2:]]
pending, attempts, reached, poller = {}, 0, [], select.poll()
start = next_round = time.monotonic()
while time.monotonic() - start < limit and not os.path.exists("/lab/probe.stop"):
    now = time.monotonic()
    if now >= next_round:
        next_round = now + 0.05
        for host, port in targets:
            s = socket.socket(socket.AF_INET6 if ":" in host else socket.AF_INET)
            s.setblocking(False)
            attempts += 1
            try:
                s.connect_ex((host, int(port)))
            except OSError:
                s.close()
                continue
            pending[s.fileno()] = (s, port, now)
            poller.register(s, select.POLLOUT)
    for fd, _ in poller.poll(10):
        s, port, begun = pending.pop(fd)
        poller.unregister(fd)
        error = s.getsockopt(socket.SOL_SOCKET, socket.SO_ERROR)
        if error in (0, errno.ECONNREFUSED):
            reached.append(f"{port} {'open' if error == 0 else 'refused'} at +{begun - start:.2f}s")
        s.close()
    for fd in [fd for fd, (_, _, begun) in pending.items() if now - begun > 2]:
        poller.unregister(fd)
        pending.pop(fd)[0].close()
for line in reached[:20]:
    print(line)
print(f"attempts={attempts} reached={len(reached)} seconds={time.monotonic() - start:.0f}")
PY
  vm <<'SH'
BB=docker.io/library/busybox:1.37.0-musl@sha256:ab3c17bffe320906cb217e1ef8d840a2c188a4a133b53216f6f10acb6360981d
docker rm -f w-80 w-443 w-v6 >/dev/null 2>&1 || true
docker network rm w-net6 >/dev/null 2>&1 || true
docker network create --ipv6 --subnet fd00:dead:bee0::/64 w-net6 >/dev/null
web='echo leak >/tmp/index.html; exec httpd -f -h /tmp -p'
docker run -d --restart unless-stopped --name w-80 -p 0.0.0.0:8801:80 $BB sh -c "$web 80" >/dev/null
docker run -d --restart unless-stopped --name w-443 -p 0.0.0.0:8804:443 $BB sh -c "$web 443" >/dev/null
docker run -d --restart unless-stopped --name w-v6 --network w-net6 -p '[::]:8806:80' $BB sh -c "$web 80" >/dev/null
sleep 2
SH
  # Positive control: with the guard opened on purpose the same probe must see all three ports.
  vm 'nft insert rule inet aitown_filter forward accept'
  probe_start 30
  sleep 4
  local out
  out=$(probe_stop)
  vm 'systemctl reload nftables'
  for p in 8801 8804 8806; do
    grep -q "^$p open" <<<"$out" || { echo "FAIL: the probe cannot see port $p even with the guard open: $out"; return 1; }
  done
  echo "ok: control: with the guard opened on purpose the probe reaches the three published ports"

  local before after
  before=$(vm 'cat /proc/sys/kernel/random/boot_id')
  probe_start 600
  sleep 3
  vm 'systemctl reboot' || true
  sleep 10
  new_boot() { after=$(vm 'cat /proc/sys/kernel/random/boot_id') && [[ $after != "$before" ]]; }
  wait_for 300 new_boot || { echo "FAIL: did not come back over the tailnet"; return 1; }
  vm 'for i in $(seq 60); do
        n=0; for u in 127.0.0.1:8801 127.0.0.1:8804 "[::1]:8806"; do curl -fsS -m 2 http://$u/ >/dev/null 2>&1 && n=$((n+1)); done
        [ $n = 3 ] && break; sleep 2
      done; [ $n = 3 ]' || { echo "FAIL: the probed containers did not come back"; return 1; }
  sleep 20
  out=$(probe_stop)
  echo "$out"
  grep -q ' reached=0 ' <<<"$out" || { echo "FAIL: a container port was reached from outside during the reboot"; return 1; }
  echo "ok: nothing reached from outside during the whole reboot, containers up again: $(tail -1 <<<"$out")"
  vm 'docker rm -f w-80 w-443 w-v6 >/dev/null; docker network rm w-net6 >/dev/null'
}

# A host that still has the old DOCKER-USER guard loses it on the next converge.
check_legacy_guard() {
  vm <<'SH'
printf '#!/bin/sh\niptables -F DOCKER-USER\niptables -A DOCKER-USER -j DROP\n' >/usr/local/sbin/aitown-docker-user.sh
chmod 755 /usr/local/sbin/aitown-docker-user.sh
printf '[Service]\nType=oneshot\nRemainAfterExit=yes\nExecStart=/usr/local/sbin/aitown-docker-user.sh\n[Install]\nWantedBy=multi-user.target\n' \
  >/etc/systemd/system/aitown-docker-user.service
systemctl daemon-reload
systemctl enable -q --now aitown-docker-user
iptables -S DOCKER-USER | grep -c DROP >/dev/null
SH
  playbook "--tags join,nftables -e ansible_host=$TS_IP -e ansible_user=ops" || return 1
  vm <<'SH'
[ ! -e /usr/local/sbin/aitown-docker-user.sh ] && [ ! -e /etc/systemd/system/aitown-docker-user.service ]
! systemctl is-enabled -q aitown-docker-user 2>/dev/null
rules=$(iptables -S DOCKER-USER)
! grep -q DROP <<<"$rules"
SH
  echo "ok: a host with the old guard is cleaned: unit, script and its DOCKER-USER rules removed"
}
