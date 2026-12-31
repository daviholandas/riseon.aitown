# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# The lab: a private network, the workstation (ctl), a fictitious V1 (Headscale and the hub node), a phone, a restic
# REST server and two KVM guests (handover, then bright on V1's address).

save_lab() { declare -p NET4 BR_IP CTL_IP HO_IP HUB_TS HO_TS CTL_TS PHONE_TS BR_TS VM_IP TS_IP 2>/dev/null >"$LAB/state.sh" || true; }
load_lab() {
  # shellcheck disable=SC1091
  . <(sed 's/^declare -- /declare -g /' "$LAB/state.sh")
}

# hs <args>: the headscale CLI of whichever installation is running (V1 container, then the bright guest).
v1hs() { podman exec "$ID-v1" headscale "$@"; }
# on <tailnet or public address> [command]: root shell on a guest (script on stdin without a command).
# A session cut by a reboot gets no answer at all over the tailnet: without keepalives ssh waits for the TCP timeout.
SSH_OPTS+=(-o ServerAliveInterval=5 -o ServerAliveCountMax=3)
as_root() {
  local user=$1 host=$2
  shift 2
  { echo 'set -euo pipefail'; if (($#)); then printf '%s\n' "$*"; else cat; fi; } |
    ctl ssh "${SSH_OPTS[@]}" "$user@$host" sudo bash -s
}
br() { as_root ops "$BR_TS" "$@"; }
ho() { as_root ops "$HO_TS" "$@"; }

# node <name> <ip> <up args...>: a container with a real Tailscale client that trusts the lab CA.
client_up() {
  local name=$1 ip=$2
  podman run -d --name "$ID-$name" --hostname "$name" --network "$ID" --ip "$ip" \
    --add-host "headscale.example.test:$BR_IP" -v "$LAB/tls/ca.crt:/usr/local/share/ca-certificates/lab.crt:ro" \
    --cap-add NET_ADMIN,NET_RAW --device /dev/net/tun "localhost/$ID-ctl" sleep infinity >/dev/null
  podman exec "$ID-$name" update-ca-certificates >/dev/null
  podman exec -d "$ID-$name" sh -c 'tailscaled >/var/log/tailscaled.log 2>&1'
  local _
  for _ in $(seq 30); do podman exec "$ID-$name" test -S /run/tailscale/tailscaled.sock && break; sleep 1; done
}
join() { # container key
  echo "$2" | podman exec -i "$ID-$1" tailscale up --login-server=https://headscale.example.test --auth-key=file:/dev/stdin --accept-dns=false
}
v1key() { v1hs preauthkeys create --user 1 ${1:+--tags "tag:$1"} --expiration 2h | tail -1; }

lab_certs() {
  mkdir -p "$LAB/tls"
  podman run --rm --network none -v "$LAB/tls:/t" "localhost/$ID-ctl" sh -ec '
    cd /t
    openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -days 30 -nodes -keyout ca.key -out ca.crt \
      -subj /CN=lab-ca -addext basicConstraints=critical,CA:TRUE -addext keyUsage=critical,keyCertSign
    openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -keyout lab.key -out lab.csr -subj /CN=headscale.example.test
    printf "subjectAltName=DNS:headscale.example.test\nextendedKeyUsage=serverAuth\n" >ext
    openssl x509 -req -in lab.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 30 -extfile ext -out lab.crt' >/dev/null 2>&1
}

v1_up() {
  mkdir -p "$LAB/v1/headscale-data" "$LAB/v1/config"
  cp "$BHERE/vm/v1/config.yaml" "$BHERE/vm/v1/acl.hujson" "$LAB/v1/config/"
  cp "$LAB/tls/lab.crt" "$LAB/tls/lab.key" "$LAB/v1/headscale-data/"
  podman run -d --name "$ID-v1" --network "$ID" --ip "$BR_IP" -v "$LAB/v1/config:/etc/headscale:ro" \
    -v "$LAB/v1/headscale-data:/var/lib/headscale" --tmpfs /var/run/headscale "$HS_IMAGE" serve >/dev/null
  local _
  for _ in $(seq 30); do v1hs users list >/dev/null 2>&1 && break; sleep 1; done
  v1hs users create aitown >/dev/null
}

# vm_boot <name> <container ip> <guest ip> <memory MB> <mac> [vCPUs, default 2]: a fresh Ubuntu guest, as delivered by a provider.
vm_boot() {
  local name=$1 cip=$2 gip=$3 mem=$4 mac=$5 pub dir=$LAB/$1
  pub=$(ctl cat /root/.ssh/id_ed25519.pub)
  mkdir -p "$dir/seed"
  cat >"$dir/seed/user-data" <<CF
#cloud-config
disable_root: false
ssh_pwauth: false
ssh_authorized_keys: ["$pub"]
ca_certs:
  trusted:
    - |
$(sed 's/^/      /' "$LAB/tls/ca.crt")
runcmd:
  # Stands in for public DNS.
  - echo "$BR_IP headscale.example.test" >>/etc/hosts
  # Stands in for the provider's Monarx agent.
  - |
    mkdir -p /tmp/monarx/DEBIAN
    printf 'Package: monarx-agent\\nVersion: 1\\nArchitecture: all\\nMaintainer: lab\\nDescription: stand-in\\n' >/tmp/monarx/DEBIAN/control
    dpkg-deb --build /tmp/monarx /tmp/monarx.deb
    dpkg -i /tmp/monarx.deb
CF
  printf 'instance-id: %s-%s\nlocal-hostname: %s-node\n' "$ID" "$name" "$name" >"$dir/seed/meta-data"
  cat >"$dir/seed/network-config" <<CF
version: 2
ethernets:
  public0:
    match: {macaddress: "$mac"}
    set-name: eth0
    addresses: ["$gip/24"]
    routes: [{to: default, via: $NET4.1}]
    nameservers: {addresses: [$NET4.1]}
CF
  podman run --rm --network none -v "$dir:/lab" "localhost/$ID-qemu" \
    genisoimage -quiet -output /lab/seed.iso -volid cidata -joliet -rock /lab/seed/user-data /lab/seed/meta-data /lab/seed/network-config
  podman run -d --name "$ID-$name" --network "$ID" --ip "$cip" --cap-add NET_ADMIN --device /dev/kvm --device /dev/net/tun \
    -e VM_CPUS="${6:-2}" -e VM_MEM_MB="$mem" -e VM_MAC="$mac" \
    -v "$dir:/lab" -v "$CACHE/images/$IMAGE_SHA256.img:/cache/base.img:ro" -v "$HERE/vm/qemu-run.sh:/qemu-run.sh:ro" \
    "localhost/$ID-qemu" /qemu-run.sh >/dev/null
  local _
  for _ in $(seq 90); do
    ssh_ok "root@$gip" && break
    sleep 2
  done
  ssh_ok "root@$gip" || { tail -n 30 "$dir/console.log"; fail "$name did not answer on SSH"; }
  ssh_ctl "root@$gip" cloud-init status --wait >/dev/null || true
  ctl sh -c "ssh-keygen -R $gip >/dev/null 2>&1; ssh-keyscan -t ed25519 $gip >>/root/.ssh/known_hosts 2>/dev/null"
}

bright_lab_up() {
  mkdir -p "$LAB/logs" "$LAB/empty"
  : >"$LAB/results.tsv"
  [[ -e /dev/kvm && -e /dev/net/tun ]] || fail "needs /dev/kvm and /dev/net/tun"
  local start=$SECONDS pids=() p
  fetch_image >"$LAB/logs/image.log" 2>&1 &
  pids+=($!)
  build_images >"$LAB/logs/build.log" 2>&1 &
  pids+=($!)
  build_tools >"$LAB/logs/tools.log" 2>&1 &
  pids+=($!)
  podman pull -q "$HS_IMAGE" >"$LAB/logs/headscale.log" 2>&1 &
  pids+=($!)
  podman pull -q "$REST_IMAGE" >"$LAB/logs/rest.log" 2>&1 &
  pids+=($!)
  for p in "${pids[@]}"; do wait "$p" || { tail -n 20 "$LAB"/logs/*.log; fail "lab setup"; }; done

  local n
  for n in $(shuf -i 20-250 -n 20); do
    NET4=10.214.$n
    podman network create --subnet "$NET4.0/24" "$ID" >/dev/null 2>&1 && break
    NET4=
  done
  [[ -n $NET4 ]] || fail "no free test subnet"
  # BR_IP is the public address of VPS 1: V1 has it first, the reinstalled guest afterwards.
  BR_IP=$NET4.10 CTL_IP=$NET4.3 HO_IP=$NET4.11 HUB_TS='' HO_TS='' CTL_TS='' PHONE_TS='' TS_IP=''
  BR_TS=100.64.0.1
  save_lab
  lab_certs
  v1_up
  podman run -d --name "$ID-rest" --network "$ID" --ip "$NET4.8" -e OPTIONS=--no-auth "$REST_IMAGE" >/dev/null
  # The workstation builds the deployer: lend it this machine's Go and module cache, read-only.
  podman run -d --name "$ID-ctl" --hostname workstation --network "$ID" --ip "$CTL_IP" \
    --add-host "headscale.example.test:$BR_IP" -v "$LAB/tls/ca.crt:/usr/local/share/ca-certificates/lab.crt:ro" \
    -v "$(go env GOROOT):/usr/local/go:ro" -v "$(go env GOMODCACHE):/root/go/pkg/mod:ro" \
    -e GOTOOLCHAIN=local -e GOPROXY=off \
    --cap-add NET_ADMIN,NET_RAW --device /dev/net/tun "localhost/$ID-ctl" sleep infinity >/dev/null
  ctl update-ca-certificates >/dev/null
  podman exec -d "$ID-ctl" sh -c 'tailscaled >/var/log/tailscaled.log 2>&1'
  ctl ln -s /usr/local/go/bin/go /usr/local/bin/go
  ctl sh -c 'mkdir -p /lab /root/.ssh && ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519'
  lab_sync_bright
  deploy_repo_create
  echo "== lab ready ($((SECONDS - start))s)"
}

# The code under test, with the two lab-CA changes to the bright files.
lab_sync_bright() {
  lab_sync
  ctl mkdir -p /lab/src/scripts
  ctl sh -c 'cat >/lab/src/scripts/verify-bright-image.py' <"$REPO/scripts/verify-bright-image.py"
  ctl sed -i '/acme_dns/d; /^\ttls {$/,/^\t}$/c\\ttls internal' \
    /lab/src/nodes/bright/caddy/Caddyfile /lab/src/nodes/bright/caddy/Caddyfile.factory
  ctl sed -i '/^acme_url:/,/^tls_letsencrypt_challenge_type:/c\tls_cert_path: /var/lib/headscale/lab.crt\ntls_key_path: /var/lib/headscale/lab.key' \
    /lab/src/nodes/bright/headscale/config.yaml.j2
}
