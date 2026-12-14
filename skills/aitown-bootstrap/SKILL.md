---
name: aitown-bootstrap
description: Bootstrap and release dual-VPS Hub and Spoke infrastructure safely from the workstation with any AI agent.
---

# AI Town Universal Agent Bootstrap & Release Protocol

Any agent (Claude, Codex, OpenCode, Antigravity, Hermes) or operator follows a single deterministic loop from a clean Git checkout on the workstation:

```bash
./bin/aitown release next --json
```

Inspect `step_id`, `actor`, `requires_tty`, `approval_gate`, `command`, and `blockers`, then act strictly according to `actor`:

1. **`"actor": "agent"` (non-secret automation):** execute `command` directly, then re-run `./bin/aitown release next --json`.
   - Typical steps: `repo.clean`, `audit.static`, `config.rendered` (`./bin/aitown configure render --write`), `gitops.published` (`./bin/aitown gitops publish --create-private --repo-url <https-url> --json`; add `--cloudflared` only for Cloudflare Tunnel mode, and use `release next --cloudflared` there), `release.drills` (`./bin/aitown release drill --target all --json`), `release.verify` (`./bin/aitown release check --json`).
2. **`"actor": "operator_terminal"` (TTY secrets, local `sudo`, or out-of-band provider console):** NEVER ask the operator to paste secrets, API tokens, or private keys into agent chat. Hand the operator the exact local terminal command (`aitown preflight --json`, `aitown configure`, `aitown configure host-key trust`, `aitown configure secrets init --bootstrap`, or `aitown configure secrets bootstrap-forgejo`).
3. **`"actor": "human_approval"` (SHA-256 approval gates):** run the dry-run preview (`aitown configure plan` or `aitown security lockdown-ssh --target all --dry-run --json`), present the sanitized summary and full 64-hex hash, and wait for explicit operator confirmation before running `--approve-plan <HASH>`.

## Security Invariants (Never Bypass)

- Keep `git status --short` clean: write rendered GitOps overlays (`aitown gitops publish`) to isolated temporary directories, never inside `riseon.aitown`.
- `aitown configure secrets init --bootstrap` requires a real local TTY (`requires_tty: true`), resolves signed `Hub Images` digests automatically, derives 4 segregated Restic repository paths from one S3 bucket, and encrypts `hub-core` + wave-1 profiles in memory.
- `--bootstrap` is a flag of `configure secrets init` and `secrets prepare` only; never pass it to `configure plan`, `apply` or `resume`.
- Deployment uses two separate SHA-256 approvals: first `configure apply` for the infrastructure (`DEPLOY_HASH`), which stops at `awaiting-forge-credentials` when the wave-2 profiles were deferred; then `aitown configure secrets bootstrap-forgejo` provisions the 4 segregated Forgejo bot users/tokens + Woodpecker OAuth2 app via API and encrypts wave-2 profiles; then `configure plan` -> `configure resume` proves disposable `runsc` gVisor worker isolation.
- Public SSH (`22/tcp`) lockdown (`SSH_HASH`) is a completely separate second approval executed over the Tailnet under a 120s host rollback timer, only after `configure verify` and `security audit --full` pass and the provider console is confirmed open.
- With `dns.provider=cloudflare`, the operator must export `CLOUDFLARE_API_TOKEN` in the shell that runs `configure plan`, `apply` and `resume`. Never ask for its value.
- Before the first connection the operator installs the workstation public key for the initial user on both VPS (SSH uses `BatchMode`), and keeps the Spoke provider firewall at `22/tcp` only (never public `443/tcp`).
- `release check` records the lockdown once it passes; run it after `lockdown-ssh --approve-plan`.
- After deployment the operator logs in `openai-codex` and `nous` in Hermes and allows their Telegram account (see `docs/en/runbooks/bootstrap.md`).
- Never consider release complete until `aitown release check --json` returns `"verified": true` and `aitown release drill --target all --json` succeeds on both Hub and Spoke.
