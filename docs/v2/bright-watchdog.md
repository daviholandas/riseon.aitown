# Server watchdog (Bright and Handover)

This optional role (`bright_watchdog`) runs two host timers on either **Bright** (the factory server) or **Handover** (the product server). `check` uses Docker's local socket in a private network namespace and stores incident history on disk. `report` runs as a dedicated user with no Docker access. Its only IP traffic is TCP/443, enforced by a separate nftables table (`inet aitown_watchdog_report`) independent of the host firewall and SSH lockdown. DNS goes through the local systemd-resolved socket. The reporter sends signed data to one HTTPS endpoint with TLS verification and redirects disabled.

The profile (`bright` or `handover`, defaulting to `bright`) is set in `/etc/aitown-watchdog/check.env` via `WATCHDOG_PROFILE`. An unknown profile is an error.

## What each profile checks

### Shared host checks
- Docker daemon reachability
- Disk and inode pressure (enters at 15% free, clears above 20%)
- Available memory (enters below the greater of 10% or 256 MiB, clears at the greater of 15% or 384 MiB). On a 16 GiB Bright that is about 1,600 MiB to enter and 2,400 MiB to clear. A sandbox at its whole 8,192 MiB limit, the other containers at their measured use (about 1,400 MiB) and the system at the lab's 775 MiB leave about 5,500 MiB. A full sandbox is therefore not an alert by itself. `nodes/bright/tests/vm/factory-check.sh` checks it against a live sandbox.
- OOM kills (latched for 1 hour). A sandbox killed by its own memory limit counts here as well (the node's `oom_kill` counter includes memory-cgroup kills): this alert accompanies the board's memory reason for that run, it does not replace it.
- Failed systemd units (excluding `aitown-watchdog-*`; on Handover, also excluding `aitown-deployer.service` and `aitown-handover-backup.service` which have dedicated checks)
- Tailscale connectivity (`BackendState == "Running"` and online)
- NTP clock synchronization
- Pending reboot (`/run/reboot-required`)

Findings without an automatic repair alert after at least three consecutive bad readings over two minutes or more (`alertDelay = 2m`) and clear after 30 seconds of observed health (`settle = 30s`).

### Bright (`WATCHDOG_PROFILE=bright`)
- Watches the installed Compose phase (`compose.yaml` and, when present, `compose.factory.yaml`), backup age (36 hours), restore-drill age (40 days), and Headscale/factory certificate caches (14-day expiry threshold).
- When `notify-gateway` is enabled (`notify-gateway/.env` present), monitors and may restart `notify-gateway`.
- When the Telegram commands overlay is enabled (`telegram/caller-key` present, `compose.telegram.yaml`), monitors and may restart `aitown-hermes-runner` (`hermes-runner`) just like `hermes`. **Always deploy the updated Cloudflare Worker before updating the Bright server**: the Worker rejects any report carrying an unknown target.
- When the agents overlay is installed (`compose.agents.yaml`, and `compose.agy.yaml` for agy), monitors the agent runtime, the CLIs, their egress proxies and the pi gateway. The Worker needs to know these targets too, so deploy it before turning the agents on.
- Repairs known failures with up to two attempts per issue, renewing the repair budget after 30 minutes of continuous observed health.
- Under Docker filesystem disk pressure, the first attempt prunes unused build cache older than 7 days and dangling images older than 7 days labeled `io.aitown.watchdog.disposable=true`. If the disk is still full, the second attempt removes all unused build cache, which is rebuilt when needed. The disk is read again after each. It never prunes volumes or forces image removal.
- Writes the [health feed](#health-feed) for the dispatcher.

### Handover (`WATCHDOG_PROFILE=handover`)
- **Read-only observer.** Handover repairs **nothing** (structurally enforced in both finding constructors and `step()`, including disk — no prune). Every Docker command is read-only (`info`, `container ls`, `container inspect`). The Worker also rejects any Handover report with `attempts > 0`.
- Does not check Headscale, factory certificates, toolchains, or restore drills.
- **Platform containers** from `nodes/handover/platform/compose.yaml` (`caddy`, `node-exporter`, `vmagent`).
- **Backup** age (36 hours) and result (`aitown_backup_last_run_success == 1`) from `aitown_backup_handover.prom`.
- **Caddy TLS certificates** discovered from active `/etc/aitown-handover/sites/*.caddy` files against Caddy's certificate storage volume (14-day expiry threshold for ACME certificates; `1/4` of lifetime for Caddy's `local` internal CA used only in local VM labs). Certificates of removed sites are ignored.
- **Deployer** timer (`aitown-deployer.timer` active) and last successful run age (40-minute threshold: `aitown-deployer.service` has `TimeoutStartSec=30min` and a 60-second timer, so a 10-minute buffer prevents false alerts during long legitimate deployments or brief GitHub outages).
- **Dynamically discovered applications** from `/var/lib/aitown/deployer/apps/*/state.json` and each app's rendered `compose.json`, matched against Docker by Compose project label. One-shot services (`service_completed_successfully`) exiting `0` are treated as healthy.
  - Waits while the deployer is working: `aitown-deployer.service` activating or lock held, `Status == "deploying"` / `Deploying != ""`, or automatic retry (`Attempt.Next` / `Drift.Next`) due within a 5-minute grace window (`deployerRetryGrace = 5m`) unless the deployer gave up.
  - Reports distinct problems: `app-stopped`, `app-loop`, `app-unhealthy`, `app-failed` (failed, broken, refused, or overdue retry), and `app-rolled-back` (previous version running; one message, cleared by the next good release).
  - Production alerts are clearly marked (`PRODUÇÃO · <app>`); staging is marked (`staging · <app>`).
  - Applications removed from the deploy repository close their open problems silently without a false "solved" alarm storm.
  - Reports stay within 32 events and 8 KiB per packet, in strict sequence order across multiple reports.

## Health feed

The Bright profile tells the dispatcher what it found, so that stopped tasks can [continue by themselves](dispatcher.md#continuation-after-an-infrastructure-stop). It goes one way: the dispatcher never sends anything to the watchdog.

- `/var/lib/aitown-watchdog-health/health.json` (directory `0755` root, file `0644`, replaced atomically on each check) is mounted read-only in the dispatcher at `/run/factory-health` (`DISPATCHER_HEALTH_DIR`). The directory exists also with the watchdog off.
- It holds `version`, `at` and up to 50 `problems`: the open ones and those solved in the last 7 days. Each has `id` (`code:target`), `code`, `target`, `state` (`open` or `solved`), `since`, `solved_at`, `attempts`, `repairable`, `gave_up`, `last_repair` (`restart`, `prune`, `prune-all` or empty), `occurrences` over 7 days and `evidence`. The file is at most 256 KiB; evidence is dropped first when it would be larger.
- A problem appears after a repair was tried or after three bad readings, and is `solved` after 30 seconds of health.
- `evidence` is filled only for a container problem: the end of `docker logs` of that container alone, at most 8 KiB, without control characters and with recognized credentials replaced. It is still untrusted text that may try to steer whoever reads it.
- A missing, invalid or older than 5 minutes file means **unknown**: never healthy, and never a reason to act. A paused watchdog writes nothing, so its feed goes stale. Failing to write the feed does not stop checks, repairs or the report.
- The heartbeat to the Worker is unchanged and carries no logs.

## 1. Set up and update the Worker (always deploy Worker first)

1. Use the existing **alerts bot**, distinct from the Hermes bot. The Worker is the sole holder of the alerts bot token. It only calls `sendRichMessage` and, when Telegram answers 400 or 404 to that, `sendMessage` with `parse_mode` HTML and no link preview ([same look as the factory](telegram-ui.md#watchdog)). It never registers a webhook or reads bot updates. Messages still queued by an earlier version of the Worker are delivered as the plain text they are. Have the owner's chat ID ready.
2. Generate a fresh 32-byte lowercase hex send key (`openssl rand -hex 32`) **for each server** and store it in your password manager.
   - `WATCHDOG_ORIGINS` is a comma-separated list of lowercase origin IDs. The repository default in `watchdog/worker/wrangler.toml` is `bright,handover`: both servers are part of every installation.
   - `WATCHDOG_PROFILES` maps each origin to its profile (`bright` or `handover`); the default is `bright:bright,handover:handover`. For backward compatibility, `bright` defaults to profile `bright` when omitted; **any other origin without an explicit profile is refused (HTTP 401)**.
   - Each origin ID uses secret `WATCHDOG_KEY_<ORIGIN>` (uppercase, `-` replaced with `_`), so `handover` uses `WATCHDOG_KEY_HANDOVER`.
   - A Handover key cannot report Bright services, and a Bright key cannot report Handover applications or deployer codes.
3. Enable `workers.dev` and create a placeholder Worker in the Cloudflare dashboard. Choose a private, hard-to-guess name different from the default in the public repository. Keep the resulting URL in private inventory. Set `WATCHDOG_WORKER_NAME` locally and deploy with a **Workers Editor** token scoped to that Worker. A token that creates a new Worker itself requires **Admin** at the Workers product scope. Supply the account ID and deployment token as `CLOUDFLARE_ACCOUNT_ID` and `CLOUDFLARE_API_TOKEN` in the workstation environment. [Cloudflare Workers permissions](https://developers.cloudflare.com/workers/authorization/) This step is needed once.
4. Keep the Worker settings in the repository at `watchdog/worker/wrangler.toml` (`WATCHDOG_ORIGINS`, `WATCHDOG_PROFILES`, `HEARTBEAT_TIMEOUT_SECONDS`; silence detection defaults to 600 and accepts 60–86,400). Put the Worker secrets in one **SOPS-encrypted** file outside the checkout, with top-level keys `TELEGRAM_ALERTS_TOKEN`, `TELEGRAM_CHAT_ID`, `WATCHDOG_KEY_BRIGHT` and `WATCHDOG_KEY_HANDOVER` (one distinct `WATCHDOG_KEY_<ORIGIN>` for every origin in `WATCHDOG_ORIGINS`). Never keep an unencrypted copy on disk:
   ```sh
   export TF_STATE_AGE_KEY="$HOME/.config/sops/age/keys.txt"   # operator age key, see external-resources.md
   umask 077
   sops --encrypt --age "$(age-keygen -y "$TF_STATE_AGE_KEY")" \
     --input-type yaml --output-type yaml /dev/stdin \
     > "$HOME/.config/aitown/watchdog-secrets.enc.yaml"
   # Paste the YAML keys from your password manager, then verify names only:
   sops -d --output-type json "$HOME/.config/aitown/watchdog-secrets.enc.yaml" | jq 'keys'
   ```
5. Deploy from the repository with one command. It installs the pinned packages when needed, validates the secret names, refuses an origin without its key and refuses two origins sharing a key, pipes the decrypted JSON on stdin to `wrangler secret bulk` and deploys code and `wrangler.toml` vars. Secrets are never written to disk in clear or passed as process arguments; the command is idempotent:
   ```sh
   export CLOUDFLARE_ACCOUNT_ID=...
   export CLOUDFLARE_API_TOKEN=...            # Workers Editor token for this Worker
   export WATCHDOG_WORKER_NAME=...            # private name, not the repo default
   export WATCHDOG_SECRETS_FILE="$HOME/.config/aitown/watchdog-secrets.enc.yaml"
   watchdog/worker/deploy.sh
   ```
   Do not use `wrangler deploy --secrets-file`: that requires a clear secrets file on disk. Existing keys survive an update (`wrangler deploy` never deletes secrets), and Durable Object state survives because the script name, `Monitor` class and migration tag `v1` stay the same. Bright's existing state continues working with no changes.
   **Always deploy the Worker before a server reports a new target** (a new service or application code, or a new origin): the Worker refuses a whole report with an unknown target. Both `bright` and `handover` are configured by default; to add another origin, update `WATCHDOG_ORIGINS` and `WATCHDOG_PROFILES` in `watchdog/worker/wrangler.toml`, add its `WATCHDOG_KEY_<ORIGIN>` to the encrypted secrets file, run `watchdog/worker/deploy.sh`, and only then enable that server with its send key.

Use a SQLite Durable Object per origin. Its atomic state and persistent alarm handle replay, deadlines and ordered delivery without the eventual consistency or periodic scans of cron plus KV. At one heartbeat per minute an origin normally uses about 1,440 Worker requests, 1,440 Durable Object requests, 2,880 row writes, and roughly 2,880 row reads per day. Even with 100 delivered notices and 100 retries in one day, budget fewer than 1,700 Durable Object requests, about 3,600 row writes, and at most roughly 155 GB-s at 128 MiB with a five-second Telegram timeout and a conservative 0.1 seconds per heartbeat. Free allowances include 100,000 Worker requests/day, 100,000 Durable Object requests/day, 13,000 GB-s/day, 100,000 SQLite rows written/day, 5 million read/day and 5 GB stored per account. Worker Free also allows 10 ms CPU and 50 subrequests per invocation. The limits are account-wide. [Workers limits](https://developers.cloudflare.com/workers/platform/limits/) · [Durable Objects pricing](https://developers.cloudflare.com/durable-objects/platform/pricing/) Two origins use about twice the figures given for one.

Unsigned and rejected requests still consume the account's daily Worker request allowance. Keeping the endpoint private makes casual discovery less likely. The endpoint can still be flooded if its address becomes known. [Workers limits](https://developers.cloudflare.com/workers/platform/limits/)

## 2. Enable on Bright

In private operator inventory, set:
- `bright_watchdog_enabled: true`
- `bright_watchdog_endpoint: https://<worker>/v1/heartbeat`
- `bright_watchdog_send_key` (encrypted) matching `WATCHDOG_KEY_BRIGHT`
- optional `bright_watchdog_origin: bright`

Apply the Bright playbook (`nodes/bright/ansible/playbook.yml`).

## 3. Enable on Handover

After deploying the Worker with `handover` in `WATCHDOG_ORIGINS`, `WATCHDOG_PROFILES`, and `WATCHDOG_KEY_HANDOVER`:

In private Handover inventory (`inventory.yml`), set:
- `handover_watchdog_enabled: true`
- `handover_watchdog_origin: handover`
- `handover_watchdog_endpoint: https://<worker>/v1/heartbeat`

In private encrypted Handover secrets (`secrets.enc.yml`), set:
- `handover_watchdog_send_key` matching `WATCHDOG_KEY_HANDOVER` (distinct from Bright's key)

Apply the Handover playbook (`nodes/handover/ansible/playbook.yml`). The watchdog starts off by default in `nodes/handover/ansible/inventory.example.yml`.

## 4. Test

On either server:
```sh
sudo systemctl start aitown-watchdog-report@test.service
```
The bot sends a message marked **TESTE** naming that server's origin. Use `sudo systemctl start aitown-watchdog-report@report.service` to send a regular heartbeat immediately. Telegram delivery is asynchronous and retried in order with backoff and `retry_after` support.

## 5. Pause, inspect and remove

- `sudo aitown-watchdog pause 45m` pauses checks (and repairs on Bright) for up to four hours while heartbeats continue. `sudo aitown-watchdog resume` ends the manual pause.
- Both playbooks (`nodes/bright/ansible/playbook.yml` and `nodes/handover/ansible/playbook.yml`) acquire a separate `installer` pause lease before making changes and release it in `always:` even when a task fails. If Ansible loses access, the lease expires after 4 hours.
- `sudo systemctl status aitown-watchdog-check.timer aitown-watchdog-report.timer` shows timer status. Inspect `/var/lib/aitown-watchdog/status.json` for the last check and pending events. No application logs, environment variables, or secrets are included in reports. Log tails exist only in the local [health feed](#health-feed) and in the root state.
- To remove the watchdog from a server:
  1. First remove the origin from `WATCHDOG_ORIGINS` and `WATCHDOG_PROFILES` in `watchdog/worker/wrangler.toml`, set its `WATCHDOG_KEY_<ORIGIN>` to `null` in the encrypted secrets file (which makes `wrangler secret bulk` delete it, or delete it directly with `wrangler secret delete --name "$WATCHDOG_WORKER_NAME"`) and run `watchdog/worker/deploy.sh` (so stopping the timers does not alert as an outage).
  2. Set `bright_watchdog_enabled: false` (Bright) or `handover_watchdog_enabled: false` (Handover) and re-run that server's playbook. This stops the timers and removes the units, reporter account, egress rules, binary, and send key while preserving root history under `/var/lib/aitown-watchdog`.
