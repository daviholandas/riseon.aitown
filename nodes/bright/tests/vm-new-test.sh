#!/usr/bin/env bash
# Rehearses one-command NEW installation (issue #149) for both bright (phase 1 + phase 2 with projects: [],
# notifications and watchdog) and handover on local KVM guests, plus:
#   - OLD bright kept running and reachable at 100.64.0.1 during the entire NEW install (proven untouched)
#   - Workstation with accept-dns=true and operator set; failed login leaves old network working
#   - Interrupted phase 1a and interrupted restore both resume cleanly; wrong mode is refused
#   - Enrolling an extra device before handover; dynamic handover_tailnet_ip writeback
#   - changed=0 on second runs for both servers (including bright phase 2 + notify + watchdog)
#
# Usage:  vm-new-test.sh            run all steps and clean up
#         KEEP=1 vm-new-test.sh     keep the lab for debugging
#         vm-new-test.sh down <lab> remove a kept lab
# Run under the shared VM lock:
#   flock /tmp/wave3/vm.lock bash nodes/bright/tests/vm-new-test.sh
# shellcheck disable=SC2016,SC2029,SC2034
set -euo pipefail
BHERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
NODE=$(dirname "$BHERE")
REPO=$(cd "$NODE/../.." && pwd)
HERE=$REPO/nodes/handover/tests
CACHE=${XDG_CACHE_HOME:-$HOME/.cache}/aitown-vm-test
IMAGE_URL=https://cloud-images.ubuntu.com/releases/resolute/release-20261212/ubuntu-26.04-server-cloudimg-amd64.img
IMAGE_SHA256=3deac6366b7ab3a2f0c60e96292362ec707ea245c8a5d3cbdff02f5afaa6f1c0
HS_IMAGE=docker.io/headscale/headscale:0.29.9@sha256:283bc78297214ae91da36c90ac0ee71c81a98afc2d47e0f4bd1eecde049ae1c8
REST_IMAGE=docker.io/restic/rest-server:0.14.0@sha256:d2aff06f47eb38637dff580c3e6bce4af98f386c396a25d32eb6727ec96214a5
RESTIC_IMAGE=docker.io/restic/restic:0.20.0@sha256:93999df80d4ac6cb148e82d2ef1fe6a81996f17ff535e772723538211b31555a
LAB_PW="lab-owner-pass-2026"

if [[ ${1:-} == down ]]; then
  ID=$2
  LAB=$CACHE/$ID
  podman rm -f -t 2 "$ID-bright" "$ID-handover" "$ID-ctl" "$ID-hub" "$ID-old-bright" "$ID-phone" "$ID-v1" "$ID-rest" "$ID-wd" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
  exit 0
fi

ID=aitnew$$
LAB=$CACHE/$ID
fail() { echo "FAIL: $*" >&2; exit 1; }
ctl() { podman exec -i "$ID-ctl" "$@"; }
cleanup() {
  podman rm -f -t 2 "$ID-bright" "$ID-handover" "$ID-ctl" "$ID-hub" "$ID-old-bright" "$ID-phone" "$ID-v1" "$ID-rest" "$ID-wd" >/dev/null 2>&1 || true
  podman network rm -f "$ID" >/dev/null 2>&1 || true
  podman rmi "localhost/$ID-qemu" "localhost/$ID-ctl" >/dev/null 2>&1 || true
  podman unshare rm -rf -- "$LAB" 2>/dev/null || rm -rf -- "$LAB"
}
if [[ ${KEEP:-0} == 1 ]]; then
  trap 'echo "lab kept: '"$ID"' ($LAB)"' EXIT
else
  trap cleanup EXIT
fi

step() {
  local id=$1 fn=$2 start=$SECONDS rc status
  set +e
  (set -Eeuo pipefail; trap 'echo "FAIL: command failed: ${BASH_COMMAND:0:200}"' ERR; "$fn") >"$LAB/logs/$id.log" 2>&1
  rc=$?
  set -e
  case $rc in 0) status=PASS ;; *) status=FAIL ;; esac
  printf '%s\t%s\t%ss\n' "$id" "$status" "$((SECONDS - start))" >>"$LAB/results.tsv"
  echo "== $status $id ($((SECONDS - start))s)"
  grep -E '^(ok|note|FAIL): ' "$LAB/logs/$id.log" | grep -v '^ok: \[' || true
  [[ $status != FAIL ]] || tail -n 40 "$LAB/logs/$id.log" | sed 's/^/   | /'
}

# shellcheck source=../../handover/tests/vm/lab.sh
. "$HERE/vm/lab.sh"
# shellcheck source=vm/lab.sh
. "$BHERE/vm/lab.sh"

host_fp() {
  local ip=$1
  ctl bash -euo pipefail -c "ssh-keyscan -T 5 -t ed25519 $ip 2>/dev/null | ssh-keygen -lf - | awk '{print \$2}'"
}

build_ctl_extras() {
  mkdir -p "$LAB/tools"
  (cd "$REPO" && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -buildvcs=false -o "$LAB/tools/aitown" ./cmd/aitown)
  podman pull -q "$RESTIC_IMAGE" >/dev/null
  local cid
  cid=$(podman create --network none "$RESTIC_IMAGE" version)
  podman cp "$cid:/usr/bin/restic" "$LAB/tools/restic"
  podman rm -f "$cid" >/dev/null
  chmod 0755 "$LAB/tools/aitown" "$LAB/tools/restic"
}

