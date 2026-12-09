# Changelog

All notable changes to **AI Town** (`riseon.aitown`) are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Changed & Fixed (Pre-Release VPS Readiness)
- **Headscale / Caddy Port Isolation:** Bound Headscale to `${HUB_PUBLIC_IP}:443` / `:3478` (`hub/.env.example`, `hub/compose.yaml`), freeing `${HUB_TAILNET_IP}:443` for Caddy internal TLS, and ignored generated `hub/headscale/config.yaml` in `.gitignore`.
- **Hermes Entrypoint & `/toolchains` Permissions:** Added `hub/images/hermes/entrypoint.sh` (`aitown-hermes-entrypoint`) to reconcile Factory profiles/plugins into `HERMES_HOME` on startup, wired optional `./hermes/.env`, and guarded root-only `chown` in `aitown-toolchains-sync`.
- **Dual-Stack Bootstrap & Unified Admin (`ops`):** Unified Ansible, Terraform, and `aitown host init` around `ops` with optional `admin_uid`, added IPv6 SSH bootstrap rate-limiting to `nftables.conf.j2`, added checksum-verified Argo CD bootstrap to `ansible/roles/k3s/tasks/main.yml`, and added `ansible-core`, `python3-debian`, and `/usr/local/bin/aitown` build to `bootstrap/install-vps-tools.sh`.
- **Public-Repo GitOps & SOPS Hub Env Conversion:** Normalized `PlanSetup` hashes across workstation/VPS paths, added `aitown gitops render` and `aitown gitops render-headscale`, and converted YAML `stringData`/`data` SOPS payloads to sorted `KEY=VALUE` streams for `hub-env` targets (added `secrets/examples/hub-core.example.yaml`).

## [1.0.0] - 2026-12-08

### Added
- **Hub & Spoke Dual-VPS Architecture:**
  - **Hub (2 vCPU / 8 GB / 100 GB):** All-containerized control plane running Headscale (TLS-ALPN-01 + embedded DERP + Zero-Trust ACLs), Caddy (Tailnet-only TLS via Cloudflare DNS-01), Komodo Core & Periphery, Hermes Agent (with lightweight offline Holographic SQLite+FTS5+HRR memory), `sandbox-broker` (up to 3 concurrent gVisor `runsc` workers without exposing `docker.sock` to agents), and `sandbox-egress-proxy`.
  - **Spoke (4 vCPU / 16 GB / 200 GB):** Hardened K3s cluster managed by Argo CD (App-of-Apps), featuring Forgejo (Git + OCI Container Registry), Woodpecker CI (Kubernetes-native ephemeral Pod backend, zero DinD), Envoy Gateway (`public-gateway` opt-in vs `internal-gateway` Tailnet-only), `cert-manager` (Cloudflare DNS-01), VictoriaMetrics + Grafana, and Renovate.
- **Absorbed Software Factory Governance (`factory/`):**
  - Unified agent governance, 3 specialized profiles (`architect-lead`, `engineer`, `reviewer`), Control Panel, risk classification engine, pluggable Forge Adapter (`forgejo` default + `github` optional), and Hub `docker-gvisor` container sandboxing.
- **Modular Terraform & Minimal Ansible:**
  - VPS-agnostic Ubuntu core with optional Hostinger dual-VPS + edge firewall module and optional Cloudflare DNS module.
  - Split `ansible/hub.yml` and `ansible/spoke.yml` playbooks with dual-stack `nftables` and fail-closed `DOCKER-USER` chain.
- **Go CLI (`aitown` v1.0, Schema v3):**
  - Multi-node Hub & Spoke provisioning (`aitown setup --role hub|spoke`, `aitown provision`), target-aware SOPS+age secrets streaming, 26-check static & runtime security audit, Forgejo/GitHub repository hardening, and integrated `aitown factory` commands.
- **Full Bilingual Documentation:**
  - Open-source English primary documentation (`README.md`, `docs/en/`) and complete 1:1 Portuguese mirror (`README.pt-BR.md`, `docs/pt-BR/`).
