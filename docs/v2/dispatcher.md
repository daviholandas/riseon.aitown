# Bright dispatcher

The dispatcher polls GitHub Issues, calls Hermes over a Unix socket, publishes a pull request, and serves the dashboard and its authenticated API on one HTTPS origin. A human merges the pull request. GitHub labels, checks, reviews and deployment evidence drive the workflow.

## Configuration

Mount the dashboard build at `/srv/dashboard` and a configuration file at `/etc/aitown/dispatcher.yaml`.

```yaml
origin: https://factory.example.com
owner: owner-login
app_bot: example-factory[bot]
authors: [another-allowed-author]
concurrent: 1
daily_runs: 12
daily_tokens: 60000000
run_token_reserve: 10000000
metrics_url: https://metrics.example.com
projects:
  - repo: octo-org/example
    checks: ["verify / verify", "security / security"]
    check_app: github-actions
    deploy_repo: octo-org/deploy
    deploy_actor: example-deployer[bot]
    production_url: https://app.example.com
```

Project `repo` and `deploy_repo` names are normalized to lowercase during validation; duplicates that differ only by case are refused.

Add the board labels to each project before starting. The Owner and the dispatcher App can create issues the dispatcher accepts at once. Only the issue author, the Owner and the dispatcher App can edit actionable issue contents, and approval must follow the current specification or edit. A sensitive diff is blocked before push and can be approved by moving it to Pronto.

The item and its detail include `content_version`, a digest of the displayed title and issue body. The approval dialog shows that snapshot. A dashboard move that records approval sends `content_version` with `from` and `to`, including for sensitive and blocked items. Missing or stale versions return HTTP 409 before any approval or label change and refresh the board and detail. The Owner must read the current version before approving again.

Only the Owner and the dispatcher change `type:`, `stage:` or remove `sensitive`/`blocked`; the Owner counts the same whether the label comes from the dashboard or straight from GitHub. Adding `sensitive` or `blocked` tightens control and counts from anyone. On an issue neither has accepted yet, labels from another actor are a suggestion: the item stays in Backlog with `needs_owner` and an event naming the actor, and a suggested `type:bug` does not skip approval. On an accepted item, a control-relieving change by another actor is not applied, the last trusted state stays, and the dispatcher blocks the item with `owner_action: unblock` until the Owner lifts it. When the actor or the label history cannot be determined, the item does not advance and nothing is written.

Keep the App PEM and `DISPATCHER_APP_ID`, `DISPATCHER_INSTALLATION_ID`, `DISPATCHER_PASSWORD_HASH` and optional `DISPATCHER_METRICS_TOKEN` in the dispatcher only. Use a bcrypt hash with cost 10–14. The default PEM path is `/run/secrets/dispatcher-app.pem` and can be changed with `DISPATCHER_APP_KEY`. The App installs on selected product repositories only and needs **Issues read/write**, **Contents read/write**, **Pull requests read/write**, **Checks read**, and **Deployments read**, plus implicit **Metadata read**. Never install it on the factory's own repositories — this one, the deploy repository, or any repository holding the workflows and images the factory depends on — because the dispatcher can push branches and open pull requests there. Restrict the default branch to human merge with its required checks and owner review. [GitHub App permissions](https://docs.github.com/en/apps/creating-github-apps/registering-a-github-app/choosing-permissions-for-a-github-app) · [Installation tokens](https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/authenticating-as-a-github-app-installation)

Run both services as UID 1000. Enable `AITOWN_DISPATCH_RUNNER=1` on Hermes and give both services a private socket mount at `/run/hermes-runner` and the sandbox workspace volume at `/workspaces`. The dispatcher mounts the socket directory read-only and keeps private Git objects and its journal on a separate volume at `/var/lib/aitown/dispatcher`. Only Hermes mounts the broker socket. Hermes persists receipts under `$HERMES_HOME/dispatcher-runs`. Remove `AITOWN_RUNNER_HOMES` from phase 2 configuration. Match `AITOWN_RUNNER_CONCURRENCY` to `concurrent`. The runner defaults to a 60-minute limit `AITOWN_RUNNER_TIMEOUT` (3600 seconds; maximum 7200). The sandbox broker sets `BROKER_MAX_TTL_SECONDS` to 3900 seconds so a sandbox outlives the runner timeout plus its 150-second stop grace.

