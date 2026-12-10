# CLI Reference (`docs/en/cli-reference.md`)

> **[English](cli-reference.md) | [Português (BR)](../pt-BR/cli-reference.md)**

Every command accepts global flags `--config <path>`, `--repo <dir>`, and `--json` for structured machine output.

## Lifecycle & Bootstrap Commands

| Command | Description |
|---|---|
| `aitown init` | Write clean Schema v3 config at `~/.config/aitown/config.yaml` (`0600`). |
| `aitown capabilities --json` | Print JSON catalog of commands and embedded skills. |
| `aitown preflight` | Validate required tools (`ssh`, `git`, `sops`, `age`), SSH key mode `0600`, and config schema. |
| `aitown host-key trust --host <h> --fingerprint SHA256:...` | Verify remote SSH key out-of-band and append to `known_hosts` (`0600`). |
| `aitown host init --target hub\|spoke` | Bootstrap non-root `ops` sudo user and hardened SSH directory on clean Ubuntu 26.04 LTS VPS. |
| `aitown host sync --target hub\|spoke\|all [--ref HEAD] [--remote-dir /opt/aitown] [--dry-run]` | Ship the committed tree (`git archive`: never untracked or gitignored files such as `hub/.env`) over SSH to `/opt/aitown`, keep existing directory modes and generated files, and record the commit in `/opt/aitown/.aitown-revision`. Files deleted upstream are not removed. |
| `aitown tailnet join --target hub\|spoke\|workstation [--expiration 15m] [--dry-run]` | Create the Headscale user `aitown` when absent and a single-use pre-auth key tagged `tag:<target>` on the Hub, then run `tailscale up --auth-key=file:/dev/stdin` on the node (the key travels on stdin, never in a command line or the output) and print its tailnet IPv4. |
| `aitown setup --role hub\|spoke [--admin-user <user>] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Converge local VPS node cleanly via SHA-256 plan verification (renders Headscale config on Hub; applies Spoke policies + root Argo CD app). |
| `aitown provision --target hub\|spoke\|all [--remote-repo /opt/aitown] [--gitops-repo <url>] [--gitops-branch <rev>] [--dry-run] [--approve-plan <hash>]` | Orchestrate Hub and Spoke convergence from workstation over SSH and print the last lines of each remote setup. The default `--remote-repo` puts the Hub stack in `/opt/aitown/hub`, where `secrets apply` writes. A first Hub run ends with status `awaiting-tailnet` (only Headscale started) until `HUB_TAILNET_IP` exists on the Hub. |
| `aitown gitops render --domain <d> --out <dir> [--internal-domain <id>] [--repo-url <url>] [--branch main]` | Render `spoke/policies` and `spoke/clusters/main` with real domains/URLs into an isolated directory outside this repo. |
| `aitown gitops render-headscale [--repo <dir>]` | Materialize `hub/headscale/config.yaml` from `config.yaml.tmpl` and `hub/.env`. |

## Secrets, Security & Verification

| Command | Description |
|---|---|
| `aitown secrets list` | List SOPS+age Hub & Spoke secret profiles. |
| `aitown secrets import-file <profile> --source <file> [--age <recipient>]` | Encrypt a local secret into `secrets/<profile>.sops.yaml`. |
| `aitown secrets apply --target hub\|spoke\|all [--dry-run]` | Decrypt locally with workstation `age` key and stream over SSH. |
| `aitown security audit [--static]` | Run 31 GitSecOps repository static checks (`--static`) or add live Hub & Spoke SSH runtime probes. |
| `aitown security lockdown-ssh [--target hub\|spoke\|all] [--dry-run]` | Verify active `tailscale0` `100.x` IPv4 and disable public port `22/tcp` via `nftables`. |
| `aitown doctor [--target hub\|spoke\|all]` | Check Hub Docker/gVisor/Compose and Spoke K3s/Argo CD readiness. |
| `aitown smoke [--target hub\|spoke\|all]` | End-to-end runtime verification gate (nonzero exit on critical failures). |
| `aitown status [--watch] [--interval 5s]` | Render clean stdlib tabular health status across Hub and Spoke. |

## Access, Governance & Factory

| Command | Description |
|---|---|
| `aitown ssh --target hub\|spoke [cmd...]` | Open interactive shell or run a command using `StrictHostKeyChecking=yes`. |
| `aitown kctl [args...]` | Execute `kubectl` against Spoke K3s over hardened SSH. |
| `aitown kubeconfig` | Fetch Spoke kubeconfig rewritten to its Tailnet IP (`0600`). |
| `aitown tunnel [--target hub\|spoke\|all]` | Open authenticated SSH forwards (`127.0.0.1` ports `9119`, `9120`, `8080`, `3000`, `8000`, `3001`). |
| `aitown repo harden <owner/repo> --provider forgejo\|github` | Enforce branch protection, approvals, and required status checks (see [`repo harden`](#aitown-repo-harden)). |
| `aitown factory status\|mode\|sync\|verify` | Inspect Factory state, enforce `docker-gvisor` sandbox mode, sync or verify profiles. |
| `aitown credentials` | Display non-reversible SHA-256 fingerprints of stored local credentials. |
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
