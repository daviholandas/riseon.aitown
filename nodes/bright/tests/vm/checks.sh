# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
BRDIR=/lab/src/nodes/bright/ansible
HODIR=/lab/src/nodes/handover/ansible

# "name ip" per node, sorted, from a headscale `nodes list -o json`.
node_table() { jq -r '.[] | "\(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first) \(.id)"' | sort; }
site() { ctl curl -fsS -m 5 --cacert /lab/caddy-root.crt --resolve "hello.example.com:443:$HO_IP" https://hello.example.com/; }
public_site_up() { [[ $(site 2>/dev/null) == "hello from production"* ]]; }
# ts <container> <tailnet ip>: does a tailnet packet get there?
ts_ping() { podman exec "$ID-$1" tailscale ping --c 1 --timeout 3s "$2" >/dev/null 2>&1; }

ho_playbook() { ctl sh -c "cd $HODIR && ANSIBLE_FORCE_COLOR=0 ansible-playbook -i /lab/ho-inv.yml playbook.yml -e @/lab/ho-secrets.yml $*" </dev/null; }
br_playbook() { ctl sh -c "cd $BRDIR && ANSIBLE_FORCE_COLOR=0 ansible-playbook -i /lab/br-inv.yml playbook.yml -e @/lab/br-secrets.yml $*" </dev/null; }

check_v1() {
  client_up hub "$NET4.5"
  join hub "$(v1key hub)"
  HUB_TS=$(podman exec "$ID-hub" tailscale ip -4)
  vm_boot handover "$NET4.7" "$HO_IP" 4096 52:54:00:77:00:11

  # The handover node, installed by its own playbook against V1, as in production.
  ctl bash -euo pipefail <<'SH'
r() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
metrics="test-$(r)"
echo "$metrics" >/lab/metrics.token
cat >/lab/ho-secrets.yml <<CF
handover_sops_age_key: "$(grep AGE-SECRET-KEY /lab/age.key)"
handover_git_access_token: ""
handover_registry_user: ""
handover_registry_token: ""
handover_metrics_token: "$metrics"
handover_cloudflare_dns_token: "$(r | head -c 40)"
handover_restic_env: |
  RESTIC_REPOSITORY=/repo
  RESTIC_PASSWORD=$(r)
CF
SH
  local key
  key=$(v1key handover)
  ctl sh -c 'cat >/lab/ho-inv.yml' <<CF
all:
  children:
    handover:
      hosts:
        handover-node:
          ansible_host: $HO_IP
          ansible_user: root
          bright_tailnet_ip: "$HUB_TS"
          headscale_url: https://headscale.example.test
          deploy_repo_url: git://$CTL_IP/deploy
          deployer_third_party: ["docker.io/library/"]
          deployer_own_images: []
          deployer_cosign_keys: {}
          deployer_apps:
            production/hello: {Ports: [18080]}
            staging/hello: {Ports: [18081]}
          deployer_overrides: {WaitSeconds: 60, StabilitySeconds: 20, RetrySeconds: 10}
          handover_sites:
            - {host: hello.example.com, port: 18080, public: true}
            - {host: hello-staging.internal.example.com, port: 18081, public: false}
CF
  # The workstation joins first, as the lockdown is proven from it.
  join ctl "$(v1key workstation)"
  CTL_TS=$(ctl tailscale ip -4)
  ho_playbook "-e tailscale_authkey=$key" >"$LAB/logs/handover-playbook.log" 2>&1 || { tail -30 "$LAB/logs/handover-playbook.log"; return 1; }
  HO_TS=$(v1hs nodes list -o json | node_table | awk '$1 == "handover-node" {print $2}')
  ctl sh -c "ssh-keyscan -t ed25519 $HO_TS >>/root/.ssh/known_hosts 2>/dev/null"
  client_up phone "$NET4.6"
  join phone "$(v1key workstation)"
  PHONE_TS=$(podman exec "$ID-phone" tailscale ip -4)
  save_lab
  ctl sh -c 'nc -z 127.0.0.1 9418 || git daemon --detach --export-all --base-path=/lab /lab/deploy'
  wait_for 600 ho '[ "$(jq -r .Status /var/lib/aitown/deployer/apps/production-hello/state.json)" = ok ]' ||
    { ho 'journalctl -u aitown-deployer -n 20 --no-pager | cut -c1-300' || true; echo "FAIL: the app was not deployed"; return 1; }
  ho 'docker compose --project-directory /opt/aitown/handover exec -T caddy cat /data/caddy/pki/authorities/local/root.crt' |
    ctl sh -c 'cat >/lab/caddy-root.crt'
  wait_for 60 public_site_up || { echo "FAIL: public site not served"; return 1; }
  v1hs nodes list -o json | node_table >"$LAB/nodes.v1"
  cat "$LAB/nodes.v1"
  [[ $HUB_TS == 100.64.0.1 ]] || { echo "FAIL: hub is $HUB_TS"; return 1; }
  echo "ok: V1 up with $(wc -l <"$LAB/nodes.v1") nodes (hub $HUB_TS); handover installed by its playbook and serving its public site"
}

check_export() {
  podman stop -t 10 "$ID-v1" >/dev/null # a stopped server: no write is in flight
  tar -C "$LAB/v1" -czf "$LAB/state.tar.gz" headscale-data config
  sha256sum "$LAB/state.tar.gz" | cut -d' ' -f1 >"$LAB/state.sha"
  ctl sh -c 'cat >/lab/state.tar.gz' <"$LAB/state.tar.gz"
  tar -tzf "$LAB/state.tar.gz" | grep -E 'db\.sqlite|_private\.key|config\.yaml'
  echo "ok: V1 state exported with the server stopped"
}

check_outage() {
  podman rm -f "$ID-v1" "$ID-hub" >/dev/null
  date +%s >"$LAB/outage.start"
  sleep 20
  local bad=0
  public_site_up && echo "ok: VPS 1 gone: the handover public site still answers" || { echo "FAIL: public site down"; bad=1; }
  ssh_ok "ops@$HO_TS" && echo "ok: VPS 1 gone: the existing tailnet session path workstation -> handover (SSH) still works" ||
    echo "note: VPS 1 gone: workstation cannot SSH to the handover over the tailnet"
  ts_ping phone "$HO_TS" && echo "note: VPS 1 gone: phone -> handover still pings (direct path)" || echo "note: VPS 1 gone: phone -> handover does not ping"
  ssh_ok "ops@$HO_IP" && { echo "FAIL: public SSH open on the handover"; bad=1; }
  return $bad
}

# The handover reboots on its own at 04:30 when an update needs it: what if that happens while VPS 1 is away?
check_handover_reboot() {
  local boots
  boots=$(grep -ac 'Linux version' "$LAB/handover/console.log")
  ho 'systemd-run --on-active=2 systemctl reboot' >/dev/null
  rebooted() { (($(grep -ac 'Linux version' "$LAB/handover/console.log") > boots)); }
  wait_for 120 rebooted || { echo "FAIL: the handover did not reboot"; return 1; }
  wait_for 180 public_site_up || { echo "FAIL: public site did not come back after the reboot without VPS 1"; return 1; }
  echo "ok: handover rebooted without VPS 1: public site is back"
  sleep 30
  public_site_up || { echo "FAIL: public site not stable"; return 1; }
  ssh_ok "ops@$HO_IP" && { echo "FAIL: public SSH open after the reboot"; return 1; }
  if ssh_ok "ops@$HO_TS"; then
    echo "note: after the reboot the tailnet SSH still works"
  else
    echo "note: after the reboot without Headscale the handover has NO remote access (tailnet down, public SSH closed): console only"
  fi
  echo "ok: public SSH stays closed"
}

br_inventory() { # archive sha [retired node]
  ctl sh -c 'cat >/lab/br-inv.yml' <<CF
all:
  children:
    bright:
      hosts:
        bright-node:
          ansible_host: $BR_IP
          ansible_user: root
          bright_public_ip: $BR_IP
          domain: example.test
          internal_domain: internal.example.test
          bright_tailnet_ip: 100.64.0.1
          handover_tailnet_ip: $HO_TS
          headscale_extra_records:
            - {name: hello-staging.internal.example.test, value: $HO_TS}
          headscale_dropped_records: [hub.internal.example.test, spoke.internal.example.test, komodo.internal.example.test]
          headscale_retired_nodes: [${3:-hub}]
          headscale_state_archive: "$1"
          headscale_state_sha256: "$2"
CF
  ctl bash -euo pipefail <<SH
r() { head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
[ -f /lab/br-secrets.yml ] || cat >/lab/br-secrets.yml <<CF
bright_cloudflare_dns_token: "\$(r | head -c 40)"
metrics_token: "\$(cat /lab/metrics.token)"
bright_restic_env: |
  RESTIC_REPOSITORY=rest:http://$NET4.8:8000/bright
  RESTIC_PASSWORD=\$(r)
CF
SH
}

# A damaged or missing archive must stop the playbook before anything on the host changes.
check_bad_archive() {
  vm_boot bright "$NET4.4" "$BR_IP" 16384 52:54:00:77:00:10 4
  local sha bad=0
  sha=$(<"$LAB/state.sha")
  ctl bash -euo pipefail <<'SH'
cd /lab
head -c 4096 state.tar.gz >truncated.tar.gz
cp state.tar.gz flipped.tar.gz
printf '\xff\xff\xff\xff' | dd of=flipped.tar.gz bs=1 seek=3000 conv=notrunc status=none
rm -rf x && mkdir x && tar -xzf state.tar.gz -C x
# Fold the write-ahead log in first: it holds good copies of the pages and would repair the damage.
python3 -I -c 'import sqlite3; db = sqlite3.connect("x/headscale-data/db.sqlite"); db.execute("pragma wal_checkpoint(truncate)"); db.close()'
rm -f x/headscale-data/db.sqlite-*
pages=$(($(stat -c %s x/headscale-data/db.sqlite) / 4096))
dd if=/dev/zero of=x/headscale-data/db.sqlite bs=4096 seek=1 count=$((pages - 1)) conv=notrunc status=none
tar -C x -czf baddb.tar.gz headscale-data config
: >x/headscale-data/db.sqlite
rm -f x/headscale-data/db.sqlite-*
tar -C x -czf emptydb.tar.gz headscale-data config
rm -rf x
SH
  refuse() { # label archive sha
    br_inventory "$2" "$3"
    if br_playbook >"$LAB/logs/refuse.log" 2>&1; then
      echo "FAIL: $1 accepted"; bad=1
    else
      echo "ok: $1 refused: $(grep -m1 -oE '\[ERROR\]: .{0,130}' "$LAB/logs/refuse.log")"
    fi
  }
  refuse "truncated archive (checksum of the good one)" /lab/truncated.tar.gz "$sha"
  refuse "truncated archive (checksum taken after the damage)" /lab/truncated.tar.gz "$(ctl sha256sum /lab/truncated.tar.gz | cut -d' ' -f1)"
  refuse "altered archive (checksum of the good one)" /lab/flipped.tar.gz "$sha"
  refuse "damaged database (matching checksum)" /lab/baddb.tar.gz "$(ctl sha256sum /lab/baddb.tar.gz | cut -d' ' -f1)"
  refuse "empty database (matching checksum)" /lab/emptydb.tar.gz "$(ctl sha256sum /lab/emptydb.tar.gz | cut -d' ' -f1)"
  refuse "no archive at all" "" ""
  as_root root "$BR_IP" 'test ! -e /usr/bin/docker && test ! -e /etc/aitown-nftables-tailnet.conf && dpkg -s monarx-agent >/dev/null' ||
    { echo "FAIL: a refused run changed the host"; bad=1; }
  ((bad)) || echo "ok: the host is untouched: no Docker, no Headscale"
  return $bad
}

check_install() {
  br_inventory /lab/state.tar.gz "$(<"$LAB/state.sha")"
  local start=$SECONDS epoch
  epoch=$(date +%s)
  # Time until the restored Headscale answers again.
  (until ctl curl -fsS -m 2 https://headscale.example.test/health >/dev/null 2>&1; do sleep 1; done
   date +%s >"$LAB/outage.end") &
  local watch=$!
  br_playbook >"$LAB/logs/bright-first.log" 2>&1 || { kill $watch 2>/dev/null; tail -40 "$LAB/logs/bright-first.log"; return 1; }
  wait_for 30 test -s "$LAB/outage.end" || { kill $watch 2>/dev/null; echo "FAIL: Headscale not answering"; return 1; }
  local recap
  recap=$(grep -E '^bright-node +:' "$LAB/logs/bright-first.log" | tr -s ' ')
  echo "ok: whole playbook from zero in $((SECONDS - start))s: $recap"
  echo "note: Headscale answered again $(($(<"$LAB/outage.end") - epoch))s after the playbook started"
  ctl sh -c "ssh-keyscan -t ed25519 $BR_TS >>/root/.ssh/known_hosts 2>/dev/null"
  local bad=0
  ssh_ok "ops@$BR_IP" && { echo "FAIL: public SSH still open for ops"; bad=1; }
  ssh_ok "root@$BR_IP" && { echo "FAIL: public SSH still open for root"; bad=1; }
  ssh_ok "ops@$BR_TS" || { echo "FAIL: tailnet SSH closed"; bad=1; }
  br 'grep -q aitown-ssh-tailnet /etc/nftables.conf && test ! -e /root/.ssh/authorized_keys && ! dpkg -l "monarx-*" 2>/dev/null | grep -q ^ii' ||
    { echo "FAIL: lockdown or Monarx removal incomplete"; bad=1; }
  br 'docker ps --format "{{.Names}}" | sort' | tr '\n' ' '
  echo
  [[ $(br 'docker ps -q | wc -l') == 6 ]] || { echo "FAIL: expected the 6 phase 1 containers"; bad=1; }
  ((bad)) || echo "ok: public SSH closed, tailnet SSH for ops; Monarx removed; phase 1 only, no image of ours and no LLM or Telegram credential"
  return $bad
}

brhs() { br "docker exec aitown-headscale headscale $*"; }

check_reconnect() {
  local start=$SECONDS bad=0
  wait_for 300 ssh_ok "ops@$HO_TS" || { echo "FAIL: the handover did not come back on the tailnet"; return 1; }
  echo "note: tailnet SSH to the handover (rebooted during the outage) works by itself; total outage $(($(date +%s) - $(<"$LAB/outage.start")))s"
  wait_for 120 ts_ping phone "$HO_TS" || { echo "FAIL: phone does not reach the handover"; bad=1; }
  wait_for 60 ts_ping phone "$PHONE_TS" || true
  [[ $(ctl tailscale ip -4) == "$CTL_TS" && $(podman exec "$ID-phone" tailscale ip -4) == "$PHONE_TS" && $(ho 'tailscale ip -4') == "$HO_TS" ]] ||
    { echo "FAIL: an address changed"; bad=1; }
  brhs 'nodes list -o json' | node_table >"$LAB/nodes.new"
  cat "$LAB/nodes.new"
  # Same name, address and node id for every node but the hub, which gave its address to the bright.
  diff <(grep -v '^hub ' "$LAB/nodes.v1") <(grep -v '^bright ' "$LAB/nodes.new") || { echo "FAIL: the node list changed"; bad=1; }
  [[ $(awk '$1 == "bright" {print $2}' "$LAB/nodes.new") == 100.64.0.1 ]] || { echo "FAIL: the bright is not 100.64.0.1"; bad=1; }
  brhs 'nodes list -o json' | jq -e '.[] | select(.given_name == "bright") | .tags == ["tag:bright"]' >/dev/null || { echo "FAIL: bright tag"; bad=1; }
  ((bad)) || echo "ok: workstation, phone and handover reconnected with the same ids and addresses and no new key; bright took 100.64.0.1 as tag:bright"
  local name
  for name in bright.internal.example.test handover.internal.example.test factory.internal.example.test hello-staging.internal.example.test; do
    ho "tailscale dns query $name A" | grep -q '100\.64\.' || { echo "FAIL: record $name not served"; bad=1; }
  done
  # The Hermes site is gone: its record must not come back, and the lost-record check must not have blocked the swap.
  ho 'tailscale dns query hermes.internal.example.test A' | grep -q '100\.64\.' &&
    { echo 'FAIL: the retired hermes record is still served'; bad=1; }
  ((bad)) || echo "ok: MagicDNS serves the extra records (bright, handover, factory, the private site); dead and retired V1 records dropped"
  public_site_up || { echo "FAIL: public site"; bad=1; }
  return $bad
}

vmq() { br "curl -fsS -m 5 http://127.0.0.1:8428/api/v1/query --data-urlencode 'query=$1'"; }
check_metrics() {
  local bad=0 v
  arrived() { [[ $(vmq 'count(up{node_role="handover"})' | jq '.data.result | length') == 1 ]]; }
  wait_for 240 arrived || { ho 'docker logs --tail 20 $(docker ps -q --filter name=vmagent)' || true; echo "FAIL: no handover sample in VictoriaMetrics"; return 1; }
  v=$(vmq 'aitown_deploy_ok{node_role="handover",stack="production-hello"}' | jq -r '.data.result[0].value[1]')
  [[ $v == 1 ]] || { echo "FAIL: deploy metric from the handover: $v"; bad=1; }
  echo "ok: samples sent by the handover reached VictoriaMetrics over the tailnet (aitown_deploy_ok=1)"
  local token code
  token=$(ctl cat /lab/metrics.token)
  for path in 'api/v1/query?query=up' 'api/v1/export?match[]=up' 'api/v1/admin/tsdb/delete_series?match[]=up'; do
    code=$(ho "curl -s -o /dev/null -w '%{http_code}' -m 5 -H 'Authorization: Bearer $token' 'http://100.64.0.1:8428/$path'")
    [[ $code != 2* ]] || { echo "FAIL: vmauth allowed $path ($code)"; bad=1; }
  done
  code=$(ho "curl -s -o /dev/null -w '%{http_code}' -m 5 -X POST -H 'Authorization: Bearer wrong' http://100.64.0.1:8428/api/v1/write")
  [[ $code == 401 ]] || { echo "FAIL: wrong token got $code"; bad=1; }
  tcp "$BR_IP" 8428 && { echo "FAIL: 8428 open on the public address"; bad=1; }
  ((bad)) || echo "ok: vmauth is write only, refuses a wrong token (401) and is closed on the public address"
  return $bad
}
tcp() { ctl timeout 4 bash -c "exec 3<>/dev/tcp/$1/$2" >/dev/null 2>&1; }

check_backup() {
  br 'systemctl start aitown-bright-backup.service' || { br 'journalctl -u aitown-bright-backup -n 30 --no-pager' || true; return 1; }
  br 'grep -q "aitown_backup_last_run_success{backup=\"bright\"} 1" /var/lib/aitown/textfile/aitown_backup_bright.prom'
  br 'KEEP=1 /usr/local/sbin/aitown-bright-restore-drill'
  br <<'SH'
r=/var/lib/aitown/restore-drill/staging/volumes/headscale-data
live=/var/lib/docker/volumes/aitown-bright_headscale-data/_data
for f in noise_private.key derp_server_private.key; do cmp "$r/$f" "$live/$f"; done
[ "$(sqlite3 "$r/db.sqlite" 'select hostname,ipv4 from nodes order by id')" = "$(sqlite3 "$live/db.sqlite" 'select hostname,ipv4 from nodes order by id')" ]
cmp /var/lib/aitown/restore-drill/staging/config/config.yaml /opt/aitown/nodes/bright/headscale/config.yaml
rm -rf /var/lib/aitown/restore-drill/*
SH
  echo "ok: daily unit backed Headscale up to the restic repository; restored keys and node table equal the live ones"
}

# Probe the public address continuously while the bright reboots.
check_reboot() {
  ctl sh -c 'cat >/lab/probe.py' <<'PY'
import socket, sys, threading, time
host, ports, seconds = sys.argv[1], [int(p) for p in sys.argv[2].split(",")], float(sys.argv[3])
end, attempts, reached = time.time() + seconds, {}, set()
def probe(port):  # one thread per port: a filtered port must not slow the others down
    while time.time() < end:
        attempts[port] = attempts.get(port, 0) + 1
        try:
            socket.create_connection((host, port), 0.2).close()
            reached.add(port)
        except OSError:
            pass
        time.sleep(0.05)
threads = [threading.Thread(target=probe, args=(p,)) for p in ports]
for t in threads:
    t.start()
for t in threads:
    t.join()
print(f"attempts={sum(attempts.values())} reached={sorted(reached)}")
PY
  ctl python3 -I /lab/probe.py "$BR_IP" 22,80,2375,5000,8428,8429,8431,9090,9100,50443 90 >"$LAB/probe.out" &
  local probe=$!
  sleep 2
  local boot
  boot=$(br 'cat /proc/sys/kernel/random/boot_id')
  br 'systemd-run --on-active=2 systemctl reboot' >/dev/null
  local start=$SECONDS
  sleep 10
  wait_for 200 br "test \"\$(cat /proc/sys/kernel/random/boot_id)\" != $boot && test \"\$(docker ps -q | wc -l)\" = 6" || {
    echo "FAIL: containers did not come back"
    br 'docker ps -a --format "{{.Names}} {{.Status}}"; systemctl --failed --no-legend; systemctl is-active docker tailscaled; tailscale ip -4; journalctl -b -u docker -p warning --no-pager | tail -n 15 | cut -c1-250' || true
    return 1
  }
  local took=$((SECONDS - start))
  wait $probe
  cat "$LAB/probe.out"
  grep -q 'reached=\[\]' "$LAB/probe.out" || { echo "FAIL: a private port answered on the public address"; return 1; }
  wait_for 120 ssh_ok "ops@$HO_TS" || { echo "FAIL: handover unreachable after the bright rebooted"; return 1; }
  br '! systemctl --failed --no-legend | grep .'
  echo "ok: bright rebooted: back with 6 containers in ${took}s; nothing private reachable meanwhile ($(<"$LAB/probe.out"))"
}

check_second_run() {
  local log=$LAB/logs/bright-second.log
  br_inventory "" ""
  br_playbook "-e ansible_host=$BR_TS -e ansible_user=ops" >"$log" 2>&1 || { tail -40 "$log"; return 1; }
  local recap changed
  recap=$(grep -E '^bright-node +:' "$log" | tr -s ' ')
  changed=$(awk '/^TASK \[/{t=$0; sub(/^TASK \[/,"",t); sub(/\].*/,"",t)} /^changed:/{print t}' "$log" | sort -u)
  [[ -z $changed ]] || { echo "FAIL: changed on the second run: $changed"; return 1; }
  ssh_ok "ops@$BR_IP" && { echo "FAIL: the second run reopened public SSH"; return 1; }
  echo "ok: second run over the tailnet, without the archive: $recap"
}

