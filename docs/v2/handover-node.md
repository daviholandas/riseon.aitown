# Handover node (VPS 2)

The handover node runs only products: Docker, Caddy, the deployer and minimal metrics. No K3s, nothing from the factory.
Code lives in `nodes/handover/`.

| Path | Content |
|---|---|
| `ansible/` | Playbook for a fresh Ubuntu 26.04, reusing the `base`, `nftables`, `tailscale`, `docker_gvisor` and `ssh_lockdown` roles |
| `platform/` | Compose project: Caddy, node-exporter, vmagent |
| `deployer/` | Go program that applies the `deploy` repository, with its service and timer |
| `deploy-example/` | Layout of the private `deploy` repository |
| `backup/` | restic backup and its timer |
| `tests/` | Local end-to-end tests (deployer, backup, lockdown) |

## Provisioning

For the real installation, step by step with the way back from each step, see [handover-install.md](handover-install.md).

Reinstalling the VPS destroys its data: warn the owner first. Keep the provider's console available.

Before the first run:

1. On the factory node: apply the current Headscale ACL (it has `tag:handover`), set `METRICS_INGEST_TOKEN`, and
   create a single-use pre-auth key for `tag:handover`.
2. Create an age key for this node only (`age-keygen`). Its public key and the operator's are the recipients in the
   `deploy` repository. Never copy the operator key to a server. Create the image signing key (see Signatures).