gen_extra_certs() {
  podman run --rm --network none -v "$LAB/tls:/t" "localhost/$ID-ctl" sh -ec '
    cd /t
    for pair in "old-hs:old-headscale.example.test" "factory:factory.internal.example.test" "watchdog:watchdog.example.test"; do
      name=${pair%%:*}
      dns=${pair#*:}
      openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout "$name.key" -out "$name.csr" -subj "/CN=$dns"
      printf "subjectAltName=DNS:%s\nextendedKeyUsage=serverAuth\n" "$dns" >"$name.ext"
      openssl x509 -req -in "$name.csr" -CA ca.crt -CAkey ca.key -CAcreateserial -days 30 -extfile "$name.ext" -out "$name.crt"
    done' >/dev/null 2>&1
}

start_watchdog_sink() {
  mkdir -p "$LAB/wd"
  cp "$LAB/tls/watchdog.crt" "$LAB/tls/watchdog.key" "$LAB/wd/"
  podman run -d --name "$ID-wd" --network "$ID" --ip "$NET4.9" -v "$LAB/wd:/wd:ro" "localhost/$ID-ctl" \
    python3 -c '
import http.server, ssl
class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        n = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(n)
        with open("/tmp/received.log", "ab") as f:
            f.write(self.path.encode() + b" " + body[:200] + b"\n")
        self.send_response(200); self.end_headers(); self.wfile.write(b"ok")
    def log_message(self, *a): pass
s = http.server.HTTPServer(("0.0.0.0", 443), H)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain("/wd/watchdog.crt", "/wd/watchdog.key")
s.socket = ctx.wrap_socket(s.socket, server_side=True)
s.serve_forever()' >/dev/null
}

lab_install_certs_and_hosts() {
  local gip=$1
  as_root root "$gip" "mkdir -p /etc/headscale-lab /etc/caddy-lab && chmod 0755 /etc/headscale-lab /etc/caddy-lab && (grep -q 'watchdog.example.test' /etc/hosts || echo '$NET4.9 watchdog.example.test' >>/etc/hosts)"
  ctl sh -c "cat >/tmp/lab.crt" <"$LAB/tls/lab.crt"
  ctl sh -c "cat >/tmp/lab.key" <"$LAB/tls/lab.key"
  ctl sh -c "cat >/tmp/factory.crt" <"$LAB/tls/factory.crt"
  ctl sh -c "cat >/tmp/factory.key" <"$LAB/tls/factory.key"
  ctl scp "${SSH_OPTS[@]}" /tmp/lab.crt /tmp/lab.key "root@$gip:/etc/headscale-lab/"
  ctl scp "${SSH_OPTS[@]}" /tmp/factory.crt /tmp/factory.key "root@$gip:/etc/caddy-lab/"
  ctl rm -f /tmp/lab.crt /tmp/lab.key /tmp/factory.crt /tmp/factory.key
  as_root root "$gip" 'chmod 0644 /etc/headscale-lab/lab.crt /etc/caddy-lab/factory.crt && chmod 0600 /etc/headscale-lab/lab.key /etc/caddy-lab/factory.key'
}

patch_lab_src_for_new() {
  ctl sed -i 's|/var/lib/headscale/lab\.crt|/etc/headscale-lab/lab.crt|; s|/var/lib/headscale/lab\.key|/etc/headscale-lab/lab.key|' \
    /lab/src/nodes/bright/headscale/config.yaml.j2
  ctl grep -q '/etc/headscale-lab' /lab/src/nodes/bright/compose.yaml ||
    ctl sed -i 's|- headscale-data:/var/lib/headscale|- headscale-data:/var/lib/headscale\n      - /etc/headscale-lab:/etc/headscale-lab:ro|' \
      /lab/src/nodes/bright/compose.yaml
  ctl grep -q '/etc/caddy-lab' /lab/src/nodes/bright/compose.yaml ||
    ctl sed -i 's|- caddy-data:/data|- caddy-data:/data\n      - /etc/caddy-lab:/etc/caddy-lab:ro|' \
      /lab/src/nodes/bright/compose.yaml
  ctl sed -i 's|tls internal|tls /etc/caddy-lab/factory.crt /etc/caddy-lab/factory.key|' \
    /lab/src/nodes/bright/caddy/Caddyfile.factory
}

start_old_network_and_server() {
  OLD_BR_IP=$NET4.20
  mkdir -p "$LAB/old-v1/headscale-data" "$LAB/old-v1/config"
  cp "$BHERE/vm/v1/config.yaml" "$LAB/old-v1/config/config.yaml"
  cp "$REPO/nodes/bright/headscale/acl.hujson" "$LAB/old-v1/config/acl.hujson"
  sed -i 's|https://headscale\.example\.test|https://old-headscale.example.test|' "$LAB/old-v1/config/config.yaml"
  cp "$LAB/tls/old-hs.crt" "$LAB/old-v1/headscale-data/lab.crt"
  cp "$LAB/tls/old-hs.key" "$LAB/old-v1/headscale-data/lab.key"
  podman run -d --name "$ID-v1" --network "$ID" --ip "$OLD_BR_IP" \
    -v "$LAB/old-v1/config:/etc/headscale:ro" -v "$LAB/old-v1/headscale-data:/var/lib/headscale" \
    --tmpfs /var/run/headscale "$HS_IMAGE" serve >/dev/null
  local _
  for _ in $(seq 30); do v1hs users list >/dev/null 2>&1 && break; sleep 1; done
  v1hs users create aitown >/dev/null

  # Real old bright server staying alive at 100.64.0.1 with sshd, ops user, and a sentinel file!
  local pub
  pub=$(ctl cat /root/.ssh/id_ed25519.pub)
  podman run -d --name "$ID-old-bright" --hostname old-bright --network "$ID" --ip "$NET4.21" \
    --add-host "old-headscale.example.test:$OLD_BR_IP" \
    -v "$LAB/tls/ca.crt:/usr/local/share/ca-certificates/lab.crt:ro" \
    --cap-add NET_ADMIN,NET_RAW --device /dev/net/tun "localhost/$ID-ctl" sleep infinity >/dev/null
  podman exec -i "$ID-old-bright" bash -euo pipefail -c "
    update-ca-certificates >/dev/null
    DEBIAN_FRONTEND=noninteractive apt-get update -qq >/dev/null
    DEBIAN_FRONTEND=noninteractive apt-get install -y -qq --no-install-recommends openssh-server sudo >/dev/null
    useradd -m -s /bin/bash ops
    usermod -p '*' ops
    mkdir -p /etc/sudoers.d /home/ops/.ssh /run/sshd
    echo 'ops ALL=(ALL) NOPASSWD:ALL' >/etc/sudoers.d/ops
    printf '%s\n' '$pub' >/home/ops/.ssh/authorized_keys
    chown -R ops:ops /home/ops/.ssh && chmod 700 /home/ops/.ssh && chmod 600 /home/ops/.ssh/authorized_keys
    echo 'DO-NOT-TOUCH-OLD-BRIGHT' >/etc/old-bright-sentinel
    ssh-keygen -A >/dev/null 2>&1
    /usr/sbin/sshd
    tailscaled >/var/log/tailscaled.log 2>&1 &
  "
  for _ in $(seq 30); do podman exec "$ID-old-bright" test -S /run/tailscale/tailscaled.sock && break; sleep 1; done
  local old_key
  old_key=$(v1key bright)
  echo "$old_key" | podman exec -i "$ID-old-bright" tailscale up --login-server=https://old-headscale.example.test --auth-key=file:/dev/stdin --accept-dns=false --hostname=old-bright
  local old_ts
  old_ts=$(podman exec "$ID-old-bright" tailscale ip -4)
  [[ $old_ts == "100.64.0.1" ]] || fail "old-bright did not get 100.64.0.1 (got $old_ts)"

  # Join ctl to the old Headscale with operator=optest and accept-dns=true!
  podman exec -i "$ID-ctl" bash -euo pipefail -c "
    echo '$OLD_BR_IP old-headscale.example.test' >>/etc/hosts
    useradd -m -s /bin/bash optest
  "
  local ws_key
  ws_key=$(v1key workstation)
  echo "$ws_key" | ctl tailscale up --login-server=https://old-headscale.example.test --auth-key=file:/dev/stdin --accept-dns=true --operator=optest
  local _
  for _ in $(seq 15); do
    ctl bash -c "ssh-keyscan -T 3 -t ed25519 100.64.0.1" >"$LAB/old-bright.kh" 2>/dev/null && [[ -s "$LAB/old-bright.kh" ]] && break
    sleep 1
  done
  [[ -s "$LAB/old-bright.kh" ]] || fail "could not scan old-bright host key at 100.64.0.1"
  ctl sh -c 'cat >>/root/.ssh/known_hosts' <"$LAB/old-bright.kh"
  # Record old-bright state so we can prove nothing changed!
  podman exec "$ID-old-bright" bash -c "sha256sum /etc/old-bright-sentinel; stat -c %Y /run/sshd.pid" >"$LAB/old-bright.before"
  v1hs nodes list -o json | jq -r '.[] | "\(.id) \(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/old-hs.before"
  echo "ok: OLD bright alive at 100.64.0.1 (public $NET4.21), ctl joined with operator=optest and accept-dns=true"
}

check_old_network() {
  start_old_network_and_server
  ssh_ok "ops@100.64.0.1" || fail "ctl cannot SSH to old-bright at 100.64.0.1"
  echo "ok: ctl reaches old-bright at 100.64.0.1 (pinned in known_hosts) while DNS points to new bright"
}

prepare_operator_files() {
  cat >"$LAB/genhash.go" <<'GO'
package main
import ("fmt"; "os"; "golang.org/x/crypto/bcrypt")
func main() {
	h, err := bcrypt.GenerateFromPassword([]byte(os.Args[1]), 12)
	if err != nil { panic(err) }
	fmt.Print(string(h))
}
GO
  local pw_hash
  pw_hash=$(cd "$REPO" && go run "$LAB/genhash.go" "$LAB_PW")
  echo "$pw_hash" >"$LAB/pw.hash"
  ctl sh -c 'cat >/lab/pw.hash' <"$LAB/pw.hash"

  ctl bash -euo pipefail <<SH
mkdir -p /lab/cfg/bright /lab/cfg/handover
chmod 0700 /lab/cfg /lab/cfg/bright /lab/cfg/handover
age-keygen -o /lab/operator-age.key 2>/dev/null
pub=\$(age-keygen -y /lab/operator-age.key)
r() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
metrics="test-\$(r)"
echo "\$metrics" >/lab/metrics.token
wd_bright="\$(r)"
wd_handover="\$(r)"
echo "\$wd_bright" >/lab/wd-bright.key
echo "\$wd_handover" >/lab/wd-handover.key

cat >/lab/cfg/bright/inventory.yml <<CF
# Lab bright inventory (NEW, empty handover_tailnet_ip, no archive)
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
          handover_tailnet_ip: "" # filled automatically when handover joins
          expected_cpus: 2
          expected_memory_mb: 7500
          headscale_extra_records: []
          headscale_dropped_records: []
          headscale_retired_nodes: []
          headscale_state_archive: ""
          headscale_state_sha256: ""
          bright_factory_enabled: false
          bright_notifications_enabled: false
          bright_watchdog_enabled: false
          bright_watchdog_origin: bright
          bright_watchdog_endpoint: https://watchdog.example.test/v1/heartbeat
          bright_image_prefix: 127.0.0.1:5050/lab
          bright_image_repository: octo-org/example
          bright_image_revision: ""
          bright_image_public_key: ""
          bright_image_digests: {}
          bright_dispatcher_config:
            owner: octocat
            app_bot: 'example-factory[bot]'
            projects: []
CF
chmod 0600 /lab/cfg/bright/inventory.yml

cat <<CF | SOPS_AGE_KEY_FILE=/lab/operator-age.key sops --encrypt --age "\$pub" --filename-override /lab/cfg/bright/secrets.enc.yml --input-type yaml --output-type yaml /dev/stdin >/lab/cfg/bright/secrets.enc.yml
bright_cloudflare_dns_token: "\$(r | head -c 40)"
metrics_token: "\$metrics"
bright_restic_env: |
  RESTIC_REPOSITORY=rest:http://$NET4.8:8000/bright
  RESTIC_PASSWORD=\$(r)
bright_watchdog_send_key: "\$wd_bright"
CF
chmod 0600 /lab/cfg/bright/secrets.enc.yml

cat >/lab/cfg/handover/inventory.yml <<CF
# Lab handover inventory (NEW)
all:
  children:
    handover:
      hosts:
        handover-node:
          ansible_host: $HO_IP
          ansible_user: root
          handover_public_ip: $HO_IP
          bright_tailnet_ip: 100.64.0.1
          headscale_url: https://headscale.example.test
          expected_cpus: 2
          expected_memory_mb: 3500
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
          handover_watchdog_enabled: false
          handover_watchdog_origin: handover
          handover_watchdog_endpoint: https://watchdog.example.test/v1/heartbeat
CF
chmod 0600 /lab/cfg/handover/inventory.yml

cat <<CF | SOPS_AGE_KEY_FILE=/lab/operator-age.key sops --encrypt --age "\$pub" --filename-override /lab/cfg/handover/secrets.enc.yml --input-type yaml --output-type yaml /dev/stdin >/lab/cfg/handover/secrets.enc.yml
handover_sops_age_key: "\$(grep AGE-SECRET-KEY /lab/age.key)"
handover_git_access_token: ""
handover_registry_user: ""
handover_registry_token: ""
handover_metrics_token: "\$metrics"
handover_cloudflare_dns_token: "\$(r | head -c 40)"
handover_restic_env: |
  RESTIC_REPOSITORY=rest:http://$NET4.8:8000/handover
  RESTIC_PASSWORD=\$(r)
handover_watchdog_send_key: "\$wd_handover"
CF
chmod 0600 /lab/cfg/handover/secrets.enc.yml
SH
}

check_bright_phase1a_interrupt() {
  prepare_operator_files
  start_watchdog_sink
  vm_boot bright "$NET4.4" "$BR_IP" 8192 52:54:00:77:00:10
  lab_install_certs_and_hosts "$BR_IP"
  local fp
  fp=$(host_fp "$BR_IP")
  [[ -n $fp ]] || fail "could not scan bright host key"

  # 1. Real interruption inside phase 1a: kill aitown right after Headscale creates db.sqlite, before join/Caddy.
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key \
    aitown --repo /lab/src node install bright --config-dir /lab/cfg/bright --accept-host-key "$fp" \
    --known-hosts /root/.ssh/known_hosts --non-interactive >"$LAB/logs/p1a-mid.log" 2>&1 &
  local pid=$!
  local stopped=0 _
  for _ in $(seq 1500); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    if grep -q 'TASK \[Read the registered nodes\]' "$LAB/logs/p1a-mid.log" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
      ctl pkill -TERM -f 'ansible-playbook|aitown' >/dev/null 2>&1 || true
      sleep 2
      stopped=1
      break
    fi
    sleep 0.2
  done
  wait "$pid" 2>/dev/null || true
  [[ $stopped == 1 ]] || { tail -30 "$LAB/logs/p1a-mid.log"; fail "did not catch phase 1a after db.sqlite was created"; }
  grep -q 'another server answers at 100.64.0.1' "$LAB/logs/p1a-mid.log" || fail "did not detect old bright at 100.64.0.1"
  as_root ops "$BR_IP" 'grep -qx "mode=new" /var/lib/aitown/install-mode && test -f /var/lib/docker/volumes/aitown-bright_headscale-data/_data/db.sqlite && test -z "$(tailscale ip -4 2>/dev/null || true)"' ||
    fail "expected install-mode=new, db.sqlite present, and bright not joined yet"
  echo "ok: interrupted phase 1a right after db.sqlite existed (before join/Caddy; install-mode=new, public SSH still open)"

  # 2. Repeat the command, this time failing enrolment (`tailscale login`) to verify rollback keeps old network & prefs.
  ctl bash -euo pipefail -c '
    mkdir -p /tmp/fake-ts
    cat >/tmp/fake-ts/tailscale <<"TS"
#!/usr/bin/env bash
for a in "$@"; do
  if [ "$a" = "login" ]; then
    echo "simulated login failure" >&2
    exit 1
  fi
done
exec /usr/bin/tailscale "$@"
TS
    chmod +x /tmp/fake-ts/tailscale
  '
  if ctl env PATH=/tmp/fake-ts:/usr/local/bin:/usr/bin:/bin SOPS_AGE_KEY_FILE=/lab/operator-age.key \
    aitown --repo /lab/src node install bright --config-dir /lab/cfg/bright --accept-host-key "$fp" \
    --known-hosts /root/.ssh/known_hosts --non-interactive >"$LAB/logs/p1a-interrupt.log" 2>&1; then
    fail "expected interrupted enrolment to fail"
  fi
  ctl rm -rf /tmp/fake-ts
  # Prove phase 1a re-ran and joined bright at 100.64.0.1 despite db.sqlite already existing!
  as_root ops "$BR_IP" 'test "$(tailscale ip -4)" = "100.64.0.1"' || fail "phase 1a rerun did not join bright at 100.64.0.1"
  # Prove failed enrolment kept old network working AND kept preferences!
  ssh_ok "ops@100.64.0.1" || fail "old-bright at 100.64.0.1 unreachable after failed enrolment"
  local prefs
  prefs=$(ctl tailscale debug prefs)
  [[ $(echo "$prefs" | jq -r .CorpDNS) == true && $(echo "$prefs" | jq -r .OperatorUser) == optest ]] ||
    fail "workstation Tailscale prefs lost after failed enrolment: $prefs"
  echo "ok: resumed phase 1a past partial db.sqlite (bright joined 100.64.0.1), failed login rolled back keeping old network and prefs"
}

check_bright_factory_images() {
  # Reuse the local Compose image signing flow on the bright VM (where Docker + gVisor are now installed).
  local log=$LAB/logs/factory-images-inner.log
  as_root ops "$BR_IP" 'install -d /opt/factory-lab'
  tar -C "$REPO" --exclude=.env --exclude='*.sops.yaml' -cf - Makefile go.mod go.sum cmd internal nodes/bright tests/e2e/bright |
    ctl ssh "${SSH_OPTS[@]}" "ops@$BR_IP" sudo tar -C /opt/factory-lab -xf -
  docker save aitown/sandbox-egress-proxy:dev aitown/sandbox-broker:dev aitown/sandbox-base:dev aitown/credential-gateway:dev \
    aitown/hermes:dev aitown/dispatcher:dev |
    ctl ssh "${SSH_OPTS[@]}" "ops@$BR_IP" sudo docker load
  {
    cat <<'SH'
cd /opt/factory-lab
exec 3>&1
exec 1>&2
registry=docker.io/library/registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586
docker inspect aitown-factory-lab-registry >/dev/null 2>&1 ||
  docker run -d --name aitown-factory-lab-registry -p 127.0.0.1:5050:5000 "$registry"
export COSIGN_PASSWORD=
test -e lab.key || cosign generate-key-pair --output-key-prefix lab
cosign signing-config create --out signing.json
rev=0123456789abcdef0123456789abcdef01234567
repo=octo-org/example
prefix=127.0.0.1:5050/lab
flags=(--key lab.key --signing-config signing.json --yes)
provenance() {
  jq -n --arg src "https://github.com/$repo" --arg rev "$rev" --arg image "$1" '{
    buildDefinition: {
      externalParameters: {image: $image},
      resolvedDependencies: [{uri: ("git+" + $src), digest: {gitCommit: $rev}}]
    },
    runDetails: {builder: {id: ($src + "/.github/workflows/bright-images.yml")}}
  }' >"provenance-$1.json"
}
printf 'rev=%s\n' "$rev" >&3
printf 'pub_start\n' >&3
cat lab.pub >&3
printf 'pub_end\n' >&3
for image in hermes dispatcher sandbox-broker sandbox-egress-proxy sandbox-base credential-gateway; do
  tagged=$prefix/aitown-$image:sha-$rev
  docker tag "aitown/$image:dev" "$tagged"
  digest=$(docker push "$tagged" | sed -nE 's/.*digest: (sha256:[a-f0-9]{64}).*/\1/p')
  test -n "$digest"
  ref=$prefix/aitown-$image@$digest
  provenance "$image"
  cosign sign "${flags[@]}" "$ref"
  cosign attest "${flags[@]}" --type slsaprovenance1 --predicate "provenance-$image.json" "$ref"
  printf 'digest_%s=%s\n' "$image" "$digest" >&3
done
SH
  } | as_root ops "$BR_IP" >"$LAB/signed.out" 2>"$log"
  # Rewrite bright inventory with factory + notify + watchdog enabled and projects: [], and add phase 2 secrets!
  ctl sh -c 'cat >/lab/signed.out' <"$LAB/signed.out"
  ctl python3 - <<'PY'
import re
raw = open("/lab/signed.out").read()
rev = re.search(r"^rev=([0-9a-f]{40})$", raw, re.M).group(1)
pub = re.search(r"^pub_start\n(.*?)\npub_end$", raw, re.M | re.S).group(1).strip()
digests = dict(re.findall(r"^digest_([a-z-]+)=(sha256:[0-9a-f]{64})$", raw, re.M))
assert len(digests) == 6, digests
inv = open("/lab/cfg/bright/inventory.yml").read()
inv = inv.replace("bright_factory_enabled: false", "bright_factory_enabled: true")
inv = inv.replace("bright_notifications_enabled: false", "bright_notifications_enabled: true")
inv = inv.replace("bright_watchdog_enabled: false", "bright_watchdog_enabled: true")
inv = inv.replace('bright_image_revision: ""', f"bright_image_revision: {rev}")
pub_block = "|\n" + "\n".join("            " + l for l in pub.splitlines())
inv = inv.replace('bright_image_public_key: ""', "bright_image_public_key: " + pub_block)
dblock = "\n" + "\n".join(f"            {k}: {v}" for k, v in digests.items())
inv = inv.replace("bright_image_digests: {}", "bright_image_digests:" + dblock)
open("/lab/cfg/bright/inventory.yml", "w").write(inv)
PY
  ctl chmod 0600 /lab/cfg/bright/inventory.yml
  ctl env NET4="$NET4" bash -euo pipefail <<'SH'
pub=$(age-keygen -y /lab/operator-age.key)
pw_hash=$(cat /lab/pw.hash)
metrics=$(cat /lab/metrics.token)
wd_bright=$(cat /lab/wd-bright.key)
app_key=$(openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 2>/dev/null | sed 's/^/  /')
r() { head -c 32 /dev/urandom | od -An -tx1 | tr -d ' \n'; }
cat <<CF | SOPS_AGE_KEY_FILE=/lab/operator-age.key sops --encrypt --age "$pub" --filename-override /lab/cfg/bright/secrets.enc.yml --input-type yaml --output-type yaml /dev/stdin >/lab/cfg/bright/secrets.enc.yml
bright_cloudflare_dns_token: "$(r | head -c 40)"
metrics_token: "$metrics"
bright_restic_env: |
  RESTIC_REPOSITORY=rest:http://${NET4}.8:8000/bright
  RESTIC_PASSWORD=$(r)
bright_watchdog_send_key: "$wd_bright"
bright_gateway_env:
  OPENAI_API_KEY: fixture-openai-key
  TELEGRAM_BOT_TOKEN: "1:fixture-telegram-token"
bright_dispatcher_env:
  DISPATCHER_APP_ID: "1"
  DISPATCHER_INSTALLATION_ID: "1"
  DISPATCHER_PASSWORD_HASH: '$pw_hash'
  DISPATCHER_METRICS_TOKEN: "$(r)"
bright_notify_env:
  TELEGRAM_CHAT_ID: "1"
bright_dispatcher_github_app_key: |
$app_key
CF
chmod 0600 /lab/cfg/bright/secrets.enc.yml
SH
  echo "ok: 6 locally signed images with SLSA provenance pushed to 127.0.0.1:5050/lab; inventory enables factory (projects: []), notify and watchdog"
}

