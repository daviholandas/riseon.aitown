# Products node (VPS 2)

The products node runs only products: Docker, Caddy, doco-cd and minimal metrics. No K3s, nothing from the factory.
Code lives in `nodes/products/`.

| Path | Content |
|---|---|
| `ansible/` | Playbook for a fresh Ubuntu 26.04, reusing the `base`, `nftables`, `tailscale`, `docker_gvisor` and `ssh_lockdown` roles |
| `platform/` | Compose project: socket proxy, doco-cd, Caddy, node-exporter, vmagent |
| `deploy-example/` | Layout of the private `deploy` repository |
| `guard/` | Rollback guard and its timer |
| `backup/` | restic backup and its timer |
| `deployer/` | **Prototype** replacing doco-cd, the socket proxy and the guard (not installed by the playbook) |
| `tests/` | Local end-to-end tests (rollback, backup, lockdown, deployer) |

## Provisioning

Reinstalling the VPS destroys its data: warn the owner first. Keep the provider's console available.

Before the first run:

1. On the factory node: apply the current Headscale ACL (it has `tag:products`), set `METRICS_INGEST_TOKEN`, and
   create a single-use pre-auth key for `tag:products`. To use the doco-cd API from the workstation, also add port
   9080 to the `tag:workstation` rule.
2. Create an age key for this node only (`age-keygen`). Its public key and the operator's are the recipients in the
   `deploy` repository. Never copy the operator key to a server.
3. Fill copies of `inventory.example.yml` and `secrets.example.yml` (encrypted with SOPS, outside this repository).
4. Put the fresh install's SSH host key in `known_hosts`, and run from a workstation that is already on the tailnet.

```sh
cd nodes/products/ansible
sops exec-file /path/products-secrets.enc.yml 'ansible-playbook -i /path/inventory.yml playbook.yml -e @{}'
# later runs
... -e ansible_host=<tailnet name> -e ansible_user=ops
```

### SSH lockdown order

The `ssh_lockdown` role is the only thing that closes public SSH, on both nodes. It refuses a local connection.

1. Harden and join the tailnet with public SSH open.
2. From the workstation, a new SSH connection over the tailnet must log in and `sudo` (same host key).
3. A transient systemd timer is armed to restore the previous firewall in 3 minutes.
4. The staged tailnet-only ruleset is loaded.
5. A second new connection over the tailnet must work; only then is the timer cancelled.

A later run keeps the lockdown. Each node lists its own ports (`public_tcp_ports`, `public_udp_ports`,
`tailnet_tcp_ports`): the products node opens `443/tcp` to the internet, the hub `443/tcp` and `3478/udp`. On the hub
the lockdown is opt-in: `ansible/hub.yml --tags lockdown -e ssh_lockdown=true`.
Security updates are installed by `unattended-upgrades`, rebooting at 04:30 when needed. Docker and Tailscale stay
pinned by their roles.

## Deployments

doco-cd v0.145.1 polls the `deploy` repository every 60 s, once per environment (`.doco-cd.staging.yaml`,
`.doco-cd.production.yaml`). Webhooks are off (no secret configured). The API is published on the tailnet address only,
port 9080, with one key of role `read` (deployment runs; it cannot trigger or inspect anything). Files encrypted with
SOPS are decrypted on the node with its own age key.

Each app publishes on a loopback port and Caddy (`products_sites` in the inventory) routes a host name to it. Public
sites use ACME TLS-ALPN-01 on 443 (port 80 stays closed). Private sites listen on the tailnet address and get their
certificates through DNS-01 with a Cloudflare token restricted to `Zone.DNS:Edit` on that zone; their names need an
`A` record with the tailnet address. Apps do not share networks.

## Rollback

What doco-cd does when a healthcheck fails (documentation, source of v0.145.1 and local test): the deployment is marked
failed, **the broken containers stay**, and there is **no rollback**. By default it retries the same revision without
limit. With `retry.limit: 0` it stops retrying until the revision changes.

`guard/aitown-rollback-guard` adds the missing step. Every 30 s, per doco-cd stack:

- all containers healthy for 120 s: copy the release (rendered compose, files, doco-cd labels) as last good;
- a failing revision different from the last good one, seen twice: `docker compose up --wait` from that copy.

Every stack must set `retry.limit: 0` and `reconciliation: false`, pin images by digest, and use only `compose.yaml`
plus `.env`. Expect roughly 1 to 3 minutes of outage for a bad release.

Limits:

- **Database migrations and volume data are not reverted.** Migrations must be backward compatible.
- A release that breaks after the 120 s window is considered good.
- The first release of an app has nothing to return to.
- While the broken revision is still in `deploy`, **every new commit there re-applies it** (and so does a doco-cd
  restart); the guard reverts it again. Each time is a short outage: revert the commit promptly.
  `aitown_rollback_active` stays 1 until a newer good release exists.

## Docker socket exposure

doco-cd does not mount the socket. It talks to a socket proxy on an internal network, runs as uid 65532, read-only,
without capabilities. The proxy denies exec, build, swarm, secrets, configs, plugins, auth and system endpoints.

**Remaining risk: this is still root on the node.** doco-cd must create containers, so whoever controls the doco-cd
process or can merge to the branch it polls can start a privileged container or mount `/`. That includes **staging**
files: staging write access is production access. Controls that matter:

- protect `main` in `deploy`: pull requests only, required review for production (`CODEOWNERS`);
- recommended, not built: a required CI check in `deploy` that rejects `privileged`, host paths, host networking,
  added capabilities, the Docker socket and images without digest, for both environments;
- the Git token on the node is read-only.

## Backup

Daily restic run to an S3 repository (retention 7 daily, 4 weekly, 6 monthly):

- label a database service `aitown.backup.dump: "<dump command>"`;
- label a volume of plain files `aitown.backup: "true"`.

Unlabelled data is **not** backed up. Restore (on the node, as root):

```sh
image=$(sed -n 's/^RESTIC_IMAGE=//p' /usr/local/sbin/aitown-products-backup)
docker run --rm --env-file /etc/aitown-products/restic.env -v /var/lib/aitown/restore:/restore \
  "$image" restore latest --target /restore
```

Then copy `restore/backup/volumes/<volume>/` into the volume, and feed `restore/backup/dumps/<stack>_<service>.dump`
to the database (`psql` for `pg_dumpall`). The restic password must also be kept off the node.

## Metrics

node-exporter and doco-cd metrics, plus backup and rollback textfile metrics, are pushed by vmagent over the tailnet
to `vmauth` on the factory node (port 8428, bearer token, write path only), which feeds VictoriaMetrics. Per-container metrics and alert rules are not included.

## Tests

```sh
nodes/products/tests/rollback-test.sh   # local Docker: good deploy, bad deploy, last good release returns
nodes/products/tests/backup-test.sh     # dump + volume, restic backup and restore
nodes/products/tests/lockdown-test.sh   # podman: real roles, Headscale, Tailscale; lockdown and automatic revert
nodes/products/tests/deployer-test.sh   # prototype: rollback, signatures, restart in mid-deploy
```

## Prototype: own deployer (decision pending)

`nodes/products/deployer/` replaces doco-cd, the socket proxy and the guard with one Go program run by a timer. It
deploys `<environment>/<app>` when the directory's Git tree hash changes, after an allowlist policy check of the
source and of the rendered compose file, and `cosign verify` for own images. Ports and exceptions live in
`/etc/aitown-products/deployer.json`, on the node. It reads the same repository layout; `.doco-cd.*.yaml` are ignored.

| | doco-cd + proxy + guard | deployer |
|---|---|---|
| Own code | 139 lines (bash) | about 550 lines (Go) plus tests |
| Third-party parts on the node | 2 images | `git`, `sops`, `cosign` binaries |
| Resident memory when idle | about 51 MiB | none |
| Each tick | guard every 30 s, 0.3 s CPU, 28 MB peak | every 60 s, 0.02 s, 12 MB peak |
| Bad release | restored after 1 to 3 minutes | restored in the same run |
| Unrelated commit with a broken app in Git | applied again, then reverted | ignored |
| Staging writer can become root | yes | not through anything the policy accepts |
| Image signatures | no | yes |

What the prototype does worse:

- it is security-critical code that only we review and maintain, running as root with the Docker socket;
- a release is accepted at the first successful `--wait`; the guard also required 120 s of stability;
- a failure of `up` caused by the node (port taken, disk full) rejects that content until a new change in Git or in
  the node's policy;
- no drift reconciliation: a removed container stays removed until the app changes;
- an app removed from Git keeps running;
- apps deploy one at a time, so a slow one delays the others;
- only a subset of Compose is accepted (no `secrets`, `configs`, `profiles`, `deploy`), by design;
- no API and no notifications, only per-app JSON state and textfile metrics.

Not proven: keyless signature verification against the GitHub workflow identity (tested with key pairs), HTTPS clone
with a token, and installation by Ansible (not written).
