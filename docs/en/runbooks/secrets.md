[English](secrets.md) | [Português](../../pt-BR/runbooks/secrets.md)

# Runbook: SOPS & age Secrets Lifecycle

**AI Town** follows a strict **workstation-only decryption model**. No `age` private key, Vault master key, or plaintext secret file is ever stored in Git or provisioned onto either VPS.

## 1. Core Security Rules

- Only `.sops.yaml` files encrypted with `age` recipients (`$SOPS_AGE_RECIPIENTS`) may live in source control.
- `.sops.yaml` rules enforce encryption of `data`, `stringData`, and secret payload fields while keeping Kubernetes metadata keys readable for GitOps structure checks.
- Decryption occurs strictly on the operator workstation (`~/.config/sops/age/keys.txt`), and plaintext payloads are streamed over `StrictHostKeyChecking=yes` SSH into temporary memory-backed targets or `kubectl apply -f -` (`aitown configure secrets apply`).
- CI and local validation enforce `sec-sops-rules` and `sec-no-plaintext-keys` via `aitown security audit --static`.

## 2. Workstation Setup & Key Hygiene

Back up `~/.config/sops/age/keys.txt` to an offline password manager or hardware-backed storage. Extract the public recipient into your environment before encrypting files:

```bash
export SOPS_AGE_RECIPIENTS="$(grep '# public key:' ~/.config/sops/age/keys.txt | awk '{print $NF}')"
```

Never commit `keys.txt` or `AGE-SECRET-KEY-*` anywhere inside the repository or container images.

## 3. Importing and Rotating Secrets

Use the `aitown configure secrets` command group to manage secret profiles without leaving plaintext artifacts behind:

