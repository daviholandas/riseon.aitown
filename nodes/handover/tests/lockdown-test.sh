#!/usr/bin/env bash
# Run the real base, nftables, tailscale and ssh_lockdown roles against throwaway Ubuntu 26.04 hosts: rootless podman
# containers with systemd, a real Headscale using the repository ACL and a real Tailscale client on each.
# This machine's firewall is never touched. Needs podman, network access for apt, and /dev/net/tun.
#   1. handover node: a lockdown that would cut SSH reverts by itself;
#   2. handover node: the lockdown succeeds (public 22 closed, tailnet 22 open) and a second run keeps it;
#   3. bright node: same role, opted in, keeps 443/tcp and 3478/udp public.
set -euo pipefail
REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
ID=aitn-ld$$
T=$(mktemp -d "/tmp/$ID.XXXXXX")
IMG=localhost/$ID:ubuntu
HS=docker.io/headscale/headscale:0.29.9
cleanup() {
  podman rm -f "$ID-hs" "$ID-ctl" "$ID-node" "$ID-bright" >/dev/null 2>&1 || true
  podman network rm "$ID" >/dev/null 2>&1 || true
  podman rmi "$IMG" >/dev/null 2>&1 || true
  rm -rf -- "$T"
}
trap cleanup EXIT
fail() { echo "FAIL: $*" >&2; exit 1; }

cat >"$T/Containerfile" <<'CF'
FROM docker.io/library/ubuntu:26.04
ENV DEBIAN_FRONTEND=noninteractive
RUN apt-get update && apt-get install -y --no-install-recommends systemd systemd-sysv dbus openssh-server \
  openssh-client sudo python3 python3-apt python3-debian ca-certificates curl gpg nftables iproute2 ansible-core
RUN systemctl enable ssh
STOPSIGNAL SIGRTMIN+3
CMD ["/sbin/init"]
CF
podman build -q -t "$IMG" -f "$T/Containerfile" "$T" >/dev/null
podman network create "$ID" >/dev/null

mkdir -p "$T/hs"
cp "$REPO/nodes/bright/headscale/acl.hujson" "$T/hs/acl.hujson"
cat >"$T/hs/config.yaml" <<CF
server_url: http://$ID-hs:8080
listen_addr: 0.0.0.0:8080
noise: {private_key_path: /var/lib/headscale/noise.key}
prefixes: {v4: 100.64.0.0/10, v6: "fd7a:115c:a1e0::/48"}
derp: {urls: ["https://controlplane.tailscale.com/derpmap/default"]}
database: {type: sqlite, sqlite: {path: /var/lib/headscale/db.sqlite}}
dns: {magic_dns: false, override_local_dns: false, base_domain: test.internal}
policy: {mode: file, path: /etc/headscale/acl.hujson}
unix_socket: /var/run/headscale/headscale.sock
CF
podman run -d --name "$ID-hs" --network "$ID" -v "$T/hs:/etc/headscale:ro" --tmpfs /var/lib/headscale \
  --tmpfs /var/run/headscale "$HS" serve >/dev/null
hs() { podman exec "$ID-hs" headscale "$@"; }
for _ in $(seq 30); do hs users list >/dev/null 2>&1 && break; sleep 1; done
hs users create aitown >/dev/null
key() { hs preauthkeys create --user 1 --tags "tag:$1" --expiration 1h | tail -1; }

for n in ctl node bright; do
  podman run -d --name "$ID-$n" --hostname "$n" --network "$ID" --privileged --systemd=always \
    --device /dev/net/tun "$IMG" >/dev/null
done
in_ctl() { podman exec -i "$ID-ctl" "$@"; }
for n in ctl node bright; do
  for _ in $(seq 60); do podman exec "$ID-$n" systemctl is-active --quiet ssh && break; sleep 1; done
done

