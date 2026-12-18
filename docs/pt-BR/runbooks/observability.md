[English](../../en/runbooks/observability.md) | [Português](observability.md)

# Runbook: Observabilidade e Alertas

A plataforma opera uma fábrica autônoma sem supervisão, então algo precisa avisar um humano quando ela para de funcionar. As métricas dos dois nós chegam ao VictoriaMetrics do Spoke, o `vmalert` avalia as regras e o Alertmanager as encaminha para um **bot dedicado do Telegram**.

```
Spoke: node-exporter (monitoring-node) ─┐
       kube-state-metrics, kubelet,      ├─ vmagent ─> vmsingle ─> vmalert ─> Alertmanager ─> Telegram (bot de alertas)
       Argo CD, cert-manager, Woodpecker ┘               ^
Hub:   node-exporter + textfile (saúde dos containers, backups) ─ vmagent ─ remote_write ─ Tailnet :8428 ─ vmauth ─┘
```

## 1. Componentes

| Peça | Onde | Notas |
|---|---|---|
| vmalert, Alertmanager (`configSecret: alertmanager-config`) | `monitoring` (`spoke/clusters/main/platform/victoria-metrics.yaml`) | Limites dimensionados para o Spoke de 16 GB: vmalert ≤128 Mi, Alertmanager ≤96 Mi, vmagent ≤256 Mi, vmsingle ≤1 Gi, operator ≤256 Mi, kube-state-metrics ≤128 Mi. Retenção de 7 d. `alertmanager.templateFiles` (`aitown-telegram.tmpl`) fornece o layout HTML móvel em pt-BR gerenciado via GitOps (`America/Fortaleza` BRT, `<blockquote expandable>`, link Tailnet para o Grafana). |
| Regras padrão | `defaultRules` do chart | Apenas grupos cujos alvos existem no K3s: general, alertmanager, kubernetes apps/storage/system/kubelet/apiserver, kube-state-metrics, node, vmagent/vmsingle/vmhealth/vmoperator. Desativados: etcd, controller-manager, scheduler, gravações de SLO do API server (não são coletados no K3s), os alertas permanentes de overcommit e quota-overcommit de nó único (`KubeCPUOvercommit`, `KubeMemoryOvercommit`, `KubeCPUQuotaOvercommit`, `KubeMemoryQuotaOvercommit`) e `CPUThrottlingHigh`. |
| Regras do AI Town | `spoke/clusters/main/platform/monitoring/rules/aitown-alerts.yaml` (`VMRule`) | Anotações estruturadas (`title`, `component`, `summary`, `impact`, `action`, `command`, `description` em pt-BR); tabela abaixo. |
| Métricas do host Spoke | DaemonSet `monitoring-node/node-exporter` (`monitoring/node-exporter/`) | Namespace dedicado, veja [Cluster do Spoke](../spoke-cluster.md#exceção-psa-do-node-exporter). |
| Coletas extras | `monitoring/scrapes/platform-scrapes.yaml` | Argo CD (`argocd_app_info`), controller do cert-manager (9402), servidor Woodpecker (veja §5). |
| Métricas do host Hub | serviços compose `node-exporter` + `vmagent` (`hub/compose.yaml`) | Rede do host, somente loopback, `cap_drop: ALL`, somente leitura, digest fixado, **sem `docker.sock`**. |
| Saúde dos containers do Hub | `aitown-hub-container-metrics.timer` (role Ansible `hub_ops`) | O host (não um container) lê `docker inspect` e grava métricas textfile a cada 30 s: `aitown_hub_container_{running,healthy,restart_count,start_time_seconds}`. Apenas serviços compose de longa duração são reportados. |
| Ingest de métricas | `monitoring/ingest/vmauth-ingest.yaml` | Tailnet `:8428` → `vmauth` (bearer token, somente `POST /api/v1/write`) → vmsingle. |

## 2. Regras de alerta

`critical` = agir agora (a plataforma ou seus backups não estão funcionando); `warning` = agir em até um dia.

| Alerta | Dispara quando | Severidade |
|---|---|---|
| `NodeDiskUsageHigh` / `NodeDiskUsageCritical` | sistema de arquivos > 80 % por 10 m / > 92 % por 5 m (Spoke e Hub) | warning / critical |
| `NodeMemoryPressure`, `NodeMemoryStalls`, `NodeOOMKills` | < 10 % de memória disponível por 10 m; stalls de memória PSI > 15 %; qualquer OOM kill do kernel | warning |
| `SpokeNodeExporterDown` | node-exporter do Spoke sem coleta por 5 m | warning |
| `CertificateExpiringSoon` | qualquer certificado do cert-manager expira em < 14 dias (por 1 h) | critical |
| `CertificateNotReady`, `CertManagerDown` | certificado fora de Ready por 15 m; métricas do cert-manager ausentes | warning |
| `ArgoAppOutOfSync` | aplicação `OutOfSync` por > 15 m | warning |
| `ArgoAppDegraded` | aplicação `Degraded`/`Missing` por > 15 m | critical |
| `ForgejoDown`, `WoodpeckerServerDown` | nenhuma réplica disponível por 5 m | critical |
| `WoodpeckerAgentDown` | nenhum agente pronto por 10 m | warning |
| `CIFailureRateHigh` | > 50 % de ≥ 5 pipelines falharam na última hora (requer §5) | warning |
| `ForgeCIPodsCrashLooping` | > 3 reinícios em 30 m em `forge`/`ci` | warning |
| `HubMetricsMissing` | nenhuma série `up{node_role="hub"}` por 10 m (Hub fora, Tailnet ou vmagent quebrados) | critical |
| `HubNodeExporterDown`, `HubContainerUnhealthy`, `HubContainerMetricsStale`, `HubContainerRestarting` | coleta fora por 5 m; healthcheck falhando por 10 m; timer do exporter parado por 5 m; ≥ 3 reinícios em 30 m | warning |
| `HubContainerDown` | um serviço compose de longa duração do Hub não está rodando por 5 m | critical |
| `BackupStale` | nenhum backup bem-sucedido há > 26 h (`backup="hub"`/`"k3s"`) | critical |
| `BackupFailed` | a última execução de um backup de host falhou | critical |
| `BackupNeverReported` | um backup de host nunca reportou sucesso em 26 h | critical |
| `BackupCronJobStale`, `BackupCronJobNeverSucceeded`, `BackupJobFailed` | CronJobs de backup do Forgejo/Woodpecker: > 26 h sem sucesso, nunca tiveram sucesso, Job falhou (auto-resolve assim que uma nova execução do CronJob conclui com sucesso e inibe `KubeJobFailed` duplicado) | critical |
| `RestoreDrillOverdue` | nenhum restore drill bem-sucedido há 40 dias | warning |
| mais os padrões do chart | por exemplo `KubePodCrashLooping`, `KubePersistentVolumeFillingUp`, `KubeNodeNotReady`, `TooManyLogs`, saúde dos componentes VM | conforme a regra |

`Watchdog` (sempre disparando) e `InfoInhibitor` são enviados a um receiver blackhole; aponte o `Watchdog` para um dead-man's-switch externo se quiser ser avisado quando todo o pipeline de alertas morrer.

### Investigar OOM no Hub

`NodeOOMKills` também conta eventos OOM do cgroup de containers; isso não prova que a RAM do host acabou. No Hub, consulte `sudo journalctl -k --since "30 minutes ago"` e relacione o ID em `oom_memcg` com `sudo docker ps -a --no-trunc`. Confira o limite de memória, as reinicializações e o `memory.stat` do cgroup desse container, além de `sudo docker stats --no-stream`. Buffers de sockets contam no limite do container mesmo com RSS pequeno. O Hub usa Docker; comandos de pods Kubernetes pertencem ao Spoke.

Os SDKs dos workers são provisionados fora da sandbox por `make hub-toolchains-sync`; o proxy do worker recusar downloads de SDK é esperado. Mantenha `/toolchains` somente leitura e verifique o SDK instalado e um restore NuGet em um worker real do broker. Cache gravável sozinho não comprova acesso ao registry. Registre essa evidência no defeito da Factory antes de concluí-lo; a recuperação deve revalidar os requisitos do cartão afetado.

## 3. Receiver do Telegram (bot dedicado)

1. No Telegram, crie um **novo** bot com o @BotFather (nunca reutilize o `TELEGRAM_BOT_TOKEN` do Hermes: o caminho de alertas precisa continuar funcionando quando o Hermes estiver comprometido ou fora do ar, e um token de alertas vazado não pode ler as conversas do Hermes). Adicione-o a um chat/grupo dedicado e obtenha o chat id numérico (negativo para grupos).
2. Copie `secrets/examples/spoke-alertmanager.example.yaml` para `secrets/spoke-alertmanager.sops.yaml`, preencha `bot_token` e `chat_id`, criptografe com SOPS (`sops --encrypt`) e execute `make secrets-apply TARGET=spoke`. O segredo guarda roteamento, `inhibit_rules` e as credenciais do Telegram (pois `chat_id` não pode ser lido de arquivo), enquanto a formatação das mensagens (`aitown.telegram.message`) fica em GitOps em `alertmanager.templateFiles` (`spoke/clusters/main/platform/victoria-metrics.yaml`: HTML em pt-BR com `<blockquote expandable>`, horários em `America/Fortaleza` BRT e link Tailnet para o Grafana).
3. Teste a rota de ponta a ponta com um alerta sintético; uma mensagem do Telegram deve chegar em até `group_wait` (30 s):

```bash
sudo k3s kubectl -n monitoring port-forward svc/vmalertmanager-vm 9093 &
curl -s -XPOST -H 'Content-Type: application/json' http://127.0.0.1:9093/api/v2/alerts \
  -d '[{"labels":{"alertname":"TelegramTest","severity":"warning","node_role":"spoke"},"annotations":{"title":"Teste da rota de alertas","component":"Monitoramento","summary":"Validação ponta a ponta do Alertmanager","impact":"Nenhum impacto real — alerta sintético.","action":"Confirmar o recebimento no Telegram.","command":"aitown status"}}]'
```

Até o secret existir, o pod do Alertmanager fica em `ContainerCreating`: aplique-o logo após o primeiro sync.

## 4. Envio de métricas do Hub e o ingest estreito

1. Gere um token (`openssl rand -hex 32`). Coloque-o **nos dois** `secrets/spoke-vmauth.sops.yaml` (a partir de `spoke-vmauth.example.yaml`, aplica em `monitoring/vmauth-ingest-config`) e `secrets/hub-monitoring.sops.yaml` (a partir de `hub-monitoring.example.yaml`, chave `remoteWrite_bearerToken`, gravado em `/opt/aitown/hub/monitoring/.env`). `make secrets-apply`.
2. Defina `hub_tailnet_ip` na convergência do Spoke (`-e hub_tailnet_ip=<endereço Tailnet do Hub>`, por ambiente, nunca versionado) e reexecute `make setup-spoke`: o nftables passa a aceitar `8428/tcp` somente desse endereço (cadeias input e forward, pois o ServiceLB do K3s publica a porta por DNAT). Sem isso a regra recai em "qualquer peer da Tailnet" e apenas a ACL do Headscale (`tag:hub → tag:spoke:8428`) limita quem pode conectar.
3. No Hub, `aitown setup --role hub` sobe `node-exporter` e `vmagent`. O `vmagent` envia com o label `node_role="hub"` para `http://<SPOKE_TAILNET_IP>:8428/api/v1/write`; sua fila em disco é um tmpfs limitado, então uma indisponibilidade do Spoke descarta amostras antigas em vez de encher o Hub.

Defesa em profundidade do ingest: ACL do Headscale → nftables (somente o endereço do Hub) → NetworkPolicy (`allow-vmauth-ingest`: somente origens da Tailnet/rede de pods, egress apenas para o vmsingle) → bearer token do vmauth com um único caminho permitido. O escritor não alcança os endpoints de consulta, import, admin ou delete, e o salto é criptografado por WireGuard pela Tailnet.

Rotação: gere um novo token, atualize os dois secrets, `make secrets-apply`, reinicie o `vmauth-ingest` (`kubectl -n monitoring rollout restart deployment/vmauth-ingest`) e o `vmagent` do Hub (`docker compose up -d --force-recreate vmagent`).

Verifique:

```bash
# Spoke: as séries do Hub chegam
sudo k3s kubectl -n monitoring port-forward svc/vmsingle-vm 8429 &
curl -s 'http://127.0.0.1:8429/api/v1/query?query=up{node_role="hub"}'
# Hub: arquivo de saúde dos containers e o agente
cat /var/lib/aitown/textfile/aitown_hub_containers.prom
docker logs aitown-hub-vmagent --tail 20
```

## 5. Consultas de Monitor e Entrega da Factory

O credential gateway do Hub expõe duas rotas GET fixas para o Hermes: `kube` lista recursos permitidos usando a ServiceAccount `hermes-observer`, e `victoriametrics` consulta `/api/v1/query` pelo gateway interno e pelo usuário separado `hub-reader` do vmauth. O token de escrita continua limitado ao ingest. O TLS K3s usa uma CA exclusiva da rota, com verificação de certificado habilitada. As credenciais permanecem fora do Hermes e das sandboxes.

Provisione e rotacione com `aitown configure secrets bootstrap-observer`; siga o [runbook de segredos](secrets.md). O Monitor distingue fontes indisponíveis/não configuradas de dados vazios e cobertura parcial. Uma fonte sem sinais não comprova cobertura completa. O observador cobre os seis namespaces fixos de plataforma; eventos Kubernetes em namespaces `product-*-staging` e `product-*-prod` permanecem fora do seu RBAC. Anomalias de pods nesses namespaces são coletadas por métricas.

## 6. Limites conhecidos e próximos passos

- A **taxa de falha de CI** precisa do endpoint de métricas do Woodpecker. Adicione `server.metrics.enabled: true` (porta `9001`) a `spoke/clusters/main/forge/woodpecker.yaml`; a coleta (`woodpecker-server`) e as NetworkPolicies já estão prontas e a regra fica silenciosa até as séries existirem. Confira o nome da métrica `woodpecker_pipeline_count` na sua versão do Woodpecker.
- O `monitoring-node` do Spoke e os novos apps de plataforma são aplicados pela Application raiz como manifestos simples. Se os projetos do Argo CD forem restringidos, o projeto `platform` precisa permitir `monitoring-node` e os namespaces `forge`/`ci` para os CronJobs de backup (veja [Cluster do Spoke](../spoke-cluster.md)).
- O Hub não tem coletor de hardware ou SMART, e os sandboxes gVisor dos workers não são monitorados individualmente.
