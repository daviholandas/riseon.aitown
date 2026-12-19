[English](cli-reference.md) | [Português](../pt-BR/cli-reference.md)

# CLI reference

Run `aitown configure` on the workstation to open the guided TUI ([ADR-0012](adr/ADR-0012-guided-setup-tui.md)). Global flags include `--config <path>` for the local `config.yaml`, `--repo <dir>` for the checkout and `--json` for structured results. See [bootstrap](runbooks/bootstrap.md) for the operational sequence.

## Existing VPS deployment

Use a clean checkout, verified SSH identities and a private HTTPS GitOps URL without credentials. Supply `CLOUDFLARE_API_TOKEN` through the workstation environment for managed DNS. Agents must wait for operator approval of each plan. Use full SHA-256 values of 64 lowercase hexadecimal characters.

| Command | Purpose |
|---|---|
| `aitown release next [--gitops-repo URL] [--cloudflared] --json` | Universal multi-agent state machine: inspect local prerequisites, secrets, deployment state and backup drill evidence, returning the single next step and `actor` (`agent`, `operator_terminal`, or `human_approval`). `--cloudflared` requires the tunnel profile and adds the flag to the emitted `gitops publish` and `secrets init` commands. |
| `aitown gitops publish --repo-url URL [--create-private] [--domain D] [--internal-domain ID] [--branch main] [--cloudflared[=false]] [--dry-run] --json` | Render Spoke manifests into a temporary directory outside the repo, optionally create the private GitHub repository, push the overlay, and save the credential-free URL in `setup-state.yaml`. `--cloudflared` runs the Cloudflare Tunnel; omitted keeps the published overlay's setting (off for a new overlay). The JSON report has `cloudflared` (a dry run without the flag reports `false`). |
| `aitown configure secrets init [--bootstrap] [--cloudflared] [--digests-run ID] [--gitops-repo URL] [--age RECIP]` | Masked local TTY-only wizard: fetch signed `Hub Images` digests, derive S3 Restic backup paths from one bucket, encrypt `hub-core` and wave-1 SOPS profiles in memory, and verify with `--dry-run`. |
| `aitown configure secrets prepare --json` | Preview missing inputs for encrypted profiles beyond `hub-core`. |
| `aitown configure secrets prepare --stdin [--bootstrap] --json` | Read a private JSON object mapping each profile to its key/value pairs on stdin. Bootstrap can defer the three Forgejo-dependent profiles described below. |
| `aitown configure secrets bootstrap-forgejo [--wait 10m] [--forge-url URL] [--via-ssh-port-forward] [--age RECIP]` | Authenticate to Forgejo using in-memory `spoke-forgejo`, create the 4 role-segregated bot accounts/tokens and Woodpecker OAuth2 app via API, prompt once on TTY for `RENOVATE_GITHUB_COM_TOKEN`, and encrypt wave-2 SOPS profiles. |
| `aitown configure secrets bootstrap-observer --json` | Mint a bounded Spoke observer token, copy the K3s CA and reconcile the query-only metrics reader into existing encrypted profiles. Run again after rebuilding the Spoke or before the reported token expiry. Preserves other credentials; applies nothing. |
| `aitown configure integrations github [--json]` | Guide App ID / local PEM setup, verify GitHub and discover/select one installation, then persist the connection in SOPS. Repository authorization comes only from GitHub. No migration, deployment or automatic secret apply. |
| `aitown configure plan [--gitops-repo URL] --json` | Review the targets, revision, DNS and setup actions before applying them (defaults to saved `gitops_repo` from `setup-state.yaml`). |
| `aitown configure apply [--gitops-repo URL] --approve-plan HASH --json` | Apply the approved plan to both servers. Public SSH requires independent approval to close. |
| `aitown configure resume [--gitops-repo URL] --approve-plan HASH --json` | Reconcile after an interruption using a freshly reviewed plan. |
| `aitown configure verify --json` | Check repository invariants, runtime security and service health on both nodes. |
| `aitown security audit --static --json` | Check repository invariants locally. |
| `aitown security audit --full [--prove-worker] --json` | Include live SSH checks on the Hub and Spoke (honors fresh recorded worker proof when idle; pass `--prove-worker` to launch and verify a disposable gVisor sandbox). |
| `aitown security lockdown-ssh --target all --dry-run --json` | Inspect each staged `/etc/aitown-nftables-tailnet.conf` over the Tailnet and return a separate approval hash. |
| `aitown security lockdown-ssh --target all --approve-plan HASH --json` | Apply the second plan one node at a time and verify fresh private SSH with sudo under a 120-second rollback timer. |
| `aitown release drill [--target hub\|spoke\|all] [--skip-backup] --json` | Trigger initial Hub/Spoke backups and run non-destructive SQLite restore drills over pinned SSH, recording timestamps in `setup-state.yaml`. |
| `aitown release check --json` | Require successful verification, no audit warnings and active, persistent SSH lockdown. A passing check records the SSH lockdown as complete in `setup-state.yaml`. CI, end-to-end tests and backup restores remain separate requirements. |