3. Fill copies of `inventory.example.yml` and `secrets.example.yml` (encrypted with SOPS, outside this repository).
4. Put the fresh install's SSH host key in `known_hosts`, and run from a workstation that is already on the tailnet and
   has Go (the playbook builds the deployer there, for the node's architecture, and copies it).

```sh
cd nodes/handover/ansible
sops exec-file /path/handover-secrets.enc.yml 'ansible-playbook -i /path/inventory.yml playbook.yml -e @{}'
# later runs
... -e ansible_host=<tailnet name> -e ansible_user=ops
# only the deployer, its configuration, keys and credentials
... --tags deployer
```

### SSH lockdown order

The `ssh_lockdown` role is the only thing that closes public SSH, on both nodes. It refuses a local connection.

1. Harden and join the tailnet with public SSH open.
2. From the workstation, a new SSH connection over the tailnet must log in and `sudo` (same host key).
3. A transient systemd timer is armed to restore the previous firewall in 3 minutes.
4. The staged tailnet-only ruleset is loaded.
5. A second new connection over the tailnet must work; only then is the timer cancelled.

A later run keeps the lockdown. Each node lists its own ports (`public_tcp_ports`, `public_udp_ports`,
`tailnet_tcp_ports`): the handover node opens `443/tcp` to the internet, the bright `443/tcp` and `3478/udp`. A full playbook run
includes it on both nodes ([bright runbook](bright-install.md)).
Security updates are installed by `unattended-upgrades`, rebooting at 04:30 when needed. Docker and Tailscale stay
pinned by their roles.

## Deployments

A systemd timer runs `aitown-deployer` 60 s after the previous run ends. It fetches `main` of the `deploy` repository
with a read-only token and, for each `<environment>/<app>` directory whose Git tree hash changed:

1. checks the source and the rendered Compose file against an allowlist policy;
2. decrypts `.env` with the node's age key;
3. verifies the signature of our own images and pulls;
4. runs `docker compose up --wait`;
5. watches the stack for `StabilitySeconds` (default 120): every container must stay running and healthy, with no
   restart. Only then is the release accepted. Otherwise the last accepted release returns in the same run.

Commits that do not touch an app change nothing. A one-shot service that another waits for with
`service_completed_successfully` may end with status 0.

Each app publishes on a loopback port and Caddy (`handover_sites` in the inventory) routes a host name to it. Public
sites use ACME TLS-ALPN-01 on 443 (port 80 stays closed). Private sites listen on the tailnet address and get their
certificates through DNS-01 with a Cloudflare token with `Zone:Read` and `DNS:Edit`, limited to that zone; their names need an
`A` record with the tailnet address. Apps do not share networks.

The configuration is `/etc/aitown-handover/deployer.json`, written from the inventory (`deployer_*`). It holds what the
repository cannot change: allowed image repositories, ports per app, exceptions (`deployer_apps.<key>.Allow`), keys and
limits (`deployer_overrides`).

### Memory budget

Before pulling or starting a new release, the deployer sums `mem_limit` across every accepted app in all environments
plus the app being deployed (the app being replaced counts once, with its new sum) and checks that it fits in
`node memory - ReserveMB`. Node memory is read from `/proc/meminfo` (or `NodeMemoryMB` in `deployer.json` for tests).
`ReserveMB` defaults to `2048` MiB: 608 MiB for the platform containers (`caddy` 256m, `node-exporter` 96m,
`vmagent` 256m) plus ~1440 MiB for the kernel, Docker, Tailscale, journald, backup bursts and page cache on an 8 GB node.
State files written before `MemMB` was recorded are computed from their accepted release's `compose.json`.

If a release does not fit:

- the deploy does not start and the accepted release keeps running;
- `state.json` records `Status: "refused"` with a cause naming the needed, used and available MiB (and exports
  `aitown_deploy_ok{status="refused"} 0`);
- it is **not** added to `Rejected` and spends no attempt, so the next run retries it automatically without a new commit
  once another app shrinks or is removed;
- rollback, restore and drift repair of an already accepted release are never blocked by the budget.

To resolve it, lower `mem_limit` on the app or another product, remove unused apps, or adjust `ReserveMB` in
`deployer_overrides` only if the host has more memory headroom.

### Failures: final or retried

A rejection is **final** for that content only when the fault is clearly the application's:

- the policy refuses it (including a writable bind mount of repository files), or an own image has no accepted signature;
- a container that did start is unhealthy, restarting, restarted and not yet healthy, exited with its own error, or was
  killed for exceeding its memory limit.

Everything else is **retried**: registry, network or Git errors, SOPS failure, a port already taken, a container that
never started, still "starting" at the timeout, killed from outside (exit 137/143), or any failure while the disk has
less than `MinFreeMB` (1024) free. When in doubt it retries, then rejects: the delay doubles from `RetrySeconds` (60)
up to 1 hour, and after `MaxAttempts` (8, about two hours in total) the content is rejected. While the Docker daemon
does not answer, no attempt is spent. A retry that fails at `up` or in the stability window causes a short outage of
that app before the previous release returns.

A rejection is cleared by a new commit to the app, or by a change in the node's policy or key files. To retry the same
content, empty `Rejected` and `Attempt` in `/var/lib/aitown/deployer/apps/<stack>/state.json`.

### Rollback, drift and removal

- If the rollback itself fails the app is `broken`: every run tries to restore the accepted release and fails until it
  works.
- **Drift**: a service of the accepted release that is stopped or gone is re-applied, with the same delays; after
  `MaxAttempts` the app is reported `drifted` and left alone. A running but unhealthy container is not touched. To keep
  an app stopped on purpose, stop the timer or remove it from the repository.
- **Removal**: an app whose directory left the repository is stopped (`compose down`), its volumes are kept, and
  `aitown_deploy_removed` is exported. Nothing is stopped when the fetch failed, when the environment would be left
  absent or empty, or when more than `MaxRemovals` (2) of its apps left at once; the run then fails. To remove the
  last app of an environment, or many at once, stop them by hand (`docker compose -p <stack> down`) or raise the limit.

Limits:

- **Database migrations and volume data are not reverted.** Migrations must be backward compatible.
- A release that breaks after the stability window is considered good.
- The first release of an app has nothing to return to.
- Apps deploy one at a time, and each new release holds the run for the whole window. The unit is killed after 30
  minutes; the next run resumes.
- Only a subset of Compose is accepted (no `secrets`, `configs`, `profiles`, `deploy`), by design.
- No API and no notifications: per-app JSON state, the journal and textfile metrics.

## Signatures

Our own images (`deployer_own_images`) are signed with our own cosign key, without Fulcio or Rekor. The node holds only
public keys (`deployer_cosign_keys`, installed to `/etc/aitown-handover/keys/`) and consults no transparency log. An
image under an own prefix is never accepted without a valid signature; with no key configured it is refused. Third-party
images (`deployer_third_party`) are accepted by digest.

Create the key on the workstation with `cosign generate-key-pair`. The private half and its password go only to the
`image-signing` environment of Factory CI, never to the repository or a node. Projects do not sign: the central
`sign-images.yml` workflow does, after checking the delivery run (see the
[project contract](project-contract.md#sign-images)).

Rotation: add the new public key next to the old one and run the playbook; switch the central signing key; sign the
digests still in use (including the ones you may roll back to) with it; then remove the old entry and run the playbook
again.

**Revoking a key stops new deploys, not what is already running.** A release accepted earlier keeps running, and drift
repair or a failed rollback re-applies it without verifying the signature again. After a compromise, also change or
remove the affected apps in `deploy`.

## Registry credential

Private images need a read-only login for ghcr.io, stored in `/etc/aitown-handover/docker/config.json` (root, 0600) and
given to `docker` and `cosign` through `DOCKER_CONFIG`, never on a command line. GitHub Packages accepts only a
**personal access token (classic)**; the minimum is the single scope **`read:packages`**. That scope reads every package
its account can see, so prefer a separate account that only has read access to the product packages. Set
`handover_registry_user` and `handover_registry_token`; leave both empty if all images are public.

## Docker socket

The deployer runs as root and uses the Docker socket: **it is root on the node**, and it is our own code, reviewed only
by us. The unit restricts the program itself (read-only file system, no capabilities, system call filter), not what the
socket allows. What protects the node from the `deploy` repository is the policy: an allowlist that refuses privileged
mode, host paths, writable bind mounts, host namespaces, added capabilities, public ports and unpinned or unknown images, for both
environments. Still protect `main` in `deploy` (pull requests only, `CODEOWNERS` review for production): a writer can
change what our apps run within that policy, including their data.

## Backup

Daily restic run to an S3 repository (retention 7 daily, 4 weekly, 6 monthly):

- label a database service `aitown.backup.dump: "<dump command>"`;
- label a volume of plain files `aitown.backup: "true"`.

Unlabelled data is **not** backed up. Restore (on the node, as root):

```sh
image=$(sed -n 's/^RESTIC_IMAGE=//p' /usr/local/sbin/aitown-handover-backup)
docker run --rm --env-file /etc/aitown-handover/restic.env -v /var/lib/aitown/restore:/restore \
  "$image" restore latest --target /restore
```

Then copy `restore/backup/volumes/<volume>/` into the volume, and feed `restore/backup/dumps/<stack>_<service>.dump`
to the database (`psql` for `pg_dumpall`). The restic password must also be kept off the node.

## Metrics

node-exporter metrics, plus backup and deployer textfile metrics (`aitown_deploy_ok`, `aitown_deploy_removed`,
`aitown_deployer_fetch_success`, `aitown_deployer_docker_success`, `aitown_deployer_last_run_timestamp_seconds`), are pushed by vmagent over the tailnet
to `vmauth` on the factory node (port 8428, bearer token, write path only), which feeds VictoriaMetrics. Per-container metrics and alert rules are not included.

## Tests

```sh
(cd nodes/handover/deployer && go test -race .)   # policy, classification, delays
nodes/handover/tests/deployer-test.sh             # local Docker and private registry, 28 scenarios
nodes/handover/tests/backup-test.sh               # dump + volume, restic backup and restore
nodes/handover/tests/lockdown-test.sh             # podman: real roles, Headscale, Tailscale; lockdown and automatic revert
nodes/handover/tests/vm-test.sh                   # KVM guest: whole playbook from scratch, ingress, reboot, deployer, backup
```

Not proven by these: a real VPS (reboot, unattended upgrades, Docker with nftables) and an HTTPS clone with a token.
