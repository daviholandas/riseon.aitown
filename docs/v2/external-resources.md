# External resources: DNS, storage, watchdog and repository rules

What outside the two servers a reinstall needs. The servers themselves are installed by `aitown node install` (`bright-install.md`, `handover-install.md`). **Plan is always shown first and nothing is applied without the owner's go-ahead.** Existing objects are adopted with `import` blocks, never recreated.

Terraform manages only Cloudflare DNS/R2 and GitHub; it has no Hostinger provider and no server resource. The reinstall command lives in `terraform/reinstall-vps.sh` and is never part of `terraform apply`.

## Credentials

| Credential | Used by | Smallest scope |
| --- | --- | --- |
| `CLOUDFLARE_API_TOKEN` (Terraform) | `terraform/state.sh` | **Zone:Read** and **DNS:Edit** on the one zone; Account **Workers R2 Storage:Edit**. No Workers permission. |
| `CLOUDFLARE_API_TOKEN` (wrangler) | `watchdog/worker/deploy.sh` | **Workers Editor** scoped to the single watchdog Worker. No DNS or R2. Create the placeholder Worker once in the dashboard; a token that creates one needs Admin. |
| `HOSTINGER_API_TOKEN` | `terraform/reinstall-vps.sh` only | Hostinger API tokens inherit the account user's permissions and can expire; create a dedicated expiring token and rotate it. |
| `GITHUB_TOKEN` (Terraform) | GitHub provider | Fine-grained PAT limited to the factory repositories (this repository, `factory-ci`, `deploy`): **Administration: Read and write** and **Actions: Read** (to read the environments of a private repository); Metadata: Read is implicit. No product repositories. |
| `TF_STATE_AGE_KEY` | `terraform/state.sh` | Operator age private key on the workstation only. |
| SOPS watchdog secrets file | `watchdog/worker/deploy.sh` | Operator age key. Telegram alerts bot token (`sendMessage` only), owner chat id, `WATCHDOG_KEY_BRIGHT` and `WATCHDOG_KEY_HANDOVER` (distinct 32-byte lowercase hex each). Setup in `bright-watchdog.md`. |
| `image-signing` environment secrets | GitHub Actions only | Set in **Settings → Environments → image-signing** of each signing repository, never in Terraform state or repository secrets: `BRIGHT_COSIGN_KEY`/`BRIGHT_COSIGN_PASSWORD` for this repository; `FACTORY_COSIGN_KEY`/`FACTORY_COSIGN_PASSWORD` for `factory-ci`. |

Providers read `CLOUDFLARE_API_TOKEN` and `GITHUB_TOKEN` from the environment. No token is a Terraform variable or enters state.

`terraform/tokens.sh save` asks for the Terraform and Hostinger tokens without showing them and keeps them in one SOPS file outside the repository. `terraform/tokens.sh run <command>` gives each command only its own tokens:

```sh
export TF_STATE_AGE_KEY="$HOME/.config/sops/age/keys.txt"
terraform/tokens.sh save
terraform/tokens.sh run terraform/state.sh plan -var-file "$HOME/.config/aitown/terraform/terraform.tfvars"
```

## State

`terraform/state.sh` keeps state outside the repository and encrypted with age:

- `$TF_STATE_DIR/terraform.tfstate.age` (default `~/.config/aitown/terraform`) is decrypted only into a temporary directory on `/dev/shm`, removed on exit.
- After a run that changes state it is re-encrypted and copied to `$TF_STATE_BACKUP_DIR/terraform.tfstate.age` (default `~/.config/aitown/terraform-backup`). Plan-only commands (`plan`, `validate`, `show`, `output`, `state list/show/pull`, ...) and unchanged state never rewrite the encrypted file.
- If the backup directory is on the same filesystem as the state directory, the script prints a warning: that is not a second copy. Point `TF_STATE_BACKUP_DIR` at a synced or offline location.
- The private `terraform.tfvars` also stays outside the repository; pass it with `-var-file`.

