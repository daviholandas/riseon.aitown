# Installing the bright node (VPS 1)

VPS 1 is reinstalled as `bright`. Only the Headscale state is carried over: nothing from Hermes v1 (home, workspaces,
kanban, memory, sessions) is migrated. This runbook installs phase 1: Headscale, Caddy, VictoriaMetrics behind vmauth,
vmagent, node-exporter and the daily backup. Install phase 2 over a running phase 1 using the activation steps below.

**Owner**: provider panel and console, secret values, anything that decrypts them.
**Agent**: everything else, from the workstation (tailnet node tagged `tag:workstation`, with `ansible-core`, `sops` and
`age`), each step with the owner's go-ahead.

## One-command install and update (issue #149)

For a fresh installation (default **NEW**: empty Headscale, empty factory), an update, or a disaster restore, use the
Go CLI instead of separate manual playbook runs and operator scripts:

```sh
export SOPS_AGE_KEY_FILE=/path/to/operator/keys.txt
# 1. Prepare only the two private files in ~/.config/aitown/bright/:
install -d -m 0700 ~/.config/aitown/bright
cp nodes/bright/ansible/inventory.example.yml ~/.config/aitown/bright/inventory.yml
aitown node secrets bright

# 2. Install or update (same command; default on an empty host is NEW, no archive needed):
aitown node install bright

# Restore from the latest daily restic backup instead (empty host only; confirms old server is off):
aitown node install bright --restore

# Upgrade factory images explicitly (without --rev, an existing pinned revision stays pinned so reruns stay changed=0):
aitown node install bright --rev latest
aitown node install bright --rev <40-hex-sha>
```

