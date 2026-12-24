---
name: hub-incident-recovery
description: "Live Hub/Spoke operational incident playbook for stopped containers, missing sandbox images, disk pressure, and Spoke health failures. Fixed-action recovery through `aitown housekeeper ops` after operator confirmation; `ops` SSH commands for everything else."
---

# Hub Incident Recovery (Diagnosis, Controlled Ops, Operator Commands)

`aitown-hk` has zero `sudo`, zero Docker group, and zero SSH access. Diagnose with `aitown housekeeper status|logs|inspect --local`. When a fixed action covers the recovery (`aitown housekeeper ops --local restart-hermes`, `restart-service <svc>`, `sandbox-prune`, `toolchains-sync`, `reprobe-capabilities`, the `spoke-*` actions below, or `aitown housekeeper apply --local`), ask the operator to confirm it and then run it; never do so in non-interactive runs. Otherwise print exact commands for the operator to run over `ops` SSH. Keep **live recovery** separate from **permanent repo fixes**.

## Playbooks

### 1. `aitown-caddy` Exited / Tailnet Bind Failure
- Check logs: `aitown housekeeper logs aitown-caddy --local --tail 80`
- Root cause signature: `cannot assign requested address` on `<hub-tailnet-ip>:443` after reboot (boot race with `tailscaled` when `net.ipv4.ip_nonlocal_bind=0`).
- Operator recovery:
  ```bash
  sudo sysctl -p /etc/sysctl.d/99-aitown-hub.conf
  sudo docker start aitown-caddy
  ```
- Repo fix check: confirm `net.ipv4.ip_nonlocal_bind = 1` in `ansible/roles/hub_ops/tasks/main.yml`.

### 2. `aitown-hermes` Down or Stale Factory Plugins
- Check logs: `aitown housekeeper logs aitown-hermes --local --tail 80`
- Controlled recovery: `aitown housekeeper ops --local restart-hermes`.
- Operator fallback (`ops` SSH):
  ```bash
  sudo docker compose --env-file /opt/aitown/hub/.env -f /opt/aitown/hub/compose.yaml up -d --no-build --pull never --force-recreate --no-deps hermes-bootstrap
  sudo docker wait aitown-hermes-bootstrap
  sudo docker compose --env-file /opt/aitown/hub/.env -f /opt/aitown/hub/compose.yaml up -d --no-build --pull never --force-recreate --no-deps hermes
  ```
- Prefer `/apply` (Telegram) or `aitown housekeeper apply` when the fix is already merged on `origin/main` (Tier A/B/C; Tier D needs the operator from the workstation).

### 3. `aitown-sandbox-broker` Fails Spawns (Missing `aitown/sandbox-base:1.0.0`)
- Check logs: `aitown housekeeper logs aitown-sandbox-broker --local --tail 80`
- Common cause: external/Komodo `auto_prune` deleted the untagged/idle base image.
- Operator recovery:
  ```bash
  cd /opt/aitown && sudo make hub-images-pull AITOWN_REPOSITORY=<owner>/<repo> AITOWN_ENV_FILE=/opt/aitown/hub/.env
  ```

### 4. `aitown-credential-gateway` or Egress Proxy Errors / OOM
- Check logs: `aitown housekeeper logs aitown-credential-gateway --local --tail 80`, `aitown-sandbox-egress-proxy`, `aitown-hermes-egress-proxy`.
- If an allowlist (Tier B) or gateway routes (Tier E) need updating, open a PR on `housekeeper/<slug>` and remind the operator to run `/apply` (allowlists) or apply from the workstation (routes) after merge. Never widen allowlists with wildcards or GitHub domains.

### 5. Spoke Probe Degraded (`spoke-tailscale`, `spoke-forgejo`, `spoke-argocd`, `spoke-grafana`)
- Confirm from `aitown housekeeper status --local --json` which probe failed.
- Provide the operator with targeted read-only Spoke checks (`./bin/aitown status --target spoke --json`, `./bin/aitown ssh --target spoke -- "sudo k3s kubectl get pods -A | grep -v Running"`).
- Controlled Spoke recovery (after operator confirmation; diagnose first with `aitown housekeeper inspect --local spoke-k8s ...`):
  - `aitown housekeeper ops --local spoke-prune-failed-pods <forge|ci|ci-build|renovate|products>` deletes only Failed/Evicted pods and pods in crash, image-pull, config or OOM failure states.
  - `aitown housekeeper ops --local spoke-rollout-restart <forge|ci|monitoring|products> <deployments|statefulsets> <name>` sets only the `restartedAt` annotation.
  - `aitown housekeeper ops --local spoke-argocd-refresh <app>` requests a hard refresh.
  - `aitown housekeeper ops --local spoke-trigger-renovate` creates a one-shot Job from the Renovate CronJob.
- These use the `monitoring/housekeeper-ops` ServiceAccount (per-namespace RBAC, no Secrets or pod exec). If the action reports a missing `spoke-ops.env`, ask the operator to run `aitown configure secrets bootstrap-housekeeper-ops` and `aitown configure secrets apply --target hub`.

### 6. Stale Worker Toolchains or Capability Cache
- `aitown housekeeper ops --local toolchains-sync` refreshes the shared worker toolchains (a long sync can outlive the client timeout; check `journalctl -u 'aitown-hk-ops@*'`).
- `aitown housekeeper ops --local reprobe-capabilities` re-runs the executor capability probes and reports `all_ready` and `valid_until`.

### 7. Disk Pressure / Stale Workspaces
- `aitown housekeeper ops --local sandbox-prune` removes stopped broker sandboxes.
- If logs report `ENOSPC` / full cache, ask the operator to check `df -h`, `docker system df`, and prune stale `/var/lib/docker/volumes/aitown-hub_hermes-workspaces/_data/*` directories for closed cards.

## Output Format

Report: (1) confirmed root cause + exact log line (redacted), (2) immediate operator `ops` SSH recovery command(s), (3) whether a repo PR is also opened on `housekeeper/<slug>`, and (4) post-merge rollout tier.