- **Guided wave-1 TUI wizard (or CLI TTY fallback):** open `./bin/aitown configure` -> Hub -> **Configure Wave-1 secrets (guided wizard)** (or run `./bin/aitown configure secrets init --bootstrap` on a local interactive terminal) to fetch signed `Hub Images` digests automatically, read per-field instructions for obtaining each secret, select **Cloudflare R2** (automatically deriving `s3:https://<account-id>.r2.cloudflarestorage.com/<bucket>/{hub,spoke-forgejo,spoke-k3s,spoke-woodpecker}` and storing your R2 Access Key ID / Secret Access Key under Restic's `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY`, and `AWS_DEFAULT_REGION=auto` env vars) or a generic HTTPS S3 bucket, and encrypt `hub-core` plus all wave-1 profiles strictly in memory before running `--dry-run`.
- **Single-profile file import:**
  1. Prepare the temporary secret value outside the repository (or pipe directly from a password manager). Templates live in `secrets/examples/` (including `hub-core.example.yaml`, `hermes-runtime.example.yaml` for profile `hub-hermes-env`, `hub-credential-gateway.example.yaml` and `spoke-argocd-repo.example.yaml` for a private GitOps overlay; Hub profiles authored in Kubernetes `stringData` YAML are converted automatically to Docker Compose `KEY=VALUE` `.env` format during `aitown configure secrets apply`). `hub-core` becomes the whole Hub `.env`, so it also carries the non-secret Hub image pins (`AITOWN_IMAGE_PREFIX`, `AITOWN_REPOSITORY`, the five `AITOWN_*_DIGEST`, `SANDBOX_BASE_IMAGE`).
  2. Import and encrypt it into the SOPS store (and remove the plaintext file immediately afterwards):

```bash
./bin/aitown configure secrets import-file <profile> --source /path/to/plaintext.yaml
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
| `AITOWN_WOODPECKER_TOKEN` | CI read user | Woodpecker personal token of a read-only user | Read | Held only by the credential gateway (profile `hub-credential-gateway`); the plugin in Hermes reads CI status through the gateway's `woodpecker` route (`GET`/`HEAD` only). Never forwarded into a sandbox. |
| `AITOWN_OBSERVER_TOKEN` | `kube` → K3s API on the Tailnet (bearer, exact read-only list paths) | `AITOWN_OBSERVER_URL=…/kube`; no token or kubeconfig |
| `AITOWN_OBSERVER_CA` | Base64 PEM CA bundle for the `kube` upstream only; TLS verification stays enabled | Nothing |
| `AITOWN_VM_READ_TOKEN` | `victoriametrics` → internal vmauth (`GET /api/v1/query` only) | `AITOWN_VICTORIAMETRICS_URL=…/victoriametrics`; no token |

GitHub adapter (optional): `AITOWN_GITHUB_LEAD_TOKEN`, `AITOWN_GITHUB_ENGINEER_TOKEN`, `AITOWN_GITHUB_REVIEWER_TOKEN`, fine-grained or App tokens scoped to the target repositories with `Contents: read` (engineer: `read and write`), `Pull requests: write` (engineer) / `read` (lead, reviewer), `Issues: read and write`, `Checks`/`Commit statuses: read`; never `Administration`.

Rules:

1. **Automated wave-2 provisioning (recommended):** once Forgejo is up, open `./bin/aitown configure` -> Spoke -> **Provision Forgejo bots & Wave-2 secrets** (or run `./bin/aitown configure secrets bootstrap-forgejo` on your local TTY, with `--via-ssh-port-forward` if needed before Tailnet DNS). It uses in-memory `spoke-forgejo` admin credentials to create the four segregated bot users/tokens (`lead-bot`, `engineer-bot`, `reviewer-bot`, `renovate-bot`) plus the private `riseon` import organization and its dedicated bot, creates the Woodpecker OAuth2 app, collects `RENOVATE_GITHUB_COM_TOKEN` (public release notes read-only), and encrypts `hub-hermes-env`, `spoke-woodpecker`, and `spoke-renovate`. For manual setup, put the forge tokens in `secrets/hub-hermes.sops.yaml` (profile `hub-hermes-env`, template: `secrets/examples/hermes-runtime.example.yaml`) and the Woodpecker token in `secrets/hub-credential-gateway.sops.yaml` (section 7), then apply with `aitown configure secrets apply --target hub`. The legacy shared `AITOWN_FORGEJO_TOKEN` is a deprecated plugin-only fallback (it logs a warning, is never forwarded into sandboxes); delete it after migrating.
2. Harden every target repository from the workstation with an admin token, listing the humans who may approve and merge and the bot accounts that must never do so:
   `aitown repo harden <owner>/<repo> --url https://forge.example.com --approvals-whitelist-users maintainer-a --merge-whitelist-users maintainer-a --agent-bots lead-bot,engineer-bot,reviewer-bot --checks verify [--require-signed-commits]`
3. The sandbox provider forwards the engineer or reviewer token as `AITOWN_FORGE_TOKEN` (and `GITHUB_TOKEN` for GitHub) inside that role's sandbox only; sandboxes reach Forgejo through `allowed_tailnet_hosts` in `hub/sandbox/egress-allowlist.yaml`.
4. **Rotation:** rotate each token independently (at least every 90 days and immediately after a suspected prompt-injection incident): create the new token on the bot account, update the SOPS file, `aitown configure secrets apply --target hub`, restart Hermes (`docker compose up -d hermes`), verify with `aitown status --strict`, then revoke the old token in Forgejo. Ephemeral sandboxes pick up the new value on their next exec.
5. **Verification:** the engineer token must get `403` on `POST /repos/<owner>/<repo>/pulls/<n>/merge` and on `/branch_protections`; the reviewer token must get `403` on `git push`; the Lead token must get `403` on any write to contents.

Known limitation and follow-up: one Hermes container still carries all three role tokens in its environment (the plugin needs the acting role's token in-process). Broker-minted, per-sandbox, short-lived capability tokens would remove that (phase 2 of [ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)); until then the sandbox, the guards and Hermes's egress allowlist keep tokens away from model-controlled execution and from arbitrary hosts.

## 7. Hub Credential Gateway (LLM, Telegram, Woodpecker and Firecrawl credentials)

LLM API keys, the Telegram bot token, the Woodpecker token and the Firecrawl key never enter the Hermes container ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md), [ADR-0011](../adr/ADR-0011-web-research-provenance.md)). They belong to profile `hub-credential-gateway` (`…` below is the gateway address, `http://aitown-credential-gateway:8080`):

