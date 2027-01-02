# Changelog

All notable changes to **AI Town** (`riseon.aitown`) are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added (metrics and factory health screens, #170)
- **Métricas:** period and project, autonomy, nine indicators, recent tasks with where their time went, tokens by agent, daily limits, time by stage and both servers. Each chart has its values in text, and what is not known is "sem dados", never zero.
- **Saúde:** what waits for the owner, open problems, the investigations of the Housekeeper and what was repaired alone. An unknown state is never shown as healthy.
- **Dialogs and toasts** are React components. A toast stays visible and is announced above an open dialog, and waits while it has the pointer or the focus.

### Removed
- The bridge, the former DOM views and the former stylesheet of the dashboard (ADR-0018). Every screen is a React component.

### Added (agents and projects screens, #169)
- **Agentes:** the state of each CLI with its login, and the order of each team (engineering, Lead, review, Housekeeper). A member changes place by drag, touch, keyboard or arrows. Each member or the whole chain can be tested before saving, and only a model that is not known to work asks for confirmation. A draft survives navigation and a conflict with another session.
- **Projetos:** the connected projects and the preparation of a repository in five steps (diagnosis, choices, pull request, connection, ready) in the same list. A failed preparation stays there until it is closed.
- The former views of agents, roles, projects and preparation are removed.

### Added (page of a task with the factory floor, #168)
- **Factory floor:** the page of a task shows an isometric station for each part and each review, in the order of their dependencies, with the real state and time. A task without a plan shows one station. Live updates keep the animations running, and reduced motion stops them.
- **What waits for the owner** is one card at the top: answer the questions of the Lead, approve the plan, call the Lead again, merge, or solve a problem. The approval shows the exact text and is refused if the text changed.
- **Actions of #180 and #181 in the dashboard:** send back with a reason and the choice to keep the code, edit, archive and restore, delete a task that never ran, and continue in a new task.
- **Console** fixed at the bottom, to write to the Lead or to one part. Division and team, conversation, runs, rounds, description, history and metrics are sections in the side menu, each with its own address.

### Added (readiness check before Pronto, #181)
- **No task enters Pronto without the information it needs.** In Refinamento the Lead always checks readiness (including bugs and small tasks, criteria only) and asks structured questions in `readiness.questions`, saved as state with `POST .../readiness/answers`. There is no bypass through `moves()`, Telegram, or `stage:ready` on GitHub.
- **No loop and safe edits:** at most two rounds of questions; a third round writes the specification with missing items as risks and waits for owner approval. Editing the text invalidates the check via one shared path and closes open questions; returning a task to Refinamento or Backlog resets the check while keeping former answers.
- **Telegram and metrics:** questions arrive in one message and are answered one by one with confirmation (sensitive tasks link to the dashboard). Task metrics count `missing_info_stops` and `readiness_rounds`.

### Added (life cycle of a task, #180)
- **Send a task back** to Refinamento, Em desenvolvimento or Backlog, always with a reason. It starts a new round and the former one stays recorded. The owner can keep the code or start from the default branch again, with no force push. In Refinamento the Lead waits until the owner asks for it (`POST .../refine`).
- **Edit, archive, delete and follow up:** an edit in Pronto goes back to Refinamento and needs a new approval. Only a task that never ran can be deleted, the others are archived and keep their metrics. A finished task does not go back: it creates a new one linked to it.
- **Telegram:** **Devolver**, **Refinar** and **Arquivar** with confirmation. Sensitive tasks link to the dashboard.

### Added (factory database, #179)
- **One SQLite database** (`factory.db`) keeps the tasks, the state and the settings of the dashboard instead of five JSON files. The files are imported once at the first start and kept in `before-database/`. An older dispatcher refuses the moved state.
- **History:** who changed a task or a setting, when, from where and why, and the texts of a task. It is only added to. Read it with `GET /api/v1/items/{owner}/{repo}/{number}/history`, `.../versions` and `GET /api/v1/history`.

### Added (factory database operations, restore checks and docs, ADR-0019)
- **Backup and restore verification:** added `nodes/bright/tests/backup-test.sh` proving `aitown-bright-backup` copies a live `factory.db` (with concurrent writer and `before-database/`) cleanly without `-wal`/`-shm` sidecars. `aitown-bright-restore-drill` and `nodes/bright/ansible/tasks/restore.yml` now fail closed when `dispatcher-state/dispatcher.json` is `{"moved_to":"factory.db"}` unless `factory.db` exists, passes integrity checks, and contains `meta.imported`. Pre-database JSON snapshots remain accepted. Read-only verification uses `immutable=1` when no `-wal` exists, and restored optional volumes strip any stale `-wal`/`-shm`/`-journal` sidecars.
- **Readers and docs:** updated `nodes/bright/tests/vm/factory.sh` to read and write `projects` and `preparations` documents in `factory.db` instead of legacy JSON files. Added [ADR-0019](docs/en/adr/ADR-0019-factory-database.md) (and pt-BR twin) and updated `docs/v2/dispatcher.md`, recovery/upgrade/dispatcher runbooks, security model, and `CHANGELOG.md` with persistence layout, error recovery, and manual rollback steps.

### Fixed
- **Job logs:** the dispatcher and `github_read` accept every host where GitHub keeps the logs of GitHub Actions today. Many logs could not be read before.

### Added (dashboard React foundation, shell and compression, ADR-0018)
- **React 19, TypeScript and Vite foundation:** new shell, Acid Foundry dark/light tokens, self-hosted fonts (`Space Grotesk`, `Plus Jakarta Sans`, `JetBrains Mono` via `@fontsource`, `latin` and `latin-ext` only), typed pt-BR message catalog (`src/i18n/pt-BR.ts`), web app manifest and PNG icons. Existing views stay in `web/dashboard/js/` and mount through `src/bridge/LegacyView.tsx` with no lost functionality.
- **New shell and login (prototype fidelity + sidebar):** header with hamburger button, brand and live SSE pill; single sidebar with top group (`Home`, `Board`, `Task`, `Agentes`, `Projetos`, `Métricas`, `Saúde`) and bottom group (`Nova task`, `Alertas`, `Atualizar`, `Tema`, `Sair`), narrow icon rail when closed and content-shifting when open on desktop (remembered in the browser), overlay drawer with backdrop and scroll lock below `1024 px`, prototype bottom dock (`Home`, `Board`, `+`, `Agentes` hexagon icon, `Métricas`, no counters), and exact Acid Foundry login (no theme button; unlocks only after the server accepts the password). `Fábrica 2.5D` opens the latest active or most recently run task, or a prototype-styled empty state when none exists. Muted ink meets WCAG AA 4.5:1 on every surface in both themes (`#7D8CAB` dark, `#566680` light).
- **Static gzip compression (`internal/dispatch/static.go`):** compresses dashboard static assets with gzip, sets `Vary`, `Content-Encoding`, `Content-Type`, `ETag` and `Cache-Control` (immutable for hashed build assets, revalidated for `index.html` and `manifest.webmanifest`), handles `HEAD` and conditional requests, skips already-compressed `woff2`/`png`, and never compresses or buffers `/api` or `/api/v1/stream`.
- **Supply chain controls:** exact npm pins with integrity hashes, `npm ci --ignore-scripts`, Renovate 7-day release wait, digest-pinned Node builder stage recorded in `security/images.lock.yaml` (final image holds only `dist/`), and `osv-scanner` covering `web/dashboard/package-lock.json`.

### Changed (Home and Board of the dashboard, #167)
- **Home:** the screen of the prototype: what waits for the owner first with its action, how much is being built and the autonomy of the last 30 days. Running tasks, projects and agents are in Board, Projetos and Agentes.
- **Board:** one stage at a time on the phone and on the desktop, with the cards of the prototype. A card moves from the page of the task or, on the desktop, by dragging it to a stage.
- **Filters** of the board are in the side menu.
- A divided task shows its parts on the card.

### Added (engineering and review teams, #171)
- **Team configuration and strengths:** engineering and review teams accept up to 8 members (Lead and Housekeeper keep 4). Each role entry may carry `good_at` (up to 5 short labels, 1–24 chars) stored beside `AgentEntry` in `agents.json`, preserved when omitted on `PUT /api/v1/clis/roles/{role}` and pinned per running task. Existing `agents.json` files load unchanged.
- **Independent reviewer reservation:** `checkReviewersLocked` reserves 1 independent reviewer for common tasks and 2 for sensitive tasks (counting quota-held members, excluding unavailable/unsigned/unchecked CLIs) across `checkLeadPlanLocked`, `split`/`add`/`assign` actions, and Engineer `chooseLocked` takeovers. `GET /api/v1/clis` exposes `review_warning` on `engineer` and `reviewer` naming the conflicting company.
- **Two reviews for sensitive tasks:** sensitive tasks run `behavior` then `security` sequentially on the same head from distinct companies (and distinct from every author), with zero leakage from the first answer into the second prompt or checkout. Both run even when the first requests changes; combined findings are labelled by kind. Items expose `reviews`, runs keep `review_kind`, GitHub markers remain idempotent across restarts, items becoming sensitive after one approval require the second review, legacy PRs already in `pull-request` are not sent back, and notifications stay one message per combined result.

### Added (explained and controllable task division)
- **Division reason:** with the agent runtime, the Lead always returns `division_reason` (pt-BR, 1–400 chars), saved in the specification (`<!-- aitown:division -->`) so the approval digest covers it, shown on the item view and in one line on Telegram. Older issues and Hermes-only installations keep working unchanged.
- **Owner division choice per task:** `PUT /api/v1/items/{owner}/{repo}/{number}/division` (and optional `division` on `POST /api/v1/items`) sets `mode` (`lead`, `divide`, `single`) and allowed `agents` from the engineering team until the first Engineer run starts. Contradicting specs go back to Refinement and drop approval; compatible ones keep everything. Chosen agents restrict and order runs, parts, fallbacks, corrections, `assign`, `split`, and `add`. Hermes has no route to change this choice.
- **Part agent before approval:** `PUT /api/v1/items/{owner}/{repo}/{number}/parts/{id}/agent` overrides a part's agent (or resets to `null`) while waiting for approval, rewriting the plan table and block with a new digest and returning HTTP 409 on concurrent issue edits.
- **Balanced Lead guidance:** `architect-lead/SOUL.md` and `planPrompt` describe the Lead as orchestrator with balanced criteria and 3 short examples each for dividing vs. keeping one agent.

### Added (agents: room on the disk and the GitHub of the task)
- **Home on the disk:** the home directory of a sandbox was 256 MB of memory; it is now on the disk, executable and not charged to the memory. Caches, temporary files and home share a limit of 20 GiB for each sandbox (`BROKER_MAX_DISK_MB`, which replaces `BROKER_MAX_RO_CACHE_MB`) that now also covers sandboxes that write. A run that passes it ends with a clear reason.
- **`github_read`:** the Lead, the Engineer and the Reviewer read the issues, pull requests, commits, checks, workflow runs and job logs of the repository of their task. Read-only, through the dispatcher, without a token or a network route for the agent. See `docs/v2/agent-github.md`.

### Changed (Telegram names)
- **Same names as the dashboard:** the Telegram panel, commands and notifications say `Home`, `Board`, `Nova task` and `task`. `/board` opens the board and is in the command menu; `/quadro` still works.

### Added (Housekeeper: repairs by code)
- **Stopped tasks go on by themselves:** besides an interrupted run, a factory failure, a lost checkout and a sandbox that ran out of memory continue after the dispatcher verified that the cause is gone, at most twice per task and without using an attempt. A sandbox only continues with more memory than before.
- **Health feed:** the watchdog of the factory server writes what it found, with a cleaned log tail of the failing container, to a file the dispatcher reads (`docs/v2/bright-watchdog.md`).
- **A full disk:** when pruning old build cache does not free enough, the watchdog removes all unused build cache.
- The dashboard and the alerts say when the factory acts, and when the automatic continuations are used up.

### Added (Housekeeper: the factory investigates itself)
- **Investigation of the factory's own problems:** when the watchdog gives up, a problem comes back 3 times in 7 days, or a task stays stopped because of the factory, an agent studies it on a checkout of the factory repository. Code decides when; at most 3 a day, tasks first.
- **Fixes only as draft pull requests:** the dispatcher refuses protected paths, large or unusual changes, secrets and anything that identifies the installation. Only the owner merges.
- **Factory health page** on the dashboard and a screen in the Telegram panel: what is open, what was repaired by itself, what was found and what waits for the owner. See `docs/v2/housekeeper.md`.

### Fixed (CI feedback and staging)
- **The Engineer sees why CI failed:** the evidence now has the log of the job that failed, not only of the required check that reports on it, and its end without the cleanup of the job. A log that cannot be read is logged with the reason (usually the missing **Actions: read** permission of the GitHub App).
- **A project without staging says so:** after the merge the card waits for the owner with "Homologação não configurada" and how to finish it, instead of waiting for a publication that will not happen.
- **The factory is not one of its projects:** the repository of the factory never appears in the lists of the dashboard and Telegram and cannot be connected, even when the GitHub App can reach it.

### Added (delivery metrics)
- **Real numbers on the metrics screen:** lead time, time per stage, waiting for the owner, first-pass checks, autonomy and agent changes, computed from the recorded runs and the label history, also for tasks that already exist. Periods of 7, 30 or 90 days, a project filter, tokens by agent, the daily limits and the recent tasks with where their time went.
- **Metrics of a task** on the item page, and lead time, waiting and cached share in `/metricas`. Definitions and API in `docs/v2/metrics.md`.

### Changed (agy ready to be approved as Reviewer)
- **The connector works with the real program:** the sandbox server and `session/set_model` had shapes that `agy` 1.6.7 ignores or refuses, and a separate application data directory per run signed it out. Proved with a signed-in session.
- **Its own tools are kept out:** an agent definition without built-in tools and deny rules shipped in the image, and a run ends at once on any tool call outside the sandbox.
- **Filter on the way out:** the text of a review is cleaned of anything shaped like a secret, now also Google sign-in tokens, before it goes to GitHub.
- **Run data is removed** from beside the login by `agent-host`, without touching the login.
- **Check before approval:** an enabled, unapproved agy can be signed in to and checked, and still gets no work.
- **Memory plan:** agy has 512 MiB per run, and what the equal shares leave over becomes one more run of the first CLIs that fit.
- The egress allowlist of agy has the three hosts it was seen to need. The repository defaults stay off.

### Changed (Telegram messages and panel)
- **One look for every message:** the factory notifications and the watchdog alerts are Telegram rich messages with an icon, fields, what the owner has to do and buttons. When Telegram refuses the rich form, the same message goes out as plain HTML.
- **Interactive panel:** `/painel` (or `/status`) opens a panel that changes in place, with health, attention, board, tasks, agents, metrics, servers and projects. `/nova` asks one thing at a time. Opening a screen never changes anything; an action uses a one-time button that expires in five minutes, and sensitive approvals stay in the dashboard. See `docs/v2/telegram-ui.md`.

### Fixed
- **Status of agy:** `aitown agent status` and the end of `aitown agent login` said "not signed in" after a good sign-in, because the check ran without the egress proxy.
- **Agent sign-in:** `aitown agent login` now goes through the egress proxy of the CLI; before, the login of Claude Code and Codex could not reach the provider.

### Changed (agent CLIs: pi replaces omp, ADR-0017)
- **pi 1.12.0 replaces `omp`** as the CLI of the Z.AI, MiniMax and Kilo keys, with a native RPC connector, the `agent-pi` image (with an extension that blocks every tool outside the sandbox) and a gateway that allows one path of each provider. Z.AI is now reached through the Coding Plan endpoint. The role orders and default models are the same.
- **Upgrading a server:** the playbook removes the omp containers, image, volume and files; the secret names stay; state saved with `omp` is read as `pi`. Deploy the watchdog Worker first. The check of pi with the real keys is pending.

### Added (factory v2, phase 2 on `bright`)
- **Detailed run history (trace) in runner and dispatcher:** `run_trace.py` builds redacted, bounded traces from Hermes `state.db` (read-only, WAL-tolerant) and logs (capturing fallback/provider switches and reasons, API latencies, tool errors, and the final answer even on failure). `aitown-hermes-role` snapshots the trace before deleting the profile home, `dispatcher-runner.py` exposes `GET /runs/<id>/trace` (live and final) and redacts stderr before writing to disk, and the dispatcher merges durable `phase`/`error` steps, snapshots final traces to its own volume with 30-day / 200 MiB retention, serves `GET /api/v1/items/{owner}/{repo}/{number}/runs/{run_id}`, and logs structured `slog` transition events without issue text, model text, or secrets.
- **Detailed run history in the dashboard:** item pages now show a top problem panel when blocked or failed (role, phase, reason, `run.problems`, `retry_at`, guidance, retry, jump to failing step, and plain-text report copy), inline expandable run timelines with `Tudo`/`Só problemas` filters, highlighted provider switches and errors, collapsible command output with exit codes and truncation markers, rejected final answers, live 3-second polling (only while open, active, and visible), old-run and endpoint-error states, ANSI/bidi/control-character sanitization with zero links from step text, and short blocked reasons on board and overview cards.
- **Dashboard model selection per role:** the Owner can view, edit, reorder (1–4 entries), pick from the live provider catalog, test with minimal no-tools/no-fallback probes, save with optimistic versioning, and restore defaults for Lead, Engineer and Reviewer on the **Agentes** screen. Selections persist atomically in `/var/lib/aitown/dispatcher/models.json`, are pinned per run (changes apply to the next run), and keep role provider independence and Kilo owner allowlist enforced in code. See `docs/v2/dispatcher.md`.
- **Factory services with one inventory flag** (`bright_factory_enabled`): sandbox broker, egress proxies, credential gateway, Hermes, dispatcher and dashboard, installed from images verified by signature and provenance, with rollback to phase 1. See `docs/v2/bright-install.md`.
- **Dispatcher and dashboard:** GitHub issues are the source of truth. The dispatcher is the only holder of the GitHub App credential and drives Lead, Engineer and Reviewer. Features and anything touching login, payment or database wait for the owner, whose approval is bound to the text they read. See `docs/v2/dispatcher.md`.
- **Out-of-memory recovery:** a sandbox that passes its memory limit is killed by the memory cgroup together with its sentry. The broker records how a sandbox ended (`out_of_memory`, `expired`, `removed`, `unknown`) and answers `exec` on it with HTTP 410 and that code; only a sandbox that never existed answers 404. The plugin recreates an out-of-memory sandbox at most twice per run with the same workspace and `/cache` and the original deadline, and tells the agent the limit, what was lost and to use less parallelism; the third kill ends the run, and the board, the alert and the run history say that memory was the cause. Temporary build files go to `/cache/tmp` instead of the memory-backed `/tmp`.
- **Sandbox toolchains for any stack** (.NET, Node, Python, Go, Rust, Java), synced by the playbook from a locked list, with additions from the inventory.
- **Watchdog with an external Telegram alert** (`docs/v2/bright-watchdog.md`) and **onboarding of existing repositories** in the project kit (`docs/v2/onboarding-existing-repositories.md`).

### Changed (factory defaults)
- **Lead read-only checkout and schema-derived answer contracts:** The Lead now receives a checkout of the default branch enforced read-only by the sandbox broker (same `-ro` mount probe and cleanup as the Reviewer; `/tmp` stays writable) and nothing from it is ever imported or published. Every role prompt embeds the output contract generated directly from the embedded `factory/schemas/*.schema.json`, and `acceptance_criteria` item `maxLength` is raised from `500` to `1000`. Rejected answers populate `Run.Problems` (up to 20 pt-BR items, never raw model text) and name the first problem in the blocked reason. A single JSON object inside one Markdown code fence (`` ```json ... ``` `` or `` ``` ... ``` ``) is accepted; text outside the fence is rejected. All three roles get one durable automatic format correction run (bounded previous answer as untrusted data, respecting `daily_runs`, `daily_tokens` and concurrency). For the Engineer, the local checkout is kept without pushing to GitHub and handed atomically to the correction run (no re-fetch/clone; normal `importChange`, `sensitive_paths`, `controlHold`, and `blocked: true` apply against the first run's `Parent`, `Base`, and `InitialBase`), with startup orphan cleanup protecting referenced checkouts and all cancel/block/limit paths deleting them.
- **Runner timeout and sandbox TTL:** `AITOWN_RUNNER_TIMEOUT` defaults to `3600` seconds (maximum `7200`) and is set explicitly on Hermes; `BROKER_MAX_TTL_SECONDS` and the broker default TTL are `3900` seconds so sandboxes outlive the runner timeout plus its 150-second stop grace.
- **Dispatcher token defaults:** `run_token_reserve` defaults to `10000000` and `daily_tokens` to `60000000` (`daily_runs` stays `12`). Runs exceeding `run_token_reserve` are still discarded, and the owner-facing message names `run_token_reserve`.
- **Sandbox memory limit:** `BROKER_MAX_MEMORY_MB` is `4096` MiB and `BROKER_MAX_SWAP_MB` is `1024` MiB: a sandbox may use at most 1 GiB of swap above its memory (Docker grants swap equal to memory when it is not set), so one sandbox cannot fill the node's swap. Hermes stays at `1536` MiB.
- **Project repository names:** `ValidateConfig` (and `dispatcher check-config`) normalizes `repo` and `deploy_repo` to lowercase, rejects case-insensitive duplicates, and names the project and offending field on error.

### Removed
- `make bright-toolchains-sync`: the playbook is the only way to sync the toolchains, because it checks for running sandboxes.

### Changed (node names)
- **`hub` is now `bright` and `products`/`spoke` is now `handover`** in directories (`nodes/bright`, `nodes/handover`), CLI values (`--target`, `--role`), env keys, secret profile names, image names, systemd units, metrics, Ansible and the Headscale tags (`tag:bright`, `tag:handover`). The CLI still reads a config with the former keys, and Terraform uses `moved` blocks. Rename private SOPS files and env keys to the new names. Older entries below keep the former names.

### Changed (Housekeeper post-merge apply tiers, ADR-0013)
- **Tiers 0/A/B/C/D/E.** Tier D (Hub images and toolchains, Compose and lockfiles, Spoke GitOps) now applies when the operator runs `aitown housekeeper apply` or approves it in an optional dedicated approver bot (`hub-apply-approver`); plain socket applies answer `approval_required`, and `waiting_ci` waits for signed images. The Headscale ACL and gateway routes moved from Tier B to the workstation-only Tier E.
- **Optional `hub-gitops-publisher` SOPS profile** for operator-run Spoke GitOps publishes; backup and restore drill also read the verified image digests env file.

### Added (Hub image digests outside SOPS)
- **`aitown setup hub-images-sync --rev <sha>`** resolves the CI-signed digests of a commit, verifies signature, SLSA provenance and source commit, and writes the non-secret `/var/lib/aitown/hub-images.env`, which takes precedence over `hub/.env` in the Hub Makefile targets and `aitown setup --role hub`. Setup now also refreshes the sandbox toolchains and reprobes executor capabilities when the sandbox base digest or `mise.toml` changes (new plan step, so the setup plan hash changes).

### Fixed (Factory toolchain capability)
- **Node 22 in the worker toolchains:** `hub/sandbox/mise.toml` now provisions the Node 22 LTS line next to the default Node line (`node = ["26.15.0", "22.24.0"]`). A worker mounts `/toolchains` read-only and the sandbox egress allowlist has no toolchain download host, so a contract or CI gate that requires `toolchain:node@22` could not be exercised and blocked onboarding cards as a `needs_capability` factory defect. The first entry still provides the unversioned `node`; a project `mise.toml` selects Node 22 without installing anything. After the image digest rolls, run `make hub-toolchains-sync` on the Hub and revalidate the executor capability matrix.

### Changed (Factory Housekeeper LLM providers and workstation use, ADR-0013)
- **Two providers, primary and fallback.** The Housekeeper now reaches exactly MiniMax (`minimax-code`) and Z.ai (`zai`) through `housekeeper-gateway`, which has two routes (`minimax`, `zai`; Bearer, `POST /v1/messages` only). The single Anthropic route and `HOUSEKEEPER_LLM_API_KEY`, `HOUSEKEEPER_LLM_BASE_URL` and `HOUSEKEEPER_LLM_PROVIDER` are gone: `hub-housekeeper-gateway` holds `HOUSEKEEPER_MINIMAX_API_KEY` and/or `HOUSEKEEPER_ZAI_API_KEY` (one budgeted key per provider; the default chain needs both), the runner gets `HOUSEKEEPER_MINIMAX_BASE_URL` and `HOUSEKEEPER_ZAI_BASE_URL` and no key. `HOUSEKEEPER_MODEL` (default `minimax-code/MiniMax-M4`) and the new `HOUSEKEEPER_FALLBACK_MODEL` (default `zai/glm-5.4`, on the other provider) are configurable with `--model` and `--fallback-model`; the defaults are not benchmark-backed. `configure housekeeper init|setup` take `--minimax-key-stdin|-env`, `--zai-key-stdin|-env` and `--reconfigure minimax|zai` instead of `llm`.
- **One omp profile.** `factory/housekeeper/runner/housekeeper_runner/profile.py` renders the runner's omp settings (role routing with cross-provider fallback chains, retry limits, prewalk off, `edit.mode: replace`, compaction without third-party services, tools `read,grep,glob,edit,write,bash,ast_grep,task` with a read-only `explorer` subagent) and the workstation overlay (`python3 -m housekeeper_runner omp-config --mode runner|workstation`). The runner no longer passes `--offline` (it disabled the fallback) or `--model`, and refuses models omp calls over `/chat/completions` or that have no catalog price. `internal/housekeeper/omp_e2e_test.go` runs real omp against the real gateway routes with a fake upstream.
- **Workstation use without the bot.** New `aitown housekeeper status|defects|pause|resume|handoff|retry|applied` and `aitown housekeeper work <defect-id>`: a short-lived SSH port-forward to the unpublished defect API, tokens from the workstation's SOPS profiles, and for `work` the redacted brief, a hand-off so the runner does not pick the defect, and interactive omp with your own MiniMax and Z.ai login. The API accepts an optional `source` (`telegram` default, `workstation`) on operator input and control, still allowlist-checked, with workstation update ids of at least 2^40; the card comment gets a `[source=workstation]` line. The path has not been tried on a live Hub.

### Added (Factory Housekeeper guided setup, ADR-0013)
- **`aitown configure housekeeper setup|init|protect`:** `init` generates the three machine tokens and digests, discovers the operator's Telegram ids, validates the forge token (push yes, admin/maintain no, classic refused), writes the five `hub-housekeeper-*` profiles and the `hub-core` keys (`COMPOSE_PROFILES` only once both image digests exist; otherwise `pending-images` and a rerun), idempotent, with `--rotate` and `--apply [--dry-run]`; `protect` applies and verifies GitHub branch protection with your administrator token (`--live` runs the push and merge probe on a throwaway branch, never the default branch) and exits non-zero on failure; `setup` runs both and lists what stays manual (BotFather bot, fine-grained forge token and machine account, provider spend limit). Documented in the [housekeeper runbook](docs/en/runbooks/housekeeper.md).

### Added (Factory Housekeeper secrets, ADR-0013)
- **Optional SOPS profiles:** `hub-housekeeper-api`, `-writer`, `-poller`, `-agent` and `-gateway` (examples in `secrets/examples/`). Each streams to its own Hub env file under `/opt/aitown/hub/housekeeper/` (the writer token to Hermes' optional `hermes/housekeeper-writer.env`) and accepts only its own keys. `secrets apply` checks the token digests against the tokens, refuses a Telegram bot shared with Hermes and a push token reused as the read token, and `hub-hermes-env` and `hub-credential-gateway` refuse housekeeper keys. The wizards never prompt for them; the runbook (EN/pt-BR) adds the manual BotFather step that creates the "AITown Housekeeper" bot.

### Fixed (from-scratch deployment on two new VPS)
- **Release state machine:** a passing `release check` now records the SSH lockdown, so `release next` no longer stays at `security.lockdown` after the CLI lockdown. `release next` emits the `--approve-plan` step, passes `--cloudflared` to `gitops publish` and names `CLOUDFLARE_API_TOKEN` when DNS is managed.
- **GitOps overlay:** `gitops publish --cloudflared[=false]` controls the tunnel, which now defaults to zero replicas. `gitops publish --domain` works without `config.yaml`. Upgrading a tunnel deployment: pass `--cloudflared` once, because overlays published before this change carry no opt-in marker.
- **Spoke GitOps:** the root application no longer matches nested manifests; platform applications have destinations their AppProjects permit; cert-manager leader election stays in its namespace; `public-gateway` is `ClusterIP` (`direct` mode is not supported); the Woodpecker admin is `aitown-admin`.
- **Provisioning:** `/opt/aitown` is readable by the admin group; `make hub-images-pull` pulls the digest-pinned third-party images; `headscale` is recreated when its rendered configuration changes; a disabled Hostinger provider no longer requires a token.

### Changed (CLI surface cleanup, ADR-0012 amendment)
- **No hidden commands.** Every command is in `aitown --help`, in task groups; a test enforces it. Configuration subcommands moved under `configure` (`configure config|provider|host-key|tailnet|secrets`); `host init|sync` became `provision init|sync`; `capabilities` became `skills capabilities`.
- **Removed (redundant):** `init` (use `configure`, or `configure config set --derive domain=... ` which now creates `config.yaml`), `doctor` (use `status --strict`), `kctl` (use `ssh --target spoke -- sudo k3s kubectl ...`), `credentials`, `factory status`, `factory mode`.
- **Security:** `provider login` and `credentials.env` are gone: aitown never stores a provider token. `HOSTINGER_API_TOKEN` is read from the environment of the one command (or the TUI's memory-only prompt); `preflight` only reports whether it is set.

### Added (Guided setup, ADR-0012)
- **One entry point for configuration.** `aitown configure` is the guided path; `configure config|provider|host-key|tailnet|secrets` are the same steps for automation and CI. The assistant derives phase state from real facts (config, keys, secrets, trusted fingerprints) and runs the Hub bring-up in a single pass: provision, tailnet join, record both tailnet IPs in `hub-core`, apply secrets, provision again, resuming from the last sub-step after a failure.
- **Security:** `golang.org/x/crypto` v0.61.0 (clears GO-2026-5932); child processes get a minimal environment and report stderr; plans are approved by hash.
- **`aitown configure`:** guided, resumable first-run assistant (Charm TUI on a terminal; offline `status`/`render` and `--json` otherwise). `terraform.tfvars` and `.sops.yaml` are now 100% generated from `config.yaml`. API tokens are ephemeral (memory only); SSH fingerprints are confirmed by typing them. The Charm stack (`bubbletea` 1.3.11, `bubbles` 1.0.1, `lipgloss` 1.1.1, `huh` 1.0.1) is confined to `internal/setup/tui`.

### Security (Gap Remediation: Software Factory, GitSecOps, SDLC)
- **Sandbox broker isolation:** `exec`/`delete` now only act on broker-managed `runsc` sandboxes (404 otherwise). Exec workdir is confined to the task workspace. Each sandbox mounts only its own workspace (volume `Subpath`), `/toolchains` is read-only, and caches live in a private `/cache` tmpfs. The broker runs non-root with a dedicated socket group and `network_mode: none`, and validates env in the handler (400). A broker-side denylist keeps LLM, Telegram, Woodpecker and lead/admin secrets out of every sandbox.
- **Exec correctness:** removed the 60 s overall client timeout. Exec runs under `timeout --kill-after=10s -- <N>s` (default 600 s, ceiling 1800 s), verified against real coreutils. Concurrency check and create are serialized, and a workspace created by a failed create is rolled back.
- **Factory risk policy:** agent instruction files (`AGENTS.md`, `SOUL.md`, `SKILL.md`, prompts, `.factory/**`) are `sensitive`. Woodpecker/Forgejo pipelines, `**/clusters/**`, compose, Renovate, mise and SOPS files are `infra`. Test changes are `routine` only when purely additive. `protected_instruction_files` is enabled for workers.
- **Least-privilege agents:** the `architect-lead` terminal runs in a credential-free sandbox (static audit forbids `terminal.backend: local`). Per-role Forgejo/GitHub tokens, with the role token forwarded per exec as `AITOWN_FORGE_TOKEN` (`sandbox_forward_env` was a silent no-op). Sandbox egress is limited to registries. Per-profile and Forgejo/Woodpecker command guards. `aitown repo harden` gains approval/merge allowlists, signed commits, code-owner review and linear history.
- **Static audit rewrite:** checks parse YAML/HuJSON/Compose/nftables/Go AST instead of matching strings. Tautological checks are fixed. Lockfile cross-checks are new: compose/Spoke digests vs `images.lock.yaml`, Dockerfile `FROM`/checksums vs the locks. Self-built Hub images use mandatory env digests. A mutation suite proves every check fails on its own. 30 checks in total.

- **Lead-only memory (ADR-0009):**
  - Only `architect-lead` keeps long-term memory (offline Holographic).
  - `engineer` and `reviewer` run with no memory provider, no built-in `MEMORY.md`/`USER.md` and no `memory`/`session_search` toolsets. The guard blocks every memory tool for them, reads included, so the reviewer's review no longer shares the author's or the Lead's memory.
  - `holographic` is pinned to the Lead only. `aitown factory sync` removes it from worker profiles and `verify` reports it as drift.
  - The new contract eval `memory_lead_only` locks this in.

- **Hermes Agent v1.0.0 and current plugins/tools on the Hub:**
  - `hermes-agent` moves from v0.23.6 to v1.0.0 (`2e0157d`), pinned by release tag + commit. The factory is compatible with its breaking changes. Its imports and terminal-backend interface are unchanged. Unattended turns still allow feature pushes and `tea pulls create`/`gh pr create`. `delegation.max_iterations` is already set on every profile. Default-catalog plugin auto-installs stay off (`security.allow_lazy_installs: false`, `HERMES_DISABLE_LAZY_INSTALLS=1`).
  - The Hermes lock is now Hermes's own vetted dependency set. `make hermes-lock` exports upstream's `uv.lock` and its `override-dependencies`, which carry the Pillow 13 security floor; the old procedure ignored them and could not resolve v1.0.0. Packages outside upstream's lock get a 3-day PyPI quarantine.
  - The Hermes image writes Hermes's `install-stamp.json` and `/etc/hermes/image-provenance.json`. Without the stamp, v1.0.0 reports version `unknown` and `hermes profile install` refuses the factory profiles. A smoke run of the factory installer inside the image caught this.
  - The Hermes image ships Hermes's package manager runtime sealed, as upstream's image does. v1.0.0 publishes every plugin through it, and without it every plugin install fails with `packaged PM runtime is missing`. PM's pinned uv, node, ffmpeg and ripgrep are staged; the optional Chromium stays out of the container that holds the secrets.
  - The Hermes image builds SQLite 3.55.0 (checksum-pinned) instead of Debian's 3.40.1, which has the WAL-reset corruption bug. On that library Hermes v1 falls back to `journal_mode=DELETE`.
  - Plugins:
    - `advanced-delegation` 1.2.1
    - `google` 1.0.2
    - `holographic` v0.44.1
    - `quota` v3.1.0
    - `tokeneconomizer` latest `main`
    - `hermes-security` 0.1.6 and `hermes-mobile-app-connector` 2.0.3 unchanged
  - Tools: mise 2026.12.6, gh 2.106.1, uv 0.13.13, node 26.15.0, pnpm 12.28.0, bun 1.4.5, .NET 10.0.405 (LTS line).
  - Renovate now tracks Hermes release tags (only `vX.Y.Z`) and every plugin ref through `# renovate:` annotations, always as reviewed PRs.
    - Release tags use the `git-tags` datasource, so the Spoke's Renovate needs no GitHub token. Renovate bumps only the version; `make hermes-lock` and `make plugins-pin` move the commit pins.
    - Branch-tracked plugins use `git-refs` and get commit digests directly.
    - `factory/tests/test_upstream_pins.py` fails until pins, lock and annotations agree. A local Renovate 41.60.4 dry run proposed exactly v0.23.6→v1.0.0, holographic v0.41.0→v0.44.1 and a TokenEconomizer digest for deliberately stale pins.

### Security (Credential Gateway and Hermes Egress Lockdown, ADR-0010)
- **Credential gateway:** the new `credential-gateway` service (`cmd/credential-gateway`, `internal/credgateway`, stdlib Go) is the only holder of the LLM API keys, the Telegram bot token and the Woodpecker token.
  - It injects them on fixed `https` routes (`hub/credential-gateway/routes.yaml`), strips caller credentials, and redacts echoes from response headers and streamed bodies.
  - It refuses private, metadata and CGNAT upstream addresses; only the Woodpecker route may reach the Tailnet.
  - It writes an audit line per request without the credential. New SOPS profile `hub-credential-gateway`.
- **Hermes holds placeholders only:** `aitown secrets apply` derives `hermes/credential-gateway.env` (placeholder + gateway base URL per configured key) and refuses any key without a route. The factory installer points Telegram at the gateway.
- **Hermes egress lockdown:** Hermes is attached only to `internal: true` networks, so it has no internet, host, Tailnet or external DNS.
  - Everything else it needs goes through `hermes-egress-proxy`, a second `sandbox-egress-proxy` instance with its own justified allowlist (`hub/hermes/egress-allowlist.yaml`).
  - Plugin installation moved to the secret-less one-shot `hermes-bootstrap`.
  - The Hermes extras the factory uses (`anthropic`, `telegram`, `firecrawl`, `mcp`) are hash-locked into the image, because Hermes v1 would otherwise install them from PyPI on first use.
- **New audit check `sec-hub-hermes-credential-boundary`** (Critical, 11 mutation tests); the static audit now has 31 checks.
- **Fixed:** the Hermes `environment:` block re-declared its secrets as `${VAR:-}`, which overrode the `env_file` values with empty strings. The Hermes secrets example used a file name the `hub-hermes-env` profile does not read.

### Security (Web Research through Firecrawl with URL Provenance, ADR-0011)
- **Web search and page reading for every profile:** `web_search` and `web_extract` use Firecrawl (`firecrawl-py`, hash-locked) through the credential gateway's new `firecrawl` route. Hermes holds a placeholder; the key lives only in `hub-credential-gateway`. `web.keyless_fallback: false` and an explicit backend keep Hermes from falling back to hosts that bypass the gateway. The `ddgs` extra and its search engines left the image and the Hermes allowlist.
- **Gateway features:**
  - `hosts` aliases serve a route at the root path. `firecrawl-py` drops a base path, so Hermes uses `http://aitown-firecrawl:8080`.
  - `paths` allowlists the route's endpoints (only `/v2/search` and `/v2/scrape`).
  - `provenance` enforces per-path JSON field allowlists (no `actions`, `headers`, `webhook`, `scrapeOptions`), records search results (`result_arrays`) and forwards a scrape only for a URL a search returned or a query-less page on a trusted documentation host. Refusals answer `403` without reaching Firecrawl and are logged as `provenance denied: <host>`.
- **Audit:** `sec-hub-hermes-credential-boundary` also fails when a fetch-capable route has no provenance or accepts a dangerous field, or when the Hermes allowlist contains a route's upstream host (3 new mutation tests).

### Fixed (Deploy Path to the VPSs)
Found by reading the deploy path end to end before the first staging deploy:
- **Hub secrets and compose now share a directory.** `aitown secrets apply` wrote the Hub `.env` files to `/opt/aitown/hub`, while `aitown provision` ran the compose stack from `/opt/aitown/repo/hub`. The default `--remote-repo` of `provision` and `security lockdown-ssh` is now `/opt/aitown` (`config.RemoteRepoDir`), so its `hub/` is the directory secrets, Komodo Periphery, the backup scripts and Ansible's `hub_stack_dir` already used. A test keeps every Hub destination and `hub_stack_dir` under it.
- **New `aitown host sync --target hub|spoke|all`:** ships the committed tree (`git archive`, never untracked or gitignored files) over SSH to `/opt/aitown`, keeps existing directory modes and generated files, and records the commit in `/opt/aitown/.aitown-revision`. Nothing explained how the code reached the VPS before.
- **Hub image verification works on the Hub.** The Ansible `hub_ops` role installs a checksum-pinned `cosign` (v3.1.6, new `security/artifacts.lock.yaml` entry), and `make hub-images-verify` checks SLSA provenance with `cosign verify-attestation --type slsaprovenance1`, which needs no GitHub login. `gh attestation verify` refuses to run without a login (verified in the gh v2.106.1 source), so it now runs only where `gh` is installed and logged in.
- **First Hub boot no longer fails on Caddy.** While `HUB_TAILNET_IP` is not on the host, `aitown setup --role hub` starts only Headscale and reports `awaiting-tailnet` with the next steps; `aitown provision` prints the last lines of each remote setup and that status.
- **New `aitown tailnet join --target hub|spoke|workstation`:** creates the Headscale user `aitown` and a single-use pre-auth key tagged `tag:<target>` (the tags the ACL allows), and passes it to `tailscale up --auth-key=file:/dev/stdin`, so the key never appears in a command line, a shell history or the output. Headscale's CLI flags and JSON output were checked against the pinned v0.29.8 image.
- **`hub-core` template is complete.** `secrets apply` replaces the whole Hub `.env`, but the template lacked `AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY`, the five image digests and `SANDBOX_BASE_IMAGE`. A test now fails when `hub/compose.yaml` uses a variable the template does not define.
- **New `spoke-argocd-repo` profile:** a read-only HTTPS repository Secret so Argo CD can read the private GitOps overlay (the `argocd` NetworkPolicy only allows Git over 443).
- `hub/.env.example` and the `secrets list` descriptions now name `FIRECRAWL_API_KEY`.
- Bootstrap runbook, quickstart, CLI reference, Hub stack, Spoke cluster, secrets runbook and both READMEs (en and pt-BR) follow the corrected order.
- **Sandbox egress under gVisor:**
  - Before: a `runsc` sandbox could not resolve `aitown-sandbox-egress-proxy`, because gVisor cannot reach Docker's embedded DNS on a user-defined network. Every proxied download failed (found by the Hub e2e run in CI).
  - Now: the broker looks up the proxy's address on the sandbox network through the Docker API and pins it in the sandbox's `/etc/hosts` (`ExtraHosts`).
- **CI on this branch:**
  - The validate job installs `ansible-core` 2.22 into a Python 3.14 venv, because 2.22 needs Python 3.13 or newer.
  - Two yamllint errors are fixed.
  - Trivy exceptions are scoped and time-bounded:
    - the read-only node-exporter host mounts;
    - the Woodpecker build Role;
    - the token-shaped eval input;
    - the upstream `tea` 0.16.0 binary.
  - The e2e checks read the tmpfs filesystem type as gVisor reports it, and the e2e Go pin matches production.
- **Hermes image scan gate:**
  - Before: trivy found 32 HIGH advisories, so the image never published:
    - tar 7 in npm, node's bundled npm and pnpm;
    - undici and brace-expansion in node's bundled npm;
    - msgpack and urllib3 vendored by the pip of PM's Python.
  - No npm release fixes the tar 7 advisories: the fix is tar 8, a new API that npm cannot load.
  - Now: the image no longer stages npm or pnpm, and it strips node's bundled npm/npx and that pip. PM's own `tree_digest` refreshes the changed facts.
  - The image scan passes with 0 HIGH/CRITICAL findings. The factory bootstrap converges exactly as before.
  - PM now reports npm and pnpm as missing at startup. In this image that is expected, because nothing on this Hub runs them.
- **Required `factory-pytest` check:** branch protection on `main` requires a check named `factory-pytest`. The Python 3.14/3.15 matrix reports one check per leg, so PRs waited forever for a check that never arrived. A `factory-pytest` gate job now reports the combined result. It fails if any leg fails or is cancelled, because a skipped required check would count as passing.
- **PM's node runs in the Hermes image:**
  - Before: the slim base lacks `libatomic.so.1`, which PM's node 26 links against, so node exited 127 before it started.
  - Now: the runtime stage installs `libatomic1`.
  - `build + scan (hermes)` smoke-tests the staged tools. Every executable and shared object in PM's store must resolve its libraries, and node, uv, ripgrep, ffmpeg and Python must run.
- **gitleaks on `main` after squash merges:**
  - Before: `.gitleaksignore` excused the Hub e2e test's fake `sentinel-*` values by commit fingerprint. The squash merge of #1 gave those lines a new commit SHA, so `security-scans` failed on `main`.
  - Now: `.gitleaks.toml` keeps every default rule and allowlists only `sentinel-…-xxxx` values in `tests/e2e/hub/test_provider_e2e.py`. A real token in that file is still caught.

### Changed (Hub and Spoke images, Komodo v2)
- **Komodo v2.3.4:**
  - Komodo now has a MongoDB 9.0.9 database (`komodo-mongo`, non-root).
  - Core and Periphery use key-pair authentication with Periphery connecting out (no passkey).
  - It has a declarative admin bootstrap and a ResourceSync from `/syncs/aitown`. See the migration in the upgrades runbook.
- **Debian trixie:** the Hermes (`python:3.14.11-slim-trixie`) and sandbox-base (`debian:trixie-slim`) images moved to trixie. Go builds use `golang:1.27.5-alpine3.25`; runtimes use `alpine:3.25.0`.
- **Hermes image:** PM's required tools (node, npm, pnpm, ffmpeg, ripgrep) are now staged, so the passive `install out of sync` notice is gone; only Chromium is left out. The image is about 2.7 GB.
- **Sandbox base:** `tea` 0.16.0 (sha256-pinned in `security/artifacts.lock.yaml`) is now installed. A wrapper maps `AITOWN_FORGEJO_URL`/`AITOWN_FORGE_TOKEN` to `GITEA_INSTANCE_URL`/`GITEA_TOKEN`, so `tea pulls create` works without a login step.
- **Spoke Renovate:**
  - Chart 47.13.5 with Renovate 45.15.6, digest-pinned through `image.tag`.
  - `renovate-env` now carries a read-only `RENOVATE_GITHUB_COM_TOKEN`, used for changelogs and GitHub-hosted datasources.
- **Infra images refreshed:**
  - Hub: Headscale, Caddy and the Go build/runtime bases.
  - Spoke: cloudflared, node-exporter, vmagent and vmauth, plus the backup Jobs (Python trixie, restic 0.20.0).
  - All are pinned by digest in `security/images.lock.yaml`.

### Added
- **Lead memory measurement and exit path (ADR-0009):**
  - The Lead enables Holographic's local task-outcome journal (`fact_experience`) to measure whether recalled facts help.
  - `factory/scripts/memory_export.py` exports the current facts and entities as a deterministic, read-only Markdown snapshot to version in Git. It refuses secret-like content, and agent terminals are blocked from it.
- **Supply chain of the platform itself:** workflows pinned by commit SHA with least-privilege `permissions`, plus actionlint/zizmor. gitleaks, govulncheck, trivy (vuln/secret/misconfig), kubeconform and osv-scanner run in CI. Releases ship all three binaries with SBOM, checksums, cosign signatures and SLSA provenance. Hub images are built, scanned, signed and attested in CI, published to GHCR and consumed by digest (`hub/compose.build.yaml` for local builds). Base images are digest-pinned, Hermes is hash-locked, `factory/uv.lock` is added, and Renovate covers locks, templates and Dockerfiles.
- **Product pipeline templates:** digest-pinned steps. A dedicated security workflow (gitleaks, trivy fs, semgrep, osv-scanner) runs on PRs and pushes. Delivery builds by digest, signs, attests CycloneDX, verifies and opens a GitOps promotion PR. `ci/woodpecker/pr/security` is a default required check.
- **Spoke delivery path (ADR-0007):** Forgejo→Woodpecker webhooks and OAuth work. There are two CI pools: `ci` is `restricted` via MutatingAdmissionPolicy, and `ci-build` is `baseline` with a Localhost seccomp profile for Buildah. In-cluster registry/clone names resolve through CoreDNS→Envoy. Product onboarding runs through ApplicationSets with platform-owned namespaces.
- **GitOps & admission (ADR-0008):** `spoke/policies` is reconciled by Argo CD. A dedicated `bootstrap` project; the `default` project is locked down; `sourceRepos` are exact and the cluster-resource allowlist is narrowed. `argocd`, `gateway-system`, `cert-manager` and `kyverno` get default-deny NetworkPolicies. Kyverno admits only signed, digest-pinned images from the internal registry in `product-*` namespaces. `hostUsers: false` is available as an opt-in toggle for `ci-build`.
- **AI-native SDLC:** offline contract and scenario evals (`make factory-eval`, run in CI), an opt-in live eval runner with baselines, per-card/per-profile token and cost budgets with a kill switch, and memory provenance with quarantine and TTL for untrusted sources.
- **Day-2 operations:**
  - vmalert + Alertmanager (Telegram) with curated rules.
  - Hub metrics shipped to the Spoke over the Tailnet.
  - restic backups with consistent SQLite copies for Hub, Forgejo, Woodpecker and K3s, plus restore drills (`make backup-restore-drill`).
  - Version-driven K3s and Argo CD upgrades.
  - `DOCKER_GID` discovery, and the Hub pulls and verifies signed images instead of building.
- **End-to-end tests:** Hub harness against the real broker, egress proxy and gVisor (`make e2e-hub`), Spoke PSA/CI/admission/NetworkPolicy proofs in kind (`make e2e-spoke`), and an `e2e.yml` workflow.

### Changed & Fixed (Pre-Release VPS Readiness)
- **Headscale / Caddy Port Isolation:** Bound Headscale to `${HUB_PUBLIC_IP}:443` / `:3478` (`hub/.env.example`, `hub/compose.yaml`), freeing `${HUB_TAILNET_IP}:443` for Caddy internal TLS, and ignored generated `hub/headscale/config.yaml` in `.gitignore`.
- **Hermes Entrypoint & `/toolchains` Permissions:** Added `hub/images/hermes/entrypoint.sh` (`aitown-hermes-entrypoint`) to reconcile Factory profiles/plugins into `HERMES_HOME` on startup, wired optional `./hermes/.env`, and guarded root-only `chown` in `aitown-toolchains-sync`.
- **Dual-Stack Bootstrap & Unified Admin (`ops`):** Unified Ansible, Terraform, and `aitown host init` around `ops` with optional `admin_uid`, added IPv6 SSH bootstrap rate-limiting to `nftables.conf.j2`, added checksum-verified Argo CD bootstrap to `ansible/roles/k3s/tasks/main.yml`, and added `ansible-core`, `python3-debian`, and `/usr/local/bin/aitown` build to `bootstrap/install-vps-tools.sh`.
- **Public-Repo GitOps & SOPS Hub Env Conversion:** Normalized `PlanSetup` hashes across workstation/VPS paths, added `aitown gitops render` and `aitown gitops render-headscale`, and converted YAML `stringData`/`data` SOPS payloads to sorted `KEY=VALUE` streams for `hub-env` targets (added `secrets/examples/hub-core.example.yaml`).

### Fixed (`make validate` warnings and errors)
- **Local validation runs every verifier the way CI does:**
  - Before: step 7 of `make validate` aborted with `mise ERROR No version is set for shim: shellcheck`, skipped `ansible-lint`, `yamllint`, `gitleaks`, `trivy`, `osv-scanner` and `govulncheck` as "not installed", and the `kubeconform`/`actionlint` shims had the same no-version problem.
  - Now: `.mise.toml` declares `shellcheck`, `actionlint`, `yamllint` (1.33.0, the ubuntu-24.04 version), `ansible-lint` 26.11.1 (in its own venv with `ansible-core` 2.22.0, as CI runs it), `gitleaks`, `trivy`, `kubeconform`, `osv-scanner` and `govulncheck` at the versions CI pins, so `mise install` provides them. All nine run clean, and `REQUIRE_ALL_TOOLS=1 bash scripts/validate.sh scan` passes with no findings.
  - `need_or_skip` in `scripts/validate.sh` treats a mise shim with no active version as missing (SKIP locally, error under `REQUIRE_ALL_TOOLS=1`) instead of aborting on mise's own error.
  - `factory/tests/test_toolchain_pins.py` fails a PR that moves `.mise.toml` and `.github/actions/setup-scanners/action.yml` (or the `validate.yml` linter pins) apart, because Renovate does not track the CI side.
- **Linter findings the new tools surfaced:**
  - `.yamllint.yml` now complies with what `ansible-lint` requires (`comments-indentation` off, implicit and explicit octals forbidden); without it `ansible-lint` warned on every run.
  - `vmauth-ingest.yaml` writes `defaultMode: 288` (the same value as `0440`) because the stricter octal rule rejects the leading-zero form. Three lines over 180 characters in `aitown-alerts.yaml` and `ci-pod-hardening.yaml` are re-wrapped without changing the value (`>-` folded scalar and CEL inside `|` blocks).
  - The local `ansible-lint` run holds `cryptography` at 50.0.1 (51.x makes ansible-core print a DSA `CryptographyDeprecationWarning`) and sets `ANSIBLE_DEPRECATION_WARNINGS=false` on that one command in `scripts/validate.sh`, because ansible-core 2.22 warns about its own `oneline` and `tree` callbacks. Both are upstream noise; remove them when ansible-core stops emitting it.
- **Factory pytest ran with about 360 deprecation warnings:**
  - Cause: a `factory/.venv` that was not synced to `factory/uv.lock` (fastapi 0.115 and starlette 0.46 instead of the locked 0.166 and 1.10). On the locked versions the `asyncio.iscoroutinefunction` and `anyio.abc.BlockingPortal` warnings do not exist.
  - Fix: after `cd factory && uv sync --frozen --all-extras` the suite runs with no warnings. The `dev` extra moves from `httpx` to `httpx2`, because Starlette's `TestClient` deprecates `httpx`. No `filterwarnings` were added.

### Added (no hand-edited `config.yaml` in the VPS bring-up)
- **Before:** the deploy steps told the operator to open `~/.config/aitown/config.yaml` in an editor three times: after `aitown init` (domain, internal domain, both addresses, SSH user and key), after `host init` (`ssh_user` from `root` to `ops`) and after the tailnet came up (`hub.host` / `spoke.host` to the Headscale names). Every one of those edits could be mistyped, and `aitown init` silently overwrote a configured file when re-run.
- **Now:**
  - `aitown init --domain <d> --hub-host <h> --spoke-host <h> --ssh-user root [--ssh-key --provider --hub-vps-id --spoke-vps-id --dns-provider --zone-id --forge-provider --forge-org]` writes the file. The domain is named once and `internal_domain`, the Headscale URL, the Forgejo URL and the node names are derived. On a terminal, missing essentials are asked for; without a terminal the flags are all there is and the rest keeps its placeholder.
  - `aitown init` refuses to replace an existing file unless `--force` is given (it used to overwrite it).
  - `aitown config show|get|set` reads and changes values by dotted key (`hub.host`, `provider.hub_vps_id`, `dns.zone_id`, ...). `set` changes exactly the named keys and writes only when the whole result validates.
  - `aitown host init` sets `<target>.ssh_user` to the new admin user once the node is ready, and `aitown tailnet join` records the Hub's and the Spoke's tailnet IPv4 as `<target>.tailscale_ip` (the Spoke kubeconfig already read that field, which nothing filled before).
  - `aitown tailnet switch` moves `hub.host` / `spoke.host` to `hub.<internal_domain>` / `spoke.<internal_domain>`, and only when both nodes have a recorded tailnet IPv4 and each name resolves from the workstation to exactly that address (`--skip-dns-check` waives the lookup). It pins no SSH host key: `host-key trust` for the new names stays a manual, out-of-band step, done before the switch because every SSH command uses the new names afterwards.
  - A failed update after a successful `host init` or `tailnet join` only warns, with the exact `aitown config set` command to run.
  - The quickstart, bootstrap runbook, CLI reference (EN and PT-BR), the `aitown-bootstrap` skill, the capability manifest and the deploy roteiro use these commands.

### Added (register the VPS provider token once, let `init` read the VPS from the account)
- **Before:** after the config automation the operator still had to look up the two VPS ids and public IPs in the Hostinger panel and type them into `aitown init` / `aitown config set`.
- **Now:**
  - `aitown provider login hostinger [--token-stdin]` reads the API token from a hidden prompt (or standard input), verifies it with a read-only VPS listing and only then stores it in `credentials.env` (`0600`, next to `config.yaml`). The token is never a command-line argument, never printed and never written to `config.yaml`; a `HOSTINGER_API_TOKEN` in the environment wins over the file. The operator runs it in their own terminal, so an agent can use the token through `aitown` without ever seeing it.
  - `aitown init --discover` (and, on a terminal, `aitown init` whenever the addresses are not given; `--no-discover` opts out) reads the account and fills `provider.hub_vps_id`, `provider.spoke_vps_id` and the public IPv4 of both nodes. The interactive flow offers the hidden token prompt when none is stored. Values given as flags win.
  - Roles are decided by explicit ids first (flags or config), then a host name containing `hub`/`spoke`, then the single VPS left once one role is known. Two look-alike VPS are asked about on a terminal and are an error without one: discovery never guesses. Destroyed VPS are ignored; a VPS with no IPv4 is refused; Hub and Spoke cannot be the same VPS.
  - `aitown provider vps [--json]` lists the account and `aitown provider sync [--dry-run]` refreshes ids and IPs on an existing config; a node with a recorded `tailscale_ip` keeps its `host` (it was moved on by `tailnet switch`).
  - `aitown preflight` gains an advisory `provider_token` check (never blocks the bring-up) that reports whether the token is in the environment or the credentials file, never its value.
  - `HostingerClient.List` (`GET /api/vps/v1/virtual-machines`, bare array or `{"data": [...]}`), API error bodies truncated to 300 characters, and `VPSInfo` now carries plan, CPUs and memory.
  - Docs (EN and PT-BR), the `aitown-bootstrap` skill, the capability manifest and the deploy roteiro describe the flow.
- **Limits:** the listing was verified against the Hostinger OpenAPI document and a fake HTTP server, not against a live account. The token is stored in plain text at rest (`0600`), like the rest of `credentials.env`; Terraform still needs `HOSTINGER_API_TOKEN` exported in its own environment.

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
