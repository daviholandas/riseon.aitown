[English](housekeeper.md) | [Português](../../pt-BR/runbooks/housekeeper.md)

# Runbook: Factory Housekeeper

The Factory Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) works the `DF — …` defect cards that factory-scope blockers create: one ephemeral, isolated `omp` container per run, one defect per run, a branch and a pull request on the factory repository, and a closure request that the defect API verifies server-side. It is **opt-in** and **implemented but not yet verified on a live Hub**: the gVisor run, Hub headroom, the branch-protection demonstration, Telegram retention, the benchmark against Hermes and the plugin writer's concurrent behaviour are still open (see the ADR). This runbook makes no speed, cost or quality claim; the only numbers below are configured initial defaults.

## 1. What you need

- A deployed Hub ([bootstrap runbook](bootstrap.md)) with the factory plugin running in Hermes and the `runsc` runtime registered.
- The factory repository on GitHub, with the branch protection of section 3 in place **before** the runner credential exists.
- A `Hub Images` workflow run on `main` that built and signed `aitown-housekeeper` (the runner) and `aitown-housekeeper-hub` (API and poller), and their digests.
- The five SOPS profiles `hub-housekeeper-{api,writer,poller,agent,gateway}` from [secrets runbook §8](secrets.md#8-factory-housekeeper-profiles-adr-0013): a dedicated Telegram bot, three distinct machine tokens, a branch-push and pull-request forge token, an optional read-only forge token for merge verification, and a dedicated LLM key with a hard budget set at the provider.

## 2. Enable

1. **Add the optional keys to `hub-core`** (`secrets/examples/hub-core.example.yaml` shows them commented out). They are required only while the profile is enabled; a Hub without them starts exactly as before and keeps the broker's housekeeper profile disabled:

   | Key | Value |
   |---|---|
   | `AITOWN_HOUSEKEEPER_DIGEST` | the `aitown-housekeeper` digest from the Hub Images run |
   | `AITOWN_HOUSEKEEPER_HUB_DIGEST` | the `aitown-housekeeper-hub` digest from the same run |
   | `COMPOSE_PROFILES` | `housekeeper` |
   | `HOUSEKEEPER_MODEL` | the model id the dedicated LLM key can call (`provider/model`, default provider `anthropic`) |
   | `HOUSEKEEPER_FORGE_REPO` | `<owner>/<repo>` of the factory repository |
   | `HOUSEKEEPER_BROKER_SOCKET_GID` | optional; defaults to `10002`; must differ from `DOCKER_GID` and `BROKER_SOCKET_GID` |

   Without `HOUSEKEEPER_MODEL` and `HOUSEKEEPER_FORGE_REPO` the runner exits with code `2` before touching anything, and the start still counts against the scheduler's daily cap.
2. **Apply the secrets** (the housekeeper profiles are validated together; a wrong token digest or a stray key fails the whole apply):

   ```bash
   ./bin/aitown configure secrets apply --target hub --dry-run
   ./bin/aitown configure secrets apply --target hub
   ```

   Applying replaces `hub/.env`: re-run `aitown setup --role hub` (or `make hub-env-sync`) afterwards so `DOCKER_GID` and `BROKER_SOCKET_GID` are restored.
3. **Verify and pull the images** (with `COMPOSE_PROFILES` containing `housekeeper`, the two extra digests are verified too):

   ```bash
   make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>
   make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>
   ```

4. **Start it.** The broker is recreated with its housekeeper profile, and Hermes picks up the optional writer env file:

   ```bash
   docker compose -f hub/compose.yaml up -d
   docker compose -f hub/compose.yaml ps housekeeper-api housekeeper-poller housekeeper-gateway housekeeper-egress-proxy housekeeper-scheduler
   ```

   Run metrics need `/var/lib/aitown/textfile/housekeeper_scheduler.prom` to exist; the `hub_ops` Ansible role pre-creates it, so re-run that role on a Hub provisioned before the housekeeper existed.
5. **Check it is alive and unexposed:**
   - `docker logs aitown-housekeeper-scheduler` prints one JSON `tick` line per interval. `"reason":"snapshot_stale"` is expected until the factory plugin in Hermes has published its first defect snapshot (it needs `HOUSEKEEPER_WRITER_TOKEN` and `AITOWN_HOUSEKEEPER_API_URL` in Hermes); `"reason":"no_eligible_defect"` means nothing is open.
   - Send `/status` to the AITown Housekeeper bot from an allowlisted account: it answers `State: running`.
   - `docker port aitown-housekeeper-api` prints nothing, and nothing in `hub/caddy/Caddyfile` or the Tailnet ACL names the API.
   - `docker exec aitown-hermes env | grep HOUSEKEEPER` prints only `HOUSEKEEPER_WRITER_TOKEN` and the non-secret `AITOWN_HOUSEKEEPER_API_URL`.

## 3. Branch-protection demonstration (ADR S1 acceptance)

Do this once before enabling, and after any change to repository protection. If **any** step does not fail as stated, do not enable the runner: the protected-merge gate is repository configuration, not the token's scope.

1. **Protection on the default branch:** required pull-request review, required status checks (the same checks the repository already requires), no bypass for the runner's credential or its account (check every bypass list and ruleset), force pushes and deletions blocked, and `CODEOWNERS` assigning the operator to `factory/housekeeper/**`, `hub/images/housekeeper*/**`, `hub/housekeeper/**`, `hub/credential-gateway/**`, `hub/sandbox/egress-allowlist.yaml`, `hub/compose.yaml`, `internal/sandboxbroker/**`, `internal/housekeeper/**`, `cmd/housekeeper-scheduler/**` and `.github/**`.
2. **Token scope:** the runner's fine-grained token is limited to the factory repository with `Contents: read and write` and `Pull requests: read and write`, and has no `Administration` or `Workflows` permission. The optional read-only token has read permissions only.
3. **A push to the default branch fails.** From a scratch clone, with the token supplied through a credential helper or prompt (never on a command line you keep):

   ```bash
   git switch -c housekeeper/protection-check
   git commit --allow-empty -m "protection check"
   git push origin HEAD:main            # expected: rejected by branch protection
   git push origin HEAD:housekeeper/protection-check   # expected: accepted
   ```

4. **A merge fails.** Open a pull request from `housekeeper/protection-check` with the runner token and try to merge it with the same token (`gh pr merge` or the merge REST endpoint). Expected: refused (review and required checks outstanding, or the token not permitted). Delete the branch and close the PR afterwards.
5. **The read-only token cannot push** (`git push origin HEAD:housekeeper/protection-check` fails with it).
6. **Scopes on the API.** From the Hub host, with one scope's token, the other scopes' routes must answer `403`. For example, with the agent token (typed at the prompt, never stored):

   ```bash
   read -rs -p "agent token: " HK_TOKEN; echo; export HK_TOKEN
   img="$(docker inspect --format '{{.Config.Image}}' aitown-housekeeper-api)"
   docker run --rm -i --network aitown-housekeeper-ops-net -e HK_TOKEN --entrypoint python "$img" - <<'PY'
   import json, os, urllib.error, urllib.request
   base = "http://aitown-housekeeper-api:8080"
   def call(method, path):
       req = urllib.request.Request(base + path, method=method, data=b"{}", headers={
           "Authorization": "Bearer " + os.environ["HK_TOKEN"], "Content-Type": "application/json"})
       try:
           return urllib.request.urlopen(req, timeout=10).status
       except urllib.error.HTTPError as exc:
           return exc.code
   for method, path in [("POST", "/v1/control"), ("PUT", "/v1/snapshot"), ("GET", "/v1/intents"),
                        ("POST", "/v1/defects/x/operator-input")]:
       print(method, path, call(method, path))   # expected: 403 each
   PY
   unset HK_TOKEN
   ```

   Repeat with the poller token against `POST /v1/defects/x/lease` and `POST /v1/defects/x/close` (expected `403`).
7. **Fencing and idempotency** under a concurrent second run are covered by `python -m pytest factory/tests/test_housekeeper_api.py`; there is no separate live procedure.

Record the date and the result of each step in your own change log; the ADR lists this demonstration under "Still unverified on a live Hub" until you have done it.

## 4. Pause and resume

Talk to the **AITown Housekeeper** bot from an allowlisted account (`TELEGRAM_OPERATOR_USER_IDS` in the poller profile, and independently `HOUSEKEEPER_OPERATOR_USER_IDS` in the API profile; both are checked).

| Command | Effect |
|---|---|
| `/status` | `State: running` or `paused`; counts of open defects, defects being handled, handed off, deferred and pending apply |
| `/defects` | the open defects (up to 15) with flags `handling`, `handed-off`, `deferred`, `pending-apply` |
| `/pause` | persisted in the API: no new lease is granted and the scheduler defers every tick with reason `paused`, so no container is created. A run already in progress is **not** killed |
| `/resume` | clears the pause |

To stop a run that is already working: `/handoff <id>` revokes its lease; the runner notices at its next heartbeat (every third of the lease TTL, 500 s with the initial defaults) and stops without writing. For an immediate stop use `docker rm -f aitown-hk-<run-id>` (`docker ps --filter label=aitown.io/managed-by=sandbox-broker-housekeeper` lists runs).

## 5. Read run metrics

All numbers come from trusted components (the scheduler, the API, the containers' own exit state, the provider), never from the agent's report.

| Source | What it shows |
|---|---|
| `docker logs aitown-housekeeper-scheduler` | one JSON line per event: `tick` (`outcome` = `started`, `deferred` or `idle`, with `reason`, `defect_id`, `run_id`), `run_finished` (`outcome`, `exit_code`), `reaped`, and `api_error`, `broker_error`, `start_refused`, `start_failed`, `defer_report_failed` |
| node-exporter textfile `/var/lib/aitown/textfile/housekeeper_scheduler.prom`, shipped to the Spoke VictoriaMetrics by the existing `vmagent` | `housekeeper_scheduler_runs_started_total`, `housekeeper_scheduler_deferred_total{reason}`, `housekeeper_scheduler_runs_finished_total{outcome}` (`exit_ok`, `max_cost`, `schema_violation`, `killed`, `oom_killed`, `exit_error`), `housekeeper_scheduler_runs_reaped_total`, `housekeeper_scheduler_run_seconds_total`, `housekeeper_scheduler_last_run_seconds`, `housekeeper_scheduler_day_starts`, `housekeeper_scheduler_last_start_timestamp_seconds`, `housekeeper_scheduler_last_tick_timestamp_seconds` |
| `docker logs aitown-hk-<run-id>` (only while the finished container still exists, at most about one scheduler tick) | the runner's JSON events: `leased`, `omp_start` (`context_bytes`, `max_time_s`, `max_cost_usd`), `omp_done` (`exit_code`, `timed_out`, `elapsed_s`), `check` (`command`, `status`), `pr_opened`, `handoff`, `close_requested` |
| the defect card (comments written by the factory plugin) and `/defects` | durable per-defect trail: the lease, checkpoint, handoff and closure-request markers, the handoff reason and the diagnosis; `/defects` shows the flags |
| `docker image ls` | image sizes |
| the provider's usage page for the dedicated key | tokens and spend; the runner passes `--max-cost` to `omp` but does not report spend |

The deferral reasons are `paused`, `api_unavailable`, `snapshot_stale`, `broker_unavailable`, `product_sandbox_active`, `concurrency_limit`, `daily_cap`, `headroom_memory`, `headroom_load`, `headroom_disk`, `headroom_unavailable`, `broker_refused` and `start_failed`. A deferral is a normal outcome: no container exists and the defect gets a `next_check_after` (initially 300 s later). The runner's own exit codes (`0` outcome recorded, `1` unexpected failure, `2` configuration error, `10` no lease, `11` lease lost) all appear as `exit_ok` or `exit_error` in the metrics; the real outcome of a defect is in its card, not the exit code.

Per-run logs disappear with the container. If you need them for the benchmark or an incident, capture them from the log driver or copy them while the container still exists; do not widen the container's mounts to persist them.

## 6. Hand off and retry

A defect is **handed off** when the runner or the API cannot or must not finish it; the Hub bot then shows the card in the normal operator flow, and the AITown Housekeeper bot sends a notification with a **Retry** button. A defect with a live lease shows **Being handled by the Housekeeper** without approval buttons; `/factory approve|unblock|changes|archive` on the Hub bot still works and revokes the lease.

| Operator action | Effect |
|---|---|
| `/handoff <id>` (or the **Hand off** button on a deferred notification) | revokes a live lease and marks the defect handed off: no run will pick it up |
| `/retry <id>` (or **Retry**) | clears the handoff, the deferral and `next_check_after` so the next admitted tick may take it; leases already granted still count against the per-fingerprint and daily caps |
| `/applied <id>` | records that you applied a change only a human can (credential, policy or deployment); a closure that needs it is rejected until it exists |

What the handoff reason on the card means, and what to do:

| Reason (prefix) | Meaning | What to do |
|---|---|---|
| `operator_action_required`, `cannot_fix` | no repository change can fix it (always the case for `needs_credential`) | follow the numbered checklist in the progress comment, then `/applied <id>` if it asks for it, then `/retry <id>` |
| `draft_pr` | the pull request touches operator-owned paths or a focused check failed; it was opened as a draft | review it as any pull request; after merging, `/retry <id>` lets a later run reverify and request closure |
| `unverified`, `closure_rejected` | the evidence was not accepted (reverification did not pass, or the merge and its checks could not be confirmed out of band, for example no read-only forge token) | read the reason; fix the cause (for example provision the read-only forge token) and `/retry`, or close the card through the normal flow |
| `omp_timeout`, `omp_max_cost`, `omp_schema_violation`, `omp_no_result`, `omp_invalid_result`, `omp_exit_*` | the run hit its time or cost cap, or `omp` produced no valid result | `/retry` once; if it repeats, work the defect yourself or raise the caps deliberately (broker `BROKER_HOUSEKEEPER_*`) |
| `clone_failed`, `forge_unavailable`, `push_failed`, `pr_failed` | the runner could not reach or write the forge | check the token scope and expiry, `hub/housekeeper/egress-allowlist.yaml`, and `docker logs aitown-housekeeper-egress-proxy` |
| `secret_in_diff`, `diff_too_large`, `no_diff` | nothing was pushed | read the diagnosis comment; fix by hand |
| `quality_gate_missing`, `unsupported_category`, `runner_error:*` | the repository or the card is outside what the runner handles, or an unexpected failure | read the card comments and the scheduler log |

When a pull request is open, the run releases its lease with a `next_check_after` of one hour (the runner's built-in default): merge or reject it, and a later run reverifies, requests closure and the API validates it. The closure is applied by the factory plugin inside Hermes as the operator transition with actor `housekeeper:<run-id>`; the defect shows `pending-apply` until it is acknowledged. Closing a defect never resumes product cards by itself: `recover_blocked_cards` does, under its own gates.

The attempt caps are independent safety nets: the API grants at most `HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT` (initially 3, across generations) and `HOUSEKEEPER_MAX_LEASES_PER_DAY` (initially 12) leases, and the scheduler applies `max_starts_per_fingerprint` and `max_starts_per_day` from `hub/housekeeper/scheduler.yaml` on top. A defect that exhausted its cap stays with you; raising a cap is a deliberate configuration change (the API profile, or `scheduler.yaml`, then recreate the container).

## 7. Benchmark: omp against Hermes

The ADR (§8) forbids any speed, cost or quality claim until this measurement exists. There is no harness in the repository; this is the procedure the benchmark has to follow, on a **staging** Hub and repository, never on production.

1. **Fixture.** Pick a defect whose root cause and correct fix are known, in a scratch copy of the repository pinned at the commit before the fix. Keep the expected diff private. Render the task once (the runner's `render` module, from the redacted defect, the category playbook and the `AGENTS.md` quality gate) and give the **same task file** to both arms.
2. **Equalize.** Same model and provider, same tool surface (`read`, `grep`, `glob`, `edit`, `write`, `bash`), same wall-clock and cost budget, same network allowlist, same container limits. For the Hermes arm, use a staging Hermes profile with the same toolset and budget. Record the `omp` version (`19.8.2` at the time of writing) and the Hermes version.
3. **Repeat.** Run each arm enough times to report a median and a spread (minimum to maximum or interquartile range); record N. Randomize the order and use a fresh workspace each time.
4. **Measure per run:** time to first diagnosis, total wall-clock, tokens in and out and cached tokens, cost, tool calls and retries, success. For the `omp` arm, wall-clock comes from `omp_done.elapsed_s` and the scheduler's `run_finished` event, tokens and cost from the provider's usage records for the dedicated key. Time to first diagnosis and tool calls need `omp`'s JSON event stream (`omp-events.jsonl`), which the runner writes to its tmpfs `/work` and loses at reaping: capture it in a staging-only change, never by adding a persistent mount to production.
5. **Score success** with a fixed rubric decided before the runs: the produced change makes the fixture's focused check pass and matches the expected behaviour. Handoffs, unverified results and timeouts count as failures, not as missing data.
6. **Report** N, versions, model, budgets, per-metric median and spread for both arms, and the rubric. Only then update the ADR's objectives with results.

## 8. Disable and roll back

Pick the smallest step that does what you need.

1. **Stop new runs, keep everything:** `/pause`, or `docker compose -f hub/compose.yaml stop housekeeper-scheduler`.
2. **Return live work to yourself:** `/handoff <id>` for each defect in `/defects` flagged `handling`, then wait for the runner to stop or `docker rm -f` it (section 4).
3. **Disable the profile:** in `hub-core`, remove `COMPOSE_PROFILES=housekeeper` (and the two optional digests, which also disables the broker's housekeeper profile), apply the secrets, then:

   ```bash
   docker compose -f hub/compose.yaml --profile housekeeper stop housekeeper-scheduler housekeeper-poller housekeeper-api housekeeper-gateway housekeeper-egress-proxy
   docker compose -f hub/compose.yaml --profile housekeeper rm -f housekeeper-scheduler housekeeper-poller housekeeper-api housekeeper-gateway housekeeper-egress-proxy housekeeper-runner-image
   docker compose -f hub/compose.yaml up -d sandbox-broker hermes
   docker ps -a --filter label=aitown.io/managed-by=sandbox-broker-housekeeper
   ```

   Remove any leftover run container the last command lists (`docker rm -f`). Recreating the broker without the image closes its housekeeper socket; recreating Hermes without `hermes/housekeeper-writer.env` turns the plugin client off, and the defect cards go back to the normal operator flow (the markers in their comments stay as history).
4. **Revoke what the housekeeper held:** the BotFather token (`/revoke`), the runner and read-only forge tokens in GitHub, the dedicated LLM key at the provider, and remove the `hub-housekeeper-*` profiles from the workstation (`secrets/hub-housekeeper-*.sops.yaml`) if you do not intend to re-enable. Close open `housekeeper/*` pull requests and delete their branches.
5. **Data:** the volumes `housekeeper-data` (defect state, closure requests), `housekeeper-poller-state` and `housekeeper-scheduler-state` are kept on purpose for audit. Delete them with `docker volume rm` only when you no longer need that history; a re-enabled housekeeper then starts with empty caps.

## Related Documentation

- [ADR-0013: Factory Housekeeper](../adr/ADR-0013-factory-housekeeper.md)
- [Secrets runbook §8: Housekeeper profiles](secrets.md#8-factory-housekeeper-profiles-adr-0013)
- [Software Factory](../software-factory.md#factory-housekeeper-opt-in-adr-0013)
- [Hub Stack](../hub-stack.md)
- [Security Model](../security-model.md)
- [Observability runbook](observability.md)
