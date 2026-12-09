[English](secrets.md) | [Português](../../pt-BR/runbooks/secrets.md)

# Runbook: SOPS & age Secrets Lifecycle

**AI Town** follows a strict **workstation-only decryption model**. No `age` private key, Vault master key, or plaintext secret file is ever stored in Git or provisioned onto either VPS.

## 1. Core Security Rules

- Only `.sops.yaml` files encrypted with `age` recipients (`$SOPS_AGE_RECIPIENTS`) may live in source control.
- `.sops.yaml` rules enforce encryption of `data`, `stringData`, and secret payload fields while keeping Kubernetes metadata keys readable for GitOps structure checks.
- Decryption occurs strictly on the operator workstation (`~/.config/sops/age/keys.txt`), and plaintext payloads are streamed over `StrictHostKeyChecking=yes` SSH into temporary memory-backed targets or `kubectl apply -f -` (`aitown secrets apply`).
- CI and local validation enforce `sec-sops-rules` and `sec-no-plaintext-keys` via `aitown security audit --static`.

## 2. Workstation Setup & Key Hygiene

Back up `~/.config/sops/age/keys.txt` to an offline password manager or hardware-backed storage. Extract the public recipient into your environment before encrypting files:

```bash
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

Never commit `keys.txt` or `AGE-SECRET-KEY-*` anywhere inside the repository or container images.

## 3. Importing and Rotating Secrets

Use the `aitown secrets` command group to manage secret profiles without leaving plaintext artifacts behind:

1. Prepare the temporary secret value outside the repository (or pipe directly from a password manager). Templates live in `secrets/examples/` (including `hub-core.example.yaml` and `hermes-runtime.example.yaml`; Hub profiles authored in Kubernetes `stringData` YAML are converted automatically to Docker Compose `KEY=VALUE` `.env` format during `aitown secrets apply`).
2. Import and encrypt it into the SOPS store:

```bash
./bin/aitown secrets import-file <profile> --source /path/to/plaintext.yaml
```

3. Verify the encrypted file only exposes metadata and `ENC[AES256_GCM,...]` payloads.
4. Stream updated secrets to the live Hub and Spoke hosts:

```bash
make secrets-apply
```

## 4. Rotating the `age` Recipient Key

If an operator workstation is decommissioned or compromised:

1. Generate a new `age` keypair on the clean workstation (`age-keygen`).
2. Update `.sops.yaml` with the new public recipient and remove the old recipient.
3. Re-encrypt every `*.sops.yaml` file using `sops updatekeys`.
4. Rotate all underlying credentials (Cloudflare API token, Forgejo/Woodpecker OAuth/agent secrets, Grafana admin password, Hermes model/forge tokens) and re-run `make secrets-apply`.
5. Run `./bin/aitown smoke` and `./bin/aitown security audit --static`.

## 5. Emergency Secret Audit

If you suspect accidental plaintext exposure in the working tree:

```bash
./bin/aitown security audit --static --repo . --json
make validate
```

Fix or revoke any flagged material immediately before staging or committing changes.

## 6. Per-Role Forge Tokens, Scopes and Rotation

The factory acts on the forge with three bot identities so that separation of duties holds at the credential level, not only in prompts. Create three Forgejo bot users (never use a human or admin account) and issue one access token per bot:

| Variable | Bot | Token scopes | Repository permission | Must be able to |
|---|---|---|---|---|
| `AITOWN_FORGEJO_LEAD_TOKEN` | lead bot | `read:repository`, `read:issue`, `write:issue` (issues/labels/comments), `read:user` | Read | Read repos, manage issues and labels, read commit statuses and CI status. Never push or merge. |
| `AITOWN_FORGEJO_ENGINEER_TOKEN` | engineer bot | `read:repository`, `write:repository`, `write:issue` | Write, but **not** in any approvals/merge whitelist and not an admin/owner | Push `feat/*` and `fix/*` branches, open PRs, comment. Cannot merge, approve, change branch protection or write commit statuses. |
| `AITOWN_FORGEJO_REVIEWER_TOKEN` | reviewer bot | `read:repository`, `write:issue` (comments only) | Read (add as a collaborator with Read) | Read code and PRs and post review comments. Cannot push. |
| `AITOWN_WOODPECKER_TOKEN` | CI read user | Woodpecker personal token of a read-only user | Read | Used only by the plugin in Hermes for CI status. Never forwarded into a sandbox. |

GitHub adapter (optional): `AITOWN_GITHUB_LEAD_TOKEN`, `AITOWN_GITHUB_ENGINEER_TOKEN`, `AITOWN_GITHUB_REVIEWER_TOKEN`, fine-grained or App tokens scoped to the target repositories with `Contents: read` (engineer: `read and write`), `Pull requests: write` (engineer) / `read` (lead, reviewer), `Issues: read and write`, `Checks`/`Commit statuses: read`; never `Administration`.

Rules:

1. Put the tokens in `secrets/hermes-runtime.sops.yaml` (template: `secrets/examples/hermes-runtime.example.yaml`) and apply with `aitown secrets apply --target hub`. The legacy shared `AITOWN_FORGEJO_TOKEN` is a deprecated plugin-only fallback (it logs a warning, is never forwarded into sandboxes); delete it after migrating.
2. Harden every target repository from the workstation with an admin token, listing the humans who may approve and merge and the bot accounts that must never do so:
   `aitown repo harden <owner>/<repo> --url https://forge.example.com --approvals-whitelist-users maintainer-a --merge-whitelist-users maintainer-a --agent-bots lead-bot,engineer-bot,reviewer-bot --checks verify [--require-signed-commits]`
3. The sandbox provider forwards the engineer or reviewer token as `AITOWN_FORGEJO_TOKEN` (and `GITHUB_TOKEN` for GitHub) inside that role's sandbox only; sandboxes reach Forgejo through `allowed_tailnet_hosts` in `hub/sandbox/egress-allowlist.yaml`.
4. **Rotation:** rotate each token independently (at least every 90 days and immediately after a suspected prompt-injection incident): create the new token on the bot account, update the SOPS file, `aitown secrets apply --target hub`, restart Hermes (`docker compose up -d hermes`), verify with `aitown doctor`, then revoke the old token in Forgejo. Ephemeral sandboxes pick up the new value on their next exec.
5. **Verification:** the engineer token must get `403` on `POST /repos/<owner>/<repo>/pulls/<n>/merge` and on `/branch_protections`; the reviewer token must get `403` on `git push`; the Lead token must get `403` on any write to contents.

Known limitation and follow-up: one Hermes container still carries all three role tokens in its environment (the plugin needs the acting role's token in-process). A per-profile secret store (profile `.env` files or a credential broker) would remove that; until then the sandbox and the guards keep tokens away from model-controlled execution.

## Related Documentation

- [Security Model](../security-model.md)
- [CLI Reference](../cli-reference.md)
- [Recovery Runbook](recovery.md)