| Variable | Gateway route | Hermes receives |
|---|---|---|
| `ANTHROPIC_API_KEY` | `anthropic` → `https://api.anthropic.com` (`x-api-key`) | `ANTHROPIC_API_KEY=aitown-credential-gateway`, `ANTHROPIC_BASE_URL=…/anthropic` |
| `OPENAI_API_KEY` | `openai` → `https://api.openai.com` (bearer) | placeholder + `OPENAI_BASE_URL=…/openai/v1` |
| `KILOCODE_API_KEY` | `kilocode` → `https://api.kilo.ai/api/gateway` (bearer) | placeholder + `KILOCODE_BASE_URL=…/kilocode` |
| `GOOGLE_API_KEY` | `google` → `https://generativelanguage.googleapis.com` (`x-goog-api-key`) | `GOOGLE_API_KEY`/`GEMINI_API_KEY` placeholders + `GEMINI_BASE_URL=…/google` |
| `TELEGRAM_BOT_TOKEN` | `telegram` → `https://api.telegram.org` (token in the `/bot<token>/` path) | `TELEGRAM_BOT_TOKEN=0:aitown-credential-gateway`; the installer sets `platforms.telegram.extra.base_url` |
| `AITOWN_WOODPECKER_TOKEN` | `woodpecker` → `AITOWN_WOODPECKER_URL` on the Tailnet (bearer, `GET`/`HEAD`) | `AITOWN_WOODPECKER_URL=…/woodpecker` (no token) |
| `FIRECRAWL_API_KEY` | `firecrawl` → `https://api.firecrawl.dev` (bearer; `/v2/search` and `/v2/scrape` with URL provenance) | placeholder + `FIRECRAWL_API_URL` pointing at the gateway's `aitown-firecrawl` alias (port 8080, no path) |

1. Fill `secrets/examples/hub-credential-gateway.example.yaml` outside the repository with the keys you use (all optional; leave `ANTHROPIC_API_KEY`, `GOOGLE_API_KEY`, and `OPENAI_API_KEY` empty when using direct Claude Pro/Max, Google AI Ultra, and ChatGPT/Codex subscriptions) and import it: `./bin/aitown configure secrets import-file hub-credential-gateway --source /path/to/plaintext.yaml`.
2. `aitown configure secrets apply --target hub` streams the real values to `/opt/aitown/hub/credential-gateway/.env` and derives `/opt/aitown/hub/hermes/credential-gateway.env` (placeholders and base URLs for the keys present). A key without a gateway route is refused before anything is written. `--dry-run` lists both destinations.
3. Restart both containers: `docker compose -f hub/compose.yaml up -d credential-gateway hermes`. The gateway logs the routes it enabled (names only).
4. **Verify:** `docker exec aitown-hermes env | grep -E '_API_KEY|_TOKEN'` shows only placeholders; `docker logs aitown-credential-gateway` shows one JSON line per request with `status` and no credential. For Firecrawl, a search logs `recorded N result urls` and a refused page logs `provenance denied: <host>`. `recorded 0 result urls` after successful searches, or `request field ... not allowed`, means the Firecrawl SDK or API changed shape: adjust `result_arrays` or `request_fields` in `hub/credential-gateway/routes.yaml` (never add `actions`, `headers`, `webhook` or `scrapeOptions`).
5. **Rotation:** replace the value in the SOPS file, re-apply and restart `credential-gateway` only; Hermes is unaffected. Revoke the old key at the provider afterwards.

OAuth subscriptions (`openai-codex`, `claude-subscription-directsdk`, `google-ai-ultra`, and `nous`) are logged in inside Hermes (`claude auth login` or `hermes auth add <provider>`) and refreshed by Hermes itself, so they are not gateway credentials; their tokens live in the `hermes-home` volume (`/var/lib/aitown/hermes-home/claude` for Claude) and can only reach their own allowlisted hosts (`hub/hermes/egress-allowlist.yaml`).

### Factory observation credentials

After the Spoke RBAC has synced and the `hub-credential-gateway` and `spoke-vmauth` profiles exist, run `./bin/aitown configure secrets bootstrap-observer --json`. It requests a one-year ServiceAccount token over verified SSH, reads the K3s CA, and reuses or adds a distinct query-only `hub-reader` token. Only encrypted SOPS files are written; unrelated keys and the metrics writer are preserved. The report shows the actual token expiry, which the API server may shorten. Rerun before that expiry or after reprovisioning the Spoke.

Deploy a signed credential-gateway image supporting `ca_env` and `query_params` together with the updated routes. An older binary rejects those fields. Apply the Spoke profile and restart `monitoring/vmauth-ingest`; publish the internal query HTTPRoute through GitOps. Then sync the Hub, apply its profile and recreate `credential-gateway` and Hermes using the matching signed image. The Factory Monitor and Delivery views require no kubeconfig or `kubectl` in Hermes.

### Private GitHub repository import

Connect a GitHub App once, then manage repository access in the App installation on GitHub. Factory agents, the Integrations tab and the migration selector share the installation catalog. There is no second repository allowlist in aitown and no `--github-repo` setup flag.

