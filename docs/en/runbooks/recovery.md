[English](recovery.md) | [Português](../../pt-BR/runbooks/recovery.md)

# Runbook: Backup, Incident Response, and Node Recovery

Because the Hub stores stateful runtime data (Headscale database, shared Holographic SQLite memory in `hermes-home`, Komodo state, and Factory boards) while the Spoke holds Forgejo Git repositories, packages, Woodpecker CI state, and K3s state, recovery follows a clean separation between **declarative rebuild** and **state restoration**.

## 1. Declarative Rebuild Principle

Every binary digest (`security/artifacts.lock.yaml`), container digest (`security/images.lock.yaml`), firewall rule, K3s policy, and GitOps manifest is tracked declaratively in `riseon.aitown`. You never manually patch a broken VPS in place—converge a fresh OS image or re-run the idempotent playbook and Argo CD sync.

## 2. Rebuilding the Hub Node (2 vCPU / 8 GB)

1. Provision a fresh VPS instance (or re-image via Terraform/provider).
2. Obtain the new SSH host key fingerprint out-of-band and update local trust:

```bash
./bin/aitown host-key trust --host <hub-host> --fingerprint SHA256:<new-hub-fp>
```

3. Run `aitown host init`, `make bootstrap-vps-tools`, and Hub convergence:

```bash
make setup-hub-plan
make setup-hub
```

4. Re-stream secrets from the workstation (`make secrets-apply`).
5. Restore persistent Docker volumes (Headscale SQLite/state, shared `hermes-home` volume including `memory/factory_memory.db` and factory runtime board state, Komodo state) into the respective volume mountpoints, then restart the Hub Compose stack cleanly (`docker compose up -d`).
6. Confirm Tailnet re-enrollment of the Spoke node (`aitown smoke`).

## 3. Rebuilding the Spoke Node (4 vCPU / 16 GB)

1. Provision a fresh VPS and pin the new SSH fingerprint via `aitown host-key trust`.
2. Re-run host initialization and Spoke convergence:

```bash
make setup-spoke-plan
make setup-spoke
```

3. Re-stream Spoke cluster secrets (`make secrets-apply`) and join the Spoke node back to the Hub Tailnet via Headscale pre-auth key.
4. Argo CD automatically reconciles `spoke/clusters/main/` (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, VictoriaMetrics, Grafana, Renovate).
5. Restore Forgejo repositories and database dump into Forgejo's persistent volume, then verify Woodpecker CI webhook connectivity.

## 4. Handling a Compromised Sandbox or Agent Event

- **Hub Container Sandbox (`docker-gvisor`)**: Every worker runs in `runsc` via `sandbox-broker` with dropped capabilities, read-only rootfs where applicable, strict CPU/memory/PIDs quotas, isolated internal networking (`sandbox-egress-proxy`), and no access to `docker.sock`. Kill the offending container via `sandbox-broker`/Docker and inspect `sandbox-broker` and `sandbox-egress-proxy` audit logs.
- **Spoke CI / Workload Isolation**: Woodpecker CI Pods (`ci`) and deployed apps (`products`) enforce `restricted` Pod Security Admission and default-deny NetworkPolicies, while `hermes-observer` holds strictly read-only RBAC. Delete any suspect Job/Pod immediately and review K3s audit logs.
- **Credential Compromise**: Follow [Secrets Rotation](secrets.md#4-rotating-the-age-recipient-key) immediately before re-enabling agent automation.

## 5. Post-Recovery Verification Gate

A recovery is complete only when all three checks pass:

```bash
make validate
./bin/aitown security audit --static --repo .
make smoke
```

## Related Documentation

- [Bootstrap Runbook](bootstrap.md)
- [Secrets Runbook](secrets.md)
- [Security Model](../security-model.md)
