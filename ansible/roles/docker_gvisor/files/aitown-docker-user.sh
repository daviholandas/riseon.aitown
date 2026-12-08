#!/usr/bin/env bash
# Enforce fail-closed DOCKER-USER ingress rules so published container ports
# cannot bypass host nftables on public interfaces.
set -euo pipefail

if ! command -v iptables >/dev/null 2>&1; then
  exit 0
fi

# Ensure DOCKER-USER chain exists (Docker creates it on startup).
iptables -N DOCKER-USER 2>/dev/null || true
iptables -F DOCKER-USER

# Allow established/related return traffic
iptables -A DOCKER-USER -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN

# Allow loopback, Docker bridges, and private Tailscale interface
iptables -A DOCKER-USER -i lo -j RETURN
iptables -A DOCKER-USER -i docker0 -j RETURN
iptables -A DOCKER-USER -i br-+ -j RETURN
iptables -A DOCKER-USER -i tailscale0 -j RETURN

# Allow ONLY Headscale public ports (443/tcp, 3478/udp) from external interfaces
iptables -A DOCKER-USER -p tcp --dport 443 -j RETURN
iptables -A DOCKER-USER -p udp --dport 3478 -j RETURN

# Drop all other unsolicited external ingress into published container ports
iptables -A DOCKER-USER -j DROP
