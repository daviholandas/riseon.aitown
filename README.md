# AI Town (`riseon.aitown`)

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go CLI](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)
[![Kubernetes](https://img.shields.io/badge/K3s-GitOps%20ArgoCD-326CE5.svg)](spoke/clusters/main/root-application.yaml)

**[English](README.md) | [Português (BR)](README.pt-BR.md)**

**AI Town** is an open-source, **GitSecOps-first Dual-VPS Hub & Spoke Autonomous Software Factory** and self-hosted platform. It separates AI agent orchestration from CI/CD pipelines and workload execution across two isolated virtual servers connected exclusively over a Zero-Trust Headscale/Tailscale mesh—with **zero open HTTP/HTTPS ports on the Spoke**, **Tailnet-only SSH post-bootstrap**, and **only `headscale.<domain>` unproxied in public DNS**.

> Every component in the **Hub** runs in hardened containers with **gVisor (`runsc`)** worker sandboxing (zero `docker.sock` inside agent containers). Every workload in the **Spoke** runs on **K3s + Argo CD + Forgejo + Woodpecker CI (Kubernetes backend)** with **GitSecOps security gates** (`gitleaks`, `trivy` SBOM/CVE scan, `--digestfile` promotion), **Envoy Gateway**, and **Cloudflare Tunnel (`cloudflared`) + DNS-01 TLS**.

---

## Architecture Overview

```mermaid
flowchart LR
  subgraph WS["Operator Workstation (Outside-In Control)"]
    CLI["aitown CLI & secrets stream (age private key stays local)"]
    TF["terraform/ & ansible/ playbooks"]
  end

  subgraph HUB["Hub VPS (2 vCPU / 8 GB / 100 GB) - Docker + gVisor"]
    HS["Headscale (:443 TLS-ALPN-01, :3478 UDP DERP)"]
    CADDY["Caddy (Tailnet TLS via Cloudflare DNS-01)"]
    KOMODO["Komodo (GitOps Container Manager)"]
    HERMES["Hermes Agent + Absorbed factory/ Governance"]
    BROKER["sandbox-broker (gVisor runsc Enforcer)"]
    SBX["Ephemeral Sandboxes (aitown-sandbox / docker-gvisor, max 3)"]
    HOLO["Lead-only Holographic Memory (Offline SQLite + FTS5 + HRR)"]
    HERMES -->|"/run/sandbox-broker/broker.sock"| BROKER
    BROKER --> SBX
    HERMES --> HOLO
  end

  subgraph SPOKE["Spoke VPS (4 vCPU / 16 GB / 200 GB) - K3s Cluster (Zero Public HTTP Ports)"]
    CFD["cloudflared (Outbound Tunnel to Cloudflare Edge)"]
    ENVOY_INT["Envoy internal-gateway (Tailnet HTTPS only)"]
    ENVOY_PUB["Envoy public-gateway (opt-in public-ingress via Tunnel)"]
    ARGO["Argo CD (App-of-Apps GitSecOps)"]
    FORGEJO["Forgejo (Git Forge + OCI Registry)"]
    WOODPECKER["Woodpecker CI (Pods, Buildah rootless + gitleaks/Trivy)"]
    CERT["cert-manager (Cloudflare DNS-01)"]
    APPS["Product Workloads (PSA restricted, default-deny NetPol)"]
    VM["VictoriaMetrics + Grafana + Renovate"]
    CFD -->|"Cluster-local :443"| ENVOY_PUB
  end

  CF_EDGE["Cloudflare Edge (Proxied &lt;app&gt;.&lt;domain&gt; CNAME + WAF/DDoS)"] <-->|"Outbound 7844/443"| CFD
  CLI -->|"SSH StrictHostKeyChecking=yes (Tailnet-only post-lockdown)"| HUB
  CLI -->|"SSH StrictHostKeyChecking=yes (Tailnet-only post-lockdown)"| SPOKE
  HERMES -->|"Forgejo/Woodpecker API & read-only kubectl over Tailnet"| SPOKE
  HS ---|"WireGuard Mesh + Zero-Trust ACL"| ENVOY_INT
```

---

## Core Design Principles

1. **Dual-VPS Hub & Spoke Separation:** AI control planes (`2 vCPU / 8 GB` Hub) never share host kernels, Docker sockets, or Kubernetes admin credentials with build pipelines or application runtimes (`4 vCPU / 16 GB` Spoke).
2. **Containerized Hub with gVisor (`runsc`) & Allowlisted Egress:** Hermes runs unprivileged with zero `/var/run/docker.sock` and zero external coding-agent CLIs. Ephemeral coding sandboxes (`engineer` / `reviewer`) spawn through `cmd/sandbox-broker` inside gVisor user-space kernels (`aitown-sandbox-net` `internal: true`), accessing only allowlisted package registries via `cmd/sandbox-egress-proxy` with anti-SSRF IP filtering. Hermes itself holds no LLM, Telegram or Woodpecker credential and has only `internal: true` networks: `cmd/credential-gateway` injects those credentials on fixed routes and a second egress-proxy instance allowlists the rest ([ADR-0010](docs/en/adr/ADR-0010-credential-gateway-hermes-egress.md)).
3. **On-Premises GitSecOps Forge & Serverless-Style K8s CI:** Forgejo provides private Git + OCI image hosting, while Woodpecker CI spawns native Kubernetes Pods in the `ci` (`PSA restricted`) namespace with `gitleaks`, `trivy` FS/image/CycloneDX SBOM gates, rootless Buildah (`--digestfile`), and zero privileged DinD.
4. **Zero-Port Spoke & Defense-in-Depth Ingress:**
   - Host `nftables` defaults to `policy drop` on both nodes (plus `DOCKER-USER` fail-closed rules on the Hub).
   - **Minimal public DNS:** By default only `headscale.<domain>` (`A`/`AAAA`, `proxied = false`) is published unproxied for WireGuard coordination (`:443/tcp` TLS-ALPN-01, `:3478/udp` DERP). Node hostnames (`hub.internal.*`, `spoke.internal.*`) and admin UIs resolve privately inside Headscale Split-DNS.
   - **Zero-port Spoke public apps (`tunnel` mode default):** Explicit 1st-level `<app>.<domain>` hostnames (convention: `app-<name>.<domain>`, covered by Cloudflare Free Universal SSL via `public_app_subdomains`) route through Cloudflare-proxied CNAMEs (`WAF/DDoS`) over an outbound `cloudflared` tunnel to Envoy `public-gateway`, keeping public `:443/tcp` and `:80/tcp` closed on the Spoke firewall (`direct` `443/tcp` mode remains opt-in). Only namespaces labeled `aitown.io/public-ingress: "allowed"` can attach routes.
   - **Post-bootstrap Tailnet-only SSH:** Run `./bin/aitown security lockdown-ssh` after Headscale enrollment to verify active `100.x` Tailscale IPs and close public port `22/tcp` on both nodes.
   - Internal control panels (Komodo, Hermes, Argo CD, Forgejo, Woodpecker, Grafana) are strictly reachable inside the Tailnet or via `aitown tunnel`.
5. **Absorbed Software Factory (`factory/`):** Multi-agent SDLC governance (Architect Lead, Engineer, Reviewer profiles, Kanban state machine, policy engine, meso-loop CI/review controller, Desktop/Telegram panels, and Tailnet-paired `hermes-mobile-app-connector` on `architect-lead`) ships directly inside `riseon.aitown` with a pluggable Forge adapter (`ForgejoClient` default, `GitHubClient` optional) and 100% Hub Docker+gVisor container worker sandboxing (`docker-gvisor`).
6. **Workstation-Only Secrets:** SOPS+age private keys never enter Git or either VPS. Secrets are decrypted locally in memory and streamed via `aitown configure secrets apply`.

---

## Repository Structure

| Path | Purpose |
|---|---|
| `cmd/aitown/` & `internal/` | Lean English Go CLI (`config`, `sshx`, `provider`, `secrets`, `security`, `provision`, `readiness`, `tunnel`, `repoharden`, `factorycli`, `agents`, `credentials`) + embedded skills (`skills/`) |
| `cmd/sandbox-broker/` & `cmd/sandbox-egress-proxy/` | Policy-enforced gVisor sandbox broker (`internal/sandboxbroker/`) and domain-allowlisted anti-SSRF egress proxy (`internal/egressproxy/`) |
| `cmd/credential-gateway/` | Credential-injecting reverse proxy for Hermes (`internal/credgateway/`): the only holder of LLM API keys, the Telegram token and the Woodpecker token |
| `terraform/` | Modular provisioning (`providers/hostinger/` + `dns/cloudflare/` DNS-only records) without remote state lock-in |
| `ansible/` | Role-based convergence (`base`, `nftables`, `tailscale`, `docker_gvisor`, `k3s`) with `hub.yml` & `spoke.yml` |
| `hub/` | Hardened Docker Compose control plane (`headscale`, `caddy`, `komodo` + `komodo-mongo`, `hermes` + `hermes-bootstrap`, `credential-gateway`, `hermes-egress-proxy`, `sandbox-broker`, `sandbox-egress-proxy`), Headscale ACLs, Caddyfile, Dockerfiles |
| `spoke/` | Spoke K3s policies (`namespaces.yaml` PSA, default-deny `network-policies.yaml`, `gateway-policy.yaml`, `rbac-hermes.yaml`) and Argo CD App-of-Apps (`platform/`, `forge/`, `products/_template/`) |
| `factory/` | Absorbed Software Factory (`config/`, `profiles/`, `plugin/` governance & `forge/` adapters, `sandbox/` Hub Docker+gVisor provider, `scripts/install_profiles.py`, pytest suite) |
| `templates/pipelines/` | Woodpecker CI templates (`go-cli`, `node-app`, `python-app`, `container-delivery`) and optional GitHub Actions CI template |
| `security/` | Pin lockfiles (`artifacts.lock.yaml`, `images.lock.yaml`) validated by `aitown security audit --static` |
| `docs/en/` & `docs/pt-BR/` | Complete 1:1 bilingual documentation, runbooks, and Architecture Decision Records (ADRs) |

---

## Quickstart

```bash
# 1. Build the CLI, broker, and egress proxy and inspect capabilities
make cli-build broker-build egress-proxy-build
./bin/aitown skills capabilities --json

# 2. Initialize ~/.config/aitown/config.yaml and run preflight + static security gate
export HOSTINGER_API_TOKEN=...   # optional, this shell only: aitown never stores a provider token
./bin/aitown configure                     # guided TUI: domain, VPS discovery, keys, DNS, Hub, tailnet, Spoke
# no terminal / CI: ./bin/aitown configure config set --derive domain=<domain> hub.host=<hub-ip> spoke.host=<spoke-ip>
./bin/aitown preflight
./bin/aitown security audit --static --json

# 3. Provision infrastructure & Cloudflare DNS (optional Hostinger module or any Ubuntu 26.04 LTS VPS)
cd terraform && terraform init -backend=false && terraform plan

# 4. Trust verified out-of-band SSH host keys and bootstrap admin user (initial public IPs or hostnames)
./bin/aitown configure host-key trust --host <hub-ip-or-host> --fingerprint SHA256:...
./bin/aitown configure host-key trust --host <spoke-ip-or-host> --fingerprint SHA256:...
./bin/aitown provision init --target hub
./bin/aitown provision init --target spoke
./bin/aitown provision sync --target all   # git archive of HEAD to /opt/aitown; then run bootstrap/install-vps-tools.sh there

# 5. Stream the Hub secrets (hub-core carries the Hub image digests) and converge the Hub (first run: Headscale only)
./bin/aitown configure secrets apply --target hub
./bin/aitown provision --target hub --dry-run
./bin/aitown provision --target hub --approve-plan <hash>

# 6. Join the tailnet, set HUB_TAILNET_IP/SPOKE_TAILNET_IP in hub-core, finish the Hub, then converge the Spoke
./bin/aitown configure tailnet join --target hub    # then --target spoke and --target workstation
./bin/aitown configure secrets apply --target hub && ./bin/aitown provision --target hub --approve-plan <hash>
./bin/aitown provision --target spoke --approve-plan <hash> --gitops-repo <private-overlay-url>

# 7. Stream the Spoke secrets, lock down SSH to Tailnet-only, and verify
./bin/aitown configure secrets apply --target spoke
./bin/aitown security lockdown-ssh --target all
./bin/aitown smoke
./bin/aitown tunnel
```

---

## Documentation Index

- **English:** [Architecture](docs/en/architecture.md) · [Security Model](docs/en/security-model.md) · [Quickstart](docs/en/quickstart.md) · [Hub Stack](docs/en/hub-stack.md) · [Spoke Cluster](docs/en/spoke-cluster.md) · [Software Factory](docs/en/software-factory.md) · [Exposing Products](docs/en/exposing-products.md) · [CLI Reference](docs/en/cli-reference.md) · [ADRs](docs/en/adr/README.md) · [Runbooks](docs/en/runbooks/bootstrap.md)
- **Português (Brasil):** [Arquitetura](docs/pt-BR/architecture.md) · [Modelo de Segurança](docs/pt-BR/security-model.md) · [Início Rápido](docs/pt-BR/quickstart.md) · [Stack do Hub](docs/pt-BR/hub-stack.md) · [Cluster Spoke](docs/pt-BR/spoke-cluster.md) · [Fábrica de Software](docs/pt-BR/software-factory.md) · [Exposição de Produtos](docs/pt-BR/exposing-products.md) · [Referência do CLI](docs/pt-BR/cli-reference.md) · [ADRs](docs/pt-BR/adr/README.md) · [Runbooks](docs/pt-BR/runbooks/bootstrap.md)

---

## Community & Security

- Contributions welcome — read [CONTRIBUTING.md](CONTRIBUTING.md) and [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
- Vulnerability reports follow [SECURITY.md](SECURITY.md).
- Licensed under the [Apache License 2.0](LICENSE).