```sh
export TF_STATE_AGE_KEY="$HOME/.config/sops/age/keys.txt"
terraform/state.sh plan -var-file "$HOME/.config/aitown/terraform/terraform.tfvars"
# review the plan, then:
terraform/state.sh apply -var-file "$HOME/.config/aitown/terraform/terraform.tfvars"
```

**Recovery:** copy the backup to `$TF_STATE_DIR/terraform.tfstate.age` and run `state.sh plan`; or, if both copies or the age key are lost, start with empty state and run `state.sh apply` with the private tfvars: the import blocks re-adopt every existing object by its ID without recreating anything. Never commit state or tfvars.

## DNS

Only the records in use today are managed, all DNS-only (`proxied = false`):

- `headscale.<domain>` (A/AAAA) → the **bright** role (TLS-ALPN-01 and DERP/3478).
- Each label in `public_product_sites` (`<label>.<domain>`, A/AAAA) → the **handover** role (Caddy TLS-ALPN-01).

Private names (`factory.<internal-domain>`, private product sites) stay in Headscale/MagicDNS, never in public DNS. `servers` maps a stable inventory name to `{ipv4, ipv6}`; `roles` maps each role to a server. Moving a role is changing one value in `roles`; record keys/names stay fixed and only `content` changes.

`dns_record_ids` holds existing Cloudflare record IDs (`headscale.a`, `headscale.aaaa`, `site.<label>.a`, `site.<label>.aaaa`). A record without an ID is created. **If a plan wants to create a record that already exists, its ID is missing.** No zone is managed or deleted.

## Backup storage

One R2 bucket per role (`backup_buckets`), with `prevent_destroy = true`: no plan can destroy a bucket or its objects through Terraform.

- Retention belongs to `restic forget --prune` alone. A restic repository shares `config`, `keys/*` and old packs between snapshots, so an age-based delete rule would destroy the whole backup.
- The lifecycle resource only aborts incomplete multipart uploads after 7 days. No lifecycle rule deletes objects.
- R2 object versioning is not exposed by the pinned Cloudflare provider (5.30.0). The provider also cannot import the lifecycle resource; the declared rules replace hand-made ones, so check them in the Cloudflare dashboard before applying.
- Restic S3 keys stay in the servers' Ansible secrets (one bucket key each, list/get/put/delete) and are never in Terraform state.

## Watchdog Worker

**Tool choice: wrangler.** The Worker is a multi-module Durable Object with SQLite migrations; wrangler is Cloudflare's tool for that format and is already pinned in `watchdog/worker/package.json`. Terraform's `cloudflare_workers_script` would store secret bindings in state and still need state protection, while wrangler sends secrets once over stdin, preserves the existing `Monitor` Durable Object state (`tag = "v1"`) and secrets across deployments, and gives one idempotent command.

`watchdog/worker/wrangler.toml` sets **both** origins and profiles by default (`bright,handover` / `bright:bright,handover:handover`) and silence detection. `watchdog/worker/deploy.sh` deploys from the repository: it validates the secret names, refuses an origin without its `WATCHDOG_KEY_<ORIGIN>` and refuses two origins sharing a key, pipes the SOPS-decrypted JSON on stdin to `wrangler secret bulk` (never to disk in clear or in arguments), then deploys with the private name. Secrets setup and the deploy command are in `bright-watchdog.md`.

**Deploy the Worker before a server reports a new target or origin**; the Worker refuses a whole report naming an unknown target. To add another origin, update `WATCHDOG_ORIGINS` and `WATCHDOG_PROFILES` in `wrangler.toml`, add its key to the encrypted secrets file, and run `deploy.sh`.

## GitHub environment and branch rules

Only the factory's own repositories are managed (`github_repositories`); product repositories own their rules and onboarding shows them (`verify / verify`, `security / security`, pull request, empty bypass list).

Per repository: `default_branch` (default `main`), `ruleset_name` (default `protect-main`), `ruleset_id` (0 creates a new ruleset, for a factory repository that has none today), `required_checks`, `strict_required_status_checks`, `image_signing_environment`, `signing_deployment_policy_id`, and `pull_request`: `dismiss_stale_reviews_on_push` (true), `require_code_owner_review` (false), `require_last_push_approval` (false), `required_approving_review_count` (0), `required_review_thread_resolution` (false), `allowed_merge_methods` (`merge`, `squash`, `rebase`), `required_reviewers` (empty; Team only).

