[English](ADR-0013-factory-housekeeper.md) | [Português](../../pt-BR/adr/ADR-0013-factory-housekeeper.md)

# ADR-0013: Factory Housekeeper — Agile Orca + `omp` Operator Agent (Zero Hub Containers)

- **Status:** Accepted (supersedes the earlier 5-container Hub daemon design)
- **Scope:** `skills/aitown-housekeeper/SKILL.md`, `internal/housekeeper/{defects,telegram,prompt,bot}.go`, `cmd/aitown/housekeeper_ops.go`, `.github/CODEOWNERS`

## Context

Factory product agents (`architect-lead`, `engineer`, `reviewer`) must never modify their own guardrails, CI workflows, Hub Compose stack, or Spoke policies. When a product card stalls on a structural defect (`DF — …` on the Hub `factory` Kanban board) or a Hub container crashes (for example `aitown-hermes` or `aitown-caddy`), an outside-in fixer is needed.

An earlier implementation ran five permanent Hub Compose containers (`housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy`, `housekeeper-scheduler`), a second `sandbox-broker` Unix socket, two extra Hub images, five SOPS profiles, and ~23k LOC of glue and audit mirrors. In practice it had severe flaws:
- It could **not** recover a crashed `aitown-hermes` container (it had no SSH or Docker access and depended on Hermes' plugin writer to publish defects).
- It rejected the operator's real workflow: launching `omp` quickly in an Orca terminal (workstation or mobile).
- It carried heavy unverified complexity (`housekeeper-api` had no egress to `api.github.com`, polling burned retry caps, `/retry` never reset counters).

## Decision

Replace the 5-container Hub daemon stack with a lean **Orca + `omp` Housekeeper** run from the workstation (or any Orca mobile terminal):

1. **Zero Hub containers, zero extra SOPS profiles.** No `housekeeper-*` Compose services, images, networks, volumes, broker sockets, or dedicated static-audit mirrors exist.
2. **Direct read-only Hub inspection (`internal/housekeeper/defects.go`).** `aitown housekeeper status`, `defects`, and `work` query Hub/Spoke readiness probes and the Hub `factory` Kanban SQLite database read-only directly inside the `aitown-hub_hermes-home` Docker volume over pinned SSH, plus `docker ps -a`. It works **even when `aitown-hermes` is down**.
3. **Interactive Orca + `omp` by default (`cmd/aitown/housekeeper_ops.go`).** `aitown housekeeper work [defect-id]` or `--problem "<incident>"` launches `omp` with the embedded `skills/aitown-housekeeper/SKILL.md` and live Hub container state (`--auto` runs `omp -p --no-session` and forbids live VPS mutations).
4. **Telegram notifications and 1:1 bot via the existing alerting bot (`internal/housekeeper/{telegram,bot}.go`).** `aitown housekeeper notify --event start|problem|solution|pr` redacts secrets, escapes HTML, and reuses `secrets/spoke-alertmanager.sops.yaml` (or optional `AITOWN_HOUSEKEEPER_TELEGRAM_BOT_TOKEN` / `AITOWN_HOUSEKEEPER_TELEGRAM_CHAT_ID` env overrides). `aitown housekeeper bot` runs long-polling (`getUpdates`) strictly on the workstation with fail-closed operator allowlisting (`AITOWN_HOUSEKEEPER_TELEGRAM_ALLOWED_USERS`, or a positive private DM `chat_id` by default), exposing `/status`, `/defects`, `/work` (always `--auto`, PR-only, single concurrency lock), `/cancel`, `/notify`, and `/help`.
5. **PR-only boundary.** The Housekeeper branches `housekeeper/<slug>`, runs `make cli-test`, `make factory-test`, and `./bin/aitown security audit --static --json`, and opens a PR with `gh pr create`. It **never approves or merges**; `.github/CODEOWNERS` and branch protection keep merge authority with the operator.

## Consequences

- Removed 5 Hub containers, 2 CI images, 5 SOPS profiles, 10 `sec-hk-*` audit checks + 14 shadow fixtures, and >22k LOC of maintenance burden.
- Incident recovery works even when Hermes or Caddy is stopped.
- The operator keeps a single fast mental model across workstation and Orca mobile with Telegram updates on `start`, `problem`, `solution`, and `pr`.
- Background unattended execution while the workstation is completely offline is intentionally traded away in favor of simplicity and live reliability.
