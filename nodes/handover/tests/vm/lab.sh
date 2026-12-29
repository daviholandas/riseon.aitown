# shellcheck shell=bash
# shellcheck disable=SC2016,SC2029,SC2154
# Builds the lab: images, cloud image, private network, Headscale, the VM and the controller.

tool() { mise which "$1" 2>/dev/null || command -v "$1" || fail "$1 not found"; }

fetch_image() {
  mkdir -p "$CACHE/images"
  local f=$CACHE/images/$IMAGE_SHA256.img
  if [[ ! -f $f ]]; then
    curl -fsSL --retry 3 -o "$f.part" "$IMAGE_URL"
    echo "$IMAGE_SHA256  $f.part" | sha256sum -c --quiet
    mv "$f.part" "$f"
  fi
  echo "$IMAGE_SHA256  $f" | sha256sum -c --quiet
}

build_images() {
  local ts
  ts=$(sed -n 's/^tailscale_version: "\(.*\)"/\1/p' "$REPO/ansible/group_vars/all.yml")
  podman build -q -t "localhost/$ID-qemu" -f "$HERE/vm/Containerfile.qemu" "$LAB/empty" &
  local q=$!
  podman build -q -t "localhost/$ID-ctl" --build-arg TAILSCALE_VERSION="$ts" -f "$HERE/vm/Containerfile.ctl" "$LAB/empty"
  wait "$q"
}

# Binaries for the controller. cosign is the release pinned in security/artifacts.lock.yaml, the one the node installs.
build_tools() {
  mkdir -p "$LAB/tools" "$CACHE/tools"
  cp "$(tool sops)" "$(tool age-keygen)" "$LAB/tools/"
  local url sha
  url=$(sed -n '/- name: cosign$/,/sha256:/s/.*url: "\(.*\)"/\1/p' "$REPO/security/artifacts.lock.yaml")
  sha=$(sed -n '/- name: cosign$/,/sha256:/s/.*sha256: "\(.*\)"/\1/p' "$REPO/security/artifacts.lock.yaml")
  if [[ ! -f $CACHE/tools/$sha ]]; then
    curl -fsSL --retry 3 -o "$CACHE/tools/$sha.part" "$url"
    echo "$sha  $CACHE/tools/$sha.part" | sha256sum -c --quiet
    mv "$CACHE/tools/$sha.part" "$CACHE/tools/$sha"
  fi
  install -m 0755 "$CACHE/tools/$sha" "$LAB/tools/cosign"
}

# State shared with later `run` invocations.
save_state() { declare -p NET4 NET6 HS_IP CTL_IP VM_IP VM_IP6 TS_IP CTL_TS_IP 2>/dev/null >"$LAB/state.sh" || true; }
load_state() {
  # shellcheck disable=SC1091
  . <(sed 's/^declare -- /declare -g /' "$LAB/state.sh")
}

lab_up() {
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
  for p in "${pids[@]}"; do wait "$p" || { tail -n 20 "$LAB"/logs/{image,build,tools,headscale}.log; fail "lab setup"; }; done
  echo "== images and tools ready ($((SECONDS - start))s)"

  # A private network inside the rootless podman namespace. The first free /24 of a test range.
  local n
  for n in $(shuf -i 20-250 -n 20); do
    NET4=10.213.$n NET6=fd00:a17:$n
    podman network create --subnet "$NET4.0/24" --ipv6 --subnet "$NET6::/64" "$ID" >/dev/null 2>&1 && break
    NET4=
  done
  [[ -n $NET4 ]] || fail "no free test subnet"
  HS_IP=$NET4.2 CTL_IP=$NET4.3 VM_IP=$NET4.10 VM_IP6=$NET6::10 TS_IP='' CTL_TS_IP=''
  save_state

  headscale_up
  controller_up
  vm_up
}