# Controller = the operator's workstation: SSH key, the repository, and a tag:workstation tailnet client. The host keys are
# only in a private file named by the inventory, so the lockdown probe must use the inventory's SSH options.
HOSTS_ARG="-o UserKnownHostsFile=/root/inventory_hosts"
in_ctl sh -c 'ssh-keygen -q -t ed25519 -N "" -f /root/.ssh/id_ed25519'
pub=$(in_ctl cat /root/.ssh/id_ed25519.pub)
for n in node bright; do
  podman exec "$ID-$n" sh -c "mkdir -p /root/.ssh && echo '$pub' >/root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys"
  for _ in $(seq 30); do
    in_ctl sh -c "ssh-keyscan -t ed25519 $ID-$n 2>/dev/null | grep . >>/root/inventory_hosts" && break
    sleep 1
  done
done
tar -C "$REPO" -cf - ansible nodes | in_ctl sh -c 'mkdir -p /repo && tar -C /repo -xf -'

cat >"$T/inv.yml" <<CF
all:
  children:
    handover:
      hosts:
        node:
          ansible_host: $ID-node
          ansible_user: root
          ansible_ssh_common_args: "$HOSTS_ARG"
          headscale_url: http://$ID-hs:8080
CF
# headscale_allow_empty: this test only converges the host and locks it down; there is no state to restore.
printf 'bright:\n  hosts:\n    bright:\n      ansible_host: %s-bright\n      ansible_user: root\n      ansible_ssh_common_args: "%s"\n      headscale_url: http://%s-hs:8080\n      headscale_allow_empty: true\n' \
  "$ID" "$HOSTS_ARG" "$ID" >"$T/bright.yml"
in_ctl sh -c 'cat >/repo/inv.yml' <"$T/inv.yml"
in_ctl sh -c 'cat >/repo/bright-inv.yml' <"$T/bright.yml"

play() { # playbook inventory extra-args...
  local pb=$1 inv=$2
  shift 2
  in_ctl sh -c "cd /repo/$(dirname "$pb") && ansible-playbook -i /repo/$inv $(basename "$pb") $*" >"$T/play.log" 2>&1
}
HANDOVER=nodes/handover/ansible/playbook.yml
rules() { podman exec "$ID-$1" nft list table inet aitown_filter; }
ssh_to() { # user@host
  in_ctl ssh -o BatchMode=yes -o ConnectTimeout=6 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "$1" true 2>/dev/null
}

# Bootstrap: hardening, firewall, Tailscale install and join. Then the workstation joins too.
play "$HANDOVER" inv.yml --skip-tags docker,platform,lockdown -e "tailscale_authkey=$(key handover)" ||
  { tail -40 "$T/play.log"; fail "bootstrap play"; }
in_ctl sh -c 'mkdir -p /etc/apt/keyrings'
podman exec "$ID-node" sh -c 'cat /usr/share/keyrings/tailscale-archive-keyring.gpg' |
  in_ctl sh -c 'cat >/usr/share/keyrings/tailscale-archive-keyring.gpg'
podman exec "$ID-node" sh -c 'cat /etc/apt/sources.list.d/tailscale.sources' |
  in_ctl sh -c 'cat >/etc/apt/sources.list.d/tailscale.sources'
in_ctl sh -c 'apt-get update -qq && apt-get install -y -qq tailscale >/dev/null && systemctl start tailscaled'
key workstation | in_ctl tailscale up --login-server="http://$ID-hs:8080" --auth-key=file:/dev/stdin --accept-dns=false
TS=$(podman exec "$ID-node" tailscale ip -4)
ssh_to "ops@$ID-node" || fail "public SSH should be open before the lockdown"
ssh_to "root@$ID-node" && fail "root login should be disabled by the base role"
echo "ok 1 - base, nftables and tailscale roles applied to a fresh Ubuntu 26.04; public SSH still open"

# Root login is now disabled: every later run connects as the admin user.
ADMIN=(-e ansible_user=ops)

