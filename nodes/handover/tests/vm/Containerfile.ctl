# Operator workstation of the VM rehearsal: ansible, ssh, git server and a real Tailscale client.
FROM docker.io/library/ubuntu:26.04@sha256:a8417def3fc37c2d8cf513fe69ef871d415a45a27847779fae461c5047710edd
ARG TAILSCALE_VERSION
RUN export DEBIAN_FRONTEND=noninteractive && apt-get update && \
  apt-get install -y --no-install-recommends ansible-core openssh-client git ca-certificates curl jq nmap \
    iproute2 iptables netcat-openbsd python3 && \
  curl -fsSL https://pkgs.tailscale.com/stable/ubuntu/resolute.noarmor.gpg -o /usr/share/keyrings/tailscale.gpg && \
  echo 'deb [signed-by=/usr/share/keyrings/tailscale.gpg] https://pkgs.tailscale.com/stable/ubuntu resolute main' \
    >/etc/apt/sources.list.d/tailscale.list && \
  apt-get update && apt-get install -y --no-install-recommends "tailscale=$TAILSCALE_VERSION"