Every run goes through the image's launcher, `aitown-hermes-role <architect-lead|engineer|reviewer> <run-id> --usage-file <ledger> -z <prompt>` (`AITOWN_HERMES_ROLE_COMMAND` overrides the path). The runner passes the real `$HERMES_HOME` and supplies `-z` and the prompt as separate arguments. The launcher manages `$HERMES_HOME/profiles/<run-id>` and the container entrypoint sweeps abandoned profiles on startup. The Lead keeps its memory in `$HERMES_HOME/memory`. Sign in once inside the Hermes container so Codex and Claude can use `$HERMES_HOME/auth.json` and `$HERMES_HOME/claude`. MiniMax, Z.AI and Kilo use the credential gateway routes, and Hermes uses each role's native ordered fallback chain. The Reviewer uses a broker-enforced read-only workspace, and the runner refuses review if a sandbox mount probe cannot verify that protection.

Expose the dispatcher through Caddy with the original HTTPS Host, and keep Hermes off that route: a Hermes that can reach `/api/v1/login` could hold the Owner's logins at the rate limit. Permit dispatcher outbound HTTPS to `api.github.com` and `github.com` through its allowlisted proxy. The metrics URL can be a base URL or its read-only `/api/v1/query` endpoint. Ensure it is reachable from the dispatcher; the metrics client bypasses the outbound proxy directly, so no `NO_PROXY` entry is needed. Missing metrics render as null.

## Failure handling

- A failed GitHub listing keeps the last board snapshot. A failed issue timeline delays only that item. When GitHub confirms an active issue has left the monitored set, the dispatcher requests a stop, releases the slot and shows the stopped run and an event for seven days: the item is served with `removed: true`, no owner action and no allowed moves, and the dashboard shows it as "Issue removida". Label writes preserve concurrent controls, and the dispatcher checks the latest controls before submitting a run and opening a PR. The dispatcher follows pagination links on the GitHub API origin. [GitHub REST pagination](https://docs.github.com/en/rest/using-the-rest-api/using-pagination-in-the-rest-api)
- A label event with an unknown actor or missing history pauses the item and sets `needs_owner`, `owner_action: "accept_history"` and a reason. The owner confirms the history through the authenticated `POST /api/v1/items/{owner}/{repo}/{number}/retry` with `{"accept_history":true}`; a retry without it is refused with 409. The dashboard asks what the owner is accepting before sending it. This acknowledges the gaps without applying unattributed changes that relax control. Each newly detected unauthorized relaxation still requires acknowledgment.
- The local journal reserves the execution before calling the runner. The runner persists its receipt before starting. A dispatcher restart reattaches by ID. A runner restart marks an interrupted execution failed and removes its sandbox. A stop gives the launcher up to 150 seconds for client, gateway and broker cleanup before forced termination. Up to 16 KiB of launcher stderr is saved locally per run in `$HERMES_HOME/dispatcher-runs/<run-id>.stderr`. The board uses fixed messages for launcher exit codes. Exit 3 asks for human input and exit 4 reports a factory failure and restores the revision round.
- Failed runs can report `failure_kind` and a quota `retry_at` in UTC. The runner reads the structured Hermes usage ledger and recognizes quota, login, provider unavailability and unknown model. The board uses the recognized provider identity and a fixed message with a corrective action. Provider response text and stderr stay out of the board.
- Each role's profile lists its fallback providers. When the primary answers a quota or login error, Hermes continues with the next provider of the chain and the board shows the provider and model that completed the run. A failure reaches the owner only after the chain is exhausted. Hermes records a key that answered 401 as exhausted in the credential pool of its root home, shared by every later run. For the gateway providers (MiniMax, Z.AI, Kilo) this was checked against the image: the next run still calls the gateway and completes once the provider answers again.
- Prompts use a 120 KiB UTF-8 budget. The dispatcher marks truncated CI or review feedback and blocks the item if the issue, specification and criteria still exceed the budget.
- Untrusted issue edits, malformed role output, missing verified usage, timeouts, an unexpected PR head, and a disallowed change block the issue. The dispatcher reads the default branch's `factory.yaml` for sensitive paths. It rejects protected paths, symlinks, submodules and special files. An owner can retry a blocked execution from the dashboard once the cause is addressed.
- CI failure or a request for changes allows three Engineer revisions on the same PR. After the third, `retry` is refused with 409 and the Owner decides: moving the issue to Refinamento resets the rounds. Without a free slot or daily quota an item stays in Pronto and says so in an event instead of moving to Em desenvolvimento. The UTC daily budget reserves tokens before admitting a run and uses the reported input and output afterwards. Missing usage consumes the full reservation. A report that exceeds its reservation blocks publication. The reservation is an admission limit because provider usage is only available after the calls.
- A merge on the default branch moves the issue to Homologação. A successful `production` deployment from `deploy_actor` on the exact merged commit moves it to Concluído. A deployment status can link to a PR on `deploy_repo`. The Owner can also confirm an already successful production deployment manually by applying `stage:done` on GitHub after the dispatcher placed the issue in Homologação.
