# Software Factory Governance (`docs/en/software-factory.md`)

> **[English](software-factory.md) | [Português (BR)](../pt-BR/software-factory.md)**

Historically maintained in a separate repository, the **AI Town GitSecOps Software Factory** now lives natively under `factory/` inside `riseon.aitown`.

## Layout (`factory/`)

- `factory/config/`: Fleet configuration (`home.yaml`, `execution.yaml`, `profiles.yaml`, `plugins.yaml`, `config-policy/architect-lead.yaml`).
- `factory/profiles/`: Three distinct Hermes agent personas with disjoint model families for independent review:
  - `architect-lead` (orchestration, planning, gate creation, Telegram/Desktop Control Tower; read-only on repos)
  - `engineer` (implementation, unit tests, lint, PR author; isolated sandbox)
  - `reviewer` (cold-diff + security audit on same Kanban card; strictly read-only)
- **Pinned Hermes Plugins (`factory/config/plugins.yaml`) & Shared Offline Memory:** Nine pinned plugins (`aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `quota`, `tokeneconomizer`, `google`, `holographic`, and `hermes-mobile-app-connector` on `architect-lead` + `default`) plus built-in `security-guidance` (`engineer`) — 10 active plugins total. Long-term memory uses **Holographic** (`holographic` v0.41.0, `plugins.hermes-memory-store`) over a single shared offline SQLite+FTS5+HRR database (`/var/lib/aitown/hermes-home/memory/factory_memory.db` with `embeddings: "off"` and `rerank: "off"`, read-write on `architect-lead` and read-only on workers; ~20 MB RAM, freeing ~2 GB on the Hub for up to 3 concurrent sandboxes). **Zero external coding agent CLIs** (`claude-code`, `codex`, etc.) are installed on the Hub.
- `factory/plugin/`: Backend governance engine (`boards.py`, `decisions.py`, `gates_and_blockers.py`, `meso_loop.py`, `metrics.py`, `policy/engine.py`, `project_contract.py`, `dashboard/plugin_api.py`, `desktop/plugin.js`, `tools.py`).
- `factory/plugin/forge/`: Pluggable Forge & CI adapter supporting **`ForgejoClient` + Woodpecker CI** (default) and optional **`GitHubClient`** (`AITOWN_FORGE_PROVIDER=forgejo|github`).
- `factory/sandbox/`: `ContainerSandboxProvider` (`aitown-sandbox` / `aitown-docker-gvisor`) running all workers in Hub Docker + gVisor (`runsc`) containers over `sandbox-broker` and `sandbox-egress-proxy`.
- `factory/scripts/install_profiles.py`: Deterministic idempotent installer & drift verifier, wrapped by `aitown factory sync` and `aitown factory verify`.

## Container Sandboxing & GitSecOps Delivery Tracks

Configured in `factory/config/execution.yaml` (`sandbox_mode: docker-gvisor`):
- 100% of coding and review worker slices (`engineer`, `reviewer`) execute inside ephemeral Hub **Docker + gVisor (`runsc`)** containers via `sandbox-broker` (up to `3` concurrent Hub sandboxes), on `aitown-sandbox-net` (`internal: true`) with allowlisted egress via `sandbox-egress-proxy`.
- Kanban risk classes (`routine`, `feature`, `sensitive`, `infra`) remain enforced by `factory/plugin/policy/engine.py` to govern specification requirements, human approval gates, and protected merge rulesets.
  - `routine` (merge on checks, auto-merge eligible): `docs/**`, Markdown, and purely additive test files (no deleted lines, no renames of existing tests), up to 200 changed lines.
  - `feature`: `.spec/**`, `specs/**`, any modified or deleted existing test, and test infrastructure (`conftest.py`, `testdata/`, `fixtures/`, `test_helpers*`, `setup_test*`); everything outside the routine paths.
  - `sensitive` (human spec + merge + deploy): agent instruction/control files at any depth (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `SOUL.md`, `SKILL.md`, `.cursorrules`, `*.prompt.md`, `prompts/**`, `.factory/**`, `factory/profiles/**`), build/task runners (`Makefile`, `Taskfile*`, `justfile`), auth/crypto/secrets/migrations paths, and dependency manifests/lockfiles.
  - `infra` (human spec + merge + deploy): CI/CD and runtime definitions (`.woodpecker*`, `.forgejo/**`, `.github/workflows/**`, `**/clusters/**`, `compose*.yaml`, Dockerfiles, Terraform/Ansible/Helm/K8s, `renovate.json`, `mise.toml`, `.sops.yaml`, pipeline templates).
  - The most restrictive class across all changed paths (including the previous path of renames) wins. Instruction files are never `docs_only`: only `.spec/**/*.md`, `docs/**/*.md`, and the root `README.md` get the reduced docs-only verification scope.
- Container promotions use `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml`, enforcing `gitleaks`, `trivy` FS & CycloneDX SBOM/CVE gates, and rootless Buildah `--digestfile` pushes to Forgejo Registry before Argo CD reconciliation.

Inspect and validate the execution mode from CLI:
```bash
./bin/aitown factory status
./bin/aitown factory mode docker-gvisor
```

### Hermes Mobile App Connector & Google Gemini Authentication (`google`)

- **Hermes Mobile (`hermes-mobile-app-connector`):** Enabled only on `architect-lead` and `default` dashboard home (never on `engineer` or `reviewer` workers). Pair the companion iOS/Android app strictly over the Tailscale-only dashboard URL (`https://hermes.internal.<domain>`). `hub/images/hermes/Dockerfile` pre-installs `cryptography>=50,<51` for AES-256-GCM encrypted push previews.
- **Google AI Ultra (OAuth PKCE + DPoP):** Credentials are device-bound—never copy auth files from a workstation. Enroll directly inside the Hub `hermes` container over SSH port forwarding (`hermes model` -> Google AI Ultra).
- **Gemini API Key:** Stream `GOOGLE_API_KEY` into the Hub `hermes` runtime via SOPS+age (`secrets/examples/hermes-runtime.example.yaml`).
