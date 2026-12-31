# External resources: DNS, storage, watchdog and repository rules

Everything outside the two servers that a reinstall needs: public DNS records, backup buckets, the watchdog Worker, GitHub environment/rules and the existing VPS records. The servers themselves are installed by Ansible (`docs/v2/bright-install.md` and `docs/v2/handover-install.md`).

**Plan is always shown first. Nothing is applied without the owner's go-ahead.** Existing resources are adopted with `import` blocks and never recreated.

| Area | In code | Still needs a person |
| --- | --- | --- |
| DNS | `terraform/` (`cloudflare_dns_record.records`) | Fill the existing record IDs and addresses in private tfvars |
| Backup buckets | `terraform/` (`cloudflare_r2_bucket.backup`, `cloudflare_r2_bucket_lifecycle.backup`) | Bucket names and Cloudflare token |
| Watchdog Worker | `watchdog/worker/wrangler.toml`, `watchdog/worker/deploy.sh` (wrangler) | One-time placeholder Worker, SOPS secrets file, Worker token |
| GitHub | `terraform/` (`github_repository_environment.image_signing`, `github_repository_ruleset.default_branch`) | Environment secrets (never in state), import IDs |
| Servers | `terraform/` imports the VPS as a guard; reinstall is `terraform/reinstall-vps.sh` | Typed confirmation, provider console host-key check, Ansible |

## Files

| Path | Content |
| --- | --- |
| `terraform/main.tf` | DNS records, R2 buckets and lifecycle, Hostinger VPS imports, GitHub environment and rulesets, all import blocks |
| `terraform/variables.tf` | Private inputs: addressing, roles, buckets, import IDs, GitHub factory repositories and branch rules |
| `terraform/outputs.tf` | Effective role addresses, DNS records, buckets, servers and managed repositories |
| `terraform/state.sh` | Runs Terraform with an age-encrypted state outside the repository and keeps a second copy |
| `terraform/reinstall-vps.sh` | Separate, confirmed VPS reinstall via the Hostinger API (never part of `terraform apply`) |
| `terraform/terraform.tfvars.example` | Example private variables (`octo-org/example`, `example.com`, `203.0.113.0/24`) |
| `terraform/tests/external.tftest.hcl` | Mocked-provider plan tests: adoption and role swap |
| `terraform/tests/policy_test.py` | Import completeness, `prevent_destroy` static checks and mocked replace plans |

## Tokens and secrets

Keep every value outside the repository. Use a different token per tool so one leak does not give the others' scope.

| Credential | Used by | Smallest scope |
| --- | --- | --- |
| `CLOUDFLARE_API_TOKEN` (Terraform) | `terraform/state.sh` | **Zone:Read** and **DNS:Edit** on the one zone; Account **Workers R2 Storage:Edit** for the two buckets. No Workers permission. |
| `CLOUDFLARE_API_TOKEN` (wrangler) | `watchdog/worker/deploy.sh` | **Workers Editor** (Workers Scripts:Edit) scoped to the single watchdog Worker. No DNS or R2 permission. A token that creates a Worker needs Admin once; create the placeholder in the dashboard instead. |
| `HOSTINGER_API_TOKEN` | Terraform VPS read/import; `terraform/reinstall-vps.sh` | Hostinger API tokens have no granular scopes: they inherit the account user's permissions and can be set to expire. Create a dedicated token with an expiry and rotate it; do not reuse it elsewhere. |
| `GITHUB_TOKEN` (Terraform) | GitHub provider | Fine-grained PAT limited to the factory repositories only (this repository, the private `factory-ci` and `deploy` repositories): **Administration: Read and write** (environments, deployment branch policies, rulesets); Metadata: Read is implicit. No product repositories. |
| `TF_STATE_AGE_KEY` | `terraform/state.sh` | Operator age private key on the workstation only; encrypts and decrypts Terraform state. |
| SOPS watchdog secrets file | `watchdog/worker/deploy.sh` | Operator age recipient. Contains the Telegram alerts bot token (only `sendMessage`), the owner's chat id, `WATCHDOG_KEY_BRIGHT` and optional `WATCHDOG_KEY_HANDOVER` (fresh 32-byte lowercase hex per origin from `openssl rand -hex 32`). |
| `image-signing` environment secrets | GitHub Actions only | Set in **Settings → Environments → image-signing** of each signing repository, never in Terraform state and never as repository secrets: `BRIGHT_COSIGN_KEY` / `BRIGHT_COSIGN_PASSWORD` for this repository's Bright Images workflow; `FACTORY_COSIGN_KEY` / `FACTORY_COSIGN_PASSWORD` for the central signer in `factory-ci`. |

