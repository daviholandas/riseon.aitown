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

## Mandatory Post-Merge Rollout Section in Every PR Body

Include a **Post-Merge Rollout** section classifying every changed file:
- **Tier A (`factory/**` except `tests/`, `evals/`, `housekeeper-omp.yaml`):** Operator runs `/apply` (Telegram) or `aitown housekeeper apply` after merge (`hermes-bootstrap` + `hermes` recreate + `install_profiles.py check`).
- **Tier B (allowlisted bind-mounted `hub/` configs):** Operator runs `/apply` or `aitown housekeeper apply` (recreates only the affected service).
- **Tier C (`cmd/aitown/`, `internal/` non-image packages, `skills/`, `ansible/roles/hub_ops/`):** Operator runs `/apply` or `aitown housekeeper apply` (converges `hub_ops` + schedules delayed bot restart).
- **Tier D (Hub images and toolchains, `hub/compose.yaml`, `hub/.env.example`, lockfiles, `spoke/` except the Tier E paths and `spoke/tests/`):** Only the operator can release it: `aitown housekeeper apply` from the workstation, or the button root sends through the separate approver bot (started from `/apply`). Plain socket applies answer `approval_required`; `waiting_ci` means the signed images are not published yet.
- **Tier E (`secrets/` except `examples/`, `.sops.yaml`, secrets code, Headscale config and ACL, gateway `routes.yaml`, Spoke admission/RBAC/PSA/projects/root application, `terraform/`, `bootstrap/`, host Ansible, unrecognized paths):** Blocked everywhere; state the exact workstation step.
- **Tier 0 (docs, `factory/tests/`, `factory/evals/`, `housekeeper-omp.yaml`, `secrets/examples/`, `spoke/tests/`, `CHANGELOG.md`):** Sync-only; zero container restarts.