What `aitown node install bright` does automatically:
- **Preflight (before touching the host):** checks local tools, `inventory.yml` (allowing `projects: []` and empty
  `handover_tailnet_ip` on a new bright; validating watchdog endpoints when enabled), decrypts `secrets.enc.yml` in
  memory and lists any missing key **names** (never values, including `bright_watchdog_send_key` when
  `bright_watchdog_enabled: true`), checks DNS of `headscale.<domain>`, checks SSH reachability (accepting a tailnet
  candidate only when the remote machine itself holds `bright_public_ip`, so an old bright at `100.64.0.1` is never
  touched during a reinstall), requires confirmation of the host key fingerprint against the console (refusing changed
  keys unless explicitly confirmed with `--accept-host-key`), checks Ubuntu **26.04**, architecture, vCPU and RAM
  minimums (defaults from #138; overridable with `expected_cpus` / `expected_memory_mb`), and reads
  `/var/lib/aitown/install-mode` to resume an interrupted install or refuse a conflicting mode. Refuses `--restore` on a
  live server with Headscale state.
- **Secrets (`aitown node secrets bright`):** asks without echo for human-only values, generates random keys
  (`metrics_token`, `RESTIC_PASSWORD`, `DISPATCHER_METRICS_TOKEN`, `bright_watchdog_send_key`), reuses
  `handover_metrics_token` when the handover secrets file already exists, keeps existing values, and encrypts directly
  from stdin into `secrets.enc.yml` (mode `0600`). Plaintext never reaches the disk.
- **Image digests:** reuses `provision.SyncBrightImages` (the same resolver and Cosign + SLSA v1 provenance verifier
  behind `aitown setup bright-images-sync`, invoked with `CheckOnly: true` so no separate dotenv file is written). On a
  first install with an empty `bright_image_revision`, it resolves the latest successful **Bright Images** build on
  `main`, prints its revision and date, refuses a checkout `HEAD` mismatch on a new/restore install unless
  `--allow-checkout-mismatch` is passed (warning on updates), refuses downgrades unless `--allow-downgrade` is passed,
  and saves only the revision and digest lines in `inventory.yml` (mode `0600`, atomic write, previous file backed up
  as `inventory.yml.before-<shortsha>`).
- **Empty Headscale, resumable mode marker and workstation profile:** records the chosen mode in root-only
  `/var/lib/aitown/install-mode` before phase 1a and removes it only after all checks pass (so an interrupted phase 1a
  or restore continues cleanly and a different mode is refused). Runs phase 1a with `headscale_allow_empty=true` and
  `bright_defer_lockdown=true`, keeping public SSH open. Detects when the workstation is unjoined or joined to an
  **old** Headscale (by checking `Self.PublicKey` against the new Headscale's node list), creates a single-use
  short-lived `tag:workstation` key (never printed, logged or passed on argv), adds a **new** Tailscale profile via
  `tailscale login` carrying over current preferences (`--accept-dns`, `--operator`, etc., keeping the old profile and
  switching back to it on any failure), pins `100.64.0.1` with the already confirmed host key, and then runs the exact
  same full playbook over `ops@100.64.0.1` that updates use (proving tailnet SSH, closing public SSH, converging
  factory, notifications and watchdog in one path).
- **Verification and manual steps:** automatically runs the verification table below (tailnet SSH, public port 22 closed
  and 443 open, Headscale nodes, container health, VictoriaMetrics query, factory HTTPS + HSTS when enabled, backup and
  restore drill), then prints the short list of human-only steps (adding phones/devices, signing Claude/Codex CLIs in,
  and ensuring both `bright_watchdog_send_key` and `handover_watchdog_send_key` are configured in the watchdog Worker
  per `docs/v2/external-resources.md`).
- **Restore (`--restore`):** queries the latest `bright` snapshot metadata (ID, date, host) and requires explicit
  confirmation that the old server is powered off (interactive typing `bright` or `--confirm-restore <snapshot-id|bright>`).
  Restores `headscale-data`, `caddy-data`, `hermes-home` and `dispatcher-state` directly on the host using the
  digest-pinned restic container and root-only `backup/.env` (never in process arguments), verifies required keys and
  SQLite integrity on every restored database before any service starts, moves `headscale-data/db.sqlite` into place
  last so an interrupted restore runs again cleanly, and retires the lost `bright` node entry so the new server takes
  `100.64.0.1`.

### Measured VM lab times (`nodes/bright/tests/vm-new-test.sh`, 2 vCPU / 8 GiB guest, old bright live at `100.64.0.1`)

| Step | Duration | Result |
| --- | --- | --- |
| `old-network` (live old bright at `100.64.0.1`, workstation with `operator=optest` and `accept-dns=true`) | 14 s | PASS |
| `bright-phase1a-interrupt` (killed right after `db.sqlite`, resumed past partial DB, failed login kept old network + prefs) | 225 s | PASS |
| `bright-factory-images` (6 locally signed images + SLSA provenance; factory w/ `projects: []`, notify, watchdog) | 48 s | PASS |
| `bright-resume-new` (failed after lockdown on bad digest, repaired and resumed over tailnet, dashboard returned `[]`) | 327 s (resume 217 s) | PASS |
| `old-bright-untouched` (sentinel, sshd start time and old node list unchanged) | 0 s | PASS |
| `bright-second` (phase 1 + phase 2 + notify + watchdog, over tailnet) | 87 s | `ok=152 changed=0` |
| `bright-restore-interrupt` (killed mid-copy before `db.sqlite` rename; refused without `--restore`; resumed, all 4 volumes restored) | 322 s (resume 140 s) | PASS |
| `bright-restore-refuse-live` (refused `--restore` on live server) | 3 s | PASS |

The manual V1-migration runbook steps follow below for reference.

## Secrets

Keep every value outside this repository.

| Secret | Minimum scope | Where it lives | If it leaks or is lost |
| --- | --- | --- | --- |
| Operator age key | Recipient of the operator's SOPS files | Workstation only | Re-encrypt everything with a new key |
| Operator SSH key | `root` on the fresh install, then `ops` | Workstation; public half on the node | Replace `authorized_keys` through the console |
| Headscale state archive | Holds the control plane's private keys: whoever has it can impersonate Headscale | Workstation, mode 0600, **and an encrypted offline copy**; never in git | New Headscale keys and every node enrolls again |
| Cloudflare token (`bright_cloudflare_dns_token`) | **Zone: Read** and **DNS: Edit**, limited to the one zone of the private sites | Secrets file, node | Revoke |
| Metrics token (`metrics_token`) | Only writes metrics; the value already on the handover (`handover_metrics_token`) | Secrets file, both nodes | New value on both ends |
| Restic password (in `bright_restic_env`) | A repository of its own for the bright | Secrets file, node, **and an offline copy** | Lost means no restore |
| S3 access key (in `bright_restic_env`) | One bucket or prefix, not the handover's: list, get, put, delete | Secrets file, node | Revoke. It can delete backups: turn on bucket versioning |

The Headscale pre-auth key of the node itself is created and consumed by the playbook (single use, 10 minutes,
`tag:bright`). Phase 1 needs no LLM, Telegram or Firecrawl credential and none of our images.

## What the network does while the bright is down

- The handover's public sites keep answering.
- Tailnet connections that already exist between nodes keep working; nothing new can enroll or renegotiate.
- If the handover reboots while Headscale is away, it has **no remote access at all** (tailnet down, public SSH closed)
  until Headscale is back: only the provider console. It then reconnects by itself. It reboots by itself at 04:30 when
  an update asks for it, so do not let the window cross 04:30, or hold it for the day:
  `sudo systemctl mask --now apt-daily-upgrade.timer` on the handover, and `unmask` + `start` it afterwards.
- Metrics queue in the handover's vmagent (bounded; the oldest samples are dropped).

Outage: from step 4 until Headscale answers again, that is the provider's reinstall (not measured) plus
about 2.5 minutes of playbook in the VM rehearsal (150 s until Headscale answered, 3 minutes for the whole run).

## Steps

### 1. Prepare inventory and secrets (agent; owner types the secrets)

```sh
dir=~/.config/aitown/bright; install -d -m 0700 "$dir"
cp nodes/bright/ansible/inventory.example.yml "$dir/inventory.yml"
umask 077; cp nodes/bright/ansible/secrets.example.yml "$dir/secrets.yml"
# owner fills the secrets, then:
sops --encrypt --age <operator-public-key> "$dir/secrets.yml" >"$dir/secrets.enc.yml" && rm "$dir/secrets.yml"
```

Back: delete the directory.

### 2. Compare the running V1 with this repository (agent, read only)

```sh
ssh <vps1> 'sudo docker exec aitown-headscale headscale nodes list'
ssh <vps1> 'sudo docker exec aitown-headscale cat /etc/headscale/config.yaml /etc/headscale/acl.hujson'
```

- **ACL**: the repository's [acl.hujson](../../nodes/bright/headscale/acl.hujson) *replaces* the live one. It only lets
  `tag:workstation` reach the bright (22, 443) and the handover (22, 443), and `tag:handover` reach the bright on 8428.
  A rule added by hand on VPS 1 (a phone, another server) must be added to the file first, and an untagged device has
  no access to anything.
- **DNS records**: copy `dns.extra_records` into the inventory: keep them in `headscale_extra_records` or name the dead
  ones (`spoke`, `komodo`) in `headscale_dropped_records`. The playbook refuses to lose a record silently, except for
  `hermes.<internal-domain>`: that site is gone (see phase 2) and the playbook retires the record on purpose, adding
  `factory.<internal-domain>` in its place.
- **Nodes**: the playbook deletes `hub` (`headscale_retired_nodes`) so that the new node takes `100.64.0.1`, the
  address the handover sends metrics to. It stops if it gets another address, or if a node still carries `tag:hub` or
  `tag:spoke`: add that node to the list or re-tag it.

Back: nothing changed.

### 3. Export the Headscale state (agent) and snapshot the VPS (owner)

On VPS 1. Headscale stops for a few seconds, for a consistent copy:

```sh
ssh <vps1> 'sudo sh -es' <<'SH'
umask 077
src() { docker inspect aitown-headscale -f "{{range .Mounts}}{{if eq .Destination \"$1\"}}{{.Source}}{{end}}{{end}}"; }
d=$(mktemp -d)
docker stop aitown-headscale >/dev/null
cp -a "$(src /var/lib/headscale)" "$d/headscale-data"
docker start aitown-headscale >/dev/null
mkdir "$d/config"
cp "$(src /etc/headscale/config.yaml)" "$(src /etc/headscale/acl.hujson)" "$d/config/"
tar -C "$d" -czf /root/headscale-state.tar.gz headscale-data config
rm -rf "$d"
sha256sum /root/headscale-state.tar.gz
SH
umask 077; ssh <vps1> 'sudo cat /root/headscale-state.tar.gz' >"$dir/headscale-state.tar.gz"
sha256sum "$dir/headscale-state.tar.gz"      # must equal the line printed on VPS 1
tar -tzf "$dir/headscale-state.tar.gz"       # db.sqlite, noise_private.key, derp_server_private.key, cache, config.yaml
```

Put the path and the checksum into `headscale_state_archive` and `headscale_state_sha256`. Then the owner takes a
provider snapshot and confirms that the provider console opens.

Back: nothing changed. Delete the archive if the reinstall is called off.

### 4. Reinstall the VPS (owner). The outage starts here

Fresh Ubuntu 26.04 with the operator's SSH **public** key for `root`, same public IP, DNS untouched. Read the host key
fingerprint on the console, compare it with what `ssh root@<public-ip>` shows, then accept it. The panel may not install
the key: add it to `/root/.ssh/authorized_keys` from the console.

Back: restore the snapshot. V1 returns with the same keys and addresses.

### 5. Run the playbook (agent; owner unlocks the secrets)

```sh
cd nodes/bright/ansible
sops exec-file "$dir/secrets.enc.yml" "ansible-playbook -i $dir/inventory.yml playbook.yml -e @{}"
```

In one run: it checks the archive (checksum, keys, database integrity, settings the nodes depend on) **before touching
the host**, removes the Monarx agent the provider ships, hardens the host, restores Headscale, joins the node, starts
the platform, proves SSH over the tailnet and only then closes public SSH (the firewall change reverts by itself after
3 minutes if the tailnet path fails). Public SSH is open until then. It never starts a Headscale without state.

If it stops half way, fix the cause and run it again (add `-e ansible_user=ops` if it had passed the `base` role).

Back: restore the snapshot. Before the lockdown, root SSH or `ops` on the public address still works.

### 6. Verify (agent)

| Check | Command | Expected |
| --- | --- | --- |
| Nodes | `ssh ops@100.64.0.1 'sudo docker exec aitown-headscale headscale nodes list'` | same ids and addresses; `bright` is `100.64.0.1`, `tag:bright` |
| Reconnection | `tailscale status` on workstation and phone; `ssh ops@<handover-tailnet-ip> true` | online, no new key |
| Public ports | from outside the tailnet: `nc -vz -w3 <public-ip> 22` and `443` | 22 closed, 443 open |
| Metrics | `ssh ops@100.64.0.1` then `curl -s 'http://127.0.0.1:8428/api/v1/query?query=up{node_role="handover"}'` | a sample (may take a few minutes) |
| Backup | `sudo systemctl start aitown-bright-backup && sudo /usr/local/sbin/aitown-bright-restore-drill` | `RESTORE DRILL OK` |
| Reboot | `sudo systemctl reboot`, then the rows above | same results |
| Idempotence | step 5 again with `-e ansible_host=100.64.0.1 -e ansible_user=ops` | `changed=0` |

Before a later run over the tailnet, add `100.64.0.1` to `known_hosts` with the **same** host key. The archive is no
longer needed by the playbook once the node has state: keep only the encrypted offline copy.

Back: public SSH, on the console, `cp /etc/nftables.conf.pre-lockdown /etc/nftables.conf && nft -f /etc/nftables.conf`
(the next run closes it again). Everything else: restore the snapshot. Nodes reconnect to V1 with the same keys.

## Losing the VPS later

Without an export, rebuild from the daily backup. With the restic settings on the workstation:

```sh
restic restore latest --tag bright --host aitown-bright --target "$dir/restore"
tar -C "$dir/restore/staging" -czf "$dir/headscale-state.tar.gz" --transform 's,^volumes/,,' volumes/headscale-data config
```

Then do steps 4 to 6 with that archive and its checksum, and `headscale_retired_nodes: [bright]`: the lost node holds
`100.64.0.1`. Nodes enrolled after the snapshot must enroll again.

## Phase 2

Phase 2 adds Hermes, the credential gateway, the sandbox broker, the allowlisted proxies, the dispatcher and the
factory dashboard. **One command converges phase 1 and phase 2**: there is no maintenance switch to protect the
running network, idempotence does that. Without a change nothing is restarted, and Headscale restarts only when its
own configuration or ACL changed. Keep `bright_factory_enabled: false` during initial provisioning or disaster
recovery (phase 2 needs a running Headscale), then enable it after verifying phase 1.

Hermes has no web page: the owner works through Telegram and the factory dashboard, so there is no `hermes.` site in
Caddy, no dashboard password and no Caddy link for Hermes.

### Owner preparation

1. **Signing key and its GitHub environment.** Generate a dedicated Cosign key pair offline. In the repository
   settings create the environment `image-signing`, add `BRIGHT_COSIGN_KEY` and `BRIGHT_COSIGN_PASSWORD` as
   **environment** secrets (not repository secrets, which any branch could read) and limit its deployment branches to
   `main` (add the `v*` tag pattern only if releases publish images too). The `publish` job of
   [.github/workflows/bright-images.yml](../../.github/workflows/bright-images.yml) runs on `main` and `v*` tags only: a
   pull request, from a fork or not, never reaches it, and a fork cannot read the environment in any case. Without the
   key the job stops before pushing anything. Use the public PEM for `bright_image_public_key` in the inventory.
   Rotate the key and update the pinned public key after a leak.
2. **Digests.** After the reviewed revision reaches `main` or a `v*` release tag, open its successful **Bright Images**
   workflow run. Each **publish + sign** job prints one digest. Copy all six from the same run into
   `bright_image_digests` using the keys `hermes`, `dispatcher`, `sandbox-broker`, `sandbox-egress-proxy`,
   `sandbox-base` and `credential-gateway`. With `bright_agents_enabled: true` add the four agent digests
   (`agent-runtime`, `agent-claude`, `agent-codex`, `agent-omp`); with `bright_agy_enabled: true` add `agent-agy`
   too. CI builds all five, but `aitown node install bright` resolves and verifies only the digests of the CLIs
   the installation enables: an installation without agents (or without agy) needs none of them. Set
   `bright_image_repository`, `bright_image_prefix` and
   `bright_image_revision` to the source repository, GHCR namespace and full commit SHA for that run. Pull request
   builds do not publish images. For a workstation cross-check, set `AITOWN_REPOSITORY`, `AITOWN_IMAGE_PREFIX` and
   `AITOWN_SIGNING_PUBLIC_KEY_FILE` and run `aitown setup bright-images-sync --rev <sha> --check-only --json`
   (add `--agents` to include the four agent images that `bright_agents_enabled` installs; `agent-agy` is resolved
   by the installer only when `bright_agy_enabled` is true).
3. **GHCR visibility.** Packages created by GitHub Actions are private by default. The node verifies and pulls
   without any registry credential, so make the six `ghcr.io/<owner>/aitown-*` packages (and the
   `aitown-agent-*` ones the installation enables) public (Package settings → Change visibility → Public) before
   the first activation. The images carry no secret and the repository is public,
   so this is the simple path; a private package would need a read-only pull credential on the node, which this
   installer does not have.
4. **Product repositories.** Every repository listed in `bright_dispatcher_config.projects` needs the board labels
   (`stage:*` including `stage:pull-request`, `type:*`, `priority:*`, `blocked`, `sensitive`) and a `factory.yaml` on its default branch. Without
   `factory.yaml` the dispatcher blocks every delivery.
5. **GitHub App.** Reuse the existing App. First generate a new private key in the App settings and delete the old
   one, and only then raise the permissions; installing it on the factory's own repositories is not needed.
6. **DNS.** The playbook publishes `factory.<internal-domain>` in Headscale's `dns.extra_records` (it replaced the
   retired `hermes` record), so tailnet clients that use MagicDNS resolve it. A client that does not use MagicDNS
   needs the A record in its own resolver, pointing to Bright's tailnet IPv4. Caddy uses the existing scoped
   Cloudflare token for DNS-01.
7. **Secrets.** Add the credentials below to the encrypted Bright extra-vars file. Keep the existing phase 1 fields.
   The owner decrypts through `sops exec-file`, and Ansible writes the root-readable service environments and the
   dispatcher-only key file. The operator age private key stays on the workstation.

| Setting | Minimum scope and destination |
| --- | --- |
| `bright_dispatcher_github_app_key` | The GitHub App key, installed on the selected product repositories only (never on the factory's own). Repository permissions are Contents, Issues and Pull requests (read/write), Checks and Deployments (read), Metadata (automatic read). The dispatcher alone holds the PEM and obtains short-lived installation tokens. |
| `bright_dispatcher_env` | Set the App and installation IDs and a dedicated dashboard bcrypt password hash at cost 10–14. Generate one locally with `htpasswd -nBC 12 owner` and copy only the hash after the colon. Set the owner login, App bot and allowed projects under `bright_dispatcher_config` in the private inventory. |
| `bright_dispatcher_env.DISPATCHER_METRICS_TOKEN` | Read-only node metrics for the dashboard: `openssl rand -hex 32`. It is the only credential of the read-only `/api/v1/query` route (`metrics-query`), which answers on the host for containers only and is closed on the Tailnet and on the public address. Any container on a Docker bridge can reach the port, and only the dispatcher holds the token. |
| `bright_gateway_env` LLM API keys | Enable only providers in use. Restrict to the inference project and apply provider budgets. Supported keys are ANTHROPIC, OPENAI, KILOCODE, MINIMAX, ZAI and GOOGLE with the `_API_KEY` suffix. Leave the corresponding API key unset when using a Hermes OAuth subscription. |
| `bright_gateway_env.TELEGRAM_BOT_TOKEN` | Dedicated Hermes bot. Limit authorized chats in Hermes before enabling Telegram. Also reused by `notify-gateway` when `bright_notifications_enabled: true`. |
| `bright_notify_env.TELEGRAM_CHAT_ID` | Owner chat id for dispatcher notifications (numeric, e.g. user or group id). Required only when `bright_notifications_enabled: true`. |
| `bright_notify_env.NOTIFY_CALLER_KEY` | Optional shared bearer key between the dispatcher and `notify-gateway` (at least 32 characters). When omitted, the installer generates one once on the node at `notify-gateway/.caller-key` (mode 0600) and retains it across reruns. |
| `bright_telegram_commands_enabled` / `bright_telegram_owner_id` | Optional deterministic Telegram commands overlay (`compose.telegram.yaml`, off by default). Requires `bright_notifications_enabled: true` with `bright_notify_env.TELEGRAM_CHAT_ID` equal to the positive numeric `bright_telegram_owner_id`. Generates a dedicated `telegram/caller-key` (UID 1000, mode 0400) shared only between `dispatcher` and the interactive `hermes` gateway; moves role runs to `hermes-runner`. |
| `bright_coordinator_enabled` | Optional interactive coordinator (`compose.coordinator.yaml`, off by default). Requires the agent runtime and Telegram commands. The dedicated key and socket are shared only by the dispatcher and interactive gateway. |
| `bright_gateway_env.FIRECRAWL_API_KEY` | Dedicated Firecrawl project, optional. The gateway enforces URL provenance for page fetches. |
| `bright_gateway_env.AITOWN_VM_READ_TOKEN` | Optional read-only metrics identity, with `AITOWN_VICTORIAMETRICS_UPSTREAM` pointing to the approved Tailnet HTTPS endpoint. |

The playbook writes Hermes a placeholder and gateway URL for each configured credential. The dispatcher is on
internal links to Caddy and its own allowlist proxy, which permits `api.github.com` and `github.com` over TLS only.
The factory site is published only on Bright's Tailnet IPv4 address and answers with HSTS. Hermes shares a Unix runner
socket with the dispatcher; sandboxes have neither the socket nor GitHub credentials.

### Activate and verify

If enabling Telegram notifications (`bright_notifications_enabled: true`), **deploy the updated watchdog Worker first**: the Worker rejects an entire report carrying an unknown target, and Bright's watchdog now includes `notify-gateway`. Set `bright_notifications_enabled: true` in the inventory and `bright_notify_env.TELEGRAM_CHAT_ID` in the encrypted secrets file (reusing `bright_gateway_env.TELEGRAM_BOT_TOKEN`; omit `NOTIFY_CALLER_KEY` to let the installer generate one).

Set `bright_factory_enabled: true` and rerun step 5 over the tailnet as `ops`. The playbook verifies signatures and
SLSA provenance against the public key, the selected repository, the commit **and the image name** (an image signed
for another image of the same commit is refused). It pulls by digest only after all checks pass, then runs a
disposable sandbox with `--runtime=runsc` before starting the services. Failure during these checks leaves the running
Compose project untouched.

On the node, record Headscale's identity and start time before and after activation:

```sh
sudo docker inspect -f '{{.Id}} {{.State.StartedAt}} {{.RestartCount}}' aitown-headscale
```

Open `https://factory.<internal-domain>` on the tailnet, verify Hermes and metrics, and run the playbook again
expecting `changed=0` and no container restarted. For a lab rehearsal, use `nodes/bright/tests/vm-test.sh` on a KVM
workstation. It signs local images and runs `make e2e-bright` in the gVisor guest.

The running factory containers have a combined cap of 3,600 MiB (including 64 MiB for `notify-gateway` when
enabled), 1,536 MiB of it for Hermes, and about 1,400 MiB of measured use. With Telegram commands enabled the
Telegram overlay replaces Hermes (1,024 MiB) with the interactive gateway plus `hermes-runner` (2,048 MiB): the
caps of the other services sum to 5,136 MiB, and the plan of the agents counts that case too. Without agents the
broker runs one sandbox at a time of up to 8,192 MiB, with no pool and no total limit. With the agents enabled
(compose.agents.yaml, the plan in [agents-install.md](agents-install.md)), the sandboxes share one pool of 5,120
MiB by default (`BROKER_MAX_TOTAL_MEMORY_MB`, also the per-sandbox maximum `BROKER_MAX_MEMORY_MB`; the playbook
writes it from `bright_sandbox_memory_mb`): any number of runs may open a sandbox, the sandbox count covers the
agent runs plus the one Hermes role run, and the broker answers 429 when one more sandbox does not fit in the
pool. A sandbox may use up to 3 of the 4 vCPUs and at most 1,024 MiB of swap above its memory
(`BROKER_MAX_SWAP_MB`; without an explicit limit Docker grants a container as much swap as memory, which is how a
2,048 MiB sandbox took another 2,048 MiB of the node's swap). With the factory caps, the sandbox pool, the agent
caps (see [agents-install.md](agents-install.md)) and 768 MiB of reserve, a 4 vCPU / 16 GiB node (15000 MiB)
keeps its headroom inside the node's memory plus its 2 GiB of swap; the 2,048 MiB toolchain sync never runs
beside a sandbox. `tests/bright/compose_test.go` and `tests/bright/agents_test.go` keep both sums within that
budget, and the lab checks that the node stays above the watchdog's memory floor with a sandbox at its limit
(`nodes/bright/tests/vm/factory-check.sh`).
The dispatcher's 320 MiB and its `GOMEMLIMIT` of 128 MiB come from measuring the real publish path
on a repository at the code's own limits (128 MiB of tree, 16 MiB per file): 190 MiB of cgroup peak.

### Agent CLIs and the runtime

Phase 3 adds the agent CLIs (`agent-claude`, `agent-codex`, `agent-omp` and, when `bright_agy_enabled` is true,
`agent-agy`) and `agent-runtime`, behind the inventory switch `bright_agents_enabled` (default `false`: a server
without it does not change). Turning it on, signing in, checking, renewing, signing out and turning it off are in
[agents-install.md](agents-install.md). agy is not approved yet (ADR-0016): it is installed only with
`bright_agy_enabled` and receives work only with `bright_agy_approved` on top of it.

### Sandbox toolchains

The playbook provisions `/toolchains` itself, before the dispatcher accepts work: there is no manual step to forget
and no project ever finds an empty toolchain volume. It syncs again only when the toolchain list, its lockfile, the
pinned .NET and Rust digests, the inventory additions or the sandbox base digest changed, so a second run with no
change reports `changed=0` and restarts nothing. The stamp that records a completed sync lives in the volume and is
written only after the sync succeeded, so a wiped volume or a run that failed or was interrupted is done again.

- **What is installed.** The default list is [nodes/bright/sandbox/mise.toml](../../nodes/bright/sandbox/mise.toml).
  The playbook installs it and its lockfile on the node and mounts both read-only into the init container.
- **Adding a tool or a version.** Put it in `bright_sandbox_tools` in the inventory (a mise tool name and an exact
  version, or a list of them) and run the playbook again; no new sandbox image is needed. Additions are not in the
  lockfile, so mise verifies no checksum for them, and the sync says so.
- **What is verified.** The sync installs the default list with `mise install --locked`, which checks every artifact
  against the checksum in the lockfile, and prints one line per tool: verified ones (go, node, pnpm, bun, python, uv,
  java, maven, gradle) and dotnet and rust, which mise cannot check: their digests are pinned in
  [nodes/bright/sandbox](../../nodes/bright/sandbox) and checked before anything is extracted or executed. The Rust
  components themselves are checked by rustup against the channel manifest from the same origin. A new .NET or Rust
  version needs its digest in `dotnet-sdk.sha512` or `rust.sha256`.
- **Safety.** The sync refuses to run while a sandbox is running, then stops the dispatcher and the broker so no new
  one can start, and starts again exactly what was running, also when it fails; it also requires free space on `/var/lib/docker` (`bright_toolchains_min_free_mb`, 8192 MiB by
  default). This step is the only writer of `/toolchains`; the sandboxes mount it read-only.
- **Recovery after a failed sync.** The playbook writes `.env` with the new image digests before running the sync
  because Compose reads the sync image from it. If the sync fails, the running services are started again against the
  previous `/toolchains`; fix the cause and run the playbook again instead of running `docker compose up` manually.
- **A version that is not installed.** A project that asks for one gets a message naming the tool and the version and
  where to add it, instead of a download attempt that cannot work in a sandbox.

Profiles, skills and plugins come from the read-only application image. The owner signs in once from the workstation
by running `sudo docker exec -it aitown-hermes claude auth login` on Bright and selecting Codex from the interactive
`sudo docker exec -it aitown-hermes hermes model` flow. Complete the provider prompts privately. Hermes stores logins,
memory and sessions in the persistent `hermes-home` volume.

### Maintaining phase 1 while phase 2 runs

Run the same command. Host patches, a new Headscale ACL, a new digest for Headscale or Caddy and a rotated
`metrics_token` or `bright_restic_env` converge in one run: the backup environment and vmauth are updated with the
new values, and only the services whose own files or environment changed are restarted.

The daily backup now also covers the dispatcher's state volume (approvals, run history, daily budget) next to
Headscale, Caddy and Hermes.

### Roll back

Set `bright_factory_enabled: false` and rerun step 5 over the tailnet as `ops`. This stops the factory containers (including `notify-gateway` and `hermes-runner`) and
workers, restores Caddy's phase 1 configuration and removes the factory credential files (including `notify-gateway/.env`, `notify-gateway/.caller-key`, and `telegram/`). To disable only Telegram commands, set `bright_telegram_commands_enabled: false` and rerun step 5. To disable only notifications, set `bright_notifications_enabled: false` and rerun step 5 (disable Telegram commands first). Named volumes, including
the dispatcher's state, remain available for reactivation. The retired `hermes` DNS record does not come back.
For an image-only rollback, keep the factory enabled and restore the previous approved revision and its digests (six,
plus the agent digests of the enabled CLIs). To remove only the agents while keeping the factory, set
`bright_agents_enabled: false` and rerun the playbook: the agent containers go and the login volumes stay
([agents-install.md](agents-install.md)).