The full deployment needs every encrypted profile in `configure secrets list` except `spoke-cloudflared` when no tunnel is used and the optional `hub-housekeeper-*` profiles of the opt-in Factory Housekeeper, which `aitown configure housekeeper init` creates ([runbook](runbooks/housekeeper.md)). During first boot, `--bootstrap` can defer `hub-hermes-env`, `spoke-woodpecker` and `spoke-renovate`. Pending credentials block release. Supply them after Forgejo is available, regenerate the deployment plan and obtain approval for the new hash.

## Individual commands for preparation and recovery

| Command | Description |
|---|---|
| `aitown configure config show` / `get <key>` / `set [--derive] key=value [key=value ...]` | Print the config, read one value, or change values by dotted key (`hub.host`, `spoke.ssh_user`, `provider.hub_vps_id`, `dns.zone_id`, ...). `set` changes exactly the keys named and writes only when the whole result validates (`--derive` makes `domain=<d>` also derive `internal_domain` and the Headscale/Forgejo URLs; it creates `config.yaml` when missing); an unknown key lists every valid one. |
| `aitown configure [--non-interactive]` / `configure status` / `configure render [--write] [--force]` | Guided, resumable first-run assistant (ADR-0012). On a terminal it opens a full-screen TUI (phase sidebar, generated-file review with diff, masked **in-memory-only** API-token entry, typed SSH fingerprint confirmation). Without a TTY, or with `--non-interactive`, it prints the offline progress table (`--json` supported). `configure render` previews `terraform/terraform.tfvars` and `.sops.yaml`, which are 100% generated from `config.yaml` (header `DO NOT EDIT: managed by aitown`); `--write` applies them atomically and an existing hand-edited file is a conflict that only `--force` overwrites. Progress is kept in `setup-state.yaml` (`0600`, no secrets). |
| `aitown configure provider vps [--json]` | List the provider account's VPS (id, name, state, plan, IPv4) using `HOSTINGER_API_TOKEN` from the command environment. |
| `aitown configure provider sync [--hub-vps-id <id>] [--spoke-vps-id <id>] [--dry-run]` | Write `provider.hub_vps_id`, `provider.spoke_vps_id` and the public IPv4 of both nodes into `config.yaml` from the account. Ids already in the config pin each role; ambiguity is an error; a node with a recorded `tailscale_ip` keeps its `host`. `--dry-run` prints the changes without writing. |
| `aitown skills capabilities --json` | Print JSON catalog of commands and embedded skills. |
| `aitown preflight` | Validate required tools (`ssh`, `git`, `sops`, `age`, `tailscale`), SSH key mode `0600`, and config schema. |
| `aitown configure host-key trust --host <h> --fingerprint SHA256:...` | Verify remote SSH key out-of-band and append to `known_hosts` (`0600`). |
| `aitown provision init --target hub\|spoke` | Bootstrap non-root `ops` sudo user and hardened SSH directory on clean Ubuntu 26.04 LTS VPS, then set `<target>.ssh_user` to that user in `config.yaml`. `/opt/aitown` is `root:<admin primary group>` `0750`. The initial account must already hold the workstation public key. |
| `aitown provision sync --target hub\|spoke\|all [--ref HEAD] [--remote-dir /opt/aitown] [--dry-run]` | Ship the committed tree (`git archive`: never untracked or gitignored files such as `hub/.env`) over SSH to `/opt/aitown`, keep existing directory modes and generated files, and record the commit in `/opt/aitown/.aitown-revision`. Files deleted upstream are not removed. For a non-root SSH user, `/opt/aitown` gets that user's primary group (`root:<group>` `0750`); a root login keeps the existing group. `/var/lib/aitown` is not changed. |
| `aitown configure tailnet join --target hub\|spoke\|workstation [--expiration 15m] [--dry-run]` | Create the Headscale user `aitown` when absent and a single-use pre-auth key tagged `tag:<target>` on the Hub, then run `tailscale up --auth-key=file:/dev/stdin` on the node (the key travels on stdin, never in a command line or the output) and print its tailnet IPv4. For the Hub and the Spoke it also records that address as `hub.tailscale_ip` / `spoke.tailscale_ip` in `config.yaml`. |
| `aitown configure tailnet switch [--skip-dns-check]` | Once the Hub, the Spoke and this workstation have joined, set `hub.host` / `spoke.host` to `hub.<internal_domain>` / `spoke.<internal_domain>`. Refuses unless both nodes have a recorded tailnet IPv4 and each name resolves from the workstation to exactly that address. It pins no SSH host key: pin the new names with `host-key trust` first, because every SSH command uses them afterwards. |
| `aitown setup --role hub\|spoke [--admin-user <user>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Converge local VPS node cleanly via SHA-256 plan verification (renders Headscale config on Hub; applies Spoke policies + root Argo CD app). |
| `aitown provision --target hub\|spoke\|all [--remote-repo /opt/aitown] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orchestrate Hub and Spoke convergence from workstation over SSH and print the last lines of each remote setup. The default `--remote-repo` puts the Hub stack in `/opt/aitown/hub`, where `secrets apply` writes. A first Hub run ends with status `awaiting-tailnet` (only Headscale started) until `HUB_TAILNET_IP` exists on the Hub. |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Render `spoke/policies` and `spoke/clusters/main` with real domains/URLs into an isolated directory outside this repo. `cloudflared` is always rendered at zero replicas; use `gitops publish --cloudflared` to run it. |
| `aitown gitops render-headscale [--repo <dir>]` | Materialize `hub/headscale/config.yaml` from `config.yaml.tmpl` and `hub/.env`. |

