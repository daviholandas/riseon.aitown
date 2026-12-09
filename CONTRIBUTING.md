# Contributing to AI Town

Thank you for your interest in contributing to **AI Town** (`riseon.aitown`)!

## Development Prerequisites

Install the pinned toolchains via [`mise`](https://mise.jdx.dev/):

```bash
mise install
```

Core development checks:
- **Go CLI & Sandbox Broker:** `make cli-test` (`go test -race ./... && go vet ./...`)
- **Factory Governance (Python):** `make factory-test` (`pytest`)
- **Static Security & Infrastructure Validation:** `make validate` & `make security-static`

## Architecture & Repository Layout

- `cmd/aitown/` and `internal/`: Go CLI (`aitown`) and `sandbox-broker`
- `terraform/`: VPS-agnostic IaC root + optional Hostinger and Cloudflare modules
- `ansible/`: Minimal Hub (`hub.yml`) and Spoke (`spoke.yml`) host playbooks
- `hub/`: Containerized Hub stack (Headscale, Caddy, Komodo, Hermes, Sandbox Broker, Egress Proxy)
- `spoke/`: K3s cluster policies and Argo CD GitOps manifests (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, Observability)
- `factory/`: Agent profiles, governance plugin, Forge adapters, sandbox backends, and test suite
- `docs/en/` and `docs/pt-BR/`: Bilingual documentation (1:1 parity required for documentation changes)

## Pull Request Guidelines

1. **Zero Personal Data or Secrets:** Never commit real IP addresses, domain names, age public/private keys, encrypted `*.sops.yaml` secrets, or API tokens.
2. **Security First:** Any change touching `hub/`, `spoke/`, `ansible/`, or `internal/security/` must pass `aitown security audit --static --json` and keep fail-closed boundaries intact.
3. **Tests Required:** Add or update unit tests for Go (`*_test.go`) and Python (`factory/tests/test_*.py`).
4. **Bilingual Docs:** When adding or updating documentation in `docs/en/`, update the corresponding mirror in `docs/pt-BR/` (or note why a sync PR will follow).
5. **Commit Style:** Use Conventional Commits (`feat:`, `fix:`, `docs:`, `security:`, `chore:`).