`provider "github"` reads `GITHUB_TOKEN`; the Cloudflare and Hostinger providers read `CLOUDFLARE_API_TOKEN` and `HOSTINGER_API_TOKEN`. No token is a Terraform variable or appears in state.

## Terraform state

Simplest option for one operator: a local state file **outside the repository**, encrypted with age and copied to a second location after every run.

- `terraform/state.sh` decrypts `~/.config/aitown/terraform/terraform.tfstate.age` (or `$TF_STATE_DIR`) into a temporary directory on `/dev/shm` and removes it on exit. Terraform's local state is never written unencrypted to persistent disk.
- After every Terraform run the state is re-encrypted with the operator's public key (derived from `TF_STATE_AGE_KEY`) and copied to `~/.config/aitown/terraform-backup/terraform.tfstate.age` (or `$TF_STATE_BACKUP_DIR`). Point `TF_STATE_BACKUP_DIR` at a synced or offline location for the second copy.
- The private `terraform.tfvars` (addresses, import IDs, repository names) stays outside the repository too; pass it with `-var-file`.

```sh
export TF_STATE_AGE_KEY="$HOME/.config/sops/age/keys.txt"
terraform/state.sh plan -var-file "$HOME/.config/aitown/terraform/terraform.tfvars"
# review the plan, then:
terraform/state.sh apply -var-file "$HOME/.config/aitown/terraform/terraform.tfvars"
```

**Recovery:**

1. Copy the encrypted file from the second copy back to `$TF_STATE_DIR/terraform.tfstate.age` and run `terraform/state.sh plan -var-file ...`; it decrypts with `TF_STATE_AGE_KEY`.
2. If both copies are lost, start from empty state: the import blocks in `terraform/main.tf` re-adopt every existing object using the IDs in the private tfvars. Run `terraform/state.sh apply -var-file ...` and verify the plan first; nothing is recreated when the IDs match the existing objects.
3. Losing the age key means the state cannot be decrypted; recover with step 2 and a new key, and keep the key in the password manager with the second copy.

Never commit `terraform.tfstate*` or `*.tfvars` (already in `.gitignore`).

## DNS

Only the public records in use today are managed:

- `headscale.<domain>` (A, and AAAA when the bright server has IPv6) → **bright** role. DNS-only (`proxied = false`) because Headscale uses ACME TLS-ALPN-01 and DERP over TCP/443 and UDP/3478.
- Each label in `public_product_sites` (`<label>.<domain>`, e.g. `app.example.com`; A and optional AAAA) → **handover** role. DNS-only because public product sites use Caddy ACME TLS-ALPN-01 on port 443.

Private names (`factory.<internal-domain>`, private product sites, internal services) stay in Headscale's `dns.extra_records` / MagicDNS and are never published in public DNS.

**Moving a role is one changed value.** `servers` is keyed by a stable inventory name, and `roles = { bright = "node-a", handover = "node-b" }` maps each role to a server. Change the role's server (or that server's address) in the private tfvars; every record for that role follows. Record keys, names and IDs do not change, so the plan shows only changed `content` values and never a destroy/create. Swapping both roles is swapping those two values in one place.

Import IDs live in `dns_record_ids` keyed as `headscale.a`, `headscale.aaaa`, `site.<label>.a`, `site.<label>.aaaa`. Look them up in the Cloudflare dashboard or `GET /zones/{zone_id}/dns_records`. No DNS zone is managed or deleted by Terraform.

## Backup storage

One R2 bucket per role (`backup_buckets.bright`, `backup_buckets.handover`), matching the restic repository of each server:

- `cloudflare_r2_bucket.backup` has `prevent_destroy = true`; `force_destroy` is not set. No plan can destroy a bucket.
- `cloudflare_r2_bucket_lifecycle.backup` declares the retention guard in each bucket: incomplete multipart uploads are aborted after 7 days, and objects are deleted after `backup_retention_days` (default 400 days), well above restic's own retention (7 daily, 4 weekly, 6 monthly). Restic still applies its own `forget --prune`.
- The pinned Cloudflare provider (5.30.0) exposes no R2 object-versioning resource or attribute, so versioning is not configured. The provider also does not support importing the lifecycle resource; the declared rules replace any hand-made lifecycle rules, so check the existing rules in the Cloudflare dashboard before the first apply.
- Bucket import ID is `<account_id>/<bucket_name>/<jurisdiction>`, derived from the variables. Restic S3 keys stay in the servers' encrypted Ansible secrets (one key per bucket, list/get/put/delete only) and are never in Terraform state. Without versioning, keep the restic password and bucket key in the password manager; the bucket can still lose objects through its own key, only the bucket itself is protected from Terraform.