## Secrets, Security & Verification

| Command | Description |
|---|---|
| `aitown configure secrets list` | List SOPS+age Hub & Spoke secret profiles. |
| `aitown configure secrets import-file <profile> --source <file> [--age <recipient>]` | Encrypt a local secret into `secrets/<profile>.sops.yaml`. |
| `aitown configure secrets apply --target hub\|spoke\|all [--dry-run]` | Decrypt locally with workstation `age` key and stream over SSH. |
| `aitown configure housekeeper setup [init flags] [protect flags] [--apply [--dry-run]]` | Guided, idempotent setup of the opt-in Factory Housekeeper (ADR-0013): runs `init`, then `protect`, then, with `--apply`, delivers the profiles to the Hub (only if the protection verified), and prints the checklist of what only you can do (the BotFather bot, your own fine-grained forge token, the spend limits at MiniMax and Z.ai) plus the exact next commands. |
| `aitown configure housekeeper init [--forge-repo <owner>/<repo>] [--model <provider>/<model>] [--fallback-model <provider>/<model>] [--rotate] [--reconfigure telegram,forge,forge-read,minimax,zai] [--digests-run <id>] [--apply [--dry-run]]` | Generate the agent, poller and writer tokens and their digests, discover your Telegram chat and user id from a message to the bot (`--discover-timeout`, `--operator-chat-id`, `--operator-user-id`), validate the forge token (push yes; for an `admin` or `maintain` account role a fine-grained token is accepted only when capability probes prove it has no administration access, a classic token is refused, and a read-only token that can write is refused) and write the five `hub-housekeeper-*` profiles plus `HOUSEKEEPER_MODEL`, `HOUSEKEEPER_FALLBACK_MODEL` (a primary on `minimax-code` or `zai` and a fallback on the other; defaults `minimax-code/MiniMax-M4` and `zai/glm-5.4`, not benchmark-backed), `HOUSEKEEPER_FORGE_REPO` and the two image digests to `hub-core`. `COMPOSE_PROFILES=housekeeper` is added only once both digests exist; otherwise it reports `pending-images` and can be rerun. Secrets come from a hidden prompt, `--telegram-bot-token-stdin\|-env`, `--forge-token-stdin\|-env`, `--forge-read-token-stdin\|-env` (or `--skip-read-token`), `--minimax-key-stdin\|-env` and `--zai-key-stdin\|-env` (one dedicated, budgeted key per provider; both are required), never from arguments. |
| `aitown configure housekeeper protect [--forge-repo <owner>/<repo>] [--branch <default>] [--check <context>]... [--require-reviews <n>] [--verify-only] [--live] [--admin-token-stdin] [--runner-token-stdin]` | Apply branch protection on the default branch with your own administrator token (`GITHUB_TOKEN`, stdin or a hidden prompt), then verify it: effective protection and rulesets, `CODEOWNERS`, and the runner token scope (proven by capability probes, because your own fine-grained token always reads as `admin`). When the runner token belongs to your account (single-owner mode) it requires a pull request with no required approval and `--require-reviews` defaults to 0; an explicit value wins. Exits non-zero on any failure. `--live` also proves on a throwaway probe branch that the runner token's push is refused and, when the accounts differ, its merge too (in single-owner mode the merge is recorded as a finding); the default branch is never written. |
| `aitown smoke [--target hub\|spoke\|all]` | End-to-end runtime verification gate (nonzero exit on critical failures). |
| `aitown status [--strict] [--watch] [--interval 5s] [--target hub\|spoke\|all]` | Health table for the Hub (Docker/gVisor/Compose), the Spoke (K3s/Argo CD) and the Factory; `--strict` exits non-zero when a critical check is degraded; `--watch` refreshes it. |

