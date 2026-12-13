[English](../../en/runbooks/recovery.md) | [Português](recovery.md)

# Runbook: Backup, Resposta a Incidentes e Recuperação de Nós

Como o Hub armazena dados de runtime com estado (banco SQLite/estado do Headscale, memória SQLite Holographic do Lead em `hermes-home`, estado do Komodo e quadros da Factory) enquanto o Spoke armazena repositórios Git do Forgejo, pacotes, estado do Woodpecker CI e estado do K3s, a recuperação segue uma separação limpa entre **reconstrução declarativa** e **restauração de estado**.

## 1. Princípio de Reconstrução Declarativa

Cada digest de binário (`security/artifacts.lock.yaml`), digest de container (`security/images.lock.yaml`), regra de firewall, política K3s e manifesto GitOps é rastreado declarativamente em `riseon.aitown`. Você nunca corrige manualmente uma VPS quebrada no local — converja uma imagem limpa de SO ou reexecute o playbook idempotente e o sync do Argo CD.

## 2. Reconstruindo o Nó Hub (2 vCPU / 8 GB)

1. Provisione uma nova instância VPS (ou reinstale a imagem via Terraform/provedor).
2. Obtenha o novo fingerprint da host key SSH fora de banda e atualize a confiança local:

```bash
./bin/aitown configure host-key trust --host <hub-host> --fingerprint SHA256:<novo-hub-fp>
```

3. Execute `aitown provision init`, `make bootstrap-vps-tools` e a convergência do Hub:

```bash
make setup-hub-plan
make setup-hub
```