## Watchdog Worker

**Tool choice: wrangler.** The Worker is mostly a Durable Object with SQLite migrations and a multi-module upload (`src/index.js`, `protocol.js`, `monitor.js`); wrangler is the tool Cloudflare ships for exactly that format, and the version is already pinned in `watchdog/worker/package.json`. `cloudflare_workers_script` in Terraform would also store every secret binding inside Terraform state and require state encryption for values that wrangler can send once over stdin, without adding a Terraform state risk; wrangler keeps the existing Durable Object state (`Monitor`, migration tag `v1`) and secrets across deployments, and one shell script gives the single idempotent deploy command. DNS, buckets and GitHub stay in Terraform.

Deploy from the repository root:

```sh
export CLOUDFLARE_ACCOUNT_ID=...
export CLOUDFLARE_API_TOKEN=...            # Workers Editor token for this Worker
export WATCHDOG_WORKER_NAME=...            # private name, not the repository default
export WATCHDOG_SECRETS_FILE="$HOME/.config/aitown/watchdog-secrets.enc.yaml"
watchdog/worker/deploy.sh
```

`watchdog/worker/deploy.sh` installs the pinned packages when `node_modules` is missing, validates the secret names, decrypts the SOPS file straight into a pipe for `wrangler secret bulk` (never to disk in clear and never in a process argument), and runs `wrangler deploy` with the private name. Re-running it is safe: secrets are not deleted by a deploy, the script name/class/migration tag stay the same, and the existing keys and Durable Object state survive. The Worker settings (`WATCHDOG_ORIGINS`, `WATCHDOG_PROFILES`, `HEARTBEAT_TIMEOUT_SECONDS`) live in `watchdog/worker/wrangler.toml`; create the placeholder Worker once in the Cloudflare dashboard as described in `docs/v2/bright-watchdog.md`, because the Workers Editor token cannot create a new Worker.

**Order:** deploy the Worker **before** any server starts reporting a new target or origin, because the Worker refuses an entire report that names an unknown target. Adding `handover` means editing `wrangler.toml`, adding `WATCHDOG_KEY_HANDOVER` to the encrypted secrets file, running `watchdog/worker/deploy.sh`, and only then enabling the watchdog on Handover. Full details and secret setup are in `docs/v2/bright-watchdog.md`.

## GitHub environment and branch rules

Only the factory's own repositories are managed. Product repositories are not touched here: each project owns its rules, and the factory's onboarding (`docs/v2/onboarding-existing-repositories.md`) shows the required rules (`pull_request`, `verify / verify`, `security / security`, empty bypass list).

`github_repositories` is a variable map keyed by repository name with, per repository:

| Field | Meaning |
| --- | --- |
| `default_branch` | Branch the environment and ruleset protect (default `main`) |
| `ruleset_name` / `ruleset_id` | Existing ruleset name and ID for adoption (`ruleset_id = 0` creates a new ruleset) |
| `required_checks` | Status check contexts required on the default branch (empty disables the rule) |
| `require_code_owner_review`, `required_approving_review_count` | Pull-request review rules |
| `strict_required_status_checks` | Require the branch to be up to date before merging |
| `image_signing_environment` | Create/adopt the `image-signing` environment with a custom branch policy limited to `default_branch` |
| `signing_deployment_policy_id` | Existing deployment branch policy ID to import for that environment |

The ruleset is active on `~DEFAULT_BRANCH` with an **empty bypass list**, blocks deletion and force pushes, requires a pull request (code owner review and approvals per the variables) and the configured required checks.

**Secrets are never in state.** Terraform manages only the environment and its branch policy. Set the Cosign key pairs manually in **Settings → Environments → image-signing → Environment secrets** of each signing repository (`BRIGHT_COSIGN_KEY`/`BRIGHT_COSIGN_PASSWORD` for this repository; `FACTORY_COSIGN_KEY`/`FACTORY_COSIGN_PASSWORD` for `factory-ci`). Keep them out of repository secrets and out of tfvars; rotate them in the UI and offline copy.

Import IDs: the environment is `<repository>:image-signing`; the deployment policy ID comes from `GET /repos/{owner}/{repo}/environments/image-signing/deployment-branch-policies`; the ruleset ID from `GET /repos/{owner}/{repo}/rulesets`. Put them in the private tfvars. If a repository already has different rules, set `ruleset_name` and the check/review fields to match before applying; the first real plan shows the differences.