1. Create a dedicated GitHub App with `Contents: read` and the implicit `Metadata: read`, no write, workflows, administration or organization permissions. Disable webhooks; no public callback is needed. Install on the source account using **Only select repositories**. Keep the RSA PEM key outside the repository.
2. On the workstation, run the guided connection:

   ```bash
   ./bin/aitown configure integrations github
   ```

   The assistant asks for the App ID and local PEM path, validates the App, discovers installations and lets you choose the account. You do not type an installation ID or repository list. It encrypts the identity/key in SOPS and reports that Hub application is pending; it neither applies secrets nor migrates repositories. See `--help` for the noninteractive `--json` path.
   For automation, use the noninteractive equivalent (when only one installation qualifies):

   ```bash
   ./bin/aitown configure integrations github \
     --app-id APP_ID --private-key-file /secure/path/app.pem --json
   ```

   If several accounts qualify, add `--installation-account ACCOUNT`. No repository name is needed.

3. Deliver the matching signed gateway image and `routes.yaml` together, apply the Hub profile with `aitown configure secrets apply --target hub`, then recreate the gateway and Hermes. The prior binary rejects the new route schema. Hermes receives only `AITOWN_FORGEJO_IMPORT_GATEWAY_URL` for this connection.

The **Integrations** tab shows the App, connected account, status, available repositories and last refresh. **Refresh** reloads the catalog; **Manage access on GitHub** opens the installation settings. Adding or removing selected repositories on GitHub requires no aitown configuration change or container restart. This first version connects one App installation.

In **Flow & Sandboxes**, choose **Private GitHub**, search for the repository and explicitly migrate it. The Lead can use `factory_github_integration(refresh=true)` to discover the same sources and `factory_migrate_repository(source_url, source_auth='github')` to import. Public HTTPS migration remains unchanged. Migration creates no Kanban card and launches no onboarding.

The gateway uses a metadata-only discovery token to paginate the installation catalog and verifies current installation membership before every migration, including when a clone token is cached. GitHub outages, removed access, a suspended installation or insufficient permissions block the operation before Forgejo. It mints a token limited to the chosen repository with `contents: read`, never returns credentials to the caller, and forces a private non-mirror destination in the import organization. Infrastructure/governance repositories remain blocked by platform policy even when selected in GitHub.

SOPS stores `AITOWN_IMPORT_GITHUB_APP_ID`, `AITOWN_IMPORT_GITHUB_INSTALLATION_ID` and `AITOWN_IMPORT_GITHUB_APP_PRIVATE_KEY` (base64 PEM); the existing Forgejo organization/importer token come from `hub-hermes-env`. Repository names are discovered at runtime. Reconnecting removes the obsolete PAT and repository-list fields from both `data` and `stringData`. Reprovisioning restores the connection and rebuilds the catalog without recreating the App.

The App key remains a long-lived secret; rotate it through the workstation assistant, apply and recreate the gateway, then revoke the old key in GitHub. Suspend or uninstall the App installation to block GitHub access. Neither the browser nor Hermes/worker containers receive the App key or source tokens. Hermes retains its existing Forgejo importer token for metadata and protection steps.

An existing empty destination remains blocked for separate recovery; reconnecting the App never deletes, recreates or fills it implicitly. Onboarding is a separate action after verification, and merges remain human decisions.


## 8. Factory Housekeeper Profiles (ADR-0013)

The Factory Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) is opt-in. Its five profiles are optional: the setup wizards never prompt for them, a Hub without them deploys unchanged, and `aitown configure secrets apply` silently skips a profile that was not imported. Each profile is streamed to one env file read by one component, and accepts only its own keys; a stray key (an LLM key, a Telegram token, an age key) is rejected before anything is written.

