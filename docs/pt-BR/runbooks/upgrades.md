[English](../../en/runbooks/upgrades.md) | [Português](upgrades.md)

# Runbook: Upgrades e Rollback

Todo upgrade é uma mudança revisada em um lockfile ou em uma versão fixada no Git, seguida de uma convergência idempotente. Nada é atualizado implicitamente e nada é corrigido à mão em um host. Antes de qualquer upgrade, garanta que o último backup é recente e que o último restore drill passou ([runbook de recuperação](recovery.md#5-backups)); a role do K3s também tira o próprio snapshot.

| Componente | Fixado em | Aplicado por | Atualiza quando |
|---|---|---|---|
| K3s | `security/artifacts.lock.yaml` (`k3s`: versão, URL do instalador, sha256), `ansible/group_vars/all.yml` (`k3s_version`), `ansible/roles/k3s/defaults/main.yml` (`k3s_apparmor_profile_reviewed_version`) | `make setup-spoke` (role Ansible `k3s`) | o `k3s --version` instalado difere de `k3s_version` |
| Argo CD | `security/artifacts.lock.yaml` (`argocd`: versão, URL do manifesto em um commit, sha256) | `make setup-spoke` (role Ansible `k3s`) | a versão/checksum do lock difere da registrada no namespace `argocd` (`aitown.io/argocd-manifest-version`) |
| Plataforma via Helm (Envoy Gateway, cert-manager, VictoriaMetrics, Forgejo, Woodpecker, Renovate) | `targetRevision` em `spoke/clusters/main/**` | Argo CD (auto-sync) | a mudança é mesclada na branch acompanhada |
| Containers do Hub | digests em `hub/compose.yaml` / `hub/.env` (`AITOWN_*_DIGEST`), `security/images.lock.yaml` | `make setup-hub` (`aitown setup --role hub`) | os digests mudam; as assinaturas são verificadas antes do pull |
| Binários de host (Tailscale, restic, ...) | `security/artifacts.lock.yaml`, `ansible/group_vars/all.yml` | `make setup-hub` / `make setup-spoke` | o lock muda |
| Hermes Agent | `hub/images/hermes/Dockerfile` (`HERMES_AGENT_VERSION` + `HERMES_AGENT_COMMIT`), `hub/images/hermes/requirements.txt` (`make hermes-lock`) | rebuild da imagem do Hermes + `make setup-hub` | o Renovate propõe uma nova release `vX.Y.Z` (PR revisado) |
| Plugins Hermes | `factory/config/plugins.yaml` (`ref` por plugin, com uma linha `# renovate:`; `make plugins-pin` para plugins acompanhados por tag) | `aitown factory sync` | o Renovate propõe uma nova release do plugin ou um novo commit da branch de origem (PR revisado) |

## 1. Atualizando o K3s

1. Leia as notas de versão do K3s e do Kubernetes de todas as versões entre a instalada e a alvo. **Atualize uma versão minor do Kubernetes por vez**; a role recusa um downgrade e um minor pulado (sobrescreva um salto deliberado com `-e k3s_allow_minor_skip=true`).
2. Revise `ansible/roles/k3s/files/apparmor-cri-containerd` contra o novo perfil do containerd do K3s. Só então defina `k3s_apparmor_profile_reviewed_version` com a nova versão: a role verifica `k3s_version == k3s_apparmor_profile_reviewed_version`, então o perfil nunca fica defasado em silêncio.
3. Atualize os três lugares juntos: a entrada `k3s` de `security/artifacts.lock.yaml` (`version`, a tag da `url` e o `sha256` desse `install.sh`), `k3s_version` em `ansible/group_vars/all.yml` e a versão revisada acima. A role também verifica que `k3s_version` é igual à versão do lock, então uma atualização pela metade falha antes de tocar no nó.
4. Confirme que os backups estão recentes: `BackupStale` não está disparando e `sudo systemctl start aitown-spoke-backup.service` funciona.
5. Planeje e aplique:

```bash
make setup-spoke-plan          # revise o hash do plano
make setup-spoke APPROVE_PLAN=<hash>
```

O que a role faz quando as versões diferem: verifica o salto de versão, tira um snapshot pré-upgrade consistente do datastore SQLite (`/var/lib/aitown/k3s-pre-upgrade/state-<antiga>-<timestamp>.db`, com verificação de integridade; os três mais recentes são mantidos), reexecuta o instalador com checksum verificado usando `INSTALL_K3S_VERSION` (que substitui o binário e reinicia o serviço), espera o nó ficar `Ready` **e** reportar o novo `kubeletVersion` e então continua (namespaces PSA, Argo CD, ...). Reexecutar com as versões iguais não faz nada.

6. Verifique: `sudo k3s kubectl get nodes`, `argocd app list` (todos `Synced`/`Healthy`), nenhum alerta novo disparando, `make smoke` e, depois, um novo `make backup-restore-drill ROLE=spoke`.

### Rollback do K3s

O K3s não suporta downgrade in-place entre versões minor, e um minor mais novo pode ter migrado o esquema do datastore. Faça o rollback restaurando o snapshot pré-upgrade junto com o binário antigo:

```bash
sudo systemctl stop k3s
# 1. recoloque a cópia pré-upgrade do datastore (use o arquivo mais recente da versão ANTIGA)
ls -1t /var/lib/aitown/k3s-pre-upgrade/
sudo sqlite3 /var/lib/aitown/k3s-pre-upgrade/state-<antiga>-<timestamp>.db 'PRAGMA integrity_check;'   # deve imprimir ok
sudo cp -a /var/lib/aitown/k3s-pre-upgrade/state-<antiga>-<timestamp>.db /var/lib/rancher/k3s/server/db/state.db
sudo rm -f /var/lib/rancher/k3s/server/db/state.db-wal /var/lib/rancher/k3s/server/db/state.db-shm
# 2. reinstale a versão antiga com o instalador que já foi baixado e teve o checksum verificado
sudo INSTALL_K3S_VERSION=<versao-antiga> INSTALL_K3S_SKIP_START=true /var/tmp/k3s-install.sh server \
  --disable traefik --disable gateway-api-crd --write-kubeconfig-mode 0640 --secrets-encryption \
  --kube-apiserver-arg=admission-control-config-file=/etc/rancher/k3s/psa-config.yaml --node-name aitown-spoke
sudo systemctl start k3s
```

Em seguida reverta a mudança no Git (lock, `k3s_version`, versão revisada do AppArmor) para que o repositório volte a corresponder ao nó. Para uma regressão de **patch** (mesmo minor) você pode, em vez disso, reverter a mudança no Git e reexecutar `make setup-spoke`: a role instala o patch mais antigo. Se o próprio nó estiver quebrado, reconstrua-o e restaure o datastore a partir do backup offsite ([runbook de recuperação](recovery.md#62-restaurando-o-spoke)).

## 2. Atualizando o Argo CD

1. Escolha a release, leia as notas de upgrade (mudanças de CRD e RBAC) e então atualize a entrada `argocd` de `security/artifacts.lock.yaml`: `version`, a `url` (fixada no **commit** da release, nunca em uma branch) e o `sha256` desse `manifests/install.yaml`. Mantenha `security/images.lock.yaml` (`quay.io/argoproj/argocd`, `indirect`) em sincronia.
2. `make setup-spoke-plan` e `make setup-spoke APPROVE_PLAN=<hash>`. A role `k3s` baixa o manifesto com verificação de checksum, compara `<versão>/<prefixo do sha256>` com a anotação `aitown.io/argocd-manifest-version` do namespace `argocd` e, quando diferem, aplica o manifesto com server-side apply, reaplica a configuração `server.insecure`, registra a nova versão e espera o rollout de `argocd-server`, `argocd-repo-server`, `argocd-applicationset-controller` e do application controller. Use `-e argocd_force_apply=true` para reaplicar a mesma versão (por exemplo, após editar um recurso à mão).
3. Verifique: `argocd version`, `argocd app list` e que nada fique `OutOfSync` por mais de 15 minutos (`ArgoAppOutOfSync`).

Rollback: restaure a entrada anterior do lock e reexecute `make setup-spoke`; o server-side apply converge os manifestos de volta (leia antes as notas da release: mudanças de esquema de CRD podem ser sem volta; nesse caso restaure o snapshot do K3s acima).

## 3. Atualizando os containers do Hub

1. Mescle a mudança que atualiza as imagens; o CI (`hub-images.yml`) constrói, escaneia, assina e atesta as imagens próprias e imprime seus digests. Quando o workflow terminar, atualize os digests com `sudo aitown setup hub-images-sync --rev <SHA do commit mesclado>` no Hub, que os verifica e grava `/var/lib/aitown/hub-images.env` (ele vence o `hub/.env`; veja [stack do Hub](../hub-stack.md#digests-das-imagens-fora-do-sops-varlibaitownhub-imagesenv)). Editar os valores `AITOWN_*_DIGEST` em `hub/.env` continua funcionando quando esse arquivo não existe (e os placeholders de `hub/.env.example` somente se o conjunto de variáveis mudar); digests de terceiros mudam em `hub/compose.yaml` **e** em `security/images.lock.yaml`.
2. Confira que métricas e backups estão verdes e então execute `make setup-hub-plan` / `make setup-hub`. O `aitown setup --role hub` grava o GID do docker do host em `hub/.env`, executa `make hub-images-pull` (verificação da assinatura cosign e da proveniência SLSA das cinco imagens do projeto, depois o pull delas e o das imagens de terceiros pelo digest fixado em `hub/compose.yaml`, que não têm a assinatura verificada) e só então `docker compose up -d --no-build --pull never`. Uma falha de assinatura aborta antes de qualquer coisa ser substituída. O Compose monta `acl.hujson`, `Caddyfile`, as allowlists de egress, `routes.yaml` e `vmagent-scrape.yml` como arquivos únicos, e um container em execução não enxerga a substituição feita pelo `provision sync`: quando algum deles mudar, execute `docker compose -f hub/compose.yaml up -d --no-build --pull never --force-recreate <serviço>` para o serviço correspondente (`headscale`, `caddy`, `sandbox-egress-proxy`, `hermes-egress-proxy`, `credential-gateway`, `vmagent`).
3. Verifique: `docker compose ps`, nenhum alerta `HubContainer*`, `aitown smoke`.

Rollback: execute `aitown setup hub-images-sync --rev <SHA do commit anterior>` (ou, sem `hub-images.env`, defina os digests anteriores em `hub/.env`) e reexecute `make setup-hub`. Rollbacks de dados usam o backup do Hub ([runbook de recuperação](recovery.md#61-restaurando-o-hub)).

### 3.1 Migração única: Komodo v2, gateway de credenciais e Debian trixie

A release que introduz o gateway de credenciais ([ADR-0010](../adr/ADR-0010-credential-gateway-hermes-egress.md)) também leva o Komodo para a v2 e as imagens baseadas em Debian para o trixie. Faça tudo numa janela de manutenção, depois de um backup recente:

1. **Segredos.** Mova as chaves de API de LLM, o `TELEGRAM_BOT_TOKEN` e o `AITOWN_WOODPECKER_TOKEN` dos perfis do Hermes e do core para o `hub-credential-gateway` ([runbook de segredos](secrets.md#7-gateway-de-credenciais-do-hub-credenciais-de-llm-telegram-e-woodpecker)). No `hub-core`, remova o `KOMODO_PASSKEY` e adicione `KOMODO_INIT_ADMIN_PASSWORD`, `KOMODO_DATABASE_USERNAME` e `KOMODO_DATABASE_PASSWORD` (modelos: `secrets/examples/hub-core.example.yaml`, `komodo-auth.example.yaml`). Adicione `AITOWN_CREDENTIAL_GATEWAY_DIGEST` ao `hub/.env`. Depois rode `aitown configure secrets apply --target hub`.
2. **Implante:** `make setup-hub`. O `hermes-bootstrap` roda uma vez antes do Hermes; o Komodo Core inicializa o MongoDB, cria o `admin` a partir do `KOMODO_INIT_ADMIN_PASSWORD` e o servidor `hub-local`, e Core e Periphery trocam os pares de chaves que geram no volume `komodo-keys`.
3. **ResourceSync do Komodo (uma vez, na UI):** crie um ResourceSync do tipo *Files on Server* chamado `aitown` apontando para `/syncs/aitown`, para que o `hub/komodo/resources.toml` volte a ser reconciliado. O estado do Komodo v1 não é migrado; as definições de stack voltam desse arquivo.
4. **Verifique:** `docker compose ps` (tudo saudável; `hermes-bootstrap` terminou com `0`), `docker exec aitown-hermes env | grep -E '_API_KEY|_TOKEN'` mostra só placeholders, uma mensagem do Telegram chega ao Lead, `aitown factory verify` não reporta drift e `aitown smoke` passa.

## 4. Toolchains dos sandboxes do Hub

`hub/sandbox/mise.toml` acompanha as decisões de toolchain do repositório (`.mise.toml`: Go `1.27.5`, Python `3.14.x`, uv). O gerenciador mise do Renovate propõe novas versões; runtimes com política de suporte ficam na linha LTS (.NET 10, Temurin 25) e o Python fica abaixo do 3.15 porque o Hermes exige `<3.15`. Após uma mudança, reconstrua a imagem `aitown-sandbox-base` (CI), atualize o digest como acima e execute `make setup-hub`: ele roda `make hub-toolchains-sync` para renovar o volume `/toolchains` e refaz a sondagem de capacidades do executor sempre que o digest da base de sandbox ou o `mise.toml` mudam.

## 5. Hermes Agent e plugins Hermes

O Hub roda a última release do Hermes e os refs mais recentes dos plugins; o Renovate abre um PR revisado para cada novidade (nunca com automerge: ambos rodam dentro do container do Hermes, ao lado dos segredos dele).

1. **PR de release do Hermes** (`hub/images/hermes/Dockerfile`): leia as notas de release do upstream em busca de quebras (chaves de config, API de plugins, plataformas ou provedores movidos) e confira a factory contra elas. Rode `make hermes-lock` na branch do PR e faça commit do Dockerfile e de `hub/images/hermes/requirements.txt`: ele fixa o commit para o qual a nova tag aponta e refaz o lock das dependências (os testes da factory ficam vermelhos até isso). Reconstrua a imagem localmente e faça um smoke test do instalador da factory nela (`docker run ... install_profiles.py apply` contra um `HERMES_HOME` descartável) antes do merge: uma release pode mudar como o Hermes instala perfis e plugins. O CI reconstrói e assina a imagem; depois atualize o `AITOWN_HERMES_DIGEST` como na [seção 3](#3-atualizando-os-containers-do-hub).
2. **PR de plugin** (`factory/config/plugins.yaml`): revise o diff do plugin entre o ref antigo e o novo. Plugins acompanhados por branch (`git-refs`) chegam com o novo commit; para um plugin acompanhado por tag (`git-tags`) rode `make plugins-pin` na branch, que fixa o `ref` no commit para o qual a nova tag aponta e atualiza o marcador `# pinned:` (os testes da factory ficam vermelhos até isso).
3. **Aplique** após o merge: no Hub, `docker compose -f hub/compose.yaml up -d` roda de novo o `hermes-bootstrap` (o instalador da factory, na `edge-net`, sem segredos) antes de reiniciar o Hermes; ele reinstala cada plugin no ref fixado (`hermes plugins install <source> --ref <sha> --force`) e remove plugins que um perfil não lista mais. O container do Hermes em execução não consegue instalar nada (sem rota para GitHub ou PyPI, instalações sob demanda desligadas). Numa instalação de workstation, o `aitown factory sync` faz o mesmo. `aitown factory verify` não pode reportar drift.
4. **Extras novos:** se uma release mover para um extra opcional um provedor, plataforma ou ferramenta que a factory usa, adicione-o a `extras` em `hub/images/hermes/lock.sh` e rode `make hermes-lock` de novo; caso contrário ele falha em runtime, porque o Hermes não consegue instalá-lo.

Rollback: reverta o PR, reconstrua (ou volte ao `AITOWN_HERMES_DIGEST` anterior) e rode `aitown factory sync` de novo; o estado em `hermes-home` só é restaurado do backup do Hub se uma release o tiver migrado ([runbook de recuperação](recovery.md#61-restaurando-o-hub)).

## 6. Atualizações de dependências e freshness

Duas instâncias do Renovate, com escopos separados, propõem atualizações, e uma verificação de freshness pega o que nenhuma das duas propôs.

- **GitHub App Mend Renovate** gerencia o `riseon.aitown` com o `renovate.json`: agendamento diário, mais atualizações de segurança imediatas via `osvVulnerabilityAlerts` e `vulnerabilityAlerts`. Nenhum PAT do GitHub com escrita fica no Spoke, e o App tem `workflows: write` nativo para os pins de workflows.
- **CronJob do Renovate no Spoke** (`spoke/clusters/main/platform/renovate.yaml`) roda duas vezes ao dia (`0 3,15 * * *`) estritamente para os repositórios de produto no Forgejo, com `osvVulnerabilityAlerts` e um `onboardingConfig` que dá a cada repositório novo os mesmos padrões de segurança.
- **Verificação de freshness:** `make freshness` imprime cada pin ao lado da release mais nova do upstream. O workflow diário `.github/workflows/freshness.yml` roda `scripts/check-freshness.py --strict`, que falha com um pin atrasado ou uma isenção expirada. Defina `GH_TOKEN` para evitar o limite de requisições anônimas da API do GitHub.
- **Isenções:** `security/freshness-exemptions.yaml` lista as retenções deliberadas (nenhuma hoje: `exemptions: []`, as retenções da "Wave 2" foram removidas; veja a [seção 7](#7-upgrades-com-quebra-da-wave-2)). Cada entrada precisa de `pin`, `reason` e `expired_at`; depois dessa data ela deixa de isentar o pin, então atualize ou justifique de novo.

## 7. Upgrades com quebra da Wave 2

Esses upgrades não são seguros para aplicar às cegas. O Argo CD faz auto-sync da branch acompanhada, então **o merge é o rollout**: leia esta seção e faça a preparação antes do merge. O `security/freshness-exemptions.yaml` agora está vazio (`exemptions: []`).

### 7.1 Cutover do Kyverno 3.10.0 (v1.20.0)

O chart `3.10.0` executa um hook pre-upgrade `check-legacy-policies` que interrompe o upgrade enquanto existirem políticas legadas `kyverno.io`. O chart `3.9.2` já traz os CRDs `policies.kyverno.io`, então migre a política primeiro:

1. Garanta que o AppProject `platform-policies` já sincronizou (ele precisa permitir `ImageValidatingPolicy`).
2. Sincronize o `admission-policy` **primeiro**: ele cria a `ImageValidatingPolicy` e o Argo CD faz o prune da `ClusterPolicy` legada. Confira com `kubectl get imagevalidatingpolicy verify-product-images` (pronta) e `kubectl get clusterpolicy` (vazio).
3. Depois sincronize o `kyverno`. Se ele tiver rodado antes do passo 2 e o hook tiver falhado, sincronize de novo quando a `ClusterPolicy` tiver sumido.
4. Prove a admissão com `spoke/tests/admission-kind.sh` e com uma imagem assinada e outra não assinada em um namespace de produto.

### 7.2 Forgejo: upgrades majors sequenciais (SQLite)

As migrações de banco são de mão única. **Nunca salte de `10` direto para `15` com dados reais.** O target revision no Git já é `17.3.5`; portanto, em um Forgejo com dados, percorra os passos abaixo **antes** de fazer o merge: cada passo é um commit revisado próprio na branch acompanhada (a root app desfaz edições manuais). Uma instalação nova, sem dados, vai direto para `17.3.5`.

1. Faça um backup restic e uma cópia do PVC `gitea-shared-storage`, e confira que eles restauram ([runbook de recuperação](recovery.md#5-backups)).
2. Interrompa as escritas (pause o CI e os pushes) ou esvazie as filas: `kubectl -n forge exec deploy/forgejo -c forgejo -- forgejo manager flush-queues`.
3. Avance **uma versão major por vez**. Após cada passo, espere o Pod ficar pronto, leia o log de migração e rode `kubectl -n forge exec deploy/forgejo -c forgejo -- forgejo doctor check --all` antes de continuar.

| Passo | `targetRevision` do chart | Forgejo | Valor extra necessário neste passo |
|---|---|---|---|
| 1 | `12.5.4` + `image.tag: 11.0.16` | `11.0.16` | `redis-cluster.enabled: false` |
| 2 | `13.0.0` | `12.0.0` | `valkey-cluster.enabled: false` |
| 3 | `14.0.0` | `12.0.1` | — |
| 4 | `15.0.4` | `13.0.4` | — |
| 5 | `16.2.2` | `14.0.4` | — |
| 6 | `17.3.5` | `15.0.14` | — |

Os charts `12.x` e `13.x` implantam um cluster Redis/Valkey por padrão, por isso esses passos precisam do valor extra; o chart `17.3.5` não tem mais essas chaves. Rollback: restaure o backup do PVC ou do restic feito antes do passo que falhou junto com o `targetRevision` anterior; rebaixar apenas o chart não funciona.

### 7.3 VictoriaMetrics 0.102.0 (v1.159.0) e Grafana 13.4

O chart `victoria-metrics-k8s-stack 0.102.0` instala as regras padrão por meio de um `syncJob` e muda o layout dos valores de `defaultRules`; portanto, migre os overrides de `defaultRules` junto com a versão. Ele renderiza `grafana:13.4.0-distroless`, que não tem shell. Após o sync, confira que o Job `vm-sync-job` teve sucesso, que as regras desativadas para um K3s de nó único continuam ausentes, que os alertas são avaliados e que os dashboards do Grafana carregam.

### 7.4 K3s v1.37.4+k3s1

Siga a [seção 1](#1-atualizando-o-k3s). Essa release traz o containerd `v2.3.8`; o perfil AppArmor revisado acrescenta `deny network alg,` e `deny network vsock,`. Ela também embute o chart `gateway-api-crd` (canal standard); a role Ansible `k3s` passa `--disable gateway-api-crd` para que o Envoy Gateway mantenha a posse dos CRDs da Gateway API.

### 7.5 Assinatura offline com cosign v3.1.7

O cosign v3 usa por padrão o signing config e o novo formato de bundle. A assinatura offline, com chave, precisa de:

- `cosign sign` e `cosign attest`: `--use-signing-config=false --new-bundle-format=false --tlog-upload=false`
- `cosign verify` e `cosign verify-attestation`: `--insecure-ignore-tlog=true --new-bundle-format=false`
