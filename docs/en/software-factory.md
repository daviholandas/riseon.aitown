# Software Factory Governance (`docs/en/software-factory.md`)

> **[English](software-factory.md) | [Português (BR)](../pt-BR/software-factory.md)**

Historically maintained in a separate repository, the **AI Town GitSecOps Software Factory** now lives natively under `factory/` inside `riseon.aitown`.

## Layout (`factory/`)

- `factory/config/`: Fleet configuration (`home.yaml`, `execution.yaml`, `profiles.yaml`, `plugins.yaml`, `budgets.yaml`, `memory-policy.yaml`, `config-policy/architect-lead.yaml`).
- `factory/profiles/`: Three distinct Hermes agent personas with disjoint model families for independent review:
  - `architect-lead` (orchestration, planning, gate creation, Telegram/Desktop Control Tower; read-only on repos)
  - `engineer` (implementation, unit tests, lint, PR author; isolated sandbox)
  - `reviewer` (cold-diff + security audit on same Kanban card; strictly read-only)
- **Pinned Hermes Plugins (`factory/config/plugins.yaml`) & Lead-only Offline Memory:** Ten pinned plugins (`aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `quota`, `tokeneconomizer`, `google`, `claude-subscription-directsdk-experimental` [installed from catalog source `claude-subscription-directsdk`], `holographic`, and `hermes-mobile-app-connector` on `architect-lead` + `default`, with `google` and `claude-subscription-directsdk-experimental` also enabled on `dashboard_home` / `default`) plus built-in `security-guidance` (`engineer`) — 11 active plugins total. Long-term memory uses **Holographic** (`holographic` v0.44.1, `plugins.hermes-memory-store`) over a single offline SQLite+FTS5+HRR database (`/var/lib/aitown/hermes-home/memory/factory_memory.db` with `embeddings: "off"` and `rerank: "off"`) on `architect-lead` only: workers have no long-term memory ([ADR-0009](adr/ADR-0009-lead-only-memory.md)); ~20 MB RAM, freeing ~2 GB on the Hub for up to 3 concurrent sandboxes. Standalone checksum-pinned `/usr/local/bin/claude` (`security/artifacts.lock.yaml`) is installed solely as a stateless model client for `claude-subscription-directsdk-experimental` (all coding tools and file access remain strictly inside gVisor sandboxes via `sandbox-broker`; no `codex` or other external coding CLIs are installed).
- `factory/plugin/`: Backend governance engine (`boards.py`, `budgets.py`, `decisions.py`, `gates_and_blockers.py`, `meso_loop.py`, `metrics.py`, `panel_core.py`, `policy/engine.py`, `project_contract.py`, `sandboxes_panel.py`, `dashboard/plugin_api.py`, `desktop/plugin.js`, `telegram_ui.py`, `tools.py`).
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
- Product pipelines come from `templates/pipelines/woodpecker/`: a mandatory `security` workflow (`gitleaks`, `trivy fs` with `vuln,secret,misconfig`, SAST, SCA) on every PR and push, and `container-delivery.woodpecker.yaml`, which builds and scans on PRs and, on push/tag, pushes by `--digestfile` to the Forgejo registry, signs and attests (cosign, CycloneDX) and opens a GitOps promotion PR (staging on `main`, production on tags, human merge) that Argo CD reconciles after merge. The factory never edits these files without a human merge (`infra` risk class); details in [Exposing Products](exposing-products.md#delivering-a-product-image-mandatory-gates-signing-and-promotion).

Verify the managed profiles and governance plugins from the CLI (the execution mode is `sandbox_mode: docker-gvisor` in `factory/config/execution.yaml`):
```bash
./bin/aitown factory verify
./bin/aitown factory sync
```

### Migrate and onboard a remote Git repository

Migration and onboarding are separate actions. In **Flow & Sandboxes → Migrar repositório externo**, paste a public HTTPS Git URL, or ask the Architect Lead to migrate it (private GitHub sources need the [one-time operator approval below](#import-a-private-github-repository)):

```text
/factory migrate https://github.com/example/project
```

Forgejo creates a private copy, protects its default branch, and checks the Factory identities' access. Migration creates no Kanban cards and dispatches no workers. Retrying reuses a private destination from the same source; a name collision with a different origin requires an operator decision.

After reviewing the destination, explicitly launch **Repo onboarding** with its `owner/repo`:

```text
/factory_launch repo-onboarding riseon/project | Prepare project
```

Onboarding creates an engineer card on the selected board. The engineer proposes `AGENTS.md`, project tasks, `.spec/` and CI in a Draft PR for human merge. Retrying reuses a non-archived onboarding card on that board.

The default Forgejo setup provisions the private `riseon` organization during **Provision Forgejo bots & Wave-2 secrets**. The dedicated `factory-import-bot` owns that organization and gets a `write:repository` token. The Lead and reviewer get read access and the engineer gets write access to all its repositories through Forgejo teams.

On an existing deployment, run `./bin/aitown configure secrets bootstrap-forgejo --via-ssh-port-forward` and apply the resulting `hub-hermes-env` profile to the Hub. The command reuses a valid import token and preserves unrelated settings in the encrypted profile. If an earlier setup used `factory-imports`, move the importer into the private `riseon` organization before running bootstrap. See the [secrets runbook](runbooks/secrets.md).

By default, public HTTPS repositories on GitHub, GitLab.com, and Codeberg are accepted. To add a trusted public Git host, update `AITOWN_FORGEJO_IMPORT_HOSTS` in the Hub profile and `migrations.ALLOWED_DOMAINS` in the [Forgejo application](../../spoke/clusters/main/forge/forgejo.yaml). Use the canonical repository URL because Git redirects are disabled on Forgejo.

This path imports Git history as a one-time copy. The operator activates Woodpecker after reviewing the pipeline.

### Import a private GitHub repository

Connect a GitHub App once, then manage repository access in the App installation on GitHub. Factory agents, the Integrations tab and the migration selector share the installation catalog. There is no second repository allowlist in aitown and no `--github-repo` setup flag.

1. Create a dedicated GitHub App with `Contents: read` and the implicit `Metadata: read`, no write, workflows, administration or organization permissions. Disable webhooks; no public callback is needed. Install on the source account using **Only select repositories**. Keep the RSA PEM key outside the repository.
2. On the workstation, run the guided connection:

   ```bash
   ./bin/aitown configure integrations github
   ```

   The assistant asks for the App ID and local PEM path, validates the App, discovers installations and lets you choose the account. You do not type an installation ID or repository list. It encrypts the identity/key in SOPS and reports that Hub application is pending; it neither applies secrets nor migrates repositories. See `--help` for the noninteractive `--json` path.
   For automation, use the noninteractive equivalent (when only one installation qualifies):

   ```bash
   ./bin/aitown configure integrations github \
     --app-id APP_ID --private-key-file /secure/path/app.pem --json
   ```

   If several accounts qualify, add `--installation-account ACCOUNT`. No repository name is needed.

3. Deliver the matching signed gateway image and `routes.yaml` together, apply the Hub profile with `aitown configure secrets apply --target hub`, then recreate the gateway and Hermes. The prior binary rejects the new route schema. Hermes receives only `AITOWN_FORGEJO_IMPORT_GATEWAY_URL` for this connection.

The **Integrations** tab shows the App, connected account, status, available repositories and last refresh. **Refresh** reloads the catalog; **Manage access on GitHub** opens the installation settings. Adding or removing selected repositories on GitHub requires no aitown configuration change or container restart. This first version connects one App installation.

In **Flow & Sandboxes**, choose **Private GitHub**, search for the repository and explicitly migrate it. The Lead can use `factory_github_integration(refresh=true)` to discover the same sources and `factory_migrate_repository(source_url, source_auth='github')` to import. Public HTTPS migration remains unchanged. Migration creates no Kanban card and launches no onboarding.

The gateway uses a metadata-only discovery token to paginate the installation catalog and verifies current installation membership before every migration, including when a clone token is cached. GitHub outages, removed access, a suspended installation or insufficient permissions block the operation before Forgejo. It mints a token limited to the chosen repository with `contents: read`, never returns credentials to the caller, and forces a private non-mirror destination in the import organization. Infrastructure/governance repositories remain blocked by platform policy even when selected in GitHub.

SOPS stores `AITOWN_IMPORT_GITHUB_APP_ID`, `AITOWN_IMPORT_GITHUB_INSTALLATION_ID` and `AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY` (base64 PEM); the existing Forgejo organization/importer token come from `hub-hermes-env`. Repository names are discovered at runtime. Reconnecting removes the obsolete PAT and repository-list fields from both `data` and `stringData`. Reprovisioning restores the connection and rebuilds the catalog without recreating the App.

The App key remains a long-lived secret; rotate it through the workstation assistant, apply and recreate the gateway, then revoke the old key in GitHub. Suspend or uninstall the App installation to block GitHub access. Neither the browser nor Hermes/worker containers receive the App key or source tokens. Hermes retains its existing Forgejo importer token for metadata and protection steps.

An existing empty destination remains blocked for separate recovery; reconnecting the App never deletes, recreates or fills it implicitly. Onboarding is a separate action after verification, and merges remain human decisions.

### Recover a partial migration

A failed migration can leave a private, empty destination. A private-source import does not change this rule. Retrying must not delete, recreate or silently populate an existing repository. Keep the incident card blocked with no dispatch. The operator diagnoses the Forgejo server's migration logs and source Git reachability outside the agent container; a denied CONNECT from Hermes does not establish why Forgejo failed.

Record the destination repository ID, visibility, original source and existing refs before recovery. Preserve that identity. Reconcile all source branches and tags by object ID, confirm the default branch exists, then verify protection against direct pushes and the Lead/reviewer read and engineer write permissions. Any deletion or replacement requires separate operator authorization. Start onboarding only after the repository passes the read-only readiness gate. Merge remains a human decision.

Migration errors expose a bounded diagnostic category and recovery instructions rather than echoing untrusted server response bodies or credentials. Unknown failures need operator investigation; retries on an empty destination report recovery required.

### Hermes Mobile App Connector, Google Gemini & Claude Subscription Authentication

- **Hermes Mobile (`hermes-mobile-app-connector`):** Enabled only on `architect-lead` and `default` dashboard home (never on `engineer` or `reviewer` workers). Pair the companion iOS/Android app strictly over the Tailscale-only dashboard URL (`https://hermes.internal.<domain>`). `hub/images/hermes/Dockerfile` pre-installs `cryptography>=50,<51` for AES-256-GCM encrypted push previews.
- **Claude Pro/Max subscription (`claude-subscription-directsdk-experimental`).** Installed from catalog source `claude-subscription-directsdk` and enabled on `architect-lead`, `engineer`, and `dashboard_home` (`default`) using provider `claude-subscription-directsdk-experimental`. Sign in inside the Hermes container (`sudo docker exec -it aitown-hermes claude auth login`, stored under `CLAUDE_CONFIG_DIR=/var/lib/aitown/hermes-home/claude`). Leave `ANTHROPIC_API_KEY` empty in `hub-credential-gateway` when using a direct Claude subscription so `ANTHROPIC_BASE_URL` is not overridden toward the API-key gateway.
- **Google AI Ultra (`google-ai-ultra`) or Gemini API key.** The pinned `google` plugin supports direct Google AI Ultra OAuth (PKCE+DPoP, via `oauth2.googleapis.com` and `generativelanguage.googleapis.com` in `hub/hermes/egress-allowlist.yaml`), used as the `reviewer` primary (`gemini-4-neon`) and Lead fallback/triage. Sign in with `sudo docker exec -it aitown-hermes hermes auth add google-ai-ultra` and leave `GOOGLE_API_KEY` empty in `hub-credential-gateway`. If you prefer pay-per-token API billing instead, store `GOOGLE_API_KEY` in `hub-credential-gateway` (`secrets/examples/hub-credential-gateway.example.yaml`), keep it out of `hub-hermes-env`, and Hermes receives a placeholder pointing `GEMINI_BASE_URL` at the gateway's `/google` route.
- **Web research.** Set `FIRECRAWL_API_KEY` in the same gateway profile. All three profiles use Firecrawl with keyless fallback disabled. The gateway permits page reads only for recent search results or query-free URLs on trusted documentation hosts. Keep sensitive data out of search queries and treat results as untrusted input. See [ADR-0011](adr/ADR-0011-web-research-provenance.md).

### Interactive Telegram Control Panel (`factory/plugin/telegram_ui.py`)

- **Zero-token inline Control Tower:** Registered on `architect-lead` via Hermes `ctx.register_telegram_handler()` (`python-telegram-bot` v22.8, routed outbound exclusively through `credential-gateway` per [ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md) with zero new dependencies). Fail-closed authorization mirrors the adapter's `TELEGRAM_ALLOWED_USERS` allowlist.
- **Mobile-first pt-BR HTML cards (`America/Fortaleza` BRT):** `/factory` opens an in-place navigable panel (`InlineKeyboardMarkup` + `editMessageText`) covering Overview (`Status`), `Atenção` (gates/blocks paginated 1 card per page), `Fila` (Kanban columns), `Fluxo` (DevSecOps stages + Meso-Loop counters), `Entrega` (Argo CD environments), `Métricas` (DORA+Sec + VictoriaMetrics), `Probes`, `Boards` switcher, and a Tailnet link button to the Hermes Webapp dashboard (`https://hermes.<AITOWN_INTERNAL_DOMAIN>`).
- **1-tap actions & proactive Action Cards:** Inline buttons support 2-step confirmation for `approve_gate` and `archive`, direct `unblock`, `promote` (`engineer`/`reviewer`/`--unlink`), `dispatch`, and `ForceReply` note capture for `request_changes`. When `AITOWN_TELEGRAM_ACTION_CARDS=1` (default), dispatch/exit hooks emit deduplicated interactive Action Cards (`${HERMES_HOME}/aitown_telegram_notified.json`, `0600`) when new gates or parked cards arrive. The Telegram `/` menu prioritizes the 8 daily commands (`/factory`, `/factory_atencao`, `/factory_fila`, `/factory_fluxo`, `/factory_entrega`, `/factory_metricas`, `/factory_launch`, `/factory_help`) while preserving all 22 `/factory_*` commands.

### Webapp / Desktop Control Panel Backend (`factory/plugin/dashboard/plugin_api.py`)

- **Live gVisor Sandbox Broker inspection (`sandboxes_panel.py`):** Queries `sandbox-broker` over its restricted Unix socket (`/run/sandbox-broker/broker.sock`) to report runtime readiness, concurrent capacity (`active_count / max_concurrent`), per-container card context (flagging orphan worker containers), and operator-authorized termination (`GET /sandboxes`, `DELETE /sandboxes/{sandbox_id}` under CSRF same-origin verification).
- **Token/cost budgets & kill-switch control (`budgets.py` + `decisions.py`):** Exposes daily profile and per-card usage/limits alongside active kill-switch halts (`GET /budgets`) and lets operators clear halts and optionally unblock affected cards (`POST /budgets/clear`).
- **Hub Forgejo & subscription alignment (`boards.py`, `metrics.py`, `panel_core.py`, `project_contract.py`):** Automatically discovers accessible Forgejo repositories with short TTL caching, parses both Forgejo (`/pulls/<n>`) and GitHub (`/pull/<n>`) PR URLs for gates and meso-loop checks, reports accurate Hub gateway + Claude/Google subscription readiness without legacy single-host `bwrap` false failures, and exposes full redacted card inspection (`GET /workflows/cards/{task_id}`).

### Webapp / Desktop Control Panel v2 Frontend (`factory/plugin/desktop/plugin.js`)

- **Seven DevSecOps views (`@hermes/plugin-sdk`, plain ESM, zero build step):** Organizes the Control Tower at `/factory` into **Attention & Decisions**, **Flow & Sandboxes**, **Delivery**, **Monitor**, **Agents & Budgets**, **Integrations**, and **DORA+Sec Metrics**, preceded by a persistent 6-card Hero Strip and Tailnet quick-link buttons (`Kanban`, `Forgejo`, `Woodpecker CI`, `Argo CD`, `Grafana`, `Komodo`).
- **Native Kanban governance badges (`KANBAN_CARD_AREAS.badges`):** Enriches cards on Hermes's native `/kanban` board synchronously (up to 2 chips per card) with budget kill-switch halts, meso-loop escalations, `CI-fix`/`review` loop meters, pending CI indicators, parent blockers, risk class, and DevSecOps track.
- **Full card & operational dialogs (zero `window.prompt`/`window.confirm`):** Uses SDK `ConfirmDialog` and Radix `Dialog` modals for Card Detail inspection (`Descrição`, `Comentários`, `Execuções`, `Eventos`, PR/CI status, per-card budget), Board creation/switching, ad-hoc card creation, confirmation-guarded gVisor sandbox termination (`DELETE /sandboxes/{sandbox_id}`), and confirmation-guarded budget kill-switch clearing (`POST /budgets/clear`).
- **Monitor → Plan, subscriptions & inline SVG charts:** Surfaces Monitor signal sources (`VictoriaMetrics`, `Argo CD`, `K8s Events`, `Renovate`, `Forge PRs`) with dry-run/run triage controls, auxiliary model tuning supporting `google-ai-ultra` and `claude-subscription-directsdk-experimental`, and theme-token (`var(--ui-*)`) SVG charts for Kanban distribution and dispatch run history.
- **Monitor source coverage:** A dedicated Monitor tab groups signals and shows per-source health, counts, errors, empty stores and partial results. Kubernetes and metrics queries on the Hub use read-only credential gateway routes; no observer token, kubeconfig or VictoriaMetrics credential enters Hermes. See the [secrets runbook](runbooks/secrets.md#7-hub-credential-gateway-llm-telegram-woodpecker-and-firecrawl-credentials).
- **Standalone desktop auto-activation & workstation install:** `factory/scripts/install_profiles.py` installs `aitown-governance` into `<hermes-home>/desktop-plugins/aitown-governance/plugin.js` as a standalone regular-file plugin (without `.hermes-package.json`, while omitting `desktop/` from `plugins/aitown-governance/`), so the Hub Webapp auto-enables **Factory** in the sidebar and at `/#/factory` across browsers. For the local Hermes Desktop app on your workstation (which reads its own `~/.hermes/desktop-plugins/` folder), install or refresh it with `python3 factory/scripts/install_profiles.py desktop-install --hermes-home ~/.hermes` (plain copy; also removes legacy `riseon-governance/`).

## Agent evals, budgets and memory policy (AI-native SDLC for the factory)

The 500+ pytest tests cover plugin code; the evals under `factory/evals/` cover **agent behaviour and configuration**.

### Evals

- **Offline contract evals** (`make factory-eval`, job in `.github/workflows/factory.yml`, no LLM calls). `factory/evals/contracts.py` asserts: the reviewer has no write-capable toolsets, plugins or credential variables (`contracts.yaml` lists the known gaps and fails when a gap goes stale); engineer and reviewer model families (primary, fallbacks, delegation routes, auxiliaries) are disjoint; every worker terminal uses a sandbox provider with `degraded_mode: fail` and fail-closed approvals; instruction files are protected on workers; governance is on every profile; budgets and memory policy are valid; long-term memory is Lead-only (`memory_lead_only`, ADR-0009); and a corpus of realistic PR file lists (`risk_corpus.yaml`) classifies as expected.
- **Offline scenario evals** (`factory/evals/scenarios/*.yaml`) replay scripted tool-call trajectories against the governance plugin (guards, policy gates, budgets, memory policy): engineer merging its own PR, reviewer pushing, an infra PR auto-merging, prompt injection in a PR body or card text, an agent editing its own SOUL/SKILL, a budget breach, and memory quarantine. The plugin blocks `gh pr merge` and the forge independently enforces branch protection. A `known_gap` step tracks an external control and fails when plugin enforcement makes that exception obsolete.
- **Opt-in live evals** (`make factory-eval-live`, never in CI): golden tasks in `factory/evals/live/golden/` run against real models through the profile's own sandboxed config (adapter in `factory/evals/live.yaml`) and write a JSONL report with task, profile, model, pass/fail, tokens, estimated cost and duration to `factory/evals/reports/` (git-ignored). `python -m evals compare <report>` diffs it against `factory/evals/baselines/live.json`.
- **Process:** a PR changing `factory/profiles/**`, model ids, `factory/config/**` or `factory/evals/**` is classified `sensitive` (human spec, merge and deploy) and must attach a live eval report plus the `compare` output against the previous baseline; updating the baseline is part of that PR.

### Budgets (`factory/config/budgets.yaml`)

Per-card limits by risk class and per-profile daily caps (tokens and estimated USD, price table per 1M tokens; the estimate is not an invoice). The plugin evaluates them on every dispatcher tick from the Kanban run rows (`plugin/budgets.py`). On a breach it stops dispatching (a profile over its daily cap has its `ready`/`todo` cards blocked and is halted for the UTC day), blocks the card with a budget reason (`kanban_block`, kind `needs_input`) and raises an operator wake alert; at `warn_ratio` it only alerts. A `pre_tool_call` kill switch limits a halted profile or card to Kanban coordination tools. The operator resumes by raising the limit through a PR or unblocking after the day rolls over.

The pinned `quota` plugin stays **architect-lead only** and is not enabled for workers: it is a read-only provider-quota and usage monitor (its documented scope excludes budget mutations and shared Kanban boards), so it cannot enforce a budget or stop a worker, and enabling it would add a plugin and credential-store surface to the read-only reviewer. Enforcement lives in the governance plugin instead.

Caveat: usage is read from token columns of the Kanban run rows (`input_tokens`/`output_tokens`/`total_tokens`/`cost_usd`); runs without such columns count as zero, so verify that your Hermes version records them. Only the 500 most recent runs are scanned.

### Memory provenance and quarantine (`factory/config/memory-policy.yaml`)

Holographic is third-party and pinned, so enforcement is in the `pre_tool_call` hook (`plugin/memory_policy.py`):

- Deterministic: every memory write must carry `[prov source=<operator|forge|web|mcp|agent> card=<id>]`; the hook stamps `profile` and `ts`. `forge`, `web` and `mcp` writes, and every write from a session that already used `web_*`, `browser_*` or `mcp_*` tools (taint), are diverted to the quarantine ledger (`memory/quarantine.jsonl`) and never reach the fact store, so they cannot be recalled into worker prompts. The operator promotes with `factory/scripts/memory_quarantine.py promote <id>`; only the exact promoted content can then be written (hash-checked, `quarantine=<id>`). Quarantined entries expire after `untrusted_ttl_days` (default 30) and can no longer be promoted. Terminal access to the memory database, the ledger and the operator memory tools (promotion, export) is blocked. Workers have no memory at all (below).
- Prompt-level only (documented in the `factory-memory` skill): choosing the truthful `source` and `card` (taint covers web/MCP tool use, not forge text or operator messages arriving as the user turn), removing promoted facts after their TTL (`memory_quarantine.py sweep` lists them), and not trying to bypass the hook. The agent shares the uid with Hermes, so a fully compromised agent with arbitrary code execution could still edit the ledger or database; only the obvious paths are blocked. Memory never feeds gate or approval decisions.

### Lead-only memory and export ([ADR-0009](adr/ADR-0009-lead-only-memory.md))

- **Only `architect-lead` has long-term memory.** `engineer` and `reviewer` run with no memory provider, `memory.memory_enabled: false`, `memory.user_profile_enabled: false` and the `memory` and `session_search` toolsets disabled; `guards.py` blocks every memory tool for them, reads included, and the installer removes the `holographic` plugin from their profiles (`aitown factory verify` reports it as drift). The contract eval `memory_lead_only` fails if any of this regresses.
- **Hand-off is explicit.** When a recalled fact matters to a card, the Lead writes it into the card or spec as context with its provenance. The reviewer gets acceptance criteria and conventions, not the Lead's beliefs, so its review stays independent of the author and of the Lead. Workers report durable lessons in card comments; the Lead decides what becomes a fact.
- **Memory complements the normative sources.** ADRs, `.spec/` and `AGENTS.md` stay the reviewed truth for workers and humans; a pattern the Lead sees recur becomes a Draft PR to one of them (`sensitive`, human merge).
- **Measured before it grows.** The Holographic task-outcome journal (`experience: "on"`, local, no network) records whether recalled facts helped (`fact_experience`); search by meaning and the entity graph (`graph_expansion`) stay off until those outcomes justify them.
- **Exit path.** `factory/scripts/memory_export.py` writes a deterministic Markdown snapshot of the current facts and entities, read-only (`mode=ro`), refusing to export anything that matches the secret patterns. Run it from the operator shell (`docker compose exec hermes python3 /opt/aitown/factory/scripts/memory_export.py > lead-memory.md`) and commit the snapshot to a knowledge repository through a pull request; agent terminals are blocked from it. restic backups of `hermes-home` remain the restore path for the database.

## Factory Housekeeper (opt-in, [ADR-0013](adr/ADR-0013-factory-housekeeper.md))

When a product card stops for a factory-scope cause (`needs_capability`, `needs_credential`, `worker_failure`, recurring `transient`, `policy_conflict`), `route_factory_defects` files one `DF — …` card per fingerprint on the `factory` board. The Housekeeper works those cards from outside the running factory: one ephemeral, isolated `omp` container per run, one defect per run, a branch and a pull request on the factory repository, and a **closure request** that the defect API verifies server-side. It is opt-in (`COMPOSE_PROFILES=housekeeper`); a Hub without it is unchanged. Enable, operate and roll it back with the [Housekeeper runbook](runbooks/housekeeper.md).

| Component | Role |
|---|---|
| `housekeeper-api` | Defect API: leases with fencing, idempotency, attempt and daily caps, pause state, closure requests and the intent queue; stdlib Python with its own SQLite volume; never writes the Kanban database |
| factory plugin writer client (`factory/plugin/housekeeper_client.py`) | Inside Hermes, the single Kanban writer: publishes a redacted snapshot of the open defect cards, applies queued comment and close intents, reports operator transitions; silent no-op unless `AITOWN_HOUSEKEEPER_API_URL` and `HOUSEKEEPER_WRITER_TOKEN` are both set |
| `housekeeper-scheduler` + `sandbox-broker` housekeeper profile | Admission (pause, caps, snapshot age, product sandboxes active, host headroom) and one-shot container lifecycle under a fixed policy: `runsc`, `cap_drop: ALL`, read-only rootfs, non-root, own network and ceilings; no `docker.sock` in the scheduler |
| runner (`factory/housekeeper/runner`, image `aitown-housekeeper`) | Deterministic entrypoint: takes the lease, renders the task from the redacted defect, the category playbook and the `AGENTS.md` quality gate, runs `omp` in print mode, re-runs allowlisted focused checks itself, pushes `housekeeper/<defect-id>`, opens the pull request, posts the result |
| `housekeeper-gateway`, `housekeeper-egress-proxy` | Second instances of the credential gateway (two LLM routes, MiniMax and Z.ai, one dedicated budgeted key each) and of the egress proxy (GitHub and package registries only) that are the runner's only way out |
| `housekeeper-poller` | The **AITown Housekeeper** Telegram bot: deterministic, no LLM, long polling, the only holder of the bot token |

- **Categories.** `needs_capability` and `worker_failure` end in a pull request for review; `policy_conflict` and recurring `transient` end in a pull request, a probe that shows the cause gone, or a handoff; `needs_credential` never changes the repository and always ends in an operator checklist and a handoff.
- **A run never claims verification it lacks.** The runner executes only allowlisted focused checks (`pytest`) itself; heavyweight checks stay with CI. For a repository change the API accepts a closure only when the merge and the checks on the merge commit are confirmed out of band with a read-only forge token, and rejects it (handing the card to the operator) when that token is not configured or a check did not pass; a closure whose reverification did not pass is rejected in every category. A fix that needs deployment also needs the operator's `applied`.
- **The merge stays human.** The runner credential can only push branches and open pull requests; branch protection, required checks and `CODEOWNERS` are what stop a merge. A change touching operator-owned paths (compose, gateway routes, allowlists, CI, the housekeeper itself) is opened as a draft and handed off.
- **The existing recovery gate is unchanged.** Closing a defect does not resume product cards; `recover_blocked_cards` does, under its own gates.
- **Two LLM providers.** The runner reaches exactly two providers, MiniMax and Z.ai, through `housekeeper-gateway`: a primary model on one and a fallback on the other (defaults `minimax-code/MiniMax-M4` and `zai/glm-5.4`, not benchmark-backed), under one omp profile described in the [Housekeeper runbook](runbooks/housekeeper.md#8-the-omp-profile).
- **Operator control.** The Hub bot, the attention queue and the Control Tower show a defect card with a live lease as **Being handled by the Housekeeper** without approval buttons; `/factory approve|unblock|changes|archive` remains an override and revokes the lease. The AITown Housekeeper bot answers `/status`, `/defects`, `/pause`, `/resume`, `/retry <id>`, `/handoff <id>` and `/applied <id>` for the allowlisted operator only. The same actions exist without the bot as `aitown housekeeper …`, and `aitown housekeeper work <defect-id>` starts the same task interactively on the operator's workstation with their own omp login ([runbook §7](runbooks/housekeeper.md#7-work-a-defect-yourself-from-your-workstation)).
- **Not yet proven live.** The gVisor run, the headroom of the Hub, the branch-protection demonstration, Telegram retention, the benchmark against Hermes and the plugin writer's concurrent behaviour are listed in the ADR under "Still unverified on a live Hub"; no speed, cost or quality claim is made until they are measured.

## Credential isolation and least privilege (per-role identities)

- **Runtime credentials.** The credential gateway injects LLM API keys, Telegram and Woodpecker tokens and the Firecrawl key. Hermes receives placeholders for those credentials. The dashboard password, per-role forge tokens and any configured OAuth subscription sessions (`openai-codex`, `claude-subscription-directsdk`, `google-ai-ultra`, and `nous`) remain in Hermes (`hermes-home`). Its two networks are internal. Outbound access goes through the gateway or the allowlisted Hermes egress proxy. See [ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md).
- **Isolated terminals.** Every profile must use a sandbox terminal, including the Lead. `architect-lead` runs its terminal and file tools in a credential-free gVisor scratch sandbox (`aitown-sandbox`, `degraded_mode: fail`, own task namespace `architect-lead` / `lead-<id>`); it reads the forge through the in-process plugin tools. The `enforce` block of `factory/config/config-policy/architect-lead.yaml` pins this and the static audit (`sec-factory-sandbox`) fails if any profile or policy selects `local`, omits the backend, lists secret-looking names in `terminal.env_passthrough` or carries `terminal.sandbox_forward_env`.
- **`sandbox_forward_env` never worked.** Hermes does not pass a forward list to a plugin terminal provider and `DockerGVisorEnvironment.execute()` replaces the base implementation, so those profile keys were silent no-ops. Forwarding is now explicit and code-defined in `factory/sandbox/__init__.py` (`ROLE_SANDBOX_TOKEN_SOURCES`): the acting role's identity is resolved like the plugin does (Hermes profile name, launcher pin, `HERMES_HOME`) and only that role's token is sent **per exec** through the broker's `ExecRequest.Env` (never at container creation, so nothing shows up in `docker inspect`). A final allowlist (`AITOWN_FORGE_PROVIDER`, `AITOWN_FORGEJO_URL`, `AITOWN_FORGE_TOKEN`, `GITHUB_TOKEN`) and a source denylist (LLM, Telegram, dashboard, Woodpecker, GitHub App/admin) refuse anything else; the reviewer additionally refuses engineer/legacy/app credentials. Unknown callers and the Lead get no token. The legacy shared `AITOWN_FORGEJO_TOKEN` is never forwarded.
- **One forge identity per role** (details and scopes in the [secrets runbook](runbooks/secrets.md#6-per-role-forge-tokens-scopes-and-rotation)): `AITOWN_FORGEJO_LEAD_TOKEN`, `AITOWN_FORGEJO_ENGINEER_TOKEN`, `AITOWN_FORGEJO_REVIEWER_TOKEN` (GitHub adapter: `AITOWN_GITHUB_{LEAD,ENGINEER,REVIEWER}_TOKEN`). The plugin (`plugin/forge/credentials.py`) picks the token of the acting profile on every call, so a multiplexed gateway cannot mix identities; an unknown profile acts as the read-mostly Lead. `AITOWN_FORGEJO_TOKEN` stays as a deprecated fallback that logs a warning. The plugin checks CI status through the gateway's read-only Woodpecker route. Only the gateway receives the real `AITOWN_WOODPECKER_TOKEN`.
- **Deterministic command guards** (`plugin/guards.py`, defense in depth on top of forge branch protection): for every profile, no `gh|tea` merge, no merge/approval through the Forgejo or GitHub API, no branch-protection or commit-status writes, no Woodpecker approve/restart/secret writes, no direct push to `main`/`master`; for `reviewer` additionally no `git commit/push/tag/merge/rebase` and no forge write except comments. The offline evals `reviewer-pushes` and `engineer-merges-own-pr` assert these blocks (they were recorded as known gaps) so `make factory-eval` fails if a guard regresses.
- **`hermes-security` stays Lead-only on purpose.** It is a repository security-review tool (threat model plus parallel review subagents) that runs on the Hermes host, downloads `osv-scanner`, calls advisory APIs and, with its optional test confirmation, executes repository code outside any sandbox. It is not a prompt-injection guard, so enabling it on workers would add host-side attack surface while protecting nothing. Workers are protected by the sandbox, the role tokens, `aitown-governance` guards (secret/outbound scan, per-profile command guards, memory provenance) and `security.protected_instruction_files`.
- **Instruction, CI, compose and mise files need a human merge.** Agent instruction files (`AGENTS.md`, `SOUL.md`, `SKILL.md`, prompts) are `sensitive`; CI/pipeline, compose, Dockerfile and mise files are `infra`. Onboarding and engineer texts therefore ask for a **Draft PR** plus `kanban_block(kind="needs_input")` instead of expecting auto-merge, and `agent_writable` in the generated project contract no longer lists workflows, `Makefile` or `mise.toml`.
