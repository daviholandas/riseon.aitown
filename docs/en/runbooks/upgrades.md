[English](upgrades.md) | [Português](../../pt-BR/runbooks/upgrades.md)

# Runbook: Upgrades and Rollback

Every upgrade is a reviewed change to a lockfile or a pinned version in Git, followed by an idempotent convergence. Nothing is upgraded implicitly and nothing is patched on a host by hand. Before any upgrade make sure the last backup is fresh and the last restore drill passed ([recovery runbook](recovery.md#5-backups)); the K3s role also takes its own snapshot.

| Component | Pinned in | Applied by | Upgrades when |
|---|---|---|---|
| K3s | `security/artifacts.lock.yaml` (`k3s`: version, installer URL, sha256), `ansible/group_vars/all.yml` (`k3s_version`), `ansible/roles/k3s/defaults/main.yml` (`k3s_apparmor_profile_reviewed_version`) | `make setup-spoke` (Ansible `k3s` role) | the installed `k3s --version` differs from `k3s_version` |
| Argo CD | `security/artifacts.lock.yaml` (`argocd`: version, manifest URL at a commit, sha256) | `make setup-spoke` (Ansible `k3s` role) | the lock version/checksum differs from the one recorded on the `argocd` namespace (`aitown.io/argocd-manifest-version`) |
| Helm-managed platform (Envoy Gateway, cert-manager, VictoriaMetrics, Forgejo, Woodpecker, Renovate) | `targetRevision` in `spoke/clusters/main/**` | Argo CD (auto-sync) | the change merges to the tracked branch |
| Hub containers | digests in `hub/compose.yaml` / `hub/.env` (`AITOWN_*_DIGEST`), `security/images.lock.yaml` | `make setup-hub` (`aitown setup --role hub`) | digests change; signatures are verified before the pull |
| Host binaries (Tailscale, restic, ...) | `security/artifacts.lock.yaml`, `ansible/group_vars/all.yml` | `make setup-hub` / `make setup-spoke` | the lock changes |
| Hermes Agent | `hub/images/hermes/Dockerfile` (`HERMES_AGENT_VERSION` + `HERMES_AGENT_COMMIT`), `hub/images/hermes/requirements.txt` (`make hermes-lock`) | Hermes image rebuild + `make setup-hub` | Renovate proposes a new `vX.Y.Z` release (reviewed PR) |
| Hermes plugins | `factory/config/plugins.yaml` (`ref` per plugin, with a `# renovate:` line; `make plugins-pin` for tag-tracked plugins) | `aitown factory sync` | Renovate proposes a new plugin release or source-branch commit (reviewed PR) |

## 1. Upgrading K3s

1. Read the K3s and Kubernetes release notes for every version between the installed one and the target. **Upgrade one Kubernetes minor version at a time**; the role refuses a downgrade and a skipped minor (override a deliberate skip with `-e k3s_allow_minor_skip=true`).
2. Review `ansible/roles/k3s/files/apparmor-cri-containerd` against the new K3s containerd profile. Only then set `k3s_apparmor_profile_reviewed_version` to the new version: the role asserts `k3s_version == k3s_apparmor_profile_reviewed_version`, so the profile can never silently lag behind.
3. Bump the three places together: the `k3s` entry of `security/artifacts.lock.yaml` (`version`, the `url` tag, and the `sha256` of that `install.sh`), `k3s_version` in `ansible/group_vars/all.yml` and the reviewed version above. The role also asserts that `k3s_version` equals the lock version, so a half-done bump fails before touching the node.
4. Confirm backups are fresh: `BackupStale` is not firing and `sudo systemctl start aitown-spoke-backup.service` succeeds.
5. Plan and apply:

```bash
make setup-spoke-plan          # review the plan hash
make setup-spoke APPROVE_PLAN=<hash>
```

What the role does when the versions differ: checks the version jump, takes a consistent pre-upgrade snapshot of the SQLite datastore (`/var/lib/aitown/k3s-pre-upgrade/state-<old>-<timestamp>.db`, integrity-checked, the last three are kept), re-runs the checksum-verified installer with `INSTALL_K3S_VERSION` (which replaces the binary and restarts the service), waits for the node to be `Ready` **and** to report the new `kubeletVersion`, then continues (PSA namespaces, Argo CD, ...). Re-running with the versions equal is a no-op.

6. Verify: `sudo k3s kubectl get nodes`, `argocd app list` (all `Synced`/`Healthy`), no new firing alerts, `make smoke`, and a fresh `make backup-restore-drill ROLE=spoke` afterwards.

### K3s rollback

K3s does not support in-place downgrades across minor versions, and a newer minor may have migrated the datastore schema. Roll back by restoring the pre-upgrade snapshot together with the old binary:

```bash
sudo systemctl stop k3s
# 1. put the pre-upgrade datastore copy back (take the newest file matching the OLD version)
ls -1t /var/lib/aitown/k3s-pre-upgrade/
sudo sqlite3 /var/lib/aitown/k3s-pre-upgrade/state-<old>-<timestamp>.db 'PRAGMA integrity_check;'   # must print ok
sudo cp -a /var/lib/aitown/k3s-pre-upgrade/state-<old>-<timestamp>.db /var/lib/rancher/k3s/server/db/state.db
sudo rm -f /var/lib/rancher/k3s/server/db/state.db-wal /var/lib/rancher/k3s/server/db/state.db-shm
# 2. reinstall the old version with the installer that was already downloaded and checksum-verified
sudo INSTALL_K3S_VERSION=<old-version> INSTALL_K3S_SKIP_START=true /var/tmp/k3s-install.sh server \
  --disable traefik --write-kubeconfig-mode 0640 --secrets-encryption \
  --kube-apiserver-arg=admission-control-config-file=/etc/rancher/k3s/psa-config.yaml --node-name aitown-spoke
sudo systemctl start k3s
```

Then revert the Git change (lock, `k3s_version`, reviewed AppArmor version) so the repository matches the node again. For a **patch-level** regression (same minor) you can instead revert the Git change and re-run `make setup-spoke`: the role installs the older patch release. If the node itself is broken, rebuild it and restore the datastore from the offsite backup ([recovery runbook](recovery.md#62-restoring-the-spoke)).

## 2. Upgrading Argo CD

1. Pick the release, read its upgrade notes (CRD and RBAC changes), then update the `argocd` entry of `security/artifacts.lock.yaml`: `version`, the `url` (pinned to the release **commit**, never a branch) and the `sha256` of that `manifests/install.yaml`. Keep `security/images.lock.yaml` (`quay.io/argoproj/argocd`, `indirect`) in step.
2. `make setup-spoke-plan` and `make setup-spoke APPROVE_PLAN=<hash>`. The `k3s` role downloads the manifest with checksum verification, compares `<version>/<sha256 prefix>` with the annotation `aitown.io/argocd-manifest-version` on the `argocd` namespace and, when it differs, applies the manifest with server-side apply, re-applies the `server.insecure` setting, records the new version and waits for the rollout of `argocd-server`, `argocd-repo-server`, `argocd-applicationset-controller` and the application controller. Use `-e argocd_force_apply=true` to re-apply the same version (for example after editing a patched resource by hand).
3. Verify: `argocd version`, `argocd app list`, and that nothing is `OutOfSync` for more than 15 minutes (`ArgoAppOutOfSync`).

Rollback: restore the previous lock entry and re-run `make setup-spoke`; server-side apply converges the manifests back (check the release notes first: CRD schema changes can be one-way, in that case restore the K3s snapshot above).

## 3. Upgrading Hub containers

1. Merge the change that bumps the images; CI (`hub-images.yml`) builds, scans, signs and attests the self-built images and prints their digests. Once the workflow finished, update the digests with `sudo aitown setup hub-images-sync --rev <merged commit SHA>` on the Hub, which verifies them and writes `/var/lib/aitown/hub-images.env` (it wins over `hub/.env`; see [Hub stack](../hub-stack.md#image-digests-outside-sops-varlibaitownhub-imagesenv)). Editing the `AITOWN_*_DIGEST` values in `hub/.env` still works when that file does not exist (and `hub/.env.example` placeholders only if the variable set changes); third-party digests change in `hub/compose.yaml` **and** `security/images.lock.yaml`.
2. Check the metrics and backups are green, then run `make setup-hub-plan` / `make setup-hub`. `aitown setup --role hub` writes the host docker GID into `hub/.env`, runs `make hub-images-pull` (cosign signature and SLSA provenance verification of the five project images, then their pull and the pull of the third-party images by the digest pinned in `hub/compose.yaml`, which are not signature-verified) and only then `docker compose up -d --no-build --pull never`. A signature failure aborts before anything is replaced. Compose mounts `acl.hujson`, `Caddyfile`, the egress allowlists, `routes.yaml` and `vmagent-scrape.yml` as single files, which a running container does not see replaced by `provision sync`: when one of them changed, run `docker compose -f hub/compose.yaml up -d --no-build --pull never --force-recreate <service>` for its service (`headscale`, `caddy`, `sandbox-egress-proxy`, `hermes-egress-proxy`, `credential-gateway`, `vmagent`).
3. Verify: `docker compose ps`, no `HubContainer*` alert, `aitown smoke`.

Rollback: run `aitown setup hub-images-sync --rev <previous commit SHA>` (or, without `hub-images.env`, set the previous digests in `hub/.env`) and re-run `make setup-hub`. Data rollbacks use the Hub backup ([recovery runbook](recovery.md#61-restoring-the-hub)).

### 3.1 One-time migration: Komodo v2, credential gateway and Debian trixie

The release that introduces the credential gateway ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)) also moves Komodo to v2 and the Debian-based images to trixie. Do it in one maintenance window, after a fresh backup:

1. **Secrets.** Move the LLM API keys, `TELEGRAM_BOT_TOKEN` and `AITOWN_WOODPECKER_TOKEN` out of the Hermes and core profiles into `hub-credential-gateway` ([secrets runbook](secrets.md#7-hub-credential-gateway-llm-telegram-and-woodpecker-credentials)). In `hub-core`, drop `KOMODO_PASSKEY` and add `KOMODO_INIT_ADMIN_PASSWORD`, `KOMODO_DATABASE_USERNAME` and `KOMODO_DATABASE_PASSWORD` (templates: `secrets/examples/hub-core.example.yaml`, `komodo-auth.example.yaml`). Add `AITOWN_CREDENTIAL_GATEWAY_DIGEST` to `hub/.env`. Then `aitown configure secrets apply --target hub`.
2. **Deploy:** `make setup-hub`. `hermes-bootstrap` runs once before Hermes; Komodo Core initialises MongoDB, creates `admin` from `KOMODO_INIT_ADMIN_PASSWORD` and the `hub-local` server, and Core and Periphery exchange the key pairs they generate in the `komodo-keys` volume.
3. **Komodo ResourceSync (once, in the UI):** create a ResourceSync of type *Files on Server* named `aitown` pointing at `/syncs/aitown`, so `hub/komodo/resources.toml` is reconciled again. Komodo v1 state is not migrated; the stack definitions come back from that file.
4. **Verify:** `docker compose ps` (all healthy; `hermes-bootstrap` exited `0`), `docker exec aitown-hermes env | grep -E '_API_KEY|_TOKEN'` shows only placeholders, a Telegram message reaches the Lead, `aitown factory verify` reports no drift and `aitown smoke` passes.

## 4. Hub sandbox toolchains

`hub/sandbox/mise.toml` follows the repository toolchain decisions (`.mise.toml`: Go `1.27.5`, Python `3.14.x`, uv). Renovate's mise manager proposes new versions; runtimes with a support policy stay on their LTS line (.NET 10, Temurin 25) and Python stays below 3.15 because Hermes requires `<3.15`. After a change, rebuild the `aitown-sandbox-base` image (CI), roll the digest as above and run `make setup-hub`: it runs `make hub-toolchains-sync` to refresh the `/toolchains` volume and reprobes the executor capabilities whenever the sandbox base digest or `mise.toml` changed.

## 5. Hermes Agent and Hermes plugins

The Hub runs the latest Hermes release and the latest plugin refs; Renovate opens a reviewed PR for each new one (never automerged: both run inside the Hermes container, next to its secrets).

1. **Hermes release PR** (`hub/images/hermes/Dockerfile`): read the upstream release notes for breaking changes (config keys, plugin API, platform or provider moves) and check the factory against them. Run `make hermes-lock` on the PR branch and commit the Dockerfile and `hub/images/hermes/requirements.txt`: it pins the commit the new tag points to and re-locks the dependencies (the factory tests stay red until then). Rebuild the image locally and smoke-test the factory installer in it (`docker run ... install_profiles.py apply` against a scratch `HERMES_HOME`) before merging: a release can change how Hermes installs profiles and plugins. CI rebuilds and signs the image; then roll the `AITOWN_HERMES_DIGEST` as in [section 3](#3-upgrading-hub-containers).
2. **Plugin PR** (`factory/config/plugins.yaml`): review the plugin diff between the old and the new ref. Branch-tracked plugins (`git-refs`) arrive with the new commit; for a tag-tracked plugin (`git-tags`) run `make plugins-pin` on the branch, which pins `ref` to the commit the new tag points to and updates its `# pinned:` marker (the factory tests stay red until then).
3. **Apply** after merge: on the Hub, `docker compose -f hub/compose.yaml up -d` re-runs `hermes-bootstrap` (the factory installer, on `edge-net`, without secrets) before restarting Hermes; it reinstalls each plugin at its pinned ref (`hermes plugins install <source> --ref <sha> --force`) and removes plugins a profile no longer lists. The running Hermes container cannot install anything (no GitHub or PyPI route, lazy installs disabled). On a workstation install, `aitown factory sync` does the same. `aitown factory verify` must report no drift.
4. **New extras:** if a release moves a provider, platform or tool the factory uses into an optional extra, add it to `extras` in `hub/images/hermes/lock.sh` and re-run `make hermes-lock`; otherwise it fails at runtime because Hermes cannot install it.

Rollback: revert the PR, rebuild (or re-pin the previous `AITOWN_HERMES_DIGEST`) and run `aitown factory sync` again; state in `hermes-home` is restored from the Hub backup only if a release migrated it ([recovery runbook](recovery.md#61-restoring-the-hub)).

## 6. Dependency updates and freshness

Two Renovate instances with separate scopes propose updates, and a freshness check catches what neither proposed.

- **Mend Renovate GitHub App** manages `riseon.aitown` with `renovate.json`: a daily schedule, plus immediate security updates from `osvVulnerabilityAlerts` and `vulnerabilityAlerts`. No GitHub write PAT lives on the Spoke, and the App has native `workflows: write` for workflow pins.
- **Spoke Renovate CronJob** (`spoke/clusters/main/platform/renovate.yaml`) runs twice a day (`0 3,15 * * *`) strictly for the product repositories on Forgejo, with `osvVulnerabilityAlerts` and an `onboardingConfig` that gives each new repository the same security defaults.
- **Freshness check:** `make freshness` prints every pin next to its newest upstream release. The daily workflow `.github/workflows/freshness.yml` runs `scripts/check-freshness.py --strict`, which fails on a lagging pin or an expired exemption. Set `GH_TOKEN` to avoid the anonymous GitHub API rate limit.
- **Exemptions:** `security/freshness-exemptions.yaml` lists the deliberate holds (today the breaking "Wave 2" upgrades: Kyverno, victoria-metrics-k8s-stack and Forgejo). Each entry needs `pin`, `reason` and `expired_at`; after that date it stops exempting the pin, so either upgrade or re-justify it.
