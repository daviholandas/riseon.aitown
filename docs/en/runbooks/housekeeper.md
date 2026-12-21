[English](housekeeper.md) | [Português](../../pt-BR/runbooks/housekeeper.md)

# Housekeeper Runbook (Hub-Hosted `aitown-hk` + `omp`)

The Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) runs **24/7 directly on the Hub VPS host** under the unprivileged `aitown-hk` system user (`nologin`, zero `sudo`, zero `docker` group, zero `age` key). It adds **zero Hub Docker containers**, works even when your workstation is turned off or when `aitown-hermes` is down, and never touches your personal `~/.omp/agent` store or local checkout.

## Security Boundaries

- **Account isolation:** `aitown-hk` uses `/usr/sbin/nologin`, belongs to no privileged group (`docker`/`sudo`/`ops`/`root`), and cannot read `/opt/aitown/hub/.env` or `/etc/sudoers.d/`.
- **Read-only socket inspector:** All container health, Kanban defect reads, and redacted log tails go through `/run/aitown-hk-inspect/inspect.sock` (`0660 root:aitown-hk`), which allows only fixed read-only queries (`ps`, `health`, `spoke-health`, `defects`, `defect <id>`, `logs <container> [1..200]`) — zero mutating Docker verbs.
- **Credential isolation:** `secrets/hub-housekeeper.sops.yaml` streams to `/opt/aitown/hub/housekeeper/.env` (`0600 root:root`). `aitown-housekeeper-bot.service` reads it via systemd `LoadCredential=housekeeper.env:/opt/aitown/hub/housekeeper/.env`. `buildOMPChildEnv` strips `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, and `SOPS_AGE_KEY_FILE` before spawning `omp` or `git`.
- **Branch & PR-only enforcement:** A root-owned read-only `pre-push` hook blocks every push outside `refs/heads/housekeeper/*`. `aitown housekeeper setup` rejects GitHub PATs with `permissions.admin == true`. PRs are **never** approved or merged by the Housekeeper.
- **Systemd sandboxing:** `NoNewPrivileges=yes`, `CapabilityBoundingSet=`, `ProtectSystem=strict`, `ProtectHome=yes`, `PrivateDevices=yes`, `PrivateTmp=yes`, `ProtectProc=invisible`, `RestrictSUIDSGID=yes`, `RestrictNamespaces=yes`, `MemoryMax=2560M`, `CPUQuota=100%`.

## Prerequisites

- Hub converged with `hub_ops` Ansible role (installs checksum-verified `omp`, `gh`, `tmux`, shared read-only `go`/`uv`, `aitown-hk`, inspector socket, and systemd unit)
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

`factory/config/housekeeper-omp.yaml` pins deterministic roles and mutual cross-provider fallbacks between `minimax-code` and `zai` only, stateless execution (`memory.backend: "off"`, `autolearn.enabled: false`, `prewalk.enabled: false`), and Hub-VPS hardening and resource limits (`browser`/`computer`/`fetch`/`web_search`/`lsp`/`eval.autoProvision`/`telemetry.otlpExportEnabled`/`task.isolation` disabled, `task.maxConcurrency: 2`, `task.workerThreads: 2`, `astGrep`/`astEdit`/`security`/`bash.gitGuard`/`bashInterceptor`/`edit.enforceSeenLines`/`tools.abortOnFabricatedResult` enabled, `compaction.enabled: true`).

## Direct Access (Workstation & Mobile, Even When Laptop Is Off)

```bash
# Workstation: attach to the persistent Hub tmux + omp session
./bin/aitown housekeeper shell

# Mobile / Orca SSH directly over Tailscale (no workstation required)
ssh <hub-tailnet-host> -t "sudo /usr/local/sbin/aitown-housekeeper-shell"
```

## CLI ↔ Telegram Bot Parity

Sending `/start` (or plain text) opens an interactive panel with inline buttons (`callback_query`) matching the Factory bot template.

| CLI | Telegram Bot | Notes |
|---|---|---|
| `aitown housekeeper setup [--token-stdin] [--gh-token-stdin\|--no-gh-token] [--repo-url URL] [--chat-id ID] [--allowed-users IDS] [--apply] [--dry-run]` | *(configures Hub profile)* | Encrypts `secrets/hub-housekeeper.sops.yaml` and with `--apply` enables `aitown-housekeeper-bot.service` on Hub. |
| `aitown housekeeper shell` | *(interactive Hub tmux+omp)* | Direct SSH/PTY access to the isolated Hub `omp` session. |
| `aitown housekeeper login [provider]` | *(Hub omp auth)* | Authenticates providers in `/var/lib/aitown-housekeeper/.omp/agent`. |
| `aitown housekeeper models [args...]` | *(Hub omp catalog)* | Lists models available to the Hub Housekeeper. |
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict] [--local]` | `/status [hub\|spoke\|all]` | Remote SSH probes or local inspector socket probes (`--local` on Hub). |
| `aitown housekeeper defects [--all] [--local]` | `/defects [all]` | Reads Hub `factory` Kanban SQLite read-only with `[🔧 Trabalhar <id>]` buttons. |
| `aitown housekeeper logs <aitown-container> [--tail 80] [--local]` | *(CLI / omp tool)* | Returns redacted trailing logs (1–200 lines) for one managed container. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--local]` | `/work [defect-id \| --problem <desc> \| <text>] [--model <m>]` | From workstation, delegates over SSH to Hub `aitown-hk`; bot always runs `omp -p --no-session` inside an ephemeral git worktree. |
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
