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
- **Security scanners (same tools and flags as CI):** `make security-scan` (`gitleaks` history, `govulncheck`, `trivy fs`, `kubeconform`, `osv-scanner`; install the pinned versions from `.github/actions/setup-scanners/action.yml`)
- **Python lockfile:** `factory/uv.lock` is committed; after editing `factory/pyproject.toml` run `cd factory && uv lock` (`make factory-lock-check` verifies it is in sync) and install with `uv sync --frozen --all-extras`. Python is aligned with the Hermes image (`3.14`, see `.mise.toml`); CI also tests `3.15`.

## Architecture & Repository Layout

- `cmd/aitown/` and `internal/`: Go CLI (`aitown`) and `sandbox-broker`
- `terraform/`: VPS-agnostic IaC root + optional Hostinger and Cloudflare modules
- `ansible/`: Minimal Hub (`hub.yml`) and Spoke (`spoke.yml`) host playbooks
- `hub/`: Containerized Hub stack (Headscale, Caddy, Komodo, Hermes, Sandbox Broker, Egress Proxy)
- `spoke/`: K3s cluster policies and Argo CD GitOps manifests (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, Observability)
- `factory/`: Agent profiles, governance plugin, Forge adapters, sandbox backends, and test suite
- `docs/en/` and `docs/pt-BR/`: Bilingual documentation (1:1 parity required for documentation changes)

## CI/CD Supply-Chain Rules

This repository is held to the standard it enforces:

- **Pin every GitHub Action by full commit SHA** with a `# vX.Y.Z` comment (Renovate keeps them current); resolve SHAs with `gh api repos/<owner>/<repo>/git/ref/tags/<tag>` (dereference annotated tags), never invent them.
- Every workflow declares top-level `permissions: contents: read`; escalate per job only (`packages: write`, `id-token: write`, `attestations: write`, `contents: write`). Use `persist-credentials: false` on checkout unless the job pushes, and pass `${{ ... }}` values through `env:` instead of interpolating them into `run:`.
- Run `actionlint` and `zizmor --config .github/zizmor.yml .github` before changing workflows; `workflow-lint` in CI fails on findings.
- **Updating CI tool pins:** scanner binaries in `.github/actions/setup-scanners/action.yml` are pinned by version **and** SHA-256. Bump both together, taking the checksum from the publisher's checksum file (for example `gh release download <tag> -R <owner>/<repo> -p '*checksums*'`) and cross-checking `sha256sum` of the downloaded archive.
- **Hub images** are built and signed in CI only (`hub-images.yml`); never reintroduce `build:` in `hub/compose.yaml` (use `hub/compose.build.yaml` for local development). New `FROM` lines must be digest-pinned (`docker buildx imagetools inspect <image:tag>`), and the pair recorded in `security/images.lock.yaml`.
- Trivy exceptions go in `.trivyignore.yaml` with a statement and an `expired_at` date.

## Pull Request Guidelines

1. **Zero Personal Data or Secrets:** Never commit real IP addresses, domain names, age public/private keys, encrypted `*.sops.yaml` secrets, or API tokens.
2. **Security First:** Any change touching `hub/`, `spoke/`, `ansible/`, or `internal/security/` must pass `aitown security audit --static --json` and keep fail-closed boundaries intact.
3. **Tests Required:** Add or update unit tests for Go (`*_test.go`) and Python (`factory/tests/test_*.py`).
4. **Bilingual Docs:** When adding or updating documentation in `docs/en/`, update the corresponding mirror in `docs/pt-BR/` (or note why a sync PR will follow).
5. **Commit Style:** Use Conventional Commits (`feat:`, `fix:`, `docs:`, `security:`, `chore:`).
