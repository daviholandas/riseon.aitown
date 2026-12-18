[English](observability.md) | [Português](../../pt-BR/runbooks/observability.md)

# Runbook: Observability and Alerting

The platform runs an autonomous factory unattended, so something must tell a human when it stops working. Metrics from both nodes land in the Spoke VictoriaMetrics, `vmalert` evaluates the rules, Alertmanager routes them to a **dedicated Telegram bot**.

```
Spoke: node-exporter (monitoring-node) ─┐
       kube-state-metrics, kubelet,      ├─ vmagent ─> vmsingle ─> vmalert ─> Alertmanager ─> Telegram (alerting bot)
       Argo CD, cert-manager, Woodpecker ┘               ^
Hub:   node-exporter + textfile (container health, backups) ─ vmagent ─ remote_write ─ Tailnet :8428 ─ vmauth ─┘
```

## 1. Components

| Piece | Where | Notes |
|---|---|---|
| vmalert, Alertmanager (`configSecret: alertmanager-config`) | `monitoring` (`spoke/clusters/main/platform/victoria-metrics.yaml`) | Limits sized for the 16 GB Spoke: vmalert ≤128 Mi, Alertmanager ≤96 Mi, vmagent ≤256 Mi, vmsingle ≤1 Gi, operator ≤256 Mi, kube-state-metrics ≤128 Mi. Retention 7 d. `alertmanager.templateFiles` (`aitown-telegram.tmpl`) provides the GitOps-managed mobile pt-BR HTML layout (`America/Fortaleza` BRT, `<blockquote expandable>`, Tailnet Grafana link). |
| Default rules | chart `defaultRules` | Only groups whose targets exist on K3s: general, alertmanager, kubernetes apps/storage/system/kubelet/apiserver, kube-state-metrics, node, vmagent/vmsingle/vmhealth/vmoperator. Off: etcd, controller-manager, scheduler, API-server SLO recordings (not scraped on K3s), the permanent single-node overcommit and quota-overcommit alerts (`KubeCPUOvercommit`, `KubeMemoryOvercommit`, `KubeCPUQuotaOvercommit`, `KubeMemoryQuotaOvercommit`), and `CPUThrottlingHigh`. |
| AI Town rules | `spoke/clusters/main/platform/monitoring/rules/aitown-alerts.yaml` (`VMRule`) | Structured annotations (`title`, `component`, `summary`, `impact`, `action`, `command`, `description` in pt-BR); table below. |
| Spoke host metrics | `monitoring-node/node-exporter` DaemonSet (`monitoring/node-exporter/`) | Dedicated namespace, see [Spoke Cluster](../spoke-cluster.md#node-exporter-psa-exception). |
| Extra scrapes | `monitoring/scrapes/platform-scrapes.yaml` | Argo CD (`argocd_app_info`), cert-manager controller (9402), Woodpecker server (see §5). |
| Hub host metrics | `node-exporter` + `vmagent` compose services (`hub/compose.yaml`) | Host network, loopback only, `cap_drop: ALL`, read-only, digest-pinned, **no `docker.sock`**. |
| Hub container health | `aitown-hub-container-metrics.timer` (Ansible role `hub_ops`) | The host (not a container) reads `docker inspect` and writes textfile metrics every 30 s: `aitown_hub_container_{running,healthy,restart_count,start_time_seconds}`. Only long-running compose services are reported. |
| Metrics ingest | `monitoring/ingest/vmauth-ingest.yaml` | Tailnet `:8428` → `vmauth` (bearer token, only `POST /api/v1/write`) → vmsingle. |

## 2. Alert rules

`critical` = act now (the platform or its backups are not working); `warning` = act within a day.

| Alert | Fires when | Severity |
|---|---|---|
| `NodeDiskUsageHigh` / `NodeDiskUsageCritical` | filesystem > 80 % for 10 m / > 92 % for 5 m (Spoke and Hub) | warning / critical |
| `NodeMemoryPressure`, `NodeMemoryStalls`, `NodeOOMKills` | < 10 % memory available for 10 m; PSI memory stalls > 15 %; any kernel OOM kill | warning |
| `SpokeNodeExporterDown` | Spoke node-exporter not scraped for 5 m | warning |
| `CertificateExpiringSoon` | any cert-manager certificate expires in < 14 days (for 1 h) | critical |
| `CertificateNotReady`, `CertManagerDown` | certificate not Ready for 15 m; cert-manager metrics missing | warning |
| `ArgoAppOutOfSync` | application `OutOfSync` for > 15 m | warning |
| `ArgoAppDegraded` | application `Degraded`/`Missing` for > 15 m | critical |
| `ForgejoDown`, `WoodpeckerServerDown` | no available replica for 5 m | critical |
| `WoodpeckerAgentDown` | no ready agent for 10 m | warning |
| `CIFailureRateHigh` | > 50 % of ≥ 5 pipelines failed in the last hour (needs §5) | warning |
| `ForgeCIPodsCrashLooping` | > 3 restarts in 30 m in `forge`/`ci` | warning |
| `HubMetricsMissing` | no `up{node_role="hub"}` series for 10 m (Hub down, Tailnet or vmagent broken) | critical |
| `HubNodeExporterDown`, `HubContainerUnhealthy`, `HubContainerMetricsStale`, `HubContainerRestarting` | scrape down 5 m; healthcheck failing 10 m; exporter timer stalled 5 m; ≥ 3 restarts in 30 m | warning |
| `HubContainerDown` | a long-running Hub compose service is not running for 5 m | critical |
| `BackupStale` | no successful backup for > 26 h (`backup="hub"`/`"k3s"`) | critical |
| `BackupFailed` | the last run of a host backup failed | critical |
| `BackupNeverReported` | a host backup never reported a success in 26 h | critical |
| `BackupCronJobStale`, `BackupCronJobNeverSucceeded`, `BackupJobFailed` | Forgejo/Woodpecker backup CronJobs: > 26 h without success, never succeeded, failed Job (auto-resolves once a newer CronJob run succeeds and inhibits duplicate `KubeJobFailed`) | critical |
| `RestoreDrillOverdue` | no successful restore drill for 40 days | warning |
| plus the chart defaults | e.g. `KubePodCrashLooping`, `KubePersistentVolumeFillingUp`, `KubeNodeNotReady`, `TooManyLogs`, VM component health | per rule |

`Watchdog` (always firing) and `InfoInhibitor` are routed to a blackhole receiver; point `Watchdog` at an external dead-man's-switch if you want to be told when the whole alerting pipeline dies.

### Investigating a Hub OOM

`NodeOOMKills` also counts container cgroup OOM events; it does not prove the host ran out of RAM. On the Hub, inspect `sudo journalctl -k --since "30 minutes ago"` and match the `oom_memcg` container ID to `sudo docker ps -a --no-trunc`. Inspect that container's memory limit, restart count and cgroup `memory.stat` as well as `sudo docker stats --no-stream`. Socket buffers are charged to the container even when process RSS is small. The Hub runs Docker, so Kubernetes pod commands belong on the Spoke.

Worker SDKs are provisioned outside the sandbox by `make hub-toolchains-sync`; an SDK download denied by the worker proxy is expected. Keep `/toolchains` read-only and verify the installed SDK and a NuGet restore in a real broker worker. A writable cache alone does not prove registry reachability. Record that evidence on the Factory defect before completing it; recovery must revalidate the affected card's requirements.

## 3. Telegram receiver (dedicated bot)

1. In Telegram, create a **new** bot with @BotFather (never reuse the Hermes `TELEGRAM_BOT_TOKEN`: the alerting path must keep working when Hermes is compromised or down, and a leaked alerting token must not read Hermes conversations). Add it to a dedicated chat/group and read its numeric chat id (negative for groups).
2. Copy `secrets/examples/spoke-alertmanager.example.yaml` to `secrets/spoke-alertmanager.sops.yaml`, fill `bot_token` and `chat_id`, encrypt with SOPS (`sops --encrypt`), then `make secrets-apply TARGET=spoke`. The secret holds the routing table, `inhibit_rules`, and Telegram credentials (since `chat_id` cannot be read from a file), while message formatting (`aitown.telegram.message`) is managed via GitOps in `alertmanager.templateFiles` (`spoke/clusters/main/platform/victoria-metrics.yaml`: pt-BR HTML with `<blockquote expandable>`, `America/Fortaleza` BRT timestamps, and a Tailnet link to Grafana).
3. Test the route end to end with a synthetic alert; a Telegram message must arrive within `group_wait` (30 s):

```bash
sudo k3s kubectl -n monitoring port-forward svc/vmalertmanager-vm 9093 &
curl -s -XPOST -H 'Content-Type: application/json' http://127.0.0.1:9093/api/v2/alerts \
  -d '[{"labels":{"alertname":"TelegramTest","severity":"warning","node_role":"spoke"},"annotations":{"title":"Teste da rota de alertas","component":"Monitoramento","summary":"Validação ponta a ponta do Alertmanager","impact":"Nenhum impacto real — alerta sintético.","action":"Confirmar o recebimento no Telegram.","command":"aitown status"}}]'
```

Until the secret exists the Alertmanager pod stays `ContainerCreating`: apply it right after the first sync.

## 4. Hub metrics shipping and the narrow ingest

1. Generate a token (`openssl rand -hex 32`). Put it in **both** `secrets/spoke-vmauth.sops.yaml` (from `spoke-vmauth.example.yaml`, applies to `monitoring/vmauth-ingest-config`) and `secrets/hub-monitoring.sops.yaml` (from `hub-monitoring.example.yaml`, key `remoteWrite_bearerToken`, written to `/opt/aitown/hub/monitoring/.env`). `make secrets-apply`.
2. Set `hub_tailnet_ip` for the Spoke convergence (`-e hub_tailnet_ip=<hub tailnet address>`, per environment, never committed) and re-run `make setup-spoke`: nftables then accepts `8428/tcp` only from that address (input and forward chains, because the K3s ServiceLB publishes the port by DNAT). Without it the rule falls back to "any Tailnet peer" and only the Headscale ACL (`tag:hub → tag:spoke:8428`) limits who can connect.
3. On the Hub, `aitown setup --role hub` starts `node-exporter` and `vmagent`. `vmagent` pushes with the label `node_role="hub"` to `http://<SPOKE_TAILNET_IP>:8428/api/v1/write`; its disk queue is a bounded tmpfs, so a Spoke outage drops old samples instead of filling the Hub.

Defence in depth for the ingest: Headscale ACL → nftables (Hub address only) → NetworkPolicy (`allow-vmauth-ingest`: only Tailnet/pod-network sources, egress only to vmsingle) → vmauth bearer token with a single allowed path. The writer cannot reach query, import, admin or delete endpoints, and the hop is WireGuard-encrypted by the Tailnet.

Rotation: generate a new token, update both secrets, `make secrets-apply`, restart `vmauth-ingest` (`kubectl -n monitoring rollout restart deployment/vmauth-ingest`) and the Hub `vmagent` (`docker compose up -d --force-recreate vmagent`).

Verify:

```bash
# Spoke: the Hub series arrive
sudo k3s kubectl -n monitoring port-forward svc/vmsingle-vm 8429 &
curl -s 'http://127.0.0.1:8429/api/v1/query?query=up{node_role="hub"}'
# Hub: container health file and agent
cat /var/lib/aitown/textfile/aitown_hub_containers.prom
docker logs aitown-hub-vmagent --tail 20
```

## 5. Factory Monitor and Delivery reads

The Hub credential gateway exposes two fixed GET-only routes to Hermes: `kube` lists allowed resources using the `hermes-observer` ServiceAccount, and `victoriametrics` queries `/api/v1/query` through the internal gateway and vmauth's separate `hub-reader` user. The writer token remains limited to ingest. K3s TLS uses a route-specific CA with certificate verification enabled. Credentials stay outside Hermes and worker sandboxes.

Provision and rotate them with `aitown configure secrets bootstrap-observer`; follow the [secrets runbook](secrets.md). Monitor distinguishes unavailable/unconfigured sources from empty data and partial coverage. A source with no findings does not prove full coverage. The observer covers the six fixed platform namespaces; Kubernetes events in `product-*-staging` and `product-*-prod` namespaces remain outside its RBAC. Pod anomalies there are collected through metrics.

## 6. Known limits and follow-ups

- **CI failure rate** needs the Woodpecker metrics endpoint. Add `server.metrics.enabled: true` (port `9001`) to `spoke/clusters/main/forge/woodpecker.yaml`; the scrape (`woodpecker-server`) and the NetworkPolicies are already in place and the rule stays silent until the series exist. Check the metric name `woodpecker_pipeline_count` against your Woodpecker version.
- Spoke `monitoring-node` and the new platform apps are applied by the root Application as plain manifests. If the Argo CD projects are tightened, the `platform` project must allow `monitoring-node` and the `forge`/`ci` namespaces for the backup CronJobs (see [Spoke Cluster](../spoke-cluster.md)).
- The Hub has no hardware or SMART collector, and gVisor worker sandboxes are not individually monitored.
