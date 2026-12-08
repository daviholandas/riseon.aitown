# Security Policy

## Security Architecture & Threat Model

AI Town is designed around defense-in-depth and zero-trust boundaries across a Hub & Spoke dual-VPS architecture:

- **No Public Control Planes:** Management dashboards (Komodo, Hermes, Forgejo, Woodpecker, Argo CD, Grafana, Hindsight) are never exposed on the public Internet. They are accessible only via the encrypted WireGuard mesh (Headscale) or authenticated SSH tunnels.
- **No Raw Docker Socket for AI Agents:** The Hermes agent container never mounts `/var/run/docker.sock`. All ephemeral coding sandboxes are created through `sandbox-broker`, which deterministically enforces gVisor (`runsc`), pinned allowlisted images, dropped capabilities (`ALL`), `no-new-privileges`, read-only root filesystems, PID/CPU/memory limits, and network isolation.
- **Docker + nftables Fail-Closed:** Host `nftables` drop policies are reinforced with a `DOCKER-USER` chain on the Hub so published ports cannot bypass host firewalling.
- **Opt-In Product Ingress Only:** Public exposure on the Spoke is isolated to Envoy `public-gateway` (`:443`), which accepts `HTTPRoute`s exclusively from namespaces labeled `aitown.io/public-ingress=allowed` with TLS 1.3 and rate limiting. Port 80 is permanently closed on both hosts.
- **Local-First Secrets (SOPS + age):** Private decryption keys live strictly on the operator workstation and are never stored in Git, on the Hub, or in the Spoke K3s cluster.

## Supported Versions

| Version | Supported |
| --- | --- |
| `1.x` (`main`) | Yes |

## Reporting a Vulnerability

**Please do not open public GitHub issues for security vulnerabilities.**

To report a security issue privately:
1. Use GitHub's **Private Vulnerability Reporting** ("Security" tab → "Report a vulnerability") on the repository, or
2. Contact the maintainers directly via the contact email listed on the repository owner's GitHub profile with `[SECURITY] riseon.aitown` in the subject line.

Please include:
- A clear description of the vulnerability and affected component (`hub/`, `spoke/`, `factory/`, `ansible/`, or Go CLI)
- Reproduction steps or proof of concept
- Potential security impact

We aim to acknowledge reports within 48 hours and provide an initial remediation assessment within 5 business days.