Defaults suit a single owner: 0 approvals and no code owner review, stale reviews dismissed on push, empty bypass list, deletion and force-push blocked. Live pull_request parameters the pinned provider (v6.13.0) cannot express: `dismissal_restriction` and `require_extra_approval_for_unattributed_changes` (see GitHub's `repository-rule-pull-request` schema).

Secrets are never in state: set the Cosign key pairs in **Settings → Environments → image-signing → Environment secrets** in the UI (names in the table above). Import IDs: environment `<repo>:image-signing`; deployment policy from `GET /repos/{owner}/{repo}/environments/image-signing/deployment-branch-policies`; ruleset from `GET /repos/{owner}/{repo}/rulesets`. A repository with no ruleset sets `ruleset_id = 0` and gets `protect-main` created.

## Servers and reinstall

Terraform never touches a server: no provider, no resource, no token. The Hostinger public API can reinstall an existing VPS in place:
`POST /api/vps/v1/virtual-machines/{virtualMachineId}/recreate` with `template_id` and `ssh_keys`
([docs](https://docs.hostinger.com/api-reference/endpoints/vps/virtual-machine/recreate-virtual-machine),
[OpenAPI](https://developers.hostinger.com/openapi/openapi.json), `VPS.V1.VirtualMachine.RecreateRequest`).
It resets the VM and deletes snapshots. Hostinger documents that an OS change keeps the server's IP address ([Operating System & Templates](https://docs.hostinger.com/vps/operating-system): "What's kept: the server's IP address"); the script still reads the server again and warns if the address changed.

`terraform/reinstall-vps.sh` is a separate command, never part of `terraform apply`:

```sh
HOSTINGER_API_TOKEN=... terraform/reinstall-vps.sh \
  --id <vps-id> --name <server-hostname> --ssh-key-file ~/.ssh/aitown-ops.pub
```

It reads `GET /api/vps/v1/virtual-machines/{id}` first and prints the real hostname, plan, CPUs, memory, IPv4 and installed template. It stops if `--name` differs from the real hostname or `actions_lock` is locked. It finds the template by exact name through `GET /api/vps/v1/templates` (default `Ubuntu 26.04 LTS`, override with `--template-name`) and stops unless exactly one matches. It asks you to type the server's **real IPv4 address**, then sends `template_id` and `ssh_keys` (token read from stdin, never arguments), waits for the recreate action with a timeout (`--timeout`, default 900 s), reads the server again and prints its state and IPv4, warning if the address changed. After it succeeds: check the new SSH host key fingerprint on the provider console, update `servers` addresses/`roles` in the private tfvars if needed, and run `aitown node install <bright|handover>`.

## First adoption and manual steps

1. Copy `terraform/terraform.tfvars.example` to a private file and fill real values and existing IDs (DNS records; ruleset and deployment policy IDs; GitHub repositories).
2. Run `terraform/state.sh plan -var-file ...`; every existing object must show an import and no unexpected create/destroy/replace. A create of an existing DNS record means a missing ID.
3. Apply only after the owner's go-ahead.
4. Deploy the Worker (`watchdog/worker/deploy.sh`) before any server reports a new target, and set the `image-signing` environment secrets in the UI.

What still needs a person: tokens and private tfvars/import IDs, GitHub environment secrets, the one-time placeholder Worker, typed IPv4 confirmation and console host-key check on each reinstall, granting the GitHub App to product repositories and their own rulesets, and running `aitown node secrets` and `aitown node install`.

## Verification limits

Mocked-provider `terraform test`, `terraform/tests/policy_test.py`, `reinstall_test.py` and `state_test.py` prove the logic (role swap changes only addresses, no lifecycle delete and no bucket destroy, no server resource, imports complete, reinstall refusals and template/action flow, state warning and plan-only no-rewrite). They cannot prove the real account: the first real `plan` after filling the private tfvars must confirm import IDs, token scopes, GitHub live fields and hand-made lifecycle rules, and that no unexpected changes appear.
