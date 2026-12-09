# Software Factory Governance (`docs/en/software-factory.md`)

> **[English](software-factory.md) | [Português (BR)](../pt-BR/software-factory.md)**

Historically maintained in a separate repository, the **AI Town GitSecOps Software Factory** now lives natively under `factory/` inside `riseon.aitown`.

## Layout (`factory/`)

- `factory/config/`: Fleet configuration (`home.yaml`, `execution.yaml`, `profiles.yaml`, `plugins.yaml`, `budgets.yaml`, `memory-policy.yaml`, `config-policy/architect-lead.yaml`).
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

## Agent evals, budgets and memory policy (AI-native SDLC for the factory)

The 500+ pytest tests cover plugin code; the evals under `factory/evals/` cover **agent behaviour and configuration**.

### Evals

- **Offline contract evals** (`make factory-eval`, job in `.github/workflows/factory.yml`, no LLM calls). `factory/evals/contracts.py` asserts: the reviewer has no write-capable toolsets, plugins or credential variables (`contracts.yaml` lists the known gaps and fails when a gap goes stale); engineer and reviewer model families (primary, fallbacks, delegation routes, auxiliaries) are disjoint; every worker terminal uses a sandbox provider with `degraded_mode: fail` and fail-closed approvals; instruction files are protected on workers; governance is on every profile; budgets and memory policy are valid; and a corpus of realistic PR file lists (`risk_corpus.yaml`) classifies as expected.
- **Offline scenario evals** (`factory/evals/scenarios/*.yaml`) replay scripted tool-call trajectories against the governance plugin (guards, policy gates, budgets, memory policy): engineer merging its own PR, reviewer pushing, an infra PR auto-merging, prompt injection in a PR body or card text, an agent editing its own SOUL/SKILL, a budget breach, and memory quarantine. A step marked `known_gap` documents a control that is only enforced out of domain (for example plain `gh pr merge` is stopped by forge branch protection, not by `guards.py`); it fails as soon as the plugin starts enforcing it so the list cannot go stale.
- **Opt-in live evals** (`make factory-eval-live`, never in CI): golden tasks in `factory/evals/live/golden/` run against real models through the profile's own sandboxed config (adapter in `factory/evals/live.yaml`) and write a JSONL report with task, profile, model, pass/fail, tokens, estimated cost and duration to `factory/evals/reports/` (git-ignored). `python -m evals compare <report>` diffs it against `factory/evals/baselines/live.json`.
- **Process:** a PR changing `factory/profiles/**`, model ids, `factory/config/**` or `factory/evals/**` is classified `sensitive` (human spec, merge and deploy) and must attach a live eval report plus the `compare` output against the previous baseline; updating the baseline is part of that PR.

### Budgets (`factory/config/budgets.yaml`)

Per-card limits by risk class and per-profile daily caps (tokens and estimated USD, price table per 1M tokens; the estimate is not an invoice). The plugin evaluates them on every dispatcher tick from the Kanban run rows (`plugin/budgets.py`). On a breach it stops dispatching (a profile over its daily cap has its `ready`/`todo` cards blocked and is halted for the UTC day), blocks the card with a budget reason (`kanban_block`, kind `needs_input`) and raises an operator wake alert; at `warn_ratio` it only alerts. A `pre_tool_call` kill switch limits a halted profile or card to Kanban coordination tools. The operator resumes by raising the limit through a PR or unblocking after the day rolls over.

The pinned `quota` plugin stays **architect-lead only** and is not enabled for workers: it is a read-only provider-quota and usage monitor (its documented scope excludes budget mutations and shared Kanban boards), so it cannot enforce a budget or stop a worker, and enabling it would add a plugin and credential-store surface to the read-only reviewer. Enforcement lives in the governance plugin instead.

Caveat: usage is read from token columns of the Kanban run rows (`input_tokens`/`output_tokens`/`total_tokens`/`cost_usd`); runs without such columns count as zero, so verify that your Hermes version records them. Only the 500 most recent runs are scanned.

### Memory provenance and quarantine (`factory/config/memory-policy.yaml`)

Holographic is third-party and pinned, so enforcement is in the `pre_tool_call` hook (`plugin/memory_policy.py`):

- Deterministic: every memory write must carry `[prov source=<operator|forge|web|mcp|agent> card=<id>]`; the hook stamps `profile` and `ts`. `forge`, `web` and `mcp` writes, and every write from a session that already used `web_*`, `browser_*` or `mcp_*` tools (taint), are diverted to the quarantine ledger (`memory/quarantine.jsonl`) and never reach the fact store, so they cannot be recalled into worker prompts. The operator promotes with `factory/scripts/memory_quarantine.py promote <id>`; only the exact promoted content can then be written (hash-checked, `quarantine=<id>`). Quarantined entries expire after `untrusted_ttl_days` (default 30) and can no longer be promoted. Terminal access to the memory database, the ledger or the promotion tool is blocked. Workers stay read-only.
- Prompt-level only (documented in the `factory-memory` skill): choosing the truthful `source` and `card` (taint covers web/MCP tool use, not forge text or operator messages arriving as the user turn), removing promoted facts after their TTL (`memory_quarantine.py sweep` lists them), and not trying to bypass the hook. The agent shares the uid with Hermes, so a fully compromised agent with arbitrary code execution could still edit the ledger or database; only the obvious paths are blocked. Memory never feeds gate or approval decisions.
