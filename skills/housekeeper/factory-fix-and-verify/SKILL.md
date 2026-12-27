---
name: factory-fix-and-verify
description: "Surgical fix, security invariant, Hub-friendly verification, and PR rollout classification guide for riseon.aitown."
---

# Factory Fix & Verify

Use this skill when authoring a minimal root-cause fix on a `housekeeper/<short-slug>` branch inside an isolated git worktree.

## Hard Sandbox & Security Invariants

- **Worker sandboxes (`runsc`):** `/toolchains` is mounted read-only; writable caches belong in `/cache`; task workdirs must stay inside `/workspaces/<task-id>`.
- **Zero `docker.sock` exposure:** Never mount `/var/run/docker.sock` in Hermes, workers, or Housekeeper.
- **Credential boundaries:** Never place real LLM, Telegram, Woodpecker, or Firecrawl secrets in Hermes or `buildOMPChildEnv`. Never forward `TELEGRAM_BOT_TOKEN`, `CREDENTIALS_DIRECTORY`, or `SOPS_AGE_KEY_FILE` to `omp`; `AITOWN_HOUSEKEEPER_OPS_SOCK` and `AITOWN_HOUSEKEEPER_APPLY_SOCK` are socket paths and are allowed.
- **Controlled sockets:** `aitown-hk-inspect` stays read-only; `aitown-hk-ops` keeps a fixed allowlist (no container creation, no `eval`, no control-plane VPN restart).
- **Default egress:** Never add `github.com`, `githubusercontent.com`, or wildcards to `hub/sandbox/egress-allowlist.yaml` or `hub/hermes/egress-allowlist.yaml`.
- **Fetch provenance:** Any fetch-capable route in `hub/credential-gateway/routes.yaml` must keep `provenance` enforced.
- **Minimal Go dependencies:** Do not introduce new Go modules (Charm stack is restricted to `internal/setup/tui`).
- **No personal identifiers or secrets:** Never commit IPs, VPS IDs, private domains, tokens, or age keys.

## Shadow Fixture Rule (`internal/security/testdata/valid/`)

When editing files audited by `internal/security/` (for example `hub/compose.yaml`, `hub/credential-gateway/routes.yaml`, `egress-allowlist.yaml`, `factory/profiles/*/config.yaml`, `ansible/roles/hub_ops/tasks/housekeeper.yml`, `ansible/roles/hub_ops/files/aitown-hk-{inspect,apply,ops}`, `ansible/roles/hub_ops/files/aitown-housekeeper-shell`, `ansible/roles/hub_ops/templates/aitown-hk-*.socket.j2`, `ansible/roles/hub_ops/templates/aitown-housekeeper-bot.service.j2`, or `cmd/aitown/housekeeper_ops.go`):
- Check whether a mirrored file exists under `internal/security/testdata/valid/` and keep it synchronized if the check asserts on the new structure.
- Always keep `internal/security/` tests and `aitown security audit --static --json` passing.

## Memory-Conscious Verification on the Hub (`2560M` RAM / `1 vCPU`)

Run targeted checks first, then required suites:
1. Go changes:
   - `CGO_ENABLED=0 go vet ./...`
   - `CGO_ENABLED=0 go test ./internal/housekeeper/... ./cmd/aitown/...` (or the touched package; avoid heavy parallel race builds on the Hub unless needed)
2. Factory Python changes:
   - Targeted: `uv --directory factory run --frozen --extra dashboard --extra dev pytest tests/<matching>.py`
   - Full suite when editing shared modules: `uv --directory factory run --frozen --extra dashboard --extra dev pytest tests`
3. Security audit (mandatory):
   - `aitown security audit --static --json` (must report `"status": "success"`, `failed: 0`)
4. Documentation changes:
   - Keep `docs/en/` and `docs/pt-BR/` 1:1 synchronized (`diff -u <(cd docs/en && find . -type f | sort) <(cd docs/pt-BR && find . -type f | sort)`).

## Keep Tier E Out of the Diff

Never make cosmetic or unrelated comment edits in Tier E files unless the fix strictly requires them. A single Tier E path blocks the whole release, which then needs the workstation.

## CI Covers the Spoke E2E

GitHub Actions runs `spoke/tests/ci-psa-kind.sh` (job `spoke (CI path on kind)` of the `E2E` workflow) automatically on PRs that touch `spoke/**`. Once CI is green, do not ask the operator to run `kind` manually on a workstation.

## Closing a Fixed Defect Card

A `DF — …` card is concluded only when it reaches `done`. Conclude it with
`aitown housekeeper ops --local kanban-action factory <defect-id> approve_gate "<root cause, fix, verification>"`:
`approve_gate` promotes a `triage` card and completes it (`complete_task(force=True)`).

Never close a fixed defect with `archive`:

- `recover_blocked_cards` (`factory/plugin/gates_and_blockers.py`) resumes an affected product card only when its defect card is `done` — plus, for `needs_capability`/`policy_conflict`, a ready capability probe and a live re-check of the card's own requirements. An archived defect resumes nothing.
- `route_factory_defects` deduplicates only against **non-archived** defect cards (`find_card_by_key` and `_load_factory_defect_cards` filter `status != 'archived'`), so the still-blocked product card immediately raises a **duplicate** defect card carrying the same `factory-defect:<fingerprint>` idempotency key.

In non-interactive runs (`--auto`, Telegram `/work`) no mutation is allowed: report the exact `approve_gate` command for the operator instead of closing the card yourself.

## Mandatory Post-Merge Rollout Section in Every PR Body

Include a **Post-Merge Rollout** section classifying every changed file. Delivery is proactive: after the merge the Hub bot picks up the release (`/autoapply`, default ON on the Hub), auto-applies Tiers 0/A/B/C and sends the 1-tap Approver Bot prompt for Tier D. `/apply` or `aitown housekeeper apply` are the manual path (when auto-apply is off, or to retry).
- **Tier A (`factory/**` except `tests/`, `evals/`, `housekeeper-omp.yaml`):** Auto-applied (`hermes-bootstrap` + `hermes` recreate + `install_profiles.py check`).
- **Tier B (allowlisted bind-mounted `hub/` configs):** Auto-applied (recreates only the affected service).
- **Tier C (`cmd/aitown/`, `internal/` non-image packages, `skills/`, `ansible/roles/hub_ops/`, excluding secrets code):** Auto-applied (converges `hub_ops` + schedules delayed bot restart).
- **Tier D (Hub images and toolchains, `hub/compose.yaml`, `hub/.env.example`, lockfiles, all `spoke/**` except `spoke/tests/`, `internal/secrets/`, `cmd/aitown/secrets_*.go`):** One operator tap in the Approver Bot (sent automatically), or `aitown housekeeper apply` from the workstation. Spoke changes are published through GitOps with an immediate Argo CD hard refresh. Plain socket applies answer `approval_required`; `waiting_ci` means the signed images are not published yet and the bot keeps waiting silently.
- **Tier E (`secrets/` except `examples/`, `.sops.yaml`, Headscale config and ACL, gateway `routes.yaml`, `terraform/`, `bootstrap/`, host Ansible, unallowlisted `hub/`, unrecognized paths):** Blocked on the Hub; state the exact workstation step.
- **Tier 0 (docs, `factory/tests/`, `factory/evals/`, `housekeeper-omp.yaml`, `secrets/examples/`, `spoke/tests/`, `CHANGELOG.md`):** Sync-only; zero container restarts.