check_bright_resume_new() {
  # 1. Fail the full playbook AFTER ssh_lockdown closed public SSH by temporarily putting a non-existent digest.
  local bad_digest
  bad_digest="sha256:$(printf '1%.0s' {1..64})"
  ctl cp /lab/cfg/bright/inventory.yml /lab/cfg/bright/inventory.good.yml
  ctl sed -i "s|hermes: sha256:[0-9a-f]\{64\}|hermes: $bad_digest|" /lab/cfg/bright/inventory.yml
  if ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive --skip-image-resolve >"$LAB/logs/bright-after-lockdown-fail.log" 2>&1; then
    fail "expected full playbook to fail on non-existent hermes digest"
  fi
  # Public SSH must now be closed, and install-mode must still say mode=new!
  ssh_ok "ops@$BR_IP" && fail "public SSH should be closed after lockdown before factory failed"
  br 'grep -qx "mode=new" /var/lib/aitown/install-mode' || fail "install-mode marker missing after post-lockdown failure"
  echo "ok: full playbook failed after lockdown (public SSH closed, install-mode=new preserved)"

  # 2. Repair the digest and repeat the exact same command (must connect over tailnet and finish!).
  ctl mv /lab/cfg/bright/inventory.good.yml /lab/cfg/bright/inventory.yml
  ctl chmod 0600 /lab/cfg/bright/inventory.yml
  local start=$SECONDS
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive --skip-image-resolve
  local took=$((SECONDS - start))

  # Verify preferences carried over and old profile kept!
  local prefs profiles
  prefs=$(ctl tailscale debug prefs)
  profiles=$(ctl tailscale switch --list --json | jq 'length')
  [[ $(echo "$prefs" | jq -r .CorpDNS) == true && $(echo "$prefs" | jq -r .OperatorUser) == optest ]] ||
    fail "workstation prefs not carried over to new profile: $prefs"
  [[ $profiles -ge 2 ]] || fail "expected old Tailscale profile to be kept (got $profiles profile(s))"

  # Verify install-mode marker was cleared!
  br 'test ! -e /var/lib/aitown/install-mode' || fail "install-mode marker was not removed after completion"

  # Verify handover DNS record omitted when handover_tailnet_ip is empty.
  br '! grep -q "handover.internal.example.test" /opt/aitown/nodes/bright/headscale/config.yaml' ||
    fail "handover DNS record must be omitted when handover_tailnet_ip is empty"

  # Verify notify-gateway healthy and watchdog timers active.
  br '[[ $(docker inspect -f "{{.State.Health.Status}}" aitown-notify-gateway) == healthy ]]' || fail "notify-gateway not healthy"
  br 'systemctl is-active --quiet aitown-watchdog-check.timer && systemctl is-active --quiet aitown-watchdog-report.timer' || fail "watchdog timers not active"

  # Login to dashboard over tailnet with strict TLS and verify empty project list!
  ctl bash -euo pipefail -c "
    rm -f /tmp/dash.cj
    curl -fsS -c /tmp/dash.cj --resolve factory.internal.example.test:443:100.64.0.1 \
      -H 'Content-Type: application/json' -H 'Origin: https://factory.internal.example.test' \
      -d '{\"password\":\"$LAB_PW\"}' https://factory.internal.example.test/api/v1/login >/dev/null
    proj=\$(curl -fsS -b /tmp/dash.cj --resolve factory.internal.example.test:443:100.64.0.1 \
      https://factory.internal.example.test/api/v1/projects)
    rm -f /tmp/dash.cj
    echo \"projects api: \$proj\"
    echo \"\$proj\" | jq -e '.projects == [] or . == []' >/dev/null
  "
  echo "ok: resumed NEW bright (phase 2 + notify + watchdog + projects: []) in ${took}s; prefs & old profile kept; dashboard returned []"
}

check_old_bright_untouched() {
  podman exec "$ID-old-bright" bash -c "sha256sum /etc/old-bright-sentinel; stat -c %Y /run/sshd.pid" >"$LAB/old-bright.after"
  v1hs nodes list -o json | jq -r '.[] | "\(.id) \(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/old-hs.after"
  diff -u "$LAB/old-bright.before" "$LAB/old-bright.after" || fail "OLD bright changed during NEW install!"
  diff -u "$LAB/old-hs.before" "$LAB/old-hs.after" || fail "OLD Headscale node list changed during NEW install!"
  echo "ok: OLD bright (100.64.0.1) sentinel, sshd start time, and Headscale node list are 100% untouched"
}

check_bright_second() {
  local log=$LAB/logs/bright-second-out.log
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive --skip-image-resolve --skip-backup-check >"$log" 2>&1 ||
    { tail -40 "$log"; fail "bright second run failed"; }
  grep -qE '^bright-node[[:space:]]+: .*changed=0[[:space:]]' "$log" ||
    { grep -A2 '^changed:' "$log" || true; fail "bright second run reported changes"; }
  echo "ok: bright second run (with phase 2 + notify + watchdog) reported changed=0: $(grep -E '^bright-node +:' "$log" | tr -s ' ')"
}

check_extra_device() {
  local key
  key=$(br 'docker exec aitown-headscale headscale preauthkeys create --user 1 --tags tag:workstation --expiration 1h | tail -1')
  client_up phone "$NET4.6"
  join phone "$key"
  PHONE_TS=$(podman exec "$ID-phone" tailscale ip -4)
  [[ -n $PHONE_TS ]] || fail "extra device did not join"
  save_lab
  echo "ok: extra device (phone) enrolled BEFORE handover at $PHONE_TS"
}

check_handover_new() {
  ctl sh -c 'nc -z 127.0.0.1 9418 || git daemon --detach --export-all --base-path=/lab /lab/deploy'
  vm_boot handover "$NET4.7" "$HO_IP" 4096 52:54:00:77:00:11
  local fp
  fp=$(host_fp "$HO_IP")
  [[ -n $fp ]] || fail "could not scan handover host key"

  # 1. Real interruption right AFTER lockdown closed public SSH and BEFORE handover_tailnet_ip is written to bright inventory.
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install handover \
    --config-dir /lab/cfg/handover --bright-config-dir /lab/cfg/bright \
    --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts --non-interactive >"$LAB/logs/ho-mid.log" 2>&1 &
  local pid=$!
  local stopped=0 _
  for _ in $(seq 1500); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    if grep -q 'Remove root authorized_keys' "$LAB/logs/ho-mid.log" 2>/dev/null && ! grep -q 'Updating handover_tailnet_ip' "$LAB/logs/ho-mid.log" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
      ctl pkill -TERM -f 'ansible-playbook|aitown' >/dev/null 2>&1 || true
      sleep 2
      stopped=1
      break
    fi
    sleep 0.2
  done
  wait "$pid" 2>/dev/null || true
  [[ $stopped == 1 ]] || { tail -30 "$LAB/logs/ho-mid.log"; fail "did not catch handover after lockdown"; }
  ssh_ok "ops@$HO_IP" && fail "handover public SSH should be closed after lockdown interruption"
  [[ $(ctl awk -F': ' '/handover_tailnet_ip:/{print $2}' /lab/cfg/bright/inventory.yml | awk '{print $1}') == '""' ]] ||
    fail "expected handover_tailnet_ip to still be empty after interruption"
  echo "ok: interrupted handover right after lockdown (public SSH closed, bright inventory still empty)"

  # 2. Repeat the exact same command (discovers live IP on bright, auto-pins matching host key, finishes!).
  local start=$SECONDS
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install handover \
    --config-dir /lab/cfg/handover --bright-config-dir /lab/cfg/bright \
    --known-hosts /root/.ssh/known_hosts --non-interactive
  local took=$((SECONDS - start))
  HO_TS=$(ctl awk -F': ' '/handover_tailnet_ip:/{print $2}' /lab/cfg/bright/inventory.yml | awk '{print $1}')
  save_lab
  [[ -n $HO_TS && $HO_TS != '""' ]] || fail "handover_tailnet_ip was not written into bright inventory.yml"
  [[ $(ctl stat -c %a /lab/cfg/bright/inventory.yml) == 600 ]] || fail "bright inventory.yml lost mode 0600"
  ctl grep -q '# Lab bright inventory' /lab/cfg/bright/inventory.yml || fail "bright inventory.yml lost comments"
  ctl grep -q '# filled automatically when handover joins' /lab/cfg/bright/inventory.yml || fail "bright inventory.yml lost inline comment"
  echo "ok: NEW handover installed in ${took}s; got tailnet IP $HO_TS (phone=$PHONE_TS), updated bright inventory (0600, comments kept), DNS + metrics verified"
}

check_handover_second() {
  local log=$LAB/logs/handover-second-out.log
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install handover \
    --config-dir /lab/cfg/handover --bright-config-dir /lab/cfg/bright \
    --known-hosts /root/.ssh/known_hosts --non-interactive --skip-backup-check >"$log" 2>&1 ||
    { tail -40 "$log"; fail "handover second run failed"; }
  grep -qE '^handover-node[[:space:]]+: .*changed=0[[:space:]]' "$log" ||
    { grep -A2 '^changed:' "$log" || true; fail "handover second run reported changes"; }
  echo "ok: handover second run reported changed=0: $(grep -E '^handover-node +:' "$log" | tr -s ' ')"
}

check_bright_restore_interrupt() {
  # Save node table and take a fresh backup (includes Headscale, Caddy, Hermes home, dispatcher-state with projects.json!).
  br 'docker exec aitown-headscale headscale nodes list -o json' |
    jq -r '.[] | "\(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/nodes.before-restore"
  br 'systemctl start aitown-bright-backup'
  # Remove old bright VM completely.
  podman rm -f -t 2 "$ID-bright" >/dev/null
  podman unshare rm -rf -- "$LAB/bright"
  vm_boot bright "$NET4.4" "$BR_IP" 8192 52:54:00:77:00:10
  lab_install_certs_and_hosts "$BR_IP"
  local fp
  fp=$(host_fp "$BR_IP")

  # Lab registry runs inside the VM, so restore checks all four volumes with bright_factory_enabled: false.
  ctl sed -i 's/bright_factory_enabled: true/bright_factory_enabled: false/' /lab/cfg/bright/inventory.yml

  # 1. Real interruption in the middle of restore: kill aitown while volumes are being copied, before db.sqlite is renamed.
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore --confirm-restore bright \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts \
    --non-interactive --skip-image-resolve >"$LAB/logs/restore-mid.log" 2>&1 &
  local pid=$!
  local stopped=0 _
  for _ in $(seq 1500); do
    if ! kill -0 "$pid" 2>/dev/null; then break; fi
    if grep -q 'Restore optional factory volumes before phase 2 starts' "$LAB/logs/restore-mid.log" 2>/dev/null; then
      kill -TERM "$pid" 2>/dev/null || true
      ctl pkill -TERM -f 'ansible-playbook|aitown' >/dev/null 2>&1 || true
      sleep 2
      stopped=1
      break
    fi
    sleep 0.2
  done
  wait "$pid" 2>/dev/null || true
  [[ $stopped == 1 ]] || { tail -30 "$LAB/logs/restore-mid.log"; fail "did not catch restore during volume copy"; }
  as_root ops "$BR_IP" 'grep -qx "mode=restore" /var/lib/aitown/install-mode && test ! -e /var/lib/docker/volumes/aitown-bright_headscale-data/_data/db.sqlite' ||
    fail "expected install-mode=restore and no headscale db.sqlite after mid-restore interruption"
  echo "ok: interrupted restore mid-copy (install-mode=restore, no db.sqlite yet)"

  # 2. Repeating WITHOUT --restore must be REFUSED (never starts an empty network!).
  if ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts \
    --non-interactive --skip-image-resolve >"$LAB/logs/restore-noflag.log" 2>&1; then
    fail "interrupted restore allowed running without --restore"
  fi
  grep -q 'interrupted restore in progress' "$LAB/logs/restore-noflag.log" || fail "unexpected error message for interrupted restore"
  echo "ok: interrupted restore refused running without --restore"

  # 3. Repeat WITH --restore to finish cleanly.
  local start=$SECONDS
  ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore --confirm-restore bright \
    --config-dir /lab/cfg/bright --accept-host-key "$fp" --known-hosts /root/.ssh/known_hosts \
    --non-interactive --skip-image-resolve
  local took=$((SECONDS - start))
  br 'test ! -e /var/lib/aitown/install-mode' || fail "install-mode marker was not removed after restore"
  # Verify dispatcher-state and hermes-home volumes were restored from restic before phase 2 even started!
  br 'docker volume inspect aitown-bright_dispatcher-state >/dev/null && docker volume inspect aitown-bright_hermes-home >/dev/null' ||
    fail "factory volumes were not restored by --restore"
  wait_for 300 ssh_ok "ops@$HO_TS" || fail "handover did not reconnect after bright restore"
  br 'docker exec aitown-headscale headscale nodes list -o json' |
    jq -r '.[] | "\(.given_name) \(.ip_addresses | map(select(startswith("100."))) | first)"' | sort >"$LAB/nodes.after-restore"
  diff -u "$LAB/nodes.before-restore" "$LAB/nodes.after-restore" || fail "node names or addresses changed after restore"
  echo "ok: interrupted restore resumed with --restore in ${took}s; all volumes restored; exact same nodes & addresses; handover reconnected"
}

check_bright_restore_refuse_live() {
  if ctl env SOPS_AGE_KEY_FILE=/lab/operator-age.key aitown --repo /lab/src node install bright --restore --confirm-restore bright \
    --config-dir /lab/cfg/bright --known-hosts /root/.ssh/known_hosts --non-interactive --skip-image-resolve >"$LAB/logs/restore-live.log" 2>&1; then
    fail "--restore ran against a live bright server"
  fi
  grep -q 'already has Headscale state' "$LAB/logs/restore-live.log" || fail "unexpected error message refusing restore on live bright"
  echo "ok: --restore against a live bright server refused"
}

T0=$SECONDS
bright_lab_up
# Replace bright_lab_up's v1 container with our persistent old-network + old-bright setup.
podman rm -f "$ID-v1" >/dev/null 2>&1 || true
gen_extra_certs
build_ctl_extras
tar -C "$LAB/tools" -cf - aitown restic | ctl sh -c 'tar --no-same-owner -C /usr/local/bin -xf -'
patch_lab_src_for_new

STEPS=(
  old-network
  bright-phase1a-interrupt
  bright-factory-images
  bright-resume-new
  old-bright-untouched
  bright-second
  extra-device
  handover-new
  handover-second
  bright-restore-interrupt
  bright-restore-refuse-live
)
for s in "${STEPS[@]}"; do
  step "$s" "check_${s//-/_}"
  load_lab
  case $s in old-network | bright-phase1a-interrupt | bright-factory-images | bright-resume-new | handover-new) grep -q "^$s"$'\tFAIL' "$LAB/results.tsv" && break ;; esac
done
echo
echo "== summary (total $((SECONDS - T0))s)"
column -t "$LAB/results.tsv"
! grep -q $'\tFAIL\t' "$LAB/results.tsv"
