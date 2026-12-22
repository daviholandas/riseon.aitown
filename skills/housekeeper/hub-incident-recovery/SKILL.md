---
name: hub-incident-recovery
description: "Live Hub/Spoke operational incident playbook for stopped containers, missing sandbox images, disk pressure, and Spoke health failures. Fixed-action recovery through `aitown housekeeper ops` after operator confirmation; `ops` SSH commands for everything else."
---

# Hub Incident Recovery (Diagnosis, Controlled Ops, Operator Commands)

`aitown-hk` has zero `sudo`, zero Docker group, and zero SSH access. Diagnose with `aitown housekeeper status|logs|inspect --local`. When a fixed action covers the recovery (`aitown housekeeper ops --local restart-hermes`, `restart-service <svc>`, `sandbox-prune`, or `aitown housekeeper apply --local`), ask the operator to confirm it and then run it; never do so in non-interactive runs. Otherwise print exact commands for the operator to run over `ops` SSH. Keep **live recovery** separate from **permanent repo fixes**.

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
- Prefer `/apply` (Telegram) or `aitown housekeeper apply` when the fix is already merged on `origin/main` (Tier A/B/C).

### 3. `aitown-sandbox-broker` Fails Spawns (Missing `aitown/sandbox-base:1.0.0`)
- Check logs: `aitown housekeeper logs aitown-sandbox-broker --local --tail 80`
- Common cause: external/Komodo `auto_prune` deleted the untagged/idle base image.
- Operator recovery:
  ```bash
  cd /opt/aitown && sudo make hub-images-pull AITOWN_REPOSITORY=<owner>/<repo> AITOWN_ENV_FILE=/opt/aitown/hub/.env
  ```

### 4. `aitown-credential-gateway` or Egress Proxy Errors / OOM
- Check logs: `aitown housekeeper logs aitown-credential-gateway --local --tail 80`, `aitown-sandbox-egress-proxy`, `aitown-hermes-egress-proxy`.
- If allowlist or routes need updating (Tier B), open a PR on `housekeeper/<slug>` and remind the operator to run `/apply` after merge. Never widen allowlists with wildcards or GitHub domains.

### 5. Spoke Probe Degraded (`spoke-tailscale`, `spoke-forgejo`, `spoke-argocd`, `spoke-grafana`)
- Confirm from `aitown housekeeper status --local --json` which probe failed.
- Provide the operator with targeted read-only Spoke checks (`./bin/aitown status --target spoke --json`, `./bin/aitown ssh --target spoke -- "sudo k3s kubectl get pods -A | grep -v Running"`).

### 6. Disk Pressure / Stale Workspaces
- `aitown housekeeper ops --local sandbox-prune` removes stopped broker sandboxes.
- If logs report `ENOSPC` / full cache, ask the operator to check `df -h`, `docker system df`, and prune stale `/var/lib/docker/volumes/aitown-hub_hermes-workspaces/_data/*` directories for closed cards.

## Output Format

Report: (1) confirmed root cause + exact log line (redacted), (2) immediate operator `ops` SSH recovery command(s), (3) whether a repo PR is also opened on `housekeeper/<slug>`, and (4) post-merge rollout tier.