| Profile | Destination | Keys | Read by |
|---|---|---|---|
| `hub-housekeeper-api` | `/opt/aitown/hub/housekeeper/api.env` | `HOUSEKEEPER_AGENT_TOKEN_SHA256`, `HOUSEKEEPER_POLLER_TOKEN_SHA256`, `HOUSEKEEPER_WRITER_TOKEN_SHA256`, `HOUSEKEEPER_OPERATOR_USER_IDS`; optional `HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT`, `HOUSEKEEPER_MAX_LEASES_PER_DAY`, `HOUSEKEEPER_MAX_CONCURRENT`, `HOUSEKEEPER_COMMENT_MAX_CHARS`, `HOUSEKEEPER_LEASE_TTL_MAX_S`, and together `HOUSEKEEPER_FORGE_REPO` + `HOUSEKEEPER_FORGE_READ_TOKEN` | `housekeeper-api` |
| `hub-housekeeper-writer` | `/opt/aitown/hub/hermes/housekeeper-writer.env` | `HOUSEKEEPER_WRITER_TOKEN` | `hermes` (optional `env_file`; the factory plugin's housekeeper client stays off without it) |
| `hub-housekeeper-poller` | `/opt/aitown/hub/housekeeper/poller.env` | `TELEGRAM_BOT_TOKEN`, `TELEGRAM_OPERATOR_CHAT_ID`, `TELEGRAM_OPERATOR_USER_IDS`, `HOUSEKEEPER_POLLER_TOKEN` | `housekeeper-poller` only |
| `hub-housekeeper-agent` | `/opt/aitown/hub/housekeeper/agent.env` | `HOUSEKEEPER_AGENT_TOKEN`, `HOUSEKEEPER_FORGE_TOKEN` (no LLM key) | `housekeeper-scheduler`, which hands exactly these two values to each runner container |
| `hub-housekeeper-gateway` | `/opt/aitown/hub/housekeeper/gateway.env` | `HOUSEKEEPER_MINIMAX_API_KEY` and/or `HOUSEKEEPER_ZAI_API_KEY` (one dedicated key per provider, each with a hard budget; the default model chain needs both) | `housekeeper-gateway` only |

Create and rotate these profiles with `aitown configure housekeeper init` (or `setup`, which also applies the branch protection; see the [housekeeper runbook](housekeeper.md#2-enable)). It generates the three machine tokens and their digests, discovers the operator's Telegram ids, validates the bot and forge tokens, writes all five profiles and the `hub-core` keys, and is idempotent. What you do by hand is create the BotFather bot, your own fine-grained forge token (without `Administration`) and the dedicated MiniMax and Z.ai keys with a spend limit at each provider; the numbered steps below mark each of those, and keep the manual equivalent of what `init` does. The `aitown housekeeper` commands (including `work`) run on the workstation and decrypt `hub-housekeeper-poller` and, for the brief of `work` only, `hub-housekeeper-agent`; they need the age key (`SOPS_AGE_KEY_FILE`) and both profiles imported, and never put a token in an argument, the environment or a log ([housekeeper runbook §7](housekeeper.md#7-work-a-defect-yourself-from-your-workstation)).

Templates: `secrets/examples/hub-housekeeper-{api,writer,poller,agent,gateway}.example.yaml`. The files are 0600 and owned like every other Hub env file. Hermes derives no placeholder or base URL from `hub-housekeeper-gateway`, `hub-credential-gateway` refuses `HOUSEKEEPER_MINIMAX_API_KEY` and `HOUSEKEEPER_ZAI_API_KEY` (and `hub-housekeeper-gateway` refuses the key name of the former single-provider setup), and `hub-hermes-env` refuses any `HOUSEKEEPER_*` key: the only housekeeper value Hermes ever holds is the writer token.

1. **Create the bot by hand (BotFather).** In Telegram open `@BotFather`, send `/newbot`, and name the bot **AITown Housekeeper** (pick any free username). Give the token to `init` at its prompt; it ends up in `TELEGRAM_BOT_TOKEN` of `hub-housekeeper-poller`. Use a dedicated bot: never reuse the Hermes bot (`hub-credential-gateway`) or the Alertmanager bot, and `aitown configure secrets apply` refuses a poller that shares the Hermes bot token. `init` discovers your numeric ids from a message you send to the bot and fills `TELEGRAM_OPERATOR_CHAT_ID`, `TELEGRAM_OPERATOR_USER_IDS` and the API's own allowlist `HOUSEKEEPER_OPERATOR_USER_IDS`. Manual equivalent: send the bot one message from your own account, read `https://api.telegram.org/bot<token>/getUpdates` once on the workstation to find your numeric `chat.id` and `from.id`, and fill all three keys.
2. **Machine tokens: `init` generates them.** Manual equivalent: generate three distinct machine tokens and the digests the API stores (`printf %s TOKEN | sha256sum`). Keep the plaintext only in its own profile:

   ```bash
   for role in agent poller writer; do
     tok="$(openssl rand -hex 32)"
     echo "$role token  (own profile): $tok"
     echo "$role digest (API profile): $(printf %s "$tok" | sha256sum | cut -d' ' -f1)"
   done
   ```

   Run it in a private terminal and clear the scrollback afterwards. Put the tokens in `HOUSEKEEPER_AGENT_TOKEN` (`hub-housekeeper-agent`), `HOUSEKEEPER_POLLER_TOKEN` (`hub-housekeeper-poller`) and `HOUSEKEEPER_WRITER_TOKEN` (`hub-housekeeper-writer`), and the digests in the matching `*_SHA256` keys of `hub-housekeeper-api`. Apply refuses a digest that does not match its token, and three identical or reused digests.
3. **Forge credentials (the token by hand, the protection by `protect`).** `HOUSEKEEPER_FORGE_TOKEN` is a fine-grained GitHub token limited to the factory repository with `Contents: read and write` and `Pull requests: read and write`, and never `Administration`, `Workflows` or a merge or bypass right. The protected-merge gate is repository configuration: branch protection on the default branch with required review and required status checks, this credential excluded from every bypass list, and `CODEOWNERS` on the protected paths. `aitown configure housekeeper protect` applies and verifies that protection, and `--live` proves on a throwaway branch that this token's push is refused (and its merge too, unless this is single-owner mode, where the merge is recorded as a finding) ([housekeeper runbook §3](housekeeper.md#3-branch-protection-adr-s1-acceptance)); do not enable the runner if it fails. `init` accepts the token only if it can push. GitHub reports your account role (`admin`) for every token you issue on your own repository, so a fine-grained token on an `admin` or `maintain` account is accepted only when capability probes prove it cannot reach the administration endpoints (single-owner mode, where you merge manually; see the [housekeeper runbook §3](housekeeper.md#3-branch-protection-adr-s1-acceptance)); a classic token on such an account is refused, and a separate machine account or GitHub App restores a technical merge gate. The optional `HOUSEKEEPER_FORGE_READ_TOKEN` (with `HOUSEKEEPER_FORGE_REPO=owner/repo`, set together or not at all) is a different, read-only token the API uses to verify merges out of band; without it, repository-change closures fail closed and you close the card yourself.
4. **LLM keys, by hand.** The Housekeeper talks to exactly two providers, MiniMax and Z.ai, and a model chain is a primary on one and a fallback on the other, so the default chain needs both. Create one dedicated key per provider with a hard budget set at that provider and give them to `init` (`--minimax-key-stdin|-env`, `--zai-key-stdin|-env`, or the hidden prompts); they are written to `HOUSEKEEPER_MINIMAX_API_KEY` and `HOUSEKEEPER_ZAI_API_KEY` of `hub-housekeeper-gateway`, and the two must differ. They are never shared with `hub-credential-gateway` (never reuse the Hermes `MINIMAX_API_KEY` or `ZAI_API_KEY`). To replace one later, run `init --reconfigure minimax` or `--reconfigure zai`.
5. **Manual equivalent of `init --apply`:** import each profile and apply (the profiles are cross-checked when applied together):

   ```bash
   ./bin/aitown configure secrets import-file hub-housekeeper-api --source /path/to/plaintext.yaml
   # repeat for hub-housekeeper-writer, -poller, -agent and -gateway, then
   ./bin/aitown configure secrets apply --target hub --dry-run
   ./bin/aitown configure secrets apply --target hub
   ```

6. Recreate the affected containers: `docker compose -f hub/compose.yaml up -d housekeeper-api housekeeper-poller housekeeper-gateway housekeeper-scheduler hermes`.
7. **Verify:** `docker exec aitown-hermes env | grep HOUSEKEEPER` prints only `HOUSEKEEPER_WRITER_TOKEN`; the poller container is the only one with `TELEGRAM_BOT_TOKEN` among the housekeeper services; the runner container never has `TELEGRAM_*`, an `*_API_KEY` or an age key.
8. **Rotation:** `aitown configure housekeeper init --rotate` regenerates the agent, poller and writer tokens and rewrites every dependent profile (then apply and recreate the containers as in steps 5 and 6). By hand, rotate each token independently (and after any suspected prompt-injection incident): generate a new token, update its own profile and the digest in `hub-housekeeper-api`, re-apply, recreate the two affected containers, then discard the old value. Rotate the BotFather token with `/revoke`, the forge tokens in GitHub, and the two LLM keys at their providers.

## Related Documentation

- [Security Model](../security-model.md)
- [ADR-0013: Factory Housekeeper](../adr/ADR-0013-factory-housekeeper.md)
- [CLI Reference](../cli-reference.md)
- [Recovery Runbook](recovery.md)
