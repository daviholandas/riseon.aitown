[English](ADR-0013-factory-housekeeper.md) | [Português](../../pt-BR/adr/ADR-0013-factory-housekeeper.md)

# ADR-0013: Factory Housekeeper — Hardened Hub-Hosted `aitown-hk` + `omp` Agent (24/7, Zero Workstation Coupling)

- **Status:** Accepted (supersedes both the 5-container Hub daemon stack and the workstation-only bot)
- **Scope:** `ansible/roles/hub_ops/{tasks/housekeeper.yml,files/aitown-hk-inspect,files/aitown-housekeeper-shell,files/aitown-hk-pre-push,templates/aitown-hk-inspect.*,templates/aitown-housekeeper-bot.service.j2}`, `security/artifacts.lock.yaml`, `skills/aitown-housekeeper/SKILL.md`, `factory/config/housekeeper-omp.yaml`, `internal/housekeeper/{defects,inspect,telegram,prompt,bot,setup}.go`, `cmd/aitown/housekeeper_ops.go`, `internal/security/{hubchecks,runtime}.go`, `secrets/examples/hub-housekeeper.example.yaml`, `.github/CODEOWNERS`

## Context

Factory product agents (`architect-lead`, `engineer`, `reviewer`) must never modify their own guardrails, CI workflows, Hub Compose stack, or Spoke policies. When a product card stalls on a structural defect (`DF — …` on the Hub `factory` Kanban board) or a Hub container stops (for example `aitown-hermes` or `aitown-caddy`), an outside-in fixer is needed.

Two earlier designs proved unsatisfactory:
- The **5-container Hub Compose stack** (~23k LOC, 2 extra images, 5 SOPS profiles) could not recover a stopped `aitown-hermes`, had unverified egress flaws, and added heavy maintenance burden.
- Running the **Telegram bot and `omp` on the operator's workstation** removed Hub overhead but coupled factory incident recovery to the operator's laptop being powered on, collided with the personal `~/.omp/agent` store, and mutated the operator's local checkout.

## Decision

Run a **lean, security-hardened Housekeeper 24/7 directly on the Hub VPS host** under an isolated unprivileged account (`aitown-hk`), with zero Docker containers added to `hub/compose.yaml` and zero workstation coupling:

1. **Unprivileged host account (`aitown-hk`).** System user with `/usr/sbin/nologin`, **zero** `sudo`, **zero** `docker`/`ops`/`root` groups, and no `age` private key. All toolchains (`omp` v19.8.6, `gh` v2.106.1) are checksum-verified from `security/artifacts.lock.yaml`, plus shared read-only `go` and `uv` symlinked into `/usr/local/bin`.
2. **Socket-activated strictly read-only inspector (`aitown-hk-inspect.socket`).** `aitown-hk` never invokes `sudo` or touches `/var/run/docker.sock`. Read-only probes (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]` with regex secret redaction) cross `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`). Mutating Docker verbs are structurally forbidden and audited by `sec-hub-housekeeper-isolation`.
3. **Systemd hardening + `LoadCredential`.** `secrets/hub-housekeeper.sops.yaml` (optional Hub profile in `internal/secrets/secrets.go`) streams to `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` reads it strictly through `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env` under `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M`, and `CPUQuota=100%`.
4. **Scrubbed `omp` env + ephemeral worktrees + `pre-push` hook.** `buildOMPChildEnv` passes an explicit allowlist environment to `omp` and git — `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, `SOPS_AGE_KEY_FILE`, and unrelated parent variables are never exposed. Every `/work` run executes inside a disposable detached git worktree under `/var/lib/aitown-housekeeper/worktrees/` with a root-owned read-only `pre-push` hook rejecting any push outside `refs/heads/housekeeper/*`.
5. **Direct workstation & mobile access.** From any workstation or Orca mobile terminal (even when the primary laptop is off), operators attach directly to the Hub's isolated `tmux` + `omp` session via `aitown housekeeper shell` (or `sudo /usr/local/sbin/aitown-housekeeper-shell`), manage Factory-only provider logins with `aitown housekeeper login|models`, or drive the 24/7 Telegram bot (`/start`, `/status`, `/defects`, `/work`, `/cancel`, `/notify`, `/help`).
6. **PR-only boundary.** The GitHub token validator (`ValidateHousekeeperGHToken`) rejects PATs with `permissions.admin == true`. The Housekeeper never approves or merges PRs; `.github/CODEOWNERS` and branch protection retain merge authority with the operator.
7. **Continuous audit enforcement.** Static check `sec-hub-housekeeper-isolation` (#32) and runtime probe `rt-hub-housekeeper` (#27) verify the `aitown-hk` boundary on every run.

## Consequences

- Zero workstation dependency: Telegram `/work` and incident recovery work 24/7 even when every operator laptop is powered off.
- Complete isolation between the operator's personal `omp` store / local checkout and the Factory Housekeeper.
- Zero extra Hub containers and no `docker.sock` or `sudo` granted to any agent account.
- Live Hub/Spoke mutations remain explicit operator SSH commands (the Housekeeper diagnoses read-only, opens PRs on `housekeeper/*`, and prints exact recovery commands for `ops`).