headscale_up() {
  mkdir -p "$LAB/hs"
  cp "$REPO/nodes/bright/headscale/acl.hujson" "$LAB/hs/acl.hujson"
  cat >"$LAB/hs/config.yaml" <<CF
server_url: http://$HS_IP:8080
listen_addr: 0.0.0.0:8080
noise: {private_key_path: /var/lib/headscale/noise.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48"}
derp: {urls: ["https://controlplane.tailscale.com/derpmap/default"]}
database: {type: sqlite, sqlite: {path: /var/lib/headscale/db.sqlite}}
dns: {magic_dns: false, override_local_dns: false, base_domain: test.internal}
policy: {mode: file, path: /etc/headscale/acl.hujson}
unix_socket: /var/run/headscale/headscale.sock
CF
  podman run -d --name "$ID-hs" --network "$ID" --ip "$HS_IP" -v "$LAB/hs:/etc/headscale:ro" \
    --tmpfs /var/lib/headscale --tmpfs /var/run/headscale "$HS_IMAGE" serve >/dev/null
  local _
  for _ in $(seq 30); do hs users list >/dev/null 2>&1 && break; sleep 1; done
  hs users create aitown >/dev/null
}
hs() { podman exec "$ID-hs" headscale "$@"; }
tskey() { hs preauthkeys create --user 1 --tags "tag:$1" --expiration 2h | tail -1; }

controller_up() {
  # The playbook builds the deployer on the control machine: lend it this machine's Go and module cache, read-only.
  podman run -d --name "$ID-ctl" --hostname workstation --network "$ID" --ip "$CTL_IP" \
    -v "$(go env GOROOT):/usr/local/go:ro" -v "$(go env GOMODCACHE):/root/go/pkg/mod:ro" \
    -e GOTOOLCHAIN=local -e GOPROXY=off \
    --cap-add NET_ADMIN,NET_RAW --device /dev/net/tun "localhost/$ID-ctl" sleep infinity >/dev/null
  podman exec -d "$ID-ctl" sh -c 'tailscaled >/var/log/tailscaled.log 2>&1'
  local _
  for _ in $(seq 30); do ctl tailscale version >/dev/null 2>&1 && ctl test -S /run/tailscale/tailscaled.sock && break; sleep 1; done
  tskey workstation | ctl tailscale up --login-server="http://$HS_IP:8080" --auth-key=file:/dev/stdin --accept-dns=false
  CTL_TS_IP=$(ctl tailscale ip -4)
  save_state
  ctl ln -s /usr/local/go/bin/go /usr/local/bin/go
  ctl sh -c 'mkdir -p /lab /root/.ssh && ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519'
  lab_sync
  deploy_repo_create
}

# Copy the code under test into the controller.
lab_sync() {
  ctl rm -rf /lab/src
  tar -C "$REPO" -cf - ansible nodes security go.mod go.sum | ctl sh -c 'mkdir -p /lab/src && tar --no-same-owner -C /lab/src -xf -'
  tar -C "$LAB/tools" -cf - . | ctl sh -c 'tar --no-same-owner -C /usr/local/bin -xf -'
  # The only test-specific change: certificates from Caddy's internal CA (no public DNS or ACME here).
  ctl sed -i '/^\ttls {$/,/^\t}$/c\\ttls internal' /lab/src/nodes/handover/ansible/templates/site.caddy.j2
}

# A throwaway deploy repository from deploy-example, with secrets encrypted for this node's disposable age key.
deploy_repo_create() {
  ctl bash -euo pipefail <<'SH'
age-keygen -o /lab/age.key 2>/dev/null
# Throwaway signing keys: "cosign" is installed on the node, "other" is not.
(cd /lab && COSIGN_PASSWORD= cosign generate-key-pair && COSIGN_PASSWORD= cosign generate-key-pair --output-key-prefix other) >/dev/null 2>&1
pub=$(age-keygen -y /lab/age.key)
cp -a /lab/src/nodes/handover/deploy-example /lab/deploy
rm -f /lab/deploy/.sops.yaml
for env in staging production; do
  printf 'POSTGRES_PASSWORD=test-only-%s\n' "$(head -c 12 /dev/urandom | od -An -tx1 | tr -d ' \n')" >/lab/deploy/$env/orders/.env
  sops encrypt --age "$pub" --input-type dotenv --output-type dotenv -i /lab/deploy/$env/orders/.env
done
git config --global user.name test
git config --global user.email test@example.invalid
git config --global init.defaultBranch main
git -C /lab/deploy init -q
git -C /lab/deploy add -A
git -C /lab/deploy commit -qm 'good release'
git -C /lab/deploy tag good
SH
}

vm_up() {
  local pub
  pub=$(ctl cat /root/.ssh/id_ed25519.pub)
  mkdir -p "$LAB/seed"
  cat >"$LAB/seed/user-data" <<CF
#cloud-config
# Like a fresh VPS: the operator's key on root.
disable_root: false
ssh_pwauth: false
ssh_authorized_keys: ["$pub"]
CF
  printf 'instance-id: %s\nlocal-hostname: handover-node\n' "$ID" >"$LAB/seed/meta-data"
  cat >"$LAB/seed/network-config" <<CF
version: 2
ethernets:
  public0:
    match: {macaddress: "$VM_MAC"}
    set-name: eth0
    addresses: ["$VM_IP/24", "$VM_IP6/64"]
    routes: [{to: default, via: $NET4.1}]
    nameservers: {addresses: [$NET4.1]}
CF
  podman run --rm --network none -v "$LAB:/lab" "localhost/$ID-qemu" \
    genisoimage -quiet -output /lab/seed.iso -volid cidata -joliet -rock /lab/seed/user-data /lab/seed/meta-data /lab/seed/network-config
  local start=$SECONDS
  podman run -d --name "$ID-vm" --network "$ID" --ip "$NET4.4" --cap-add NET_ADMIN --device /dev/kvm --device /dev/net/tun \
    -e VM_CPUS="$VM_CPUS" -e VM_MEM_MB="$VM_MEM_MB" -e VM_MAC="$VM_MAC" \
    -v "$LAB:/lab" -v "$CACHE/images/$IMAGE_SHA256.img:/cache/base.img:ro" -v "$HERE/vm/qemu-run.sh:/qemu-run.sh:ro" \
    "localhost/$ID-qemu" /qemu-run.sh >/dev/null
  local _
  for _ in $(seq 90); do
    ssh_ok "root@$VM_IP" && break
    podman container exists "$ID-vm" && [[ $(podman inspect -f '{{.State.Running}}' "$ID-vm") == true ]] ||
      { podman logs "$ID-vm"; fail "qemu exited"; }
    sleep 2
  done
  ssh_ok "root@$VM_IP" || { tail -n 30 "$LAB/console.log"; fail "VM did not answer on SSH"; }
  ssh_ctl "root@$VM_IP" cloud-init status --wait >/dev/null || true
  # Trust on first use, as the operator does.
  ctl sh -c "ssh-keyscan -t ed25519 $VM_IP >>/root/.ssh/known_hosts 2>/dev/null"
  echo "== VM up ($((SECONDS - start))s): $(ssh_ctl "root@$VM_IP" 'grep PRETTY_NAME /etc/os-release; nproc; free -m | awk "/Mem/{print \$2\"MB\"}"' | tr '\n' ' ')"
}

SSH_OPTS=(-o BatchMode=yes -o ConnectTimeout=6 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR)
ssh_ctl() { ctl ssh "${SSH_OPTS[@]}" "$@" </dev/null; }
ssh_ok() { ssh_ctl "$1" true >/dev/null 2>&1; }
# vm [command]: run as root on the node over the tailnet (script on stdin when there is no argument).
vm() {
  if (($#)); then
    printf 'set -euo pipefail\n%s\n' "$*" | ctl ssh "${SSH_OPTS[@]}" "ops@$TS_IP" sudo bash -s
  else
    { echo 'set -euo pipefail'; cat; } | ctl ssh "${SSH_OPTS[@]}" "ops@$TS_IP" sudo bash -s
  fi
}
# wait_for <seconds> <command...>
wait_for() {
  local end=$((SECONDS + $1))
  shift
  until "$@" >/dev/null 2>&1; do
    ((SECONDS < end)) || return 1
    sleep 3
  done
}