## Access, Governance & Factory

| Command | Description |
|---|---|
| `aitown ssh --target hub\|spoke [cmd...]` | Open interactive shell or run a command using `StrictHostKeyChecking=yes`. |
| `aitown kubeconfig` | Fetch Spoke kubeconfig rewritten to its Tailnet IP (`0600`). |
| `aitown tunnel [--target hub\|spoke\|all]` | Open authenticated SSH forwards (`127.0.0.1` ports `9119`, `9120`, `8080`, `3000`, `8000`, `3001`). |
| `aitown repo harden <owner/repo> --provider forgejo\|github` | Enforce branch protection, approvals, and required status checks (see [`repo harden`](#aitown-repo-harden)). |
| `aitown factory sync` / `verify` | Apply the managed Hermes factory profiles and governance plugins, or check them for drift. |
| `aitown housekeeper status\|defects\|pause\|resume\|handoff <id>\|retry <id>\|applied <id> [--operator-user-id <id>]` | Operate the opt-in Factory Housekeeper (ADR-0013) without the Telegram bot, over a short-lived SSH port-forward to the defect API (never published). Tokens come from the decrypted `hub-housekeeper-poller` SOPS profile and never appear in an argument or in output; calls are recorded with `source=workstation` and your allowlisted Telegram user id. Needs `sops` and the age key. See the [Housekeeper runbook](runbooks/housekeeper.md#7-work-a-defect-yourself-from-your-workstation). |
| `aitown housekeeper work <defect-id> [--repo-dir <dir>] [--no-claim] [--model <provider>/<model>] [--fallback-model <provider>/<model>] [--omp <bin>] [--python <bin>]` | Work a defect yourself: fetches the redacted brief (read-only, with the `hub-housekeeper-agent` token), renders `task.md` and your omp overlay with the runner's own module, hands the defect off so the runner does not pick it (`--no-claim` skips this), then starts interactive `omp` in `--repo-dir` with your own MiniMax and Z.ai login. Needs `sops`, the age key, `python3` and `omp`. Release the defect afterwards with `housekeeper retry <id>` or `applied <id>`. |
| `aitown skills install [dest]` | Export embedded operational agent skills (`skills/aitown-*`). |

## `aitown repo harden`

`aitown repo harden <owner/repo>` applies branch protection (no direct push, required approvals, blocked on rejected reviews, stale approvals dismissed, up-to-date branch) and required status checks. Run it from the workstation with an admin token (`--token`, `$AITOWN_FORGEJO_TOKEN` or `$GITHUB_TOKEN`), never a factory role token. Re-running updates the rule; opt-in controls are omitted from the request when off, so a re-run never silently disables them.

| Flag | Default | Description |
|---|---|---|
| `--provider forgejo\|github` | `forgejo` | Forge to harden. |
| `--url <url>` | | Forge base URL (required for Forgejo; GitHub defaults to `https://api.github.com`). |
| `--token <token>` | env | API token. |
| `--branch <name>` | `main` | Protected branch. |
| `--checks <ctx,...>` | `ci/woodpecker/pr/security` (Forgejo), `security` (GitHub) | Required status check contexts. The default is the mandatory security workflow of the pipeline templates; an empty list never disables it. Woodpecker names contexts `ci/woodpecker/<event>/<workflow>`, so add e.g. `ci/woodpecker/pr/ci,ci/woodpecker/pr/container-delivery` to require more, and adjust it if you changed `WOODPECKER_STATUS_CONTEXT(_FORMAT)`. |
| `--approvals-whitelist-users`, `--approvals-whitelist-teams` | none | Forgejo: only these users'/teams' approvals count (`enable_approvals_whitelist`). Never list agent bots. |
| `--merge-whitelist-users`, `--merge-whitelist-teams` | none | Forgejo: only these users/teams may merge (`enable_merge_whitelist`). Never list agent bots. |
| `--agent-bots <names>` | none | The factory bot accounts (lead/engineer/reviewer); `harden` refuses to put any of them in an approvals or merge whitelist. Without whitelists it warns that approvals and merges are not restricted to humans. |
| `--require-signed-commits` | off | Forgejo `require_signed_commits`; GitHub `required_signatures` endpoint. |
| `--require-code-owner-reviews` | off | GitHub only: require review from `CODEOWNERS`. Put `.woodpecker/**` and `.github/workflows/**` under code owners. |
| `--require-linear-history` | off | GitHub only: require linear history. |
