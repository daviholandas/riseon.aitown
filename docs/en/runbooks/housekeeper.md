[English](housekeeper.md) | [Português](../../pt-BR/runbooks/housekeeper.md)

# Housekeeper Runbook (Hub-Hosted `aitown-hk` + `omp`)

The Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) runs **24/7 directly on the Hub VPS host** under the unprivileged `aitown-hk` system user (`nologin`, zero `sudo`, zero `docker` group, zero `age` key). It adds **zero Hub Docker containers**, works even when your workstation is turned off or when `aitown-hermes` is down, and never touches your personal `~/.omp/agent` store or local checkout.

## Security Boundaries

- **Account isolation:** `aitown-hk` uses `/usr/sbin/nologin`, belongs to no privileged group (`docker`/`sudo`/`ops`/`root`), and cannot read `/opt/aitown/hub/.env` or `/etc/sudoers.d/`.
- **Read-only socket inspector:** All container health, Kanban defect reads, and redacted log tails go through `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`), which allows only fixed read-only queries (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]`, `boards`, `cards <board> [all]`, `card <board> <id>`, `hermes-status`, `spoke-k8s`, `spoke-forge`, `spoke-ci`) — zero mutating Docker verbs.
- **Fixed-action ops socket:** `/run/aitown-hk-ops/ops.sock` (`0660 root:aitown-hk`) accepts only the actions listed under [Controlled operations](#controlled-operations). Operator confirmation before using it is a prompt rule, not a technical control (see [ADR-0013](../adr/ADR-0013-factory-housekeeper.md)).
- **Credential isolation:** `secrets/hub-housekeeper.sops.yaml` streams to `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` reads it via systemd `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env`. `buildOMPChildEnv` strips `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, and `SOPS_AGE_KEY_FILE` before spawning `omp` or `git`; only the socket paths are forwarded. This is environment scrubbing, not an access control: `omp` runs as the same user and could read the credential file.
- **Fixed-action post-merge applier:** `/run/aitown-hk-apply/apply.sock` (`0660 root:aitown-hk`) is separate from the read-only inspector and accepts only `plan`, `apply` or `apply-with-approval <40-hex-rev>`. It fetches `origin/main` into `/var/lib/aitown/deploy-repo` (`0700 root:root`, never reading the agent repo), enforces fast-forward ancestry, `flock` + 60s cooldown, applies only Tiers 0/A/B/C, answers `approval_required` to Tier D and blocks Tier E.
- **Operator-only Tier D:** two ways in. (1) A human uses `sudo` outside the sockets (`sudo aitown-hk-apply apply`, which is what `aitown housekeeper apply` does from the workstation); plain socket requests and `aitown-hk-ops` (which execs the applier as root, without `SUDO_USER`) are refused. (2) A tap in the dedicated [approver bot](#phone-approval-for-tier-d), whose token only root can read. The Housekeeper bot cannot carry it: every `aitown-hk` process (`omp` included) can read its token, and a token holder can read back the messages the bot sent.
- **Branch & PR-only enforcement:** A root-owned read-only `pre-push` hook blocks every push outside `refs/heads/housekeeper/*`. `aitown housekeeper setup` rejects GitHub PATs with `permissions.admin == true`. PRs are **never** approved or merged by the Housekeeper.
- **Systemd sandboxing:** `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M`, `CPUQuota=100%`.

## Prerequisites

- Hub converged with `hub_ops` Ansible role (installs checksum-verified `omp`, `gh`, `herdr`, `herdr-core`/`hc`, shared read-only `go`/`uv`, `aitown-hk`, inspector/ops/apply sockets, and systemd unit)
- Dedicated `@BotFather` bot (never reuse the Hermes Factory bot token)
- Optional fine-grained GitHub PAT scoped strictly to the repository (`Contents: Read/Write`, `Pull requests: Read/Write`, **no** Administration)

## Configure & Deploy (`setup --apply`)

```bash
# Interactive wizard: validates BotFather token via getMe, rejects Hermes bot reuse,
# validates optional non-admin GitHub PAT, auto-discovers chat_id and operator user ID,
# encrypts secrets/hub-housekeeper.sops.yaml in memory, registers `/` commands,
# streams Hub secrets, and enables/restarts aitown-housekeeper-bot.service on Hub.
./bin/aitown housekeeper setup --apply

# Preview without writing secrets or touching Hub
./bin/aitown housekeeper setup --dry-run

# Non-interactive bot token setup (never pass secrets as CLI flags)
printf '%s\n' "$BOT_TOKEN" | ./bin/aitown housekeeper setup --token-stdin --no-gh-token --chat-id <id> --allowed-users <uid> --repo-url https://github.com/<owner>/<repo>.git --apply
```

Credential resolution priority:
1. Systemd `$CREDENTIALS_DIRECTORY/housekeeper.env` (on Hub inside `aitown-housekeeper-bot.service`)
2. Environment variables (`AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` + `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID`)
3. `secrets/hub-housekeeper.sops.yaml` (fail-closed if present and invalid)
4. Legacy `secrets/housekeeper-bot.sops.yaml` (fail-closed if present and invalid)
5. Fallback `secrets/spoke-alertmanager.sops.yaml`

## Authenticate Factory Providers on the Hub (`login` & `models`)

The Hub Housekeeper maintains its **own** isolated `omp` credential store under `/var/lib/aitown-housekeeper/.omp/agent` — completely separate from your workstation's personal `omp`:

```bash
# Interactive login inside aitown-hk on the Hub
./bin/aitown housekeeper login
./bin/aitown housekeeper login anthropic

# List/search models available in the Hub Housekeeper store
./bin/aitown housekeeper models
./bin/aitown housekeeper models find minimax
```

`factory/config/housekeeper-omp.yaml` pins deterministic roles and mutual cross-provider fallbacks between `minimax-code` and `zai` only, stateless execution (`memory.backend: "off"`, `autolearn.enabled: false`, `prewalk.enabled: false`), and Hub-VPS hardening and resource limits (`fetch`/`web_search` enabled; `browser`/`computer`/`lsp`/`eval.autoProvision`/`telemetry.otlpExportEnabled`/`task.isolation` disabled, `task.maxConcurrency: 2`, `task.workerThreads: 2`, `astGrep`/`astEdit`/`security`/`bash.gitGuard`/`bashInterceptor`/`edit.enforceSeenLines`/`tools.abortOnFabricatedResult` enabled, `compaction.enabled: true`).

## Direct Access (Workstation & Mobile, Even When Laptop Is Off)

```bash
# Workstation: attach to omp in the persistent hc terminal (detach with ctrl+\; survives SSH drops)
./bin/aitown housekeeper shell

# omp directly on the SSH terminal, no multiplexer (omp flags go after `--`)
./bin/aitown housekeeper omp
./bin/aitown housekeeper omp -- --model zai/glm-5.4

# Full Herdr TUI session
./bin/aitown housekeeper shell --tui

# Mobile / Orca SSH directly over Tailscale (no workstation required)
ssh <hub-tailnet-host> -t "sudo /usr/local/sbin/aitown-housekeeper-shell"
```

## Controlled Operations

`inspect` is read-only; `ops` and `apply` mutate. On the workstation they go over SSH; inside `aitown-hk` add `--local`.

```bash
./bin/aitown housekeeper inspect boards
./bin/aitown housekeeper inspect card factory <task-id>
./bin/aitown housekeeper inspect spoke-k8s pods ci

./bin/aitown housekeeper ops restart-hermes
./bin/aitown housekeeper ops restart-service caddy
./bin/aitown housekeeper ops kanban-action factory <task-id> unblock "note"
./bin/aitown housekeeper ops kanban-switch factory
./bin/aitown housekeeper ops sandbox-prune
```

`restart-service` accepts `hermes`, `sandbox-broker`, `sandbox-egress-proxy`, `hermes-egress-proxy`, `credential-gateway`, `caddy`, `vmagent`, `komodo-core` and `komodo-periphery`. `kanban-action` accepts `unblock`, `archive`, `approve_gate`, `promote`, `reopen` (sends a card in review back with requested changes) and `conclude` (marks a factory defect card `done`, so recovery resumes the cards it tracks; needs a proof note and never completes product cards). `archive` refuses factory defect cards: an archived defect would orphan them. `ops apply-plan|apply` delegate to the applier below.

After a Hub upgrade, a running `hc` terminal keeps its old environment: end it with `hc kill housekeeper` or reboot before the next `shell`.

## Specialist Skills

`aitown housekeeper shell`, `aitown housekeeper omp` and `/work` all start `omp` with `--no-skills` and load strictly three focused skills from `skills/housekeeper/` (embedded in the CLI binary as fallback):
- **`factory-triage`:** read-only diagnosis map across the 4 Factory failure planes (Sandbox/Broker/Egress, Governance/Kanban/Installer, Credential Gateway/Hermes, CI/Delivery/GitOps).
- **`factory-fix-and-verify`:** security invariants, `internal/security/testdata/valid/` shadow fixture rule, low-RAM Hub verification commands, and mandatory Post-Merge Rollout tier in PR descriptions.
- **`hub-incident-recovery`:** playbooks for stopped containers, missing `aitown/sandbox-base:1.0.0`, disk pressure, and Spoke health probe failures.

`aitown-housekeeper-shell` also performs a best-effort fast-forward of `/var/lib/aitown-housekeeper/repo` when it is clean and on `main` so interactive sessions pick up merged skills and `housekeeper-omp.yaml` automatically.

## Post-Merge Apply (`aitown housekeeper apply` / `/apply`)

After reviewing and merging a PR to `main`, apply it on the Hub without touching `omp`:

```bash
# Preview the diff classification (zero mutations)
./bin/aitown housekeeper apply --dry-run

# Apply merged origin/main (from the workstation: Tiers 0/A/B/C/D; Tier E is always blocked)
./bin/aitown housekeeper apply
```

| Tier | Paths | Action on `apply` |
|---|---|---|
| **A — Factory runtime** | `factory/*` (except `tests/`, `evals/`, `housekeeper-omp.yaml`) | Sync `/opt/aitown`, recreate `hermes-bootstrap` (wait for exit 0), recreate `hermes`, run `install_profiles.py check`. |
| **B — Hub bind configs** | `hub/sandbox/egress-allowlist.yaml`, `hub/hermes/egress-allowlist.yaml`, `hub/caddy/Caddyfile`, `hub/monitoring/vmagent-scrape.yml`, `hub/komodo/resources.toml` | Sync `/opt/aitown`, recreate only the affected service(s). |
| **C — Hub ops / CLI** | `cmd/aitown/*`, `skills/*`, `ansible/roles/hub_ops/*`, `internal/*` (excluding image packages and secrets code) | Sync `/opt/aitown`, run `ansible-playbook --tags hub_ops`, schedule delayed bot restart (~3s). |
| **0 — Sync-only** | `docs/*`, `factory/tests/*`, `factory/evals/*`, `factory/config/housekeeper-omp.yaml`, `tests/*`, `.github/*`, `scripts/*`, `templates/*`, `secrets/examples/*`, `spoke/tests/*`, root config/doc files | Sync `/opt/aitown`, zero container restarts. |
| **D — Images / toolchains** (operator only) | `hub/images/*`, `cmd/{sandbox-broker,sandbox-egress-proxy,credential-gateway}/*`, `internal/{sandboxbroker,egressproxy,credgateway}/*`, `hub/sandbox/mise.toml`, `go.mod`, `go.sum` | `aitown setup hub-images-sync` (or `waiting_ci`), `make hub-images-pull`, `docker compose up -d`; `mise.toml` and `sandbox-base` also run `hub-toolchains-sync` and reprobe capabilities. |
| **D — Compose / lockfiles** (operator only) | `hub/compose.yaml`, `hub/.env.example`, `security/images.lock.yaml`, `security/artifacts.lock.yaml` | `make hub-images-pull`, `docker compose up -d`; `artifacts.lock.yaml` also converges `hub_ops`. |
| **D — Spoke GitOps** (operator only) | all `spoke/*` except `spoke/tests/*` | `aitown gitops publish` with `gitops.env`, immediate Argo CD hard refresh (best effort, needs `spoke-ops.env`), then `spoke-health`. |
| **D — Secrets code** (operator only) | `internal/secrets/*`, `cmd/aitown/secrets_*.go` | Sync `/opt/aitown`, run `ansible-playbook --tags hub_ops` (rebuilds the Hub CLI), schedule delayed bot restart. |
| **E — Workstation only** | `secrets/*` (except `secrets/examples/*`), `.sops.yaml`, `hub/headscale/{config.yaml.tmpl,acl.hujson}`, `hub/credential-gateway/routes.yaml`, other unallowlisted `hub/*`, `terraform/*`, `bootstrap/*`, `ansible/{hub,spoke}.yml`, `ansible/group_vars/*`, `ansible/roles/{base,nftables,tailscale,docker_gvisor,k3s,spoke_ops}/*`, any unrecognized path | **Blocked** everywhere. |

Before any Tier D mutation the applier extracts the target commit and requires `aitown security audit --static` to pass on it. A failed rollout keeps the previous `/opt/aitown/.aitown-revision`, so `apply` can be retried.

- `waiting_ci`: `hub-images.yml` has not published every signed image of the target commit. Nothing was modified; run `apply` again later.
- `approval_required`: a plain socket apply hit Tier D, the approver bot is not usable, or `origin/main` moved. Use the approval button or run `aitown housekeeper apply` from the workstation.
- `denied` / `approval_expired`: the operator refused, or did not answer in 120s. Nothing was modified.
- **Spoke publishes** need the optional root-only profile `hub-gitops-publisher` (`secrets/hub-gitops-publisher.sops.yaml`, streamed by `aitown secrets apply` to `/opt/aitown/hub/housekeeper/gitops.env`, `0600 root:root`; give the fine-grained token only `Contents: Read/Write` on the private overlay repository). Without it the status is `blocked` and nothing is modified.
- The audit and the image verification use the installed `/usr/local/bin/aitown`. When a merge also adds audit rules or commands the installed binary lacks, converge the Hub first (`aitown setup --role hub`).

## Phone approval for Tier D

Optional. Without it, Tier D is applied from the workstation or over SSH.

1. Create a third bot with `@BotFather`, used only to approve (never the Hermes or Housekeeper bot), and send it `/start`.
2. Encrypt `secrets/hub-apply-approver.sops.yaml` from `secrets/examples/hub-apply-approver.example.yaml` (`APPROVER_TELEGRAM_BOT_TOKEN`, `APPROVER_TELEGRAM_CHAT_ID`, `APPROVER_TELEGRAM_ALLOWED_USERS`) and run `aitown secrets apply`. It lands in `/opt/aitown/hub/housekeeper/approver.env` (`0600 root:root`) and is never a `LoadCredential`.
3. With auto-apply on, the request is sent by itself after a Tier D merge. Otherwise tap **Aprovar Faixa D** on the release alert, or send `/apply` in the Housekeeper bot and tap it.
4. The approver bot shows the commit, its subject and the Tier D files. Tap **Autorizar** or **Recusar** within 2 minutes; the Housekeeper bot reports the result.

The applier (root) sends the message and polls `getUpdates` itself for the length of that request, so there is no extra daemon. The buttons carry a single-use 96-bit nonce that is never stored or printed. Only the listed user IDs in that chat count, at most one request per 60s is sent, and the approval covers only the commit shown: if `origin/main` moved, nothing is applied. Tier E stays blocked, and a configured token equal to the Housekeeper's is refused. The rollout runs inside the apply socket unit (`ProtectHome=yes`), so images in a private registry need the workstation path.

## Proactive Defect Watch and `/autowork`

The Hub bot watches the `factory` board and the Hub containers through the read-only inspector, so you learn about a problem without asking.

- **Interval:** `--watch-interval`. With `--local` (the Hub service) it defaults to `AITOWN_HOUSEKEEPER_WATCH_INTERVAL` or `2m`; `0` disables it. Without `--local` it stays off unless the flag is passed.
- **Alerts:** one per new open defect (with `🔧 Corrigir agora`, `📋 Ver defeitos` and the Auto-work toggle) and one per newly stopped container. A resolved defect or recovered container alerts again if it recurs. Successful init containers (`aitown-hermes-bootstrap`, `aitown-sandbox-toolchains-init` with `Exited (0)`) are ignored.
- **Restarts:** seen defect IDs (up to 200) persist in `autowork.json` (`0600`) and are pruned once resolved, so a bot restart (including the one `/apply` schedules) neither alerts nor starts them again. A `/work` interrupted by the restart is not relaunched: use `/work <id>`. Stopped containers are remembered in memory only, so one still stopped is alerted again after a restart.

`/autowork on|off|status` (or the inline button) controls whether a new defect also starts `/work`. It is **off** by default; `--auto-work` or `AITOWN_HOUSEKEEPER_AUTO_WORK=1` changes the initial state. The toggle is saved in `/var/lib/aitown-housekeeper/autowork.json` (`0600`) and the saved value wins over the flag and variable.

Safety limits, also with Auto-work on:

- PR-only on `housekeeper/*`; the Housekeeper never approves or merges.
- Never auto-starts a defect with `Responsável: operator` (such as `ci_repo_not_activated`) or `Categoria: needs_credential`, nor a card that lacks either line (such as a manually written one).
- At most one job at a time (`/work` or `/apply`). Defects first seen while a job runs, and extra ones found in the same tick, are alerted but **not queued**: start them with the button or `/work <id>`.
- `/autowork off` does not stop a running job; use `/cancel`.

## Proactive Post-Merge Delivery and `/autoapply`

On every watcher tick (same interval as the defect watch; a failed defect read does not stop it) the bot asks the applier for the plan of `origin/main`, so a merge is delivered without you running anything.

| Plan | Auto-apply ON | Auto-apply OFF |
|---|---|---|
| Tiers 0/A/B/C | Applies it and reports the result | One alert with `🚀 Aplicar agora`, `📋 Ver plano` and the toggle |
| Tier D | Sends the 1-tap prompt to the [approver bot](#phone-approval-for-tier-d) | One alert with `🔐 Aprovar Faixa D`, `📋 Ver plano` and the toggle |
| Tier E (`blocked`) | One alert listing up to 10 blocked files | Same |
| `waiting_ci` | Silent; checked again on the next tick | Same |

`/autoapply on|off|status` (or the inline button) changes the mode. With `--local` (the Hub service) it is **on** by default; `--auto-apply=false` or `AITOWN_HOUSEKEEPER_AUTO_APPLY=0|false` changes the initial state (`1|true` turns it on elsewhere; any other value is an error). The toggle is saved in `autowork.json` (`0600`) and the saved value wins over the flag and variable.

- **Once per commit:** `handled_release_rev` is saved in `autowork.json` before anything is applied, requested or alerted, so restarts, refusals, expirations and failures never loop. To retry the same commit, use `/apply`. Turning auto-apply on does not revisit a commit already alerted: use its button. The record is cleared once the Hub is up to date.
- **One job at a time:** while a `/work` or `/apply` runs, the release waits for a later tick.
- A Tier D prompt needs the approver bot; without it the result is `approval_required` and you apply from the workstation.

## CLI ↔ Telegram Bot Parity

Sending `/start` (or plain text) opens an interactive panel with inline buttons (`callback_query`) matching the Factory bot template.

| CLI | Telegram Bot | Notes |
|---|---|---|
| `aitown housekeeper setup [--token-stdin] [--gh-token-stdin\|--no-gh-token] [--repo-url URL] [--chat-id ID] [--allowed-users IDS] [--apply] [--dry-run]` | *(configures Hub profile)* | Encrypts `secrets/hub-housekeeper.sops.yaml` and with `--apply` enables `aitown-housekeeper-bot.service` on Hub. |
| `aitown housekeeper shell [--direct\|--tui]` | *(interactive Hub `omp`)* | Persistent `hc` terminal; `--direct` runs plain `omp`, `--tui` opens Herdr. |
| `aitown housekeeper omp [-- args...]` | *(interactive Hub `omp`)* | `omp` on the SSH PTY with no multiplexer. |
| `aitown housekeeper inspect <cmd> [args...] [--local]` | *(CLI / omp tool)* | Read-only inspector commands. |
| `aitown housekeeper ops <cmd> [args...] [--local]` | *(CLI / omp tool)* | Fixed-action Factory operations. |
| `aitown housekeeper login [provider]` | *(Hub omp auth)* | Authenticates providers in `/var/lib/aitown-housekeeper/.omp/agent`. |
| `aitown housekeeper models [args...]` | *(Hub omp catalog)* | Lists models available to the Hub Housekeeper. |
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict] [--local]` | `/status [hub\|spoke\|all]` | Remote SSH probes or local inspector socket probes (`--local` on Hub). |
| `aitown housekeeper defects [--all] [--local]` | `/defects [all]` | Reads Hub `factory` Kanban SQLite read-only with `[🔧 Trabalhar <id>]` buttons. |
| `aitown housekeeper logs <aitown-container> [--tail 80] [--local]` | *(CLI / omp tool)* | Returns redacted trailing logs (1–200 lines) for one managed container. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--local]` | `/work [defect-id \| --problem <desc> \| <text>] [--model <m>]` | From workstation, delegates over SSH to Hub `aitown-hk`; bot always runs `omp -p --no-session` inside an ephemeral git worktree. |
| `aitown housekeeper apply [--dry-run\|--plan] [--local]` | `/apply [plan\|--yes]` | Plans or applies merged `origin/main` changes on the Hub (Tiers 0/A/B/C; Tier D operator only, from the workstation; Tier E blocked). Telegram `/apply` shows the plan with a 2-step confirmation button, replaced for Tier D by the approval button. |
| `aitown housekeeper bot [--auto-apply]` | `/autoapply [on\|off\|status]` | Toggles proactive delivery of merged releases (default ON with `--local`). |
| `aitown housekeeper bot [--watch-interval 2m] [--auto-work]` | `/autowork [on\|off\|status]` | Toggles the automatic PR-only `/work` for new eligible defects. |
| *(job control)* | `/cancel` | Cancels an active `/work` execution cleanly. |
| `aitown housekeeper notify --event start\|problem\|solution\|pr --title "<t>" [--body "<b>"] [--pr <url>] [--dry-run]` | `/notify <event> <title> [\| <body> [\| <pr_url>]]` or flag style | Redacts secrets and escapes HTML before sending. |
| `aitown housekeeper bot [--local] [--dry-run]` | *(Hub systemd service)* | Refuses to poll outside `--local`/Hub mode (unless `--dry-run`) to prevent workstation coupling. |

## Verification

```bash
./bin/aitown housekeeper bot --dry-run --json
./bin/aitown housekeeper status --target hub --json
./bin/aitown housekeeper logs aitown-hermes --tail 40
./bin/aitown security audit --full --json   # verifies sec-hub-housekeeper-isolation & rt-hub-housekeeper
```
