[English](housekeeper.md) | [Português](../../pt-BR/runbooks/housekeeper.md)

# Housekeeper Runbook (Orca + `omp`)

The Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) runs directly on your workstation or in an Orca mobile terminal using `omp`. It uses **zero containers on the Hub** and works even when `aitown-hermes` is down.

## Prerequisites

- `omp` installed and authenticated on `PATH`
- Configured `aitown` SSH access to Hub (`aitown preflight`)
- `gh` authenticated for opening PRs (never approving/merging)
- Existing `secrets/spoke-alertmanager.sops.yaml` + local age key (or `AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` + `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID`) for Telegram notifications and the bot
- Optional `AITOWN_HOUSEKEEPER_TELEGRAM_ALLOWED_USERS` (comma-separated positive Telegram user IDs): required when `chat_id` is a group or channel; for a positive private DM `chat_id`, that user ID is authorized by default

## CLI ↔ Telegram Bot Parity

| CLI | Telegram Bot | Notes |
|---|---|---|
| `aitown housekeeper status [--target hub\|spoke\|all] [--strict]` | `/status [hub\|spoke\|all]` | Runs `readiness.Doctor` + Hub `docker ps -a` over SSH; bot also reports any active `/work` job. |
| `aitown housekeeper defects [--all]` | `/defects [all]` | Reads Hub `factory` Kanban SQLite read-only plus non-running Hub containers. |
| `aitown housekeeper work [defect-id] [--problem "..."] [--auto] [--model <m>] [--no-telegram]` | `/work [defect-id \| --problem <desc> \| <text>] [--model <m>]` | Bot always runs `omp -p --no-session` (`--auto`, PR-only, single concurrency lock). |
| *(job control)* | `/cancel` | Cancels an active `/work` execution cleanly. |
| `aitown housekeeper notify --event start\|problem\|solution\|pr --title "<t>" [--body "<b>"] [--pr <url>] [--dry-run]` | `/notify <event> <title> [\| <body> [\| <pr_url>]]` or flag style | Redacts secrets and escapes HTML before sending. |
| `aitown housekeeper --help` | `/help`, `/start` | Lists all available commands and usage examples. |

## Commands

```bash
# 1. Check Hub/Spoke readiness and Hub container states (works even if aitown-hermes is down)
./bin/aitown housekeeper status
./bin/aitown housekeeper status --target hub --strict --json

# 2. Inspect open factory defects and non-running Hub containers
./bin/aitown housekeeper defects
./bin/aitown housekeeper defects --all --json

# 3. Work a specific defect card (or omit ID to pick the highest-priority open defect)
./bin/aitown housekeeper work t_2a5edaea

# 4. Diagnose/recover a live incident (works even if aitown-hermes is down)
./bin/aitown housekeeper work --problem "aitown-hermes exited unexpectedly"

# 5. Non-interactive PR-only diagnosis (--auto forbids live VPS mutations)
./bin/aitown housekeeper work t_2a5edaea --auto

# 6. Send or preview a Telegram notification (redacts secrets automatically)
./bin/aitown housekeeper notify --event start --title "Investigating" --body "Checking Hub" --dry-run
./bin/aitown housekeeper notify --event pr --title "Fix ready" --body "Tests green" --pr "https://github.com/<owner>/<repo>/pull/<n>"

# 7. Run the workstation Telegram long-polling bot (1:1 CLI commands, zero Hub containers)
./bin/aitown housekeeper bot --dry-run --json
./bin/aitown housekeeper bot
```

## Running the Bot as a Workstation Service

Alertmanager only calls `sendMessage` and never polls `getUpdates`, so the workstation bot can safely reuse `secrets/spoke-alertmanager.sops.yaml` as long as only **one** `aitown housekeeper bot` process polls that token (Telegram returns HTTP `409` if two pollers run at once). Keep it running in an Orca terminal, or install an optional `systemd --user` unit pointing to `/path/to/bin/aitown housekeeper bot` with `WorkingDirectory` set to your repo checkout.

## Boundaries

- Live VPS mutations require operator confirmation inside the interactive Orca terminal (`--auto` and Telegram `/work` never mutate live VPSes).
- Telegram bot authorization is fail-closed: only messages from allowlisted positive user IDs matching the configured `chat_id` are processed; bots, unauthorized senders, wrong chats, and stale pre-boot messages are ignored silently.
- Repository fixes always go to `housekeeper/<slug>` and open a PR; the Housekeeper **never approves or merges** PRs.
- All Telegram messages redact tokens, PEM keys, age keys, and Bearer headers before sending.
