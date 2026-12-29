[English](ADR-0010-credential-gateway-hermes-egress.md) | [Português](../../pt-BR/adr/ADR-0010-credential-gateway-hermes-egress.md)

# ADR-0010: Credential Gateway and Hermes Egress Lockdown

> **Note (V2):** the nodes are now named `bright` (VPS 1, formerly "Hub") and `handover` (VPS 2, formerly "Spoke" or "products node"). This record keeps the names of its time.

- **Status:** Accepted
- **Scope:** `cmd/credential-gateway`, `internal/credgateway`, `hub/credential-gateway/routes.yaml`, `hub/hermes/egress-allowlist.yaml`, `hub/compose.yaml` (`hermes`, `hermes-bootstrap`, `credential-gateway`, `hermes-egress-proxy`, `hermes-net`), `internal/secrets/{secrets.go,gateway.go}`, `internal/security/hubchecks.go` (`sec-hub-hermes-credential-boundary`), `hub/images/hermes/lock.sh`

## Context

The `hermes` container runs the Architect Lead, the Kanban dispatcher and the Telegram gateway. It reads untrusted content (issues, PR diffs, web search results, MCP answers, Telegram messages), so a prompt injection that reaches any tool able to read the environment or make an HTTP request has to be assumed. Before this decision that container held in its environment every LLM API key (Anthropic, OpenAI, Kilo Code, Google), the Telegram bot token, the Woodpecker token, the three per-role forge tokens and the dashboard password. It sat on `edge-net` with unrestricted internet access, so one successful injection could send all of them to any host. (A separate bug blanked most of them: the service's `environment:` block re-declared the keys as `${VAR:-}`, which overrides `env_file` values with empty strings.)

The goal is that a compromised Hermes process holds as few credentials as possible and can reach as few hosts as possible. Four options were evaluated:

| Option | What Hermes ends up holding | Cost and fit |
|---|---|---|
| Vault / OpenBao (or Hermes's own `secrets:` SecretRef to Bitwarden/Vault) | Every key, in plaintext in its process environment: SecretRef resolves the secret and injects it into the environment at start | LLM API keys are static, so Vault's dynamic secrets do not apply. Adds a stateful server, unseal and backup procedures and RAM on a Hub whose limits already exceed physical memory. It changes where keys are stored, not who can read them; SOPS + age already covers keys at rest. |
| LLM proxy (LiteLLM and similar) | No LLM keys | Puts every key into a large third-party Python application with its own dependency tree; LiteLLM's PyPI package was compromised on 2026-03-24. The component that holds every key has to be small and reviewable. It covers LLM APIs only, not Telegram or Woodpecker. |
| Hermes `iron-proxy` integration | Unchanged | It protects Hermes's sandboxed terminal backends with a TLS-intercepting proxy, not the Hermes process itself, and needs a MITM CA trusted by the clients. |
| **In-repo credential gateway + network lockdown** (chosen) | Placeholders for API-key credentials | About 720 lines of stdlib Go in the repository, reviewed like the egress proxy; one more container (64 MiB). |

## Decision

1. **Credential gateway** (`cmd/credential-gateway`, `internal/credgateway`). It is a reverse proxy with fixed routes (`hub/credential-gateway/routes.yaml`): `anthropic`, `openai`, `kilocode`, `google`, `telegram` and `woodpecker` (ADR-0011 adds `firecrawl`, with URL provenance). Each route has one `https` upstream, given either literally or through `upstream_env` for the Tailnet Woodpecker URL. Upstreams with an IP literal, userinfo, query or fragment are rejected. Each route also lists its allowed methods. For every request the gateway:
   - removes any credential the caller sent: the `Authorization`, `Proxy-Authorization`, `X-Api-Key`, `X-Goog-Api-Key`, `Api-Key` and `Cookie` headers, the forwarding headers, and the `key`, `api_key`, `apikey`, `access_token` and `token` query parameters;
   - injects the real credential as a bearer token, as a named header, or into the Telegram `/bot<token>/` path;
   - redacts any echo of the credential from response headers and from streamed bodies, and drops `Set-Cookie`;
   - dials only public addresses. Loopback, RFC 1918, link-local/metadata and CGNAT addresses are refused unless the route sets `tailnet: true`;
   - streams SSE unbuffered, and enforces a body limit and a concurrency limit;
   - writes a JSON audit line without the credential (the Telegram path is masked as `/bot***/`).

   It refuses CONNECT, absolute-form and `Upgrade` requests, so it cannot be used as a general proxy. Credentials come only from its own env file (SOPS profile `hub-credential-gateway`) and are removed from the process environment once loaded. A route without a credential answers `503`. The container is read-only, non-root and `cap_drop: ALL`, publishes no ports, and is reachable only from `aitown-hermes-net`.
2. **Hermes holds placeholders only.** `aitown configure secrets apply` derives `hermes/credential-gateway.env` from the gateway profile. For each configured key it writes the placeholder `aitown-credential-gateway` (`0:aitown-credential-gateway` for Telegram) and the matching base URL: `ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, `KILOCODE_BASE_URL`, `MINIMAX_BASE_URL`, `GLM_BASE_URL`, `GEMINI_BASE_URL` or `FIRECRAWL_API_URL`. A key in the gateway profile that has no route fails the apply, so a key can never silently land in Hermes. Under Hermes `gateway.multiplex_profiles=true`, routed turns and managed workers drop container-level LLM/Firecrawl environment variables and read only from `<profile>/.env`. On runtime startup (`hub/images/hermes/entrypoint.sh`, `aitown-governance` plugin registration, and `install_profiles.py sync-gateway-env`), strictly validated LLM and Firecrawl placeholders and internal gateway URLs (never real secrets and never `TELEGRAM_BOT_TOKEN` into worker profiles) are mirrored into each profile's `.env` with `0600` permissions, and stale gateway placeholders are pruned; `install_profiles.py check` and `aitown smoke` (`factory-profile-routes`) verify convergence and multiplexed route resolution. The factory installer points Telegram at the gateway through `platforms.telegram.extra.base_url`/`base_file_url`, and the Woodpecker plugin uses `AITOWN_WOODPECKER_URL=http://aitown-credential-gateway:8080/woodpecker`. All Hermes secrets come from `env_file`, never from `environment:`.
3. **Hermes has no direct route out.** It is attached only to `internal-net` and `aitown-hermes-net`, both `internal: true`, so it has no route to the internet, the host or the Tailnet. Docker's embedded DNS does not resolve external names there, which also closes DNS as an exfiltration path. It reaches two things:
   - the gateway, directly (`NO_PROXY`);
   - `hermes-egress-proxy`, a second instance of the audited `sandbox-egress-proxy` binary with its own allowlist (`hub/hermes/egress-allowlist.yaml`). The allowlist holds non-wildcard domains, each with a justification: the OAuth inference providers, the model metadata catalog (`models.dev`), and the Lead's MCP host. (The query-only web-search engines it first listed were replaced by Firecrawl through the gateway, ADR-0011.) Wikipedia is excluded because anonymous edits would make it a public write channel. Forgejo is added through `allowed_tailnet_hosts`. Raw IPs and private and metadata addresses stay blocked.
4. **Install time is separated from run time.** Plugin and profile installation needs GitHub and PyPI. It runs in `hermes-bootstrap`, a one-shot container from the same image, on `edge-net`, with no secret and no env file. Runtime Hermes starts only after it completes successfully. Runtime Hermes skips the installer (`AITOWN_SKIP_FACTORY_BOOTSTRAP=1`) and runs with `HERMES_DISABLE_LAZY_INSTALLS=1`. Hermes ≥ 1.0 installs some providers, platforms and tools from PyPI on first use. The ones the factory uses (`anthropic`, `telegram`, `firecrawl`, `mcp`; `ddgs` until ADR-0011) are therefore hash-locked into the image by `make hermes-lock`.
5. **Enforced by the audit.** `sec-hub-hermes-credential-boundary` (Critical) fails in any of these cases:
   - the three services are missing;
   - Hermes joins a non-internal network or uses `network_mode`;
   - a secret-like variable appears in Hermes's `environment:`;
   - its proxy variables point anywhere other than `hermes-egress-proxy`;
   - Hermes loads the gateway's env file;
   - the gateway is writable, keeps capabilities, publishes ports or mounts `docker.sock`;
   - a route upstream is not `https`;
   - the Hermes allowlist has a wildcard or a GitHub domain, or connects directly to a gateway upstream host unless the route explicitly sets `direct_oauth: true` (allowed solely for `anthropic` at `api.anthropic.com` and `google` at `generativelanguage.googleapis.com`, and strictly forbidden by `internal/credgateway/config.go` on `provenance`/fetch-capable, `tailnet`, or `telegram_path` routes).

   Each case has a mutation test.

### Read-only Spoke observation

The gateway also holds `AITOWN_OBSERVER_TOKEN`, `AITOWN_OBSERVER_CA` and `AITOWN_VM_READ_TOKEN`. Its `kube` route permits exact GET list paths with a route-specific K3s CA. Its `victoriametrics` route permits only instant queries through a separate query-only vmauth user. Hermes receives `AITOWN_OBSERVER_URL` and `AITOWN_VICTORIAMETRICS_URL` only. Bootstrap and rotation run on the workstation and persist encrypted profiles; observer credentials are never mounted into Hermes.

### Woodpecker repository activation (optional)

The optional `woodpecker-activate` route (`POST /woodpecker-activate/activate`) activates a repository in Woodpecker CI after a migration. It needs a Woodpecker admin token, which only the gateway holds (`AITOWN_WOODPECKER_ADMIN_TOKEN`), and it is restricted to repositories of the `AITOWN_WOODPECKER_ACTIVATE_ORG` organization. The read-only `woodpecker` route is unchanged. Hermes receives only `AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL`: it holds no token, sends no credential, accepts that variable only when it is exactly `http://aitown-credential-gateway:8080/woodpecker-activate`, and only the Architect Lead may request an activation. A missing or failed activation is reported as a status and never fails the migration.

### Private repository import

Private GitHub imports use the connected GitHub App installation as the sole repository authorization source. The gateway discovers selected repositories using metadata-only tokens and verifies current installation access before every clone, even with a cached contents token. It blocks platform infrastructure repositories, enforces a fixed Forgejo migration endpoint and destination organization, and mints one-repository read-only tokens without returning them to Hermes or workers. The Integrations panel and Lead tool consume only a sanitized catalog. The workstation command `aitown configure integrations github` discovers installations and persists the App identity/key in SOPS without a repository allowlist. It performs no migration or deployment; existing empty targets stay blocked for separate recovery. Gateway image and routes must ship together.

## Consequences

- **Positive:** a compromised Hermes process no longer yields an LLM API key, the Telegram token or the Woodpecker token, and it can only reach allowlisted hosts. Keys are confined to a small, reviewable component that only Hermes can reach.
- **Residual risks:**
  - **OAuth subscription tiers stay in Hermes.** These are `openai-codex` (ChatGPT), `claude-subscription-directsdk` (Claude Pro/Max under `/var/lib/aitown/hermes-home/claude`), `google-ai-ultra` (Google AI Ultra), and `nous` (Nous Portal). Hermes refreshes their tokens itself and keeps them in `hermes-home`, so the gateway cannot inject them. Dual-mode routes (`anthropic` and `google`) opt in via `direct_oauth: true` so direct subscription users can reach `api.anthropic.com` and `generativelanguage.googleapis.com` through `hermes-egress-proxy` without weakening gateway isolation for fetch-capable (`api.firecrawl.dev`) or non-OAuth routes. Moving those tiers to API keys brings them behind the gateway.
  - **The per-role forge tokens and the dashboard password stay in Hermes.** The factory plugin uses the acting role's token in-process and forwards it per exec to that role's sandbox. A follow-up (phase 2) is broker-minted, per-sandbox, short-lived capability tokens.
  - **Allowlisted hosts are still theoretical exfiltration channels.** The list is kept to hosts whose content an attacker cannot read back, and every addition is a reviewed change.
  - **The gateway is a high-value target.** It holds every API key in memory; that is mitigated by its size, read-only container, no published ports and reachability only from `aitown-hermes-net`.
  - **Echo redaction is best effort.** It matches the exact credential bytes, not encodings of them.
- **Cost:** one extra container (64 MiB) plus the proxy instance (64 MiB). Bundling the four extras made the Hermes image larger (it is about 2.7 GB with PM's required tools). A change to plugins or profiles on the Hub now applies through `docker compose up -d`, which re-runs `hermes-bootstrap`, rather than inside the running container.
- **Verified locally:** a compose stack with the real images showed the following.
  - Hermes got no response from the internet directly and could not resolve external names.
  - Through the proxy, an allowlisted host answered, GitHub was refused and the metadata IP was refused.
  - Hermes's environment held placeholders only.
  - Hermes's own provider resolver produced the gateway base URLs for Anthropic, OpenAI and Kilo Code.
  - The Anthropic SDK and python-telegram-bot, configured exactly as Hermes configures them, reached the real APIs through the gateway with deliberately invalid keys (`401`/`InvalidToken`), proving routing, TLS and injection.
  - The four baked extras were importable without any lazy install.
  - A `ddgs` web search returned results through the proxy while Wikipedia, Grokipedia and Startpage were refused (before ADR-0011 replaced it).
  - Unknown routes returned `404` and unconfigured routes `503`, and the audit log held no credential.
- **Not verified here:** a live Hub deployment, calls with valid keys and the CI image build.
