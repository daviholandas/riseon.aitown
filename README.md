# AI Town (`riseon.aitown`)

[![License](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go CLI](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)
[![Kubernetes](https://img.shields.io/badge/K3s-GitOps%20ArgoCD-326CE5.svg)](spoke/clusters/main/root-application.yaml)

**[English](README.md) | [Português (BR)](README.pt-BR.md)**

**AI Town** is an open-source, security-first **Dual-VPS Hub & Spoke Autonomous Software Factory** and self-hosted GitOps platform. It separates AI agent orchestration from workload execution and CI/CD across two isolated virtual servers connected exclusively over a Zero-Trust Headscale/Tailscale mesh.

> Every component in the **Hub** runs in hardened containers with **gVisor (`runsc`)** worker sandboxing (zero `docker.sock` inside agent containers). Every workload in the **Spoke** runs on **K3s + Argo CD + Forgejo + Woodpecker CI (Kubernetes backend)** behind **Envoy Gateway** and **Cloudflare DNS-01 TLS**.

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
    SBX["Ephemeral Sandboxes (aitown-docker-gvisor)"]
    HINDSIGHT["Hindsight Memory + pgvector"]
    HERMES -->|"/run/sandbox-broker/broker.sock"| BROKER
    BROKER --> SBX
  end

  subgraph SPOKE["Spoke VPS (4 vCPU / 16 GB / 200 GB) - K3s Cluster"]
    ENVOY_INT["Envoy internal-gateway (Tailnet HTTPS only)"]
    ENVOY_PUB["Envoy public-gateway (:443 opt-in public-ingress)"]
    ARGO["Argo CD (App-of-Apps GitOps)"]
    FORGEJO["Forgejo (Git Forge + OCI Registry)"]
    WOODPECKER["Woodpecker CI (Kubernetes Pods, rootless Buildah)"]
    CERT["cert-manager (Cloudflare DNS-01)"]
    APPS["Product Workloads (PSA restricted, default-deny NetPol)"]
    VM["VictoriaMetrics + Grafana + Renovate"]
  end

  CLI -->|"SSH StrictHostKeyChecking=yes"| HUB
  CLI -->|"SSH StrictHostKeyChecking=yes"| SPOKE
  HERMES -->|"Forgejo/Woodpecker API & read-only kubectl over Tailnet"| SPOKE
  HS ---|"WireGuard Mesh + Zero-Trust ACL"| ENVOY_INT
```

---

## Core Design Principles

1. **Dual-VPS Hub & Spoke Separation:** AI control planes (`2 vCPU / 8 GB` Hub) never share host kernels, Docker sockets, or Kubernetes admin credentials with build pipelines or application runtimes (`4 vCPU / 16 GB` Spoke).
2. **Containerized Hub with gVisor (`runsc`):** Hermes runs unprivileged without `/var/run/docker.sock`. Ephemeral coding sandboxes (`engineer` / `reviewer`) spawn through Go `cmd/sandbox-broker` inside gVisor user-space kernels with `CapDrop: ALL`, `no-new-privileges`, `pidsLimit`, memory/CPU bounds, and TTL auto-reap.
3. **On-Premises Forge & Serverless-Style K8s CI:** Forgejo provides private Git + OCI image hosting, while Woodpecker CI spawns native Kubernetes Pods in the `ci` (`PSA restricted`) namespace with rootless Buildah and zero privileged DinD.
4. **Defense-in-Depth Ingress & TLS:**
   - Host `nftables` defaults to `policy drop` on both nodes (plus `DOCKER-USER` fail-closed rules on the Hub).
   - **Public surface:** Hub exposes only `:443/tcp` (Headscale TLS-ALPN-01) and `:3478/udp` (DERP); Spoke exposes `:22/tcp` and opt-in `:443/tcp` (`public-gateway`) only for namespaces explicitly labeled `aitown.io/public-ingress: "allowed"`. Port `80` stays permanently closed via **Cloudflare DNS-01**.
   - Internal control panels (Komodo, Hermes, Hindsight, Argo CD, Forgejo, Woodpecker, Grafana) are strictly reachable inside the Tailnet or via `aitown tunnel`.
5. **Absorbed Software Factory (`factory/`):** Multi-agent SDLC governance (Architect Lead, Engineer, Reviewer profiles, Kanban state machine, policy engine, meso-loop CI/review controller, Desktop/Telegram panels) ships directly inside `riseon.aitown` with a pluggable Forge adapter (`ForgejoClient` default, `GitHubClient` optional) and risk-based sandbox routing (`routine`/`feature` -> `docker-gvisor`; `sensitive`/`infra` -> `k8s`).
6. **Workstation-Only Secrets:** SOPS+age private keys never enter Git or either VPS. Secrets are decrypted locally in memory and streamed via `aitown secrets apply`.

---

## Repository Structure

| Path | Purpose |
|---|---|
| `cmd/aitown/` & `internal/` | Lean English Go CLI (`config`, `sshx`, `provider`, `secrets`, `security`, `provision`, `readiness`, `tunnel`, `repoharden`, `factorycli`, `agents`, `credentials`) + embedded skills (`skills/`) |
| `cmd/sandbox-broker/` & `internal/sandboxbroker/` | Policy-enforced Go broker bridging Hermes to gVisor (`runsc`) containers over Unix socket |
| `terraform/` | Modular provisioning (`providers/hostinger/` + `dns/cloudflare/` DNS-only records) without remote state lock-in |
| `ansible/` | Role-based convergence (`base`, `nftables`, `tailscale`, `docker_gvisor`, `k3s`) with `hub.yml` & `spoke.yml` |
| `hub/` | Hardened Docker Compose control plane (`headscale`, `caddy`, `komodo`, `hindsight`, `pgvector`, `hermes`, `sandbox-broker`), Headscale ACLs, Caddyfile, Dockerfiles |
| `spoke/` | Spoke K3s policies (`namespaces.yaml` PSA, default-deny `network-policies.yaml`, `gateway-policy.yaml`, `rbac-hermes.yaml`) and Argo CD App-of-Apps (`platform/`, `forge/`, `products/_template/`) |
| `factory/` | Absorbed Software Factory (`config/`, `profiles/`, `plugin/` governance & `forge/` adapters, `sandbox/` gVisor+K8s provider, `scripts/install_profiles.py`, 490 unit tests) |
| `templates/pipelines/` | Woodpecker CI templates (`go-cli`, `node-app`, `python-app`, `container-delivery`) and optional GitHub Actions CI template |
| `security/` | Pin lockfiles (`artifacts.lock.yaml`, `images.lock.yaml`) validated by `aitown security audit --static` |
| `docs/en/` & `docs/pt-BR/` | Complete 1:1 bilingual documentation, runbooks, and Architecture Decision Records (ADRs) |

---

## Quickstart

```bash
# 1. Build the CLI and inspect capabilities
make cli-build broker-build
./bin/aitown capabilities --json

# 2. Initialize ~/.config/aitown/config.yaml and run preflight + static security gate
./bin/aitown init
./bin/aitown preflight
./bin/aitown security audit --static --json

# 3. Provision infrastructure & Cloudflare DNS (optional Hostinger module or any Ubuntu 24.04 VPS)
cd terraform && terraform init -backend=false && terraform plan

# 4. Trust verified out-of-band SSH host keys and bootstrap admin user
./bin/aitown host-key trust --host hub.example.com --fingerprint SHA256:...
./bin/aitown host-key trust --host spoke.example.com --fingerprint SHA256:...
./bin/aitown host init --target hub
./bin/aitown host init --target spoke

# 5. Review SHA-256 execution plan and converge Hub before Spoke
./bin/aitown provision --dry-run
./bin/aitown provision --target all --approve-plan <hash>

# 6. Stream workstation SOPS+age secrets & run end-to-end verification
./bin/aitown secrets apply --target all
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
