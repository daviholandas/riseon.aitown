# Architecture (`docs/en/architecture.md`)

> **[English](architecture.md) | [Português (BR)](../pt-BR/architecture.md)**

AI Town implements an outside-in **GitSecOps** Dual-VPS **Hub & Spoke Autonomous Software Factory**, separating AI agent orchestration from CI/CD pipelines and product workloads across two isolated nodes.

## Dual-VPS Topology (Hub & Spoke)

```mermaid
flowchart TB
  WS["Workstation (aitown CLI + Terraform + age key)"] -->|SSH StrictHostKeyChecking=yes| HUB["Hub VPS (2 vCPU / 8 GB / 100 GB)"]
  WS -->|SSH StrictHostKeyChecking=yes| SPOKE["Spoke VPS (4 vCPU / 16 GB / 200 GB)"]
  HUB <-->|"Headscale/Tailscale WireGuard Mesh (ACL-enforced)"| SPOKE
```

## Node Responsibilities

### 1. Hub VPS (`2 vCPU / 8 GB / 100 GB`)

Every workload on the Hub runs containerized inside Docker Engine with **gVisor (`runsc`)** isolation for agent execution:
- **`headscale`**: Tailnet coordination plane exposing `:443/tcp` (ACME TLS-ALPN-01) and `:3478/udp` (DERP relay), plus private Split-DNS (`hub.internal.*`, `spoke.internal.*`, and all admin UIs).
- **`caddy`**: Tailnet-only HTTPS reverse proxy using Cloudflare DNS-01 certificates (`hermes.*`, `komodo.*`).
- **`komodo-core` + `komodo-periphery`**: Declarative container fleet manager accessible only over Tailnet.
- **`sandbox-broker` (`cmd/sandbox-broker`)**: Policy-enforced Go daemon on Unix socket `broker-sock` running up to **3 concurrent gVisor workers** — only component besides Komodo referencing `/var/run/docker.sock`.
- **`hermes` + `factory/` + `holographic`**: AI agent orchestrator running the Architect Lead, Telegram/Desktop Control Tower, Kanban engine, worker dispatcher without Docker socket privileges, and the Lead-only offline **Holographic** SQLite+FTS5+HRR memory (~20 MB footprint; zero Postgres or extra containers; workers have no long-term memory, [ADR-0009](adr/ADR-0009-lead-only-memory.md)).
- **Factory Housekeeper (opt-in, [ADR-0013](adr/ADR-0013-factory-housekeeper.md))**: with `COMPOSE_PROFILES=housekeeper`, `housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy` and `housekeeper-scheduler` run on the internal networks `housekeeper-net` and `housekeeper-ops-net`, and the `sandbox-broker` housekeeper profile creates one ephemeral gVisor runner container per factory defect. It works `DF — …` defect cards through the defect API and a pull request; it never merges, deploys or holds a provider key. See the [Housekeeper runbook](runbooks/housekeeper.md).

### 2. Spoke VPS (`4 vCPU / 16 GB / 200 GB`)

- **K3s Single-Node Cluster**: Traefik disabled, secrets encryption enabled, AppArmor + Pod Security Admission enforced (`restricted` on `ci`, `renovate`, `products`; `baseline` on `argocd`, `forge`, `monitoring`, `gateway-system`, `cert-manager`).
- **Argo CD**: Reconciles `spoke/clusters/main/root-application.yaml` (App-of-Apps pattern).
- **Forgejo + Woodpecker CI (GitSecOps)**: On-premises Git forge + OCI container registry (`forge`), paired with serverless-style Kubernetes Pod pipelines in `ci` (`WOODPECKER_BACKEND=kubernetes`, non-root, zero DinD) enforcing `gitleaks`, `trivy` FS/image/CycloneDX SBOM gates, and `--digestfile` immutable OCI pushes.
- **Envoy Gateway + `cloudflared` + cert-manager**: `internal-gateway` serves `*.internal.<domain>` inside the Tailnet; `public-gateway` serves opt-in 1st-level `<app>.<domain>` (`app-<name>.<domain>`) routes only for namespaces carrying `aitown.io/public-ingress: "allowed"`, fronted by a Cloudflare-proxied Tunnel (`cloudflared`) compatible with Cloudflare Free Universal SSL so the Spoke opens **zero public HTTP/HTTPS ports**.
- **Tailnet-Only SSH Lockdown**: Post-bootstrap, `./bin/aitown security lockdown-ssh` removes public port `22/tcp` once `tailscale0` (`100.x`) connectivity is verified.
- **Observability & Maintenance**: VictoriaMetrics, Grafana (internal only), and Renovate.

## 3. Data Flow Across Layers

1. Operator edits infrastructure or product specifications and pushes over Git/SSH.
2. Argo CD syncs Spoke Kubernetes state; Komodo reconciles Hub Compose definitions.
3. Hermes Control Tower schedules coding slices -> workers run exclusively in isolated Hub Docker+gVisor (`runsc`) containers (`aitown-sandbox` / `aitown-docker-gvisor`).
4. Forgejo receives commits and webhooks trigger Woodpecker CI in ephemeral rootless Pods; signed images push to Forgejo OCI registry for Argo CD rollout.


## Next Steps

- [Security Model](security-model.md)
- [Quickstart](quickstart.md)
- [CLI Reference](cli-reference.md)
