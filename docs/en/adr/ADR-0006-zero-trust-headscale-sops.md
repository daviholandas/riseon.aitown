[English](ADR-0006-zero-trust-headscale-sops.md) | [Português](../../pt-BR/adr/ADR-0006-zero-trust-headscale-sops.md)

# ADR-0006: Zero-Trust Private Mesh via Headscale & Workstation-Only SOPS/age

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** Inter-node networking, SSH identity, and secret management

## Context

Connecting two VPS nodes and an operator workstation over the public internet introduces risks: exposed control-plane APIs, brute-forced SSH ports, MITM on initial SSH key verification (TOFU), and centralized secret sprawl if long-lived decryption keys or Vault clusters sit inside the VPS infrastructure.

## Decision

1. **Private Tailnet via Self-Hosted Headscale & Minimal Public DNS:** Headscale runs on the Hub (`443/tcp` TLS-ALPN-01 + `3478/udp` DERP) with explicit ACL policies (`sec-headscale-acl`) and Split-DNS for `hub.internal.*`, `spoke.internal.*`, and all admin UIs (`9119`, `9120`, `8888`, `8080`, `3000`, `8000`, `3001`). By default (`expose_node_dns_records = false`), `headscale.<domain>` is the ONLY unproxied public infrastructure record.
2. **Host-Level Fail-Closed `nftables`, `DOCKER-USER` & Tailnet-Only SSH Lockdown:** Public firewall chains default to `drop`; Docker's `DOCKER-USER` chain blocks bypassed container ports (`sec-nftables-drop`); and `aitown security lockdown-ssh` disables public `22/tcp` post-bootstrap after verifying an active `100.x` `tailscale0` IP (`sec-ssh-tailnet-lockdown`).
3. **Strict SSH Pinning (`StrictHostKeyChecking=yes`):** `aitown` requires explicit out-of-band host key verification via `aitown configure host-key trust --host ... --fingerprint SHA256:...` (`internal/sshx`)—no automatic TOFU acceptance.
4. **Workstation-Only SOPS + `age`:** Encrypted `*.sops.yaml` secrets never decrypt in Git or in-cluster. The operator workstation decrypts locally and streams secrets over pinned SSH (`aitown configure secrets apply`). Supply-chain assets are digest-pinned in `security/artifacts.lock.yaml` and `security/images.lock.yaml`.

## Consequences

- **Minimal public footprint:** Attackers scanning public IPs see no open admin ports, no port `80`, no Kubernetes API (`6443`), and no unauthenticated registries.
- **No static VPS master keys:** Compromising a disk snapshot of the Spoke or Hub does not expose the workstation's `age` private key (`keys.txt`), limiting exposure strictly to runtime container/pod secrets already resident on that specific host.