# The VPS is lost and no export exists: rebuild it from the restic repository alone.
check_disaster() {
  br 'KEEP=1 /usr/local/sbin/aitown-bright-restore-drill >/dev/null'
  br 'cd /var/lib/aitown/restore-drill/staging && tar -cz --transform "s,^volumes/,," volumes/headscale-data config' >"$LAB/dr.tar.gz"
  br 'docker exec aitown-headscale headscale nodes list -o json' | node_table >"$LAB/nodes.before-dr"
  ctl sh -c 'cat >/lab/dr.tar.gz' <"$LAB/dr.tar.gz"
  podman rm -f -t 2 "$ID-bright" >/dev/null
  podman unshare rm -rf -- "$LAB/bright"
  vm_boot bright "$NET4.4" "$BR_IP" 16384 52:54:00:77:00:10 4
  ctl sh -c 'ssh-keygen -R 100.64.0.1 >/dev/null 2>&1'
  br_inventory /lab/dr.tar.gz "$(ctl sha256sum /lab/dr.tar.gz | cut -d' ' -f1)" bright
  br_playbook >"$LAB/logs/bright-dr.log" 2>&1 || { tail -40 "$LAB/logs/bright-dr.log"; return 1; }
  ctl sh -c "ssh-keyscan -t ed25519 100.64.0.1 >>/root/.ssh/known_hosts 2>/dev/null"
  wait_for 300 ssh_ok "ops@$HO_TS" || { echo "FAIL: the handover did not come back"; return 1; }
  br 'docker exec aitown-headscale headscale nodes list -o json' | node_table >"$LAB/nodes.after-dr"
  diff <(awk '{print $1, $2}' "$LAB/nodes.before-dr") <(awk '{print $1, $2}' "$LAB/nodes.after-dr") || { echo "FAIL: names or addresses changed"; return 1; }
  ssh_ok "ops@$BR_IP" && { echo "FAIL: public SSH open"; return 1; }
  echo "ok: bright rebuilt from the restic snapshot alone (headscale_retired_nodes=[bright]): same names and addresses, handover back by itself"
}

check_final() {
  local open bad=0
  open=$(ctl nmap -Pn -n -p- --min-rate 3000 --max-retries 2 --open -oG - "$BR_IP" | { grep -oE '[0-9]+/open' || true; } | tr '\n' ' ')
  [[ $open == "443/open " ]] || { echo "FAIL: public TCP ports: ${open:-none}"; bad=1; }
  ctl nmap -Pn -n -sU -p 3478 "$BR_IP" | grep -E '^3478/udp +open' >/dev/null || echo "note: UDP 3478 not confirmed open by nmap"
  public_site_up || { echo "FAIL: handover public site"; bad=1; }
  ((bad)) || echo "ok: public TCP ports of the bright: ${open}; handover public site up"
  return $bad
}
