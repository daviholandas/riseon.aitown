[English](recovery.md) | [Português](../../pt-BR/runbooks/recovery.md)

# Runbook: Backup, Incident Response, and Node Recovery

Because the Hub stores stateful runtime data (Headscale database, the Lead's Holographic SQLite memory in `hermes-home`, Komodo state, and Factory boards) while the Spoke holds Forgejo Git repositories, packages, Woodpecker CI state, and K3s state, recovery follows a clean separation between **declarative rebuild** and **state restoration**.

## 1. Declarative Rebuild Principle

Every binary digest (`security/artifacts.lock.yaml`), container digest (`security/images.lock.yaml`), firewall rule, K3s policy, and GitOps manifest is tracked declaratively in `riseon.aitown`. You never manually patch a broken VPS in place—converge a fresh OS image or re-run the idempotent playbook and Argo CD sync.

## 2. Rebuilding the Hub Node (2 vCPU / 8 GB)

1. Provision a fresh VPS instance (or re-image via Terraform/provider).
2. Obtain the new SSH host key fingerprint out-of-band and update local trust:

```bash
./bin/aitown configure host-key trust --host <hub-host> --fingerprint SHA256:<new-hub-fp>
```

3. Run `aitown provision init`, `make bootstrap-vps-tools`, and Hub convergence:

```bash
make setup-hub-plan
make setup-hub
```

4. Re-stream secrets from the workstation (`make secrets-apply`).
5. Restore the persistent volumes (Headscale, `hermes-home` with the boards and the Holographic memory, Komodo, Caddy) from the offsite restic repository: follow [Restoring the Hub](#61-restoring-the-hub) below, then start the stack (`docker compose up -d`, images are already pulled and verified by `aitown setup --role hub`).
6. Confirm Tailnet re-enrollment of the Spoke node (`aitown smoke`) and that the Hub metrics reach VictoriaMetrics again (`HubMetricsMissing` resolves).

## 3. Rebuilding the Spoke Node (4 vCPU / 16 GB)

1. Provision a fresh VPS and pin the new SSH fingerprint via `aitown configure host-key trust`.
2. Re-run host initialization and Spoke convergence:

```bash
make setup-spoke-plan
make setup-spoke
```

3. Re-stream Spoke cluster secrets (`make secrets-apply`) and join the Spoke node back to the Hub Tailnet via Headscale pre-auth key.
4. Argo CD automatically reconciles `spoke/clusters/main/` (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, VictoriaMetrics, Grafana, Renovate, monitoring and backups). Apply the backup credentials first (`spoke-backup-forge`, `spoke-backup-ci`) so the restore below can read the repositories.
5. Restore Forgejo, Woodpecker and, only if the cluster itself was lost, the K3s datastore from the offsite restic repositories: follow [Restoring the Spoke](#62-restoring-the-spoke) below, then verify Woodpecker CI webhook connectivity.

## 4. Handling a Compromised Sandbox or Agent Event

- **Hub Container Sandbox (`docker-gvisor`)**: Every worker runs in `runsc` via `sandbox-broker` with dropped capabilities, read-only rootfs where applicable, strict CPU/memory/PIDs quotas, isolated internal networking (`sandbox-egress-proxy`), and no access to `docker.sock`. Kill the offending container via `sandbox-broker`/Docker and inspect `sandbox-broker` and `sandbox-egress-proxy` audit logs.
- **Spoke CI / Workload Isolation**: Woodpecker CI Pods (`ci`) and deployed apps (`products`) enforce `restricted` Pod Security Admission and default-deny NetworkPolicies, while `hermes-observer` holds strictly read-only RBAC. Delete any suspect Job/Pod immediately and review K3s audit logs.
- **Credential Compromise**: Follow [Secrets Rotation](secrets.md#4-rotating-the-age-recipient-key) immediately before re-enabling agent automation.

## 5. Backups

What is backed up, where, and how often. Everything is encrypted client-side by restic (repository password kept in SOPS **and** offline) and uploaded to an S3-compatible bucket you control; use a dedicated bucket with versioning or object lock so a compromised host cannot silently destroy history.

| Data | Source | Mechanism | Schedule | Retention |
|---|---|---|---|---|
| Headscale SQLite, Komodo state, `hermes-home` (boards + Holographic memory DBs), Caddy data | Hub volumes `aitown-hub_{headscale-data,komodo-db,hermes-home,caddy-data}` | `aitown-hub-backup.timer` (systemd, Ansible role `hub_ops`): `sqlite3 .backup` copy of every SQLite file + integrity check, then the digest-pinned restic container (`backup` compose service, profile `backup`) | daily 03:15 UTC (+≤15 min) | 7 daily / 4 weekly / 6 monthly, `restic check` daily (+10 % data read on Sundays) |
| Forgejo (SQLite, bare repositories, OCI registry and packages: one PVC) | `forge/gitea-shared-storage` | CronJob `forge/forgejo-backup`: SQLite online backup in an init container, then restic reads the PVC read-only (live DB files excluded) | daily 02:30 UTC | same |
| Woodpecker server state (SQLite) | `ci/data-woodpecker-server-0` | CronJob `ci/woodpecker-backup` (same design) | daily 02:45 UTC | same |
| K3s datastore (SQLite/kine) + secrets-encryption key, token, TLS | `/var/lib/rancher/k3s/server` | `aitown-spoke-backup.timer` (Ansible role `spoke_ops`): `sqlite3 .backup` + checksum-verified restic binary | daily 02:15 UTC (+≤10 min) | same |

Design notes:

- **Consistency.** SQLite files are never copied raw: the online backup API produces a transactionally consistent copy while the service keeps writing, and the copy must pass `PRAGMA integrity_check` or the run fails. Git repositories are read by restic as they are (objects are immutable and refs are updated atomically, so a snapshot taken during a push is at worst missing that push). `forgejo dump` was deliberately not used: it writes a full archive of repositories and registry data every night (no deduplication, twice the volume in node ephemeral storage).
- **Not backed up (by design).** `hermes-workspaces` and `sandbox-toolchains` (reproducible), `.env` files (secrets live in SOPS on the workstation: `make secrets-apply`), Spoke metrics (VictoriaMetrics) and Grafana state, container images (registry content of Forgejo *is* in the PVC backup).
- **Komodo.** The generic file walk covers whatever Komodo keeps in `komodo-db`. If your Komodo version stores state in an external MongoDB/Postgres engine, add a native dump step to `aitown-hub-backup` before relying on this entry.
- **Monitoring.** Each job exports `aitown_backup_last_success_timestamp_seconds` / `aitown_backup_last_run_success` (textfile metrics) or CronJob status (kube-state-metrics). `BackupStale` (> 26 h without success), `BackupFailed`, `BackupNeverReported`, `BackupCronJobStale`, `BackupCronJobNeverSucceeded`, `BackupJobFailed` and `RestoreDrillOverdue` page through Alertmanager ([observability runbook](observability.md)).
- **Credentials.** Hub: `hub-backup` secret (`/opt/aitown/hub/backup/.env`). Spoke: `spoke-backup-forge` (`forge/backup-restic`, also read by the K3s host timer through `k3s kubectl`, cached in `/etc/aitown/backup.env`) and `spoke-backup-ci` (`ci/backup-restic`). Examples under `secrets/examples/`.

Manual run and inspection:

```bash
# Hub
sudo systemctl start aitown-hub-backup.service && journalctl -u aitown-hub-backup -n 50 --no-pager
cd /opt/aitown/hub && docker compose --profile backup run --rm backup snapshots
# Spoke host (K3s)
sudo systemctl start aitown-spoke-backup.service && journalctl -u aitown-spoke-backup -n 50 --no-pager
# Spoke CronJobs
sudo k3s kubectl -n forge create job --from=cronjob/forgejo-backup forgejo-backup-manual
sudo k3s kubectl -n ci create job --from=cronjob/woodpecker-backup woodpecker-backup-manual
```

### 5.1 Restore drills

An untested backup is not a backup. `make backup-restore-drill` restores the **latest** snapshot into a scratch directory (`/var/lib/aitown/restore-drill`, never over live data), requires every restored SQLite file to pass `PRAGMA integrity_check`, checks that the essential material is present and, on success, exports `aitown_backup_drill_last_success_timestamp_seconds` (the `RestoreDrillOverdue` alert fires after 40 days). Systemd timers run it monthly; run it by hand after any change to the backup setup and after every restore:

```bash
# on the Hub:   (hub volumes: headscale must be present; all SQLite files must pass integrity_check)
make backup-restore-drill ROLE=hub
# on the Spoke: (K3s: state.db + encryption-config.json + token + tls; Forgejo and Woodpecker: database snapshots
#                only, repositories are not pulled into the scratch area; newest snapshot must be < 26 h old)
make backup-restore-drill ROLE=spoke
KEEP=1 make backup-restore-drill ROLE=hub   # keep the restored tree for inspection (it contains secrets: delete it afterwards)
```

## 6. Restoring from Backups

Prerequisites: the restic password and S3 credentials (SOPS on the workstation, or your offline copy of the password) and a rebuilt node with the Ansible roles applied (so the compose profile, restic and the staging directories exist).

### 6.1 Restoring the Hub

```bash
cd /opt/aitown/hub
sudo install -d -m 0700 /var/lib/aitown/restore-drill
# 1. inspect and restore into the scratch directory (the container writes to /restore)
docker compose --profile backup run --rm backup snapshots
docker compose --profile backup run --rm backup restore latest --tag hub --host aitown-hub --target /restore
# (or an older one: ... restore <snapshot-id> --target /restore)
# 2. verify before touching anything
sudo find /var/lib/aitown/restore-drill -type f \( -name '*.db' -o -name '*.sqlite' -o -name '*.sqlite3' \) \
  -exec sh -c 'for f; do printf "%s: " "$f"; sqlite3 "file:$f?mode=ro" "PRAGMA integrity_check;"; done' sh {} +    # every line must end in "ok"
# 3. stop the writers, copy each volume back, start again
docker compose stop headscale caddy komodo-core komodo-periphery hermes
for vol in headscale-data komodo-db hermes-home caddy-data; do
  mp="$(docker volume inspect "aitown-hub_${vol}" --format '{{.Mountpoint}}')"
  sudo cp -a "/var/lib/aitown/restore-drill/staging/volumes/${vol}/." "${mp}/"
done
docker compose up -d
sudo find /var/lib/aitown/restore-drill -mindepth 1 -delete     # the scratch copy holds Headscale keys
```

Then confirm `aitown smoke` and that the Spoke and workstation reappear in `headscale nodes list`.

### 6.2 Restoring the Spoke

**Forgejo and Woodpecker** (restore into the PVC while the workload is scaled down). The restore runs as a one-off Job in the workload's own namespace, with the same hardening as the backup job (Pod Security `restricted`, uid of the volume owner, secret `backup-restic`). It restores the repositories/registry files straight into the volume and then replaces each live SQLite database with its consistent `.backup` copy:

```bash
sudo k3s kubectl -n forge scale deployment/forgejo --replicas=0
sudo k3s kubectl -n forge apply -f - <<'EOF'
apiVersion: batch/v1
kind: Job
metadata:
  name: forgejo-restore
  namespace: forge
  labels:
    app.kubernetes.io/part-of: aitown-backup   # selects the offsite-egress NetworkPolicy
spec:
  backoffLimit: 0
  template:
    metadata:
      labels:
        app.kubernetes.io/part-of: aitown-backup
    spec:
      restartPolicy: Never
      automountServiceAccountToken: false
      securityContext: {runAsNonRoot: true, runAsUser: 1000, runAsGroup: 1000, fsGroup: 1000, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: restic
          image: docker.io/restic/restic:0.18.1@sha256:39d9072fb5651c80d75c7a811612eb60b4c06b32ffe87c2e9f3c7222e1797e76
          command: ["/bin/sh", "-ec"]
          args:
            - |
              export RESTIC_CACHE_DIR=/cache
              restic restore latest --tag forgejo --host aitown-spoke --target / --include /data --include /staging/db
              cd /staging/db
              find . -name '*.backup' | while read -r f; do
                live="/data/${f#./}"; live="${live%.backup}"
                rm -f "$live-wal" "$live-shm" "$live-journal"
                cp -p "$f" "$live"
                echo "restored $live"
              done
          envFrom: [{secretRef: {name: backup-restic}}]
          securityContext: {allowPrivilegeEscalation: false, readOnlyRootFilesystem: true, capabilities: {drop: ["ALL"]}}
          resources: {requests: {cpu: 50m, memory: 128Mi}, limits: {cpu: "1", memory: 512Mi}}
          volumeMounts:
            - {name: data, mountPath: /data}
            - {name: staging, mountPath: /staging}
            - {name: cache, mountPath: /cache}
            - {name: tmp, mountPath: /tmp}
      volumes:
        - {name: data, persistentVolumeClaim: {claimName: gitea-shared-storage}}
        - {name: staging, emptyDir: {sizeLimit: 2Gi}}
        - {name: cache, emptyDir: {sizeLimit: 1Gi}}
        - {name: tmp, emptyDir: {sizeLimit: 256Mi}}
EOF
sudo k3s kubectl -n forge wait --for=condition=complete job/forgejo-restore --timeout=3h
sudo k3s kubectl -n forge logs job/forgejo-restore
sudo k3s kubectl -n forge delete job forgejo-restore
sudo k3s kubectl -n forge scale deployment/forgejo --replicas=1
```

For **Woodpecker** use the same Job with `namespace: ci`, `--tag woodpecker`, `runAsUser/runAsGroup/fsGroup: 65532`, `claimName: data-woodpecker-server-0`, `/data` mounted at `/var/lib/woodpecker` (restore `--include /var/lib/woodpecker`, and `live="/var/lib/woodpecker/${f#./}"`), scaling `statefulset/woodpecker-server` to 0 and back to 1. The Forgejo OCI registry content lives in the same PVC, so it is restored together with the repositories.

**K3s datastore** (only when the cluster state itself is lost; a rebuilt node normally just re-syncs from Git and needs only the Secrets, which come from SOPS):

```bash
# restic needs RESTIC_REPOSITORY (= RESTIC_REPOSITORY_K3S), RESTIC_PASSWORD and AWS_* in its environment. They are cached by
# the backup timer in /etc/aitown/backup.env (root-only) and live in the forge/backup-restic secret; export them for this shell only.
sudo systemctl stop k3s
sudo -E restic restore latest --tag k3s --host aitown-spoke --target /var/lib/aitown/restore-drill
R=/var/lib/aitown/restore-drill/var/lib/aitown/backup-staging/k3s   # the snapshot records the staging path; confirm with: find /var/lib/aitown/restore-drill -name state.db
sudo sqlite3 "$R/server/db/state.db" 'PRAGMA integrity_check;'      # must print ok
sudo cp -a "$R/server/db/state.db" /var/lib/rancher/k3s/server/db/state.db
sudo rm -f /var/lib/rancher/k3s/server/db/state.db-wal /var/lib/rancher/k3s/server/db/state.db-shm
sudo cp -a "$R/server/cred" "$R/server/tls" "$R/server/token" /var/lib/rancher/k3s/server/   # encryption key + CA + token
sudo systemctl start k3s
```

Without `server/cred/encryption-config.json` the encrypted Secrets in the datastore cannot be decrypted: that is why it travels in the same snapshot.

## 7. Post-Recovery Verification Gate

A recovery is complete only when all three checks pass:

```bash
make validate
./bin/aitown security audit --static --repo .
make smoke
make backup-restore-drill ROLE=hub     # on the Hub, and ROLE=spoke on the Spoke: proves the next disaster is recoverable
```

## Related Documentation

- [Upgrades and Rollback](upgrades.md)
- [Observability and Alerting](observability.md)
- [Bootstrap Runbook](bootstrap.md)
- [Secrets Runbook](secrets.md)
- [Security Model](../security-model.md)