# A ruleset that would cut the tailnet path: the second proof fails and the timer restores the previous one.
if play "$HANDOVER" inv.yml --tags join,lockdown "${ADMIN[@]}" -e "'{\"tailnet_tcp_ports\":[443]}'"; then
  fail "the broken lockdown reported success"
fi
grep -q "Prove SSH still works over the tailnet with the new rules" "$T/play.log" || { tail -30 "$T/play.log"; fail "failed elsewhere"; }
ssh_to "ops@$TS" && fail "tailnet SSH should be cut right now"
echo "ok 2 - lockdown that would cut SSH failed its second proof; public SSH now closed, waiting for the revert"
for _ in $(seq 50); do ssh_to "ops@$ID-node" && break; sleep 5; done
ssh_to "ops@$ID-node" || fail "public SSH not restored by the timer"
grep -q aitown-ssh-tailnet <<<"$(rules node)" && fail "locked rules still loaded"
podman exec "$ID-node" test ! -e /run/aitown-ssh-pending || fail "marker left behind"
echo "ok 3 - automatic revert restored access without anyone logged in"

# The real lockdown.
play "$HANDOVER" inv.yml --tags join,nftables "${ADMIN[@]}" || { tail -30 "$T/play.log"; fail "re-converge"; }
play "$HANDOVER" inv.yml --tags join,lockdown "${ADMIN[@]}" || { tail -30 "$T/play.log"; fail "lockdown"; }
ssh_to "ops@$ID-node" && fail "public SSH still open"
ssh_to "ops@$TS" || fail "tailnet SSH closed"
grep -q 'tcp dport 443 accept' <<<"$(rules node)" || fail "public 443 missing"
grep -q 'udp dport' <<<"$(rules node)" && fail "handover node must not open UDP"
podman exec "$ID-node" test ! -e /root/.ssh/authorized_keys || fail "root keys left"
echo "ok 4 - lockdown: public 22 closed, tailnet 22 open, only 443/tcp public"

sed -i "s/ansible_host: $ID-node/ansible_host: $TS/; s/ansible_user: root/ansible_user: ops/" "$T/inv.yml"
in_ctl sh -c 'cat >/repo/inv.yml' <"$T/inv.yml"
in_ctl sh -c "ssh-keyscan -t ed25519 $TS >>/root/inventory_hosts 2>/dev/null"
play "$HANDOVER" inv.yml --skip-tags docker,platform || { tail -30 "$T/play.log"; fail "second full run"; }
grep -E "^node +:" "$T/play.log"
ssh_to "ops@$ID-node" && fail "a later run reopened public SSH"
echo "ok 5 - a later run over the tailnet keeps the lockdown"

# Bright: join by hand, then the same role, opted in.
play nodes/bright/ansible/playbook.yml bright-inv.yml --tags base,nftables,tailscale || { tail -30 "$T/play.log"; fail "bright bootstrap"; }
key bright | podman exec -i "$ID-bright" tailscale up --login-server="http://$ID-hs:8080" --auth-key=file:/dev/stdin --accept-dns=false
HTS=$(podman exec "$ID-bright" tailscale ip -4)
ssh_to "ops@$ID-bright" || fail "bright public SSH should be open"
play nodes/bright/ansible/playbook.yml bright-inv.yml --tags lockdown -e ansible_user=ops ||
  { tail -30 "$T/play.log"; fail "bright lockdown"; }
ssh_to "ops@$ID-bright" && fail "bright public SSH still open"
ssh_to "ops@$HTS" || fail "bright tailnet SSH closed"
for want in 'tcp dport 443 accept' 'udp dport 3478 accept' 'tcp dport { 22, 443, 8428 } accept'; do
  grep -qF "$want" <<<"$(rules bright)" || fail "bright rule missing: $want"
done
echo "ok 6 - bright lockdown: public 22 closed; 443/tcp and 3478/udp public; ingest tailnet only"
echo PASS
