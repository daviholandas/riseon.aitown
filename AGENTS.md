# AGENTS.md — Repository Guidelines for `riseon.aitown`

## Overview

`riseon.aitown` is an outside-in, dual-VPS **Hub & Spoke** infrastructure and autonomous Software Factory platform:
- **Workstation** runs `aitown` CLI, Terraform (`terraform/`), SOPS+age encryption (`~/.config/sops/age/keys.txt` never leaves the workstation), and Ansible/SSH orchestration.
- **Hub VPS (`2 vCPU / 8 GB`)** runs 100% containerized under Docker + gVisor (`runsc`): Headscale (`:443` TLS-ALPN-01, `:3478/udp` DERP), Caddy (Tailnet TLS via Cloudflare DNS-01), Komodo, Hermes Agent (with offline SQLite **Holographic** memory for the Architect Lead only; workers have none, ADR-0009), `cmd/sandbox-broker` (up to 3 concurrent gVisor workers), `cmd/sandbox-egress-proxy`, and `cmd/credential-gateway` (sole holder of LLM/Telegram/Woodpecker/Firecrawl credentials; Hermes has placeholders and only `internal: true` networks, ADR-0010; Firecrawl web reads limited to search results and trusted docs hosts, ADR-0011). Alongside the Compose stack, the lean Hub-hosted **Housekeeper** runs 24/7 as an isolated unprivileged `aitown-hk` host user (`nologin`, zero `sudo`/Docker group, systemd `LoadCredential`, socket-activated read-only inspector, scrubbed `omp` env, PR-only `housekeeper/*` hook, ADR-0013).
- **Spoke VPS (`4 vCPU / 16 GB`)** runs K3s + Argo CD (`spoke/clusters/main/root-application.yaml`), Forgejo (Git + OCI), Woodpecker CI (Kubernetes backend), Envoy Gateway (`internal-gateway` vs opt-in `public-gateway`), cert-manager (Cloudflare DNS-01), VictoriaMetrics, Grafana, and Renovate.
- **Software Factory (`factory/`)** is natively absorbed (`config/`, `profiles/`, `plugin/`, `sandbox/`, `scripts/`, `tests/`), supporting both on-prem `Forgejo + Woodpecker CI` (default) and optional `GitHub` adapters, with 100% Hub Docker+gVisor container worker sandboxing (`aitown-sandbox` / `aitown-docker-gvisor` via `cmd/sandbox-broker` + `cmd/sandbox-egress-proxy`).

## Development Commands

```bash
make cli-build        # Build bin/aitown (English Cobra CLI, stdlib table status)
make broker-build       # Build bin/sandbox-broker (gVisor container broker)
make egress-proxy-build # Build bin/sandbox-egress-proxy (allowlisted anti-SSRF proxy)
make credential-gateway-build # Build bin/credential-gateway (credential-injecting gateway for Hermes, ADR-0010)
make cli-test           # Run go vet ./... && go test -race ./...
make factory-test       # Run absorbed Software Factory pytest suite
make security-static    # Run static security invariant audit (32 checks)
make validate         # Run full local IaC, container, Go, and Factory checks
```

## Coding & Security Invariants

- **Language:** Go CLI (`cmd/`, `internal/`), documentation (`README.md`, `docs/en/`), skills (`skills/`), and factory agent SOULs/skills (`factory/profiles/`) are written in **English**. Complete Portuguese mirrors live at `README.pt-BR.md` and `docs/pt-BR/`.
- **Minimal Go dependencies:** Use stdlib + `cobra`, `yaml.v3`, `golang.org/x/crypto`, `golang.org/x/term`. The Charm stack (`bubbletea`, `bubbles`, `lipgloss`, `huh`) is allowed ONLY inside `internal/setup/tui` for `aitown configure` (ADR-0012), pinned and clean under `govulncheck`/`osv-scanner`; only `internal/setup/tui` imports it, and `cmd/aitown/configure_tui.go` is the single entry point that wires it, and every command keeps a stdlib `--json` path.
- **Hub container boundaries:** Never mount `/var/run/docker.sock` inside Hermes or worker containers. Never give Hermes an LLM/Telegram/Woodpecker/Firecrawl credential or a non-internal network, and never let a fetch-capable route skip `provenance`: route new API-key services through `hub/credential-gateway/routes.yaml` and new outbound hosts through `hub/hermes/egress-allowlist.yaml` (with a justification). Pin external images in `hub/compose.yaml` and `security/images.lock.yaml` by 64-hex `sha256` digests.
- **Spoke K3s boundaries:** Keep `pod-security.kubernetes.io/enforce: restricted` for `ci`, `renovate`, and `products`; keep `default-deny-all` NetworkPolicies; never expose HTTP-01 port 80; require explicit `aitown.io/public-ingress: "allowed"` to attach HTTPRoutes to `public-gateway`.
- **No personal identifiers or secrets:** Never commit IPs, VPS IDs, private domains, personal repos, or plaintext private keys/age keys. Always run `./bin/aitown security audit --static --json` before committing.

## Quality Gate Before Finishing Any Change

1. Run `make cli-test cli-build broker-build` and `make factory-test`.
2. Run `./bin/aitown security audit --static --json` (must return `"status": "success"`, `failed: 0`).
3. Ensure `docs/en/` and `docs/pt-BR/` remain 1:1 synchronized whenever documentation changes.