## Servers and reinstall

Findings from the provider documentation and the pinned Terraform provider:

- **The Hostinger public API can reinstall an existing VPS in place**, with a chosen OS template and SSH public keys: `POST /api/vps/v1/virtual-machines/{virtualMachineId}/recreate`
  ([endpoint documentation](https://docs.hostinger.com/api-reference/endpoints/vps/virtual-machine/recreate-virtual-machine),
  [OpenAPI schema](https://developers.hostinger.com/openapi/openapi.json), request `VPS.V1.VirtualMachine.RecreateRequest`).
  `template_id` is required; `ssh_keys` is an array of SSH public keys; the operation resets the VM to its initial state, deletes snapshots and is irreversible. The IP address may change.
- **The pinned Terraform provider (hostinger/hostinger v0.1.23)** documents `hostinger_vps` import by VPS ID and update of hostname, template and SSH keys
  ([resource documentation](https://github.com/hostinger/terraform-provider-hostinger/blob/v0.1.23/docs/resources/vps.md)).
  However, its source shows that changing `template_id` calls `RecreateVirtualMachine` **without** `ssh_keys`, and destroying the resource cancels the subscription
  ([vps_resource.go](https://github.com/hostinger/terraform-provider-hostinger/blob/v0.1.23/hostinger/vps_resource.go),
  [client.go](https://github.com/hostinger/terraform-provider-hostinger/blob/v0.1.23/hostinger/client.go)).
  Terraform is therefore not used to reinstall: the `hostinger_vps.servers` resources are imported only as a guard, with `prevent_destroy = true` and `ignore_changes = [template_id]`. A plan cannot destroy or replace a server, and a template change cannot trigger the provider's recreate side effect.

**Reinstall is a separate command with a typed confirmation that names the server**, never part of `terraform apply`:

```sh
HOSTINGER_API_TOKEN=... terraform/reinstall-vps.sh \
  --id <vps-id> --name <server-name> \
  --template <ubuntu-template-id> \
  --ssh-key-file ~/.ssh/aitown-ops.pub
```

It prints that the server will be erased and asks you to type the exact server name; it then calls the recreate endpoint with `template_id` and `ssh_keys`. The token is passed to curl through a pipe, not in process arguments. After it finishes: confirm the new SSH host key fingerprint on the provider console before accepting it, update `servers` addresses/`roles` in the private tfvars if the public IP changed (`terraform/state.sh plan` shows only DNS content changes), set the hostname again if the template reset it, and run the Ansible playbook from `docs/v2/bright-install.md` or `docs/v2/handover-install.md`.

## First adoption

1. Copy `terraform/terraform.tfvars.example` to a private file outside the repository and fill real values and existing IDs (DNS record IDs, VPS IDs, GitHub ruleset and deployment policy IDs). Keep owner names, domains and IDs out of git.
2. Set the tokens in the environment and run `terraform/state.sh plan -var-file ...`. The plan must show imports for every existing object and **no unexpected create/destroy/replace**. Review every changed `content`/rule; investigate any provider-normalized difference before applying.
3. Apply only after the owner's go-ahead: `terraform/state.sh apply -var-file ...`. On the first adoption the import blocks adopt the existing objects into state.
4. Deploy the Worker with `watchdog/worker/deploy.sh` before any server reports a new target, and set the GitHub environment secrets in the UI.

## What remains manual, and why

- Creating tokens and filling private tfvars/import IDs (only the owner has the accounts and secrets).
- GitHub `image-signing` environment secrets (GitHub API/Terraform would put them in state; the owner sets them in the UI).
- The one-time placeholder Worker in the Cloudflare dashboard (Workers Editor token cannot create a Worker; Admin would be wider than needed).
- Typed confirmation for each VPS reinstall and the provider console host-key fingerprint check.
- Granting the factory GitHub App access to product repositories and enabling their own rulesets (product repositories are not managed here).
- Running Ansible on each server; creating the SOPS secret values and the operator age key.

## Verification limits

`terraform test` with mocked providers and `terraform/tests/policy_test.py` prove the logic: role swap changes only record contents, protected buckets and servers refuse a replace plan, and every adopted resource has an import block. They cannot prove the real account state: nobody has credentials here. The first real `plan` after filling the private tfvars is what proves the listed import IDs match the existing objects, that token scopes are sufficient, that existing GitHub environment/ruleset fields match the variables, whether hand-made R2 lifecycle rules differ, and that the plan has no unexpected changes.