4. Reenvie os segredos pela workstation (`make secrets-apply`).
5. Restaure os volumes persistentes (Headscale, `hermes-home` com os quadros e a memória Holographic, Komodo, Caddy) a partir do repositório restic offsite: siga [Restaurando o Hub](#61-restaurando-o-hub) abaixo e então suba a stack (`docker compose up -d`; as imagens já foram baixadas e verificadas por `aitown setup --role hub`).
6. Confirme o reingresso do nó Spoke na Tailnet (`aitown smoke`) e que as métricas do Hub voltaram a chegar ao VictoriaMetrics (o alerta `HubMetricsMissing` se resolve).

## 3. Reconstruindo o Nó Spoke (4 vCPU / 16 GB)

1. Provisione uma nova VPS e fixe o novo fingerprint SSH via `aitown configure host-key trust`.
2. Reexecute a inicialização de host e a convergência do Spoke:

```bash
make setup-spoke-plan
make setup-spoke
```

3. Reenvie os segredos do cluster Spoke (`make secrets-apply`) e reconecte o nó Spoke à Tailnet do Hub usando uma pre-auth key do Headscale.
4. O Argo CD reconcilia automaticamente `spoke/clusters/main/` (Envoy Gateway, cert-manager, Forgejo, Woodpecker CI, VictoriaMetrics, Grafana, Renovate, monitoramento e backups). Aplique primeiro as credenciais de backup (`spoke-backup-forge`, `spoke-backup-ci`) para que a restauração abaixo consiga ler os repositórios.
5. Restaure o Forgejo, o Woodpecker e, somente se o próprio cluster foi perdido, o datastore do K3s a partir dos repositórios restic offsite: siga [Restaurando o Spoke](#62-restaurando-o-spoke) abaixo e então valide a conectividade dos webhooks do Woodpecker CI.

## 4. Tratando um Sandbox ou Evento de Agente Comprometido

- **Sandbox de Container no Hub (`docker-gvisor`)**: Cada worker executa exclusivamente sob `runsc` via `sandbox-broker` com capabilities removidas, rootfs somente leitura onde aplicável, quotas rígidas de CPU/memória/PIDs, rede interna isolada (`sandbox-egress-proxy`) e nenhum acesso ao `docker.sock`. Encerre o container ofensivo via `sandbox-broker`/Docker e inspecione os logs de auditoria do `sandbox-broker` e `sandbox-egress-proxy`.
- **Isolamento de CI / Workloads no Spoke**: Pods do Woodpecker CI (`ci`) e apps publicados (`products`) impõem Pod Security Admission `restricted` e NetworkPolicies `default-deny`, enquanto o `hermes-observer` possui apenas RBAC de leitura. Delete imediatamente qualquer Job/Pod suspeito e revise os logs de auditoria do K3s.
- **Comprometimento de Credenciais**: Siga [Rotação de Segredos](secrets.md#4-rotacionando-a-chave-destinataria-age) imediatamente antes de reabilitar a automação dos agentes.

## 5. Backups

O que é copiado, para onde e com que frequência. Tudo é criptografado no cliente pelo restic (a senha do repositório fica no SOPS **e** offline) e enviado a um bucket compatível com S3 sob seu controle; use um bucket dedicado com versionamento ou object lock para que um host comprometido não consiga destruir o histórico em silêncio.

| Dado | Origem | Mecanismo | Agenda | Retenção |
|---|---|---|---|---|
| SQLite do Headscale, estado do Komodo, `hermes-home` (quadros + bancos de memória Holographic), dados do Caddy | Volumes do Hub `aitown-hub_{headscale-data,komodo-db,hermes-home,caddy-data}` | `aitown-hub-backup.timer` (systemd, role Ansible `hub_ops`): cópia `sqlite3 .backup` de todo arquivo SQLite + verificação de integridade e, depois, o container restic com digest fixado (serviço compose `backup`, profile `backup`) | diário 03:15 UTC (+≤15 min) | 7 diários / 4 semanais / 6 mensais, `restic check` diário (+10 % dos dados lidos aos domingos) |
| Forgejo (SQLite, repositórios bare, registry OCI e pacotes: um único PVC) | `forge/gitea-shared-storage` | CronJob `forge/forgejo-backup`: backup online do SQLite em um init container e, depois, o restic lê o PVC somente leitura (arquivos do banco ativo excluídos) | diário 02:30 UTC | igual |
| Estado do servidor Woodpecker (SQLite) | `ci/data-woodpecker-server-0` | CronJob `ci/woodpecker-backup` (mesmo desenho) | diário 02:45 UTC | igual |
| Datastore do K3s (SQLite/kine) + chave de secrets-encryption, token, TLS | `/var/lib/rancher/k3s/server` | `aitown-spoke-backup.timer` (role Ansible `spoke_ops`): `sqlite3 .backup` + binário restic com checksum verificado | diário 02:15 UTC (+≤10 min) | igual |

Notas de projeto:

- **Consistência.** Arquivos SQLite nunca são copiados "crus": a API de backup online gera uma cópia transacionalmente consistente enquanto o serviço continua gravando, e a cópia precisa passar em `PRAGMA integrity_check`, senão a execução falha. Repositórios Git são lidos pelo restic como estão (objetos são imutáveis e refs são atualizadas atomicamente, então um snapshot feito durante um push, no pior caso, não contém aquele push). O `forgejo dump` foi evitado de propósito: grava um arquivo completo de repositórios e dados do registry toda noite (sem deduplicação, o dobro do volume no armazenamento efêmero do nó).
- **Não copiado (por projeto).** `hermes-workspaces` e `sandbox-toolchains` (reproduzíveis), arquivos `.env` (os segredos vivem no SOPS da workstation: `make secrets-apply`), métricas do Spoke (VictoriaMetrics) e estado do Grafana, imagens de container (o conteúdo do registry do Forgejo *está* no backup do PVC).
- **Komodo.** A varredura genérica de arquivos cobre o que o Komodo guardar em `komodo-db`. Se a sua versão do Komodo guarda estado em um MongoDB/Postgres externo, adicione um passo de dump nativo ao `aitown-hub-backup` antes de confiar nesta linha.
- **Monitoramento.** Cada job exporta `aitown_backup_last_success_timestamp_seconds` / `aitown_backup_last_run_success` (métricas textfile) ou o status do CronJob (kube-state-metrics). `BackupStale` (> 26 h sem sucesso), `BackupFailed`, `BackupNeverReported`, `BackupCronJobStale`, `BackupCronJobNeverSucceeded`, `BackupJobFailed` e `RestoreDrillOverdue` acionam o Alertmanager ([runbook de observabilidade](observability.md)).
- **Credenciais.** Hub: secret `hub-backup` (`/opt/aitown/hub/backup/.env`). Spoke: `spoke-backup-forge` (`forge/backup-restic`, também lido pelo timer de host do K3s via `k3s kubectl` e mantido em cache em `/etc/aitown/backup.env`) e `spoke-backup-ci` (`ci/backup-restic`). Exemplos em `secrets/examples/`.

Execução manual e inspeção:

```bash
# Hub
sudo systemctl start aitown-hub-backup.service && journalctl -u aitown-hub-backup -n 50 --no-pager
cd /opt/aitown/hub && docker compose --profile backup run --rm backup snapshots
# Host do Spoke (K3s)
sudo systemctl start aitown-spoke-backup.service && journalctl -u aitown-spoke-backup -n 50 --no-pager
# CronJobs do Spoke
sudo k3s kubectl -n forge create job --from=cronjob/forgejo-backup forgejo-backup-manual
sudo k3s kubectl -n ci create job --from=cronjob/woodpecker-backup woodpecker-backup-manual
```

### 5.1 Simulações de restauração (restore drills)

Um backup não testado não é um backup. `make backup-restore-drill` restaura o **último** snapshot em um diretório temporário (`/var/lib/aitown/restore-drill`, nunca sobre dados ativos), exige que todo arquivo SQLite restaurado passe em `PRAGMA integrity_check`, confere que o material essencial está presente e, em caso de sucesso, exporta `aitown_backup_drill_last_success_timestamp_seconds` (o alerta `RestoreDrillOverdue` dispara após 40 dias). Timers systemd o executam mensalmente; execute-o manualmente após qualquer mudança na configuração de backup e após toda restauração:

```bash
# no Hub:   (volumes do Hub: o Headscale deve estar presente; todo arquivo SQLite deve passar no integrity_check)
make backup-restore-drill ROLE=hub
# no Spoke: (K3s: state.db + encryption-config.json + token + tls; Forgejo e Woodpecker: apenas os snapshots de banco,
#            os repositórios não são trazidos para a área temporária; o snapshot mais recente deve ter < 26 h)
make backup-restore-drill ROLE=spoke
KEEP=1 make backup-restore-drill ROLE=hub   # mantém a árvore restaurada para inspeção (contém segredos: apague depois)
```

## 6. Restaurando a partir dos Backups

Pré-requisitos: a senha do restic e as credenciais S3 (SOPS na workstation ou sua cópia offline da senha) e um nó reconstruído com as roles Ansible aplicadas (para que o profile do compose, o restic e os diretórios de staging existam).

### 6.1 Restaurando o Hub

```bash
cd /opt/aitown/hub
sudo install -d -m 0700 /var/lib/aitown/restore-drill
# 1. inspecione e restaure no diretório temporário (o container grava em /restore)
docker compose --profile backup run --rm backup snapshots
docker compose --profile backup run --rm backup restore latest --tag hub --host aitown-hub --target /restore
# (ou um mais antigo: ... restore <id-do-snapshot> --target /restore)
# 2. verifique antes de tocar em qualquer coisa
sudo find /var/lib/aitown/restore-drill -type f \( -name '*.db' -o -name '*.sqlite' -o -name '*.sqlite3' \) \
  -exec sh -c 'for f; do printf "%s: " "$f"; sqlite3 "file:$f?mode=ro" "PRAGMA integrity_check;"; done' sh {} +    # toda linha deve terminar em "ok"
# 3. pare os escritores, copie cada volume de volta e suba novamente
docker compose stop headscale caddy komodo-core komodo-periphery hermes
for vol in headscale-data komodo-db hermes-home caddy-data; do
  mp="$(docker volume inspect "aitown-hub_${vol}" --format '{{.Mountpoint}}')"
  sudo cp -a "/var/lib/aitown/restore-drill/staging/volumes/${vol}/." "${mp}/"
done
docker compose up -d
sudo find /var/lib/aitown/restore-drill -mindepth 1 -delete     # a cópia temporária contém chaves do Headscale
```

Depois confirme `aitown smoke` e que o Spoke e a workstation reaparecem em `headscale nodes list`.

### 6.2 Restaurando o Spoke

**Forgejo e Woodpecker** (restaure no PVC com a carga de trabalho escalada a zero). A restauração roda como um Job avulso no namespace da própria carga, com o mesmo endurecimento do job de backup (Pod Security `restricted`, uid dono do volume, secret `backup-restic`). Ela restaura os arquivos de repositórios/registry direto no volume e depois substitui cada banco SQLite ativo pela sua cópia consistente `.backup`:

```bash
sudo k3s kubectl -n forge scale deployment/forgejo --replicas=0
sudo k3s kubectl -n forge apply -f - <<'EOF'
apiVersion: batch/v1
kind: Job
metadata:
  name: forgejo-restore
  namespace: forge
  labels:
    app.kubernetes.io/part-of: aitown-backup   # seleciona a NetworkPolicy de egress para o offsite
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

Para o **Woodpecker**, use o mesmo Job com `namespace: ci`, `--tag woodpecker`, `runAsUser/runAsGroup/fsGroup: 65532`, `claimName: data-woodpecker-server-0`, `/data` montado em `/var/lib/woodpecker` (restaure `--include /var/lib/woodpecker` e use `live="/var/lib/woodpecker/${f#./}"`), escalando `statefulset/woodpecker-server` a 0 e de volta a 1. O conteúdo do registry OCI do Forgejo está no mesmo PVC, portanto é restaurado junto com os repositórios.

**Datastore do K3s** (somente quando o estado do próprio cluster foi perdido; um nó reconstruído normalmente apenas ressincroniza a partir do Git e precisa só dos Secrets, que vêm do SOPS):

```bash
# o restic precisa de RESTIC_REPOSITORY (= RESTIC_REPOSITORY_K3S), RESTIC_PASSWORD e AWS_* no ambiente. O timer de backup os mantém
# em cache em /etc/aitown/backup.env (somente root) e eles estão no secret forge/backup-restic; exporte-os apenas neste shell.
sudo systemctl stop k3s
sudo -E restic restore latest --tag k3s --host aitown-spoke --target /var/lib/aitown/restore-drill
R=/var/lib/aitown/restore-drill/var/lib/aitown/backup-staging/k3s   # o snapshot registra o caminho de staging; confirme com: find /var/lib/aitown/restore-drill -name state.db
sudo sqlite3 "$R/server/db/state.db" 'PRAGMA integrity_check;'      # deve imprimir ok
sudo cp -a "$R/server/db/state.db" /var/lib/rancher/k3s/server/db/state.db
sudo rm -f /var/lib/rancher/k3s/server/db/state.db-wal /var/lib/rancher/k3s/server/db/state.db-shm
sudo cp -a "$R/server/cred" "$R/server/tls" "$R/server/token" /var/lib/rancher/k3s/server/   # chave de criptografia + CA + token
sudo systemctl start k3s
```

Sem `server/cred/encryption-config.json` os Secrets criptografados no datastore não podem ser descriptografados: por isso ele viaja no mesmo snapshot.

## 7. Portão de Verificação Pós-Recuperação

Uma recuperação só é considerada concluída quando todas as três verificações passarem:

```bash
make validate
./bin/aitown security audit --static --repo .
make smoke
make backup-restore-drill ROLE=hub     # no Hub, e ROLE=spoke no Spoke: prova que o próximo desastre é recuperável
```

## Documentação Relacionada

- [Upgrades e Rollback](upgrades.md)
- [Observabilidade e Alertas](observability.md)
- [Runbook de Bootstrap](bootstrap.md)
- [Runbook de Segredos](secrets.md)
- [Modelo de Segurança](../security-model.md)
