[English](../../en/spoke-cluster.md) | [Português](spoke-cluster.md)

# Cluster do Spoke (K3s + Argo CD + Forgejo + Woodpecker CI)

O nó **Spoke** (`4 vCPU / 16 GB RAM / 200 GB`) executa um cluster **K3s** single-node endurecido dedicado ao ciclo on-premise de Git, CI/CD, GitOps, observabilidade e hospedagem segura de workloads.

## Arquitetura GitOps (`spoke/clusters/main/`)

O bootstrap instala o **Argo CD** no modelo App-of-Apps apontando para `spoke/clusters/main/` (aplicação raiz no AppProject dedicado `bootstrap`), reconciliando automaticamente plataforma, políticas e cargas de trabalho. Decisões e evidências: [ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md).

### Namespaces, Pod Security Admission e Rede

Todo namespace gerenciado impõe **NetworkPolicy padrão `default-deny`** (`sec-spoke-netpol-deny`) e rótulos rígidos de **Pod Security Admission (PSA)** (`sec-spoke-psa`):

| Namespace | Perfil PSA | Conteúdo Principal | Acesso Ingress |
|---|---|---|---|
| `argocd` | `baseline` | Controladores e UI do Argo CD | Somente `internal-gateway` |
| `gateway-system` | `baseline` | Controlador Envoy Gateway, proxies Envoy (`internal-gateway`, `public-gateway`), `cloudflared` | Sem ingress (é o ponto de entrada) |
| `cert-manager` | `baseline` | cert-manager (Cloudflare DNS-01) | Sem ingress |
| `kyverno` | `restricted` | Controlador de admissão que verifica imagens de produto assinadas ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md)) | Sem ingress |
| `forge` | `restricted` | Forgejo (Git + Registry OCI privado) | Somente `internal-gateway` |
| `monitoring` | `baseline` | VictoriaMetrics, vmalert, Alertmanager, ingest vmauth, Grafana | Somente `internal-gateway` |
| `monitoring-node` | `privileged` (exceção documentada, [abaixo](#exceção-psa-do-node-exporter)); `baseline` audit/warn | Somente o DaemonSet node-exporter | Sem ingress |
| `ci` | `restricted` | Servidor Woodpecker, agentes e Pods de step comuns (`pool: steps`) | Somente `internal-gateway` |
| `ci-build` | `baseline` enforce (exceção documentada, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)); `restricted` audit/warn | Pods de build de imagem com Buildah rootless (`pool: build`) | Sem ingress |
| `renovate` | `restricted` | Automação de atualização de dependências | Sem ingress |
| `products` | `restricted` | Namespace compartilhado de produtos (admissão de imagens aplicada) | Opt-in explícito em `public-gateway` |
| `product-<app>` | `restricted` | Um namespace por produto integrado (`products/<app>/onboarding/`); carrega `aitown.io/image-admission: enforced` | Opt-in explícito em `public-gateway` |

Todo namespace gerenciado — **inclusive os de plano de controle `argocd`, `gateway-system`, `cert-manager` e `kyverno`** — tem `default-deny-all` (não existe mais isenção; `spoke/policies/network-policies.yaml`).

### Plano de controle GitOps com privilégio mínimo ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md))

A aplicação raiz (`aitown-spoke-root`) roda no AppProject `bootstrap`, que só pode criar `Application`, `ApplicationSet` e `AppProject` em `argocd`. O restante pertence a projetos mais estreitos:

| Application (projeto) | Origem | Responsável por |
|---|---|---|
| `platform-policies` (`platform-policies`, wave `-10`) | `spoke/policies/*.yaml` | Namespaces/PSA, `NetworkPolicy`s default-deny e de liberação, RBAC, quotas, `MutatingAdmissionPolicy`s de hardening de CI. `selfHeal` + `prune`, **sem finalizer** |
| `cert-manager` (`-2`), `envoy-gateway` (`-1`), `kyverno` (`-1`), `victoria-metrics`, `renovate` (`platform`) | Charts Helm | Tipos de escopo de cluster limitados ao que os charts fixados realmente criam |
| `admission-policy` (`platform-policies`, wave `0`) | `spoke/admission/` | `ImageValidatingPolicy` do Kyverno que verifica as imagens de produto |
| `platform-config` (`platform-config`, wave `1`) | `spoke/clusters/main/platform/{cert-manager-config,cloudflare-tunnel,coredns-custom,envoy-routes}/` | Issuers, Gateways, HTTPRoutes, Deployment do túnel, override do CoreDNS |
| `platform-gateway-policy` (`platform-policies`, wave `1`) | `spoke/policies/gateway-policy.yaml` | `GatewayClass`/políticas de TLS, rate limit e cabeçalhos do Envoy (precisam das CRDs do Envoy, por isso a wave posterior) |
| projeto `forge` | Charts do Forgejo e do Woodpecker | Nenhum tipo de escopo de cluster |
| projetos `product-onboarding` / `products` | ApplicationSets | Conforme [Onboarding de produtos](#onboarding-de-produtos-spokeclustersmainproducts) |

- O AppProject `default` está **trancado** (sem repositórios de origem, sem destinos, sem recursos). Cada projeto lista seus `sourceRepos` exatos: o repositório GitOps e, por projeto, os repositórios Helm/OCI que consome. Incluir uma nova fonte de chart é uma mudança revisada em `projects/projects.yaml`; a auditoria estática também falha quando a origem de uma Application não consta na lista do seu projeto.
- **Primeiro boot e transferência de responsabilidade.** `aitown setup --role spoke` (e a role Ansible `k3s` para `namespaces.yaml`) aplica `spoke/policies/*.yaml` uma única vez, de forma imperativa, para que namespaces, rótulos PSA e default-deny existam antes de o Argo CD sincronizar qualquer coisa; `gateway-policy.yaml` fica fora dessa semente porque precisa de CRDs que o Argo CD instala depois. Em seguida aplica `root-application.yaml` (projeto `bootstrap` e aplicação raiz). A partir do primeiro sync, a Application `platform-policies` adota os mesmos objetos e os auto-corrige: apagar ou editar uma NetworkPolicy, quota ou rótulo de namespace faz o Argo CD restaurá-los. Não rode a semente de novo para "consertar" o cluster; corrija o Git.
- **Proteção contra prune.** Todo `Namespace` da plataforma (e de onboarding de produto) carrega `argocd.argoproj.io/sync-options: Prune=false,Delete=false` e a Application de políticas não tem `resources-finalizer`; remover um manifesto ou apagar a Application nunca apaga um namespace nem os PVCs dentro dele. Use a mesma anotação nos `PersistentVolumeClaim`s dos produtos (veja `products/_template/workload/app.yaml`).
- **Verificação de assinatura de commits (opt-in).** Adicione `signatureKeys: [{keyID: <id da chave GPG>}]` a cada projeto em `projects/projects.yaml` e importe as chaves públicas dos mantenedores (`argocd gpg add --from <chave.asc>` ou o ConfigMap `argocd-gpg-keys-cm`); o Argo CD passa a recusar revisões cujo commit não esteja assinado por uma delas. Fica **desligada por padrão de propósito**: commits mesclados pela interface web do GitHub são assinados pela chave do GitHub, não pela do mantenedor, e um espelho para o Forgejo reescreve commits; habilitar sem cuidado interromperia toda a reconciliação. Ative quando mesclar localmente com commits assinados (ou importar a chave web-flow do GitHub) e o espelho preservar assinaturas. Valide com um commit propositalmente não assinado em um branch de teste antes de confiar nela.
- Um overlay privado (`aitown gitops render --repo-url ...`) reescreve a URL do repositório de forma consistente na aplicação raiz, nos AppProjects e nas Applications com origem Git. O Argo CD lê esse repositório privado com o perfil `spoke-argocd-repo` (`secrets/examples/spoke-argocd-repo.example.yaml`): um Secret de repositório em `argocd` com o rótulo `argocd.argoproj.io/secret-type: repository` e um token HTTPS somente leitura, porque o egress do repo-server só libera hosts Git na porta `443`.

### NetworkPolicies do plano de controle

Cada namespace de plano de controle tem `default-deny-all` mais liberações estreitas (em `spoke/policies/network-policies.yaml`; as portas são portas de container):

| Namespace | Liberado |
|---|---|
| `argocd` | DNS; tráfego interno (redis `6379`, repo-server `8081`, dex, server `8080`); controladores/server → kube-apiserver `6443`; **somente o repo-server** → HTTPS público `443` (faixas privadas, Tailnet e link-local excluídas) e o gateway interno do Envoy `10443` (espelho do GitOps hospedado no Forgejo); `argocd-server` ← gateway interno do Envoy `8080`. O manifesto de instalação do Argo CD traz políticas só de ingress que continuam valendo (aditivas; a do server aceita qualquer origem — aplicar patch no manifesto para estreitá-la é um follow-up). |
| `gateway-system` | DNS; controlador Envoy Gateway → kube-apiserver, ← proxies em xDS `18000-18002`, ← webhook do kube-apiserver `9443`; Job certgen → kube-apiserver; proxies do `internal-gateway` ← qualquer origem em `10443`, → somente namespaces com `aitown.io/internal-ingress: allowed`; proxies do `public-gateway` ← somente `cloudflared`, → somente namespaces com `aitown.io/public-ingress: allowed`; `cloudflared` mantém `constrain-cloudflared` |
| `cert-manager` | DNS; todos os componentes → kube-apiserver `6443`; **somente o controller** → `443` público (API Cloudflare, ACME) e `53` público (auto-verificação DNS-01); webhook ← kube-apiserver `10250` |
| `kyverno` | DNS; → kube-apiserver `6443`; → gateway interno do Envoy `10443` (registry, para ler assinaturas); webhook `9443` ← kube-apiserver |

O kube-apiserver é liberado por porta (`6443`) porque o ClusterIP `kubernetes` sofre DNAT para o endereço do nó (que não está no Git) antes da avaliação da política. O `spoke/tests/netpol-kind.sh` prova no kind que o Argo CD ainda renderiza e sincroniza, o cert-manager ainda instala e emite, o Envoy ainda roteia, e que remover uma regra de liberação quebra o fluxo correspondente.

### Admissão de imagens nos namespaces de produto ([ADR-0008](adr/ADR-0008-gitops-least-privilege-and-image-admission.md))

O Kyverno (somente o controlador de admissão) aplica a `ImageValidatingPolicy` `verify-product-images` (`policies.kyverno.io/v1`, `spoke/admission/image-policy.yaml`) em `product-*` e `products`: toda imagem de container, init container e container efêmero deve (1) vir de `registry.internal.<dominio>/`, (2) estar fixada por digest (`@sha256:<64 hex>`; tags são rejeitadas, não resolvidas) e (3) ter uma assinatura cosign que valide com a chave pública do Secret `kyverno/cosign-public-key` (chave de dados `cosign.pub`). As assinaturas ficam ao lado da imagem no registry do Forgejo (`sha256-<digest>.sig`); a verificação não precisa de Rekor, Fulcio nem do TUF do Sigstore.

- **Fail closed.** `failurePolicy: Fail`: enquanto o Kyverno estiver indisponível, novos Pods em namespaces de produto são rejeitados (Pods em execução continuam). Isso vale para crash, eviction ou partição; **escalar o Kyverno para zero não é uma indisponibilidade**: no shutdown gracioso o Kyverno apaga suas próprias webhook configurations e a admissão falha aberta até ele voltar, então não use isso como manutenção. Os webhooks são limitados pelo rótulo de namespace da plataforma `aitown.io/image-admission: enforced` (definido em `onboarding/namespace.yaml` e em `products`), então uma queda do Kyverno não bloqueia namespaces de sistema ou da plataforma; a política também casa `product-*`/`products` pelo nome e a auditoria exige o rótulo em todo namespace de produto.
- **Importar a chave pública.** Rode `cosign generate-key-pair` na workstation; coloque a chave privada e a senha nos segredos de organização do Woodpecker `cosign_private_key` / `cosign_password`; copie `secrets/examples/cosign-public-key.example.yaml`, cole o `cosign.pub`, criptografe com SOPS e use `aitown configure secrets apply`. Nome, chave de dados e namespace são fixados pela convenção de assinatura. Rotacionar significa substituir ambos e reexecutar os pipelines de entrega; imagens assinadas com a chave antiga deixam de ser admitidas para novos Pods.
- **Registry privado.** O Kyverno lê assinaturas anonimamente, a menos que o registry exija credenciais; se os pacotes de `registry.internal.<dominio>` forem privados, forneça um pull secret ao Kyverno (valor `imagePullSecrets` do chart) e referencie-o na política (`spec.credentials.secrets`).
- **Depuração.** Um Pod/Deployment rejeitado devolve a mensagem da validação que falhou no erro da API. `kubectl -n kyverno logs deploy/kyverno-admission-controller` mostra as consultas de assinatura; `kubectl get imagevalidatingpolicy verify-product-images` deve estar `Ready`. Prove o comportamento com `spoke/tests/admission-kind.sh`.

### Exceção PSA do node-exporter

As métricas de host (disco, memória, carga) exigem que o node-exporter leia o sistema de arquivos raiz do host, `/proc`, `/sys` e o diretório textfile por volumes `hostPath`. O `hostPath` é proibido pelo Pod Security `baseline` e `restricted`, então o `monitoring` não pode hospedá-lo e o node-exporter do próprio chart permanece desativado. A exceção fica confinada ao namespace dedicado `monitoring-node` (declarado em `spoke/policies/network-policies-monitoring.yaml` para que o `aitown setup` o crie antes do Argo CD; `spoke/clusters/main/platform/monitoring/node-exporter/node-exporter.yaml` contém a carga):

- ele só pode conter o DaemonSet `node-exporter`: o `aitown security audit --static` (`sec-spoke-psa`) falha diante de qualquer outro tipo de workload, de qualquer Application do Argo CD que aponte para o namespace, da ausência do label `aitown.io/privileged-exception: node-exporter` ou dos labels `baseline` de audit/warn, e nenhum outro namespace pode impor `privileged`;
- o DaemonSet roda como `65534`, com `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]`, rootfs somente leitura, sem `privileged`, sem `hostNetwork`/`hostPID`/`hostIPC`, e todo `hostPath` montado `readOnly` (a auditoria verifica cada ponto e rejeita sockets de runtime de containers);
- `default-deny-all` mais uma regra de ingress: somente o `vmagent` em `monitoring` alcança `:9100`; o pod não tem egress.

## Alertas, métricas de host e backups

As operações de dia 2 ficam em `spoke/clusters/main/platform/monitoring/` e `.../backup/` (aplicadas pela Application raiz) e em `spoke/policies/network-policies-monitoring.yaml` (NetworkPolicies aditivas):

| Caminho | Finalidade |
|---|---|
| `platform/victoria-metrics.yaml` | vmalert, Alertmanager (`configSecret`), regras padrão selecionadas, limites de recursos |
| `monitoring/rules/aitown-alerts.yaml` | regras de alerta do AI Town |
| `monitoring/node-exporter/`, `monitoring/scrapes/` | métricas de host, coletas de Argo CD / cert-manager / Woodpecker |
| `monitoring/ingest/vmauth-ingest.yaml` | ingest autenticado, somente escrita, pela Tailnet para o vmagent do Hub |
| `backup/forgejo-backup.yaml`, `backup/woodpecker-backup.yaml` | CronJobs diários (`forge`, `ci`): backup online do SQLite + restic, Pod Security `restricted` |

Os CronJobs de backup rodam **dentro do `restricted`** (não-root com o uid dono do volume, sem escalonamento de privilégio, todas as capabilities removidas, seccomp `RuntimeDefault`, rootfs somente leitura, sem hostPath); seu único egress é DNS e HTTPS público para o repositório offsite (faixas privadas, da Tailnet e link-local excluídas). O datastore do K3s é copiado a partir do host (não é um objeto Kubernetes) pela role Ansible `spoke_ops`. Detalhes: [observabilidade](runbooks/observability.md), [recuperação](runbooks/recovery.md#5-backups).

## Forgejo & Woodpecker CI On-Premise

- **Forgejo**: Forja Git privada + Registry OCI containerizado na Tailnet, eliminando a necessidade de expor código-fonte proprietário ou fluxos internos antes da publicação.
- **Woodpecker CI (Backend Kubernetes + GitSecOps + Buildah Rootless)**:
  - Opera nativamente criando Pods no namespace `ci` sob perfil PSA `restricted` (`sec-spoke-woodpecker-k8s`), executando portões GitSecOps (`gitleaks`, `trivy` FS/imagem/SBOM CycloneDX) e Buildah rootless (`--digestfile`).
  - **Zero Docker-in-Docker (DinD)**: Imagens de container são construídas sem privilégios elevados e enviadas ao registry interno do Forgejo somente após passar nos scans.

### Pools de CI, webhooks e caminho do registry

- **Dois pools de agente:** `woodpecker-agent` (`pool=steps`, Pods de step em `ci`, PSA `restricted`) e `woodpecker-build-agent` (`pool=build`, Pods de step em `ci-build`). O workflow escolhe o pool com `labels: {pool: steps|build}`; os templates em `templates/pipelines/woodpecker/` já fazem isso.
- **Hardening por admissão:** os Pods de step do Woodpecker v3.21.0 não trazem um security context de container completo por conta própria, então `spoke/policies/ci-pod-hardening.yaml` (`MutatingAdmissionPolicy`, executa antes do PSA) adiciona os campos de responsabilidade da plataforma: Pods de `ci` ficam não-root, sem escalonamento de privilégio, `drop: ALL`, seccomp `RuntimeDefault`; Pods de `ci-build` recebem um conjunto mínimo de capabilities e o perfil seccomp `Localhost` local ao nó `aitown-buildah.json` (instalado pela role Ansible `k3s`). Ambas as políticas também casam com o init container de permissão do workspace que o Woodpecker adiciona desde a v3.14.0 e fixam o security context dele. `spoke/policies/ci-build-rbac.yaml` concede ao agente apenas o necessário em `ci-build`.
- **Webhooks:** o Forgejo alcança o Woodpecker em `http://woodpecker-server.ci.svc.cluster.local` (`WOODPECKER_EXPERT_WEBHOOK_HOST`); `webhook.ALLOWED_HOST_LIST` do Forgejo permite exatamente esse host e as NetworkPolicies abrem apenas `forge → servidor ci:8000`. O login OAuth usa `WOODPECKER_EXPERT_FORGE_OAUTH_HOST` (URL pública do forge); o Woodpecker 3.x também troca o code OAuth nesse host público, então `allow-ci-server` abre egress para os Pods proxy do Envoy `internal-gateway` na `10443`.
- **Registry e clone:** os Pods resolvem `forge.internal.<dominio>` e `registry.internal.<dominio>` para o Service do Envoy `internal-gateway` via `coredns-custom` (`platform/coredns-custom/`), com verificação TLS completa; os nós fazem pull por digest pelo nome da Tailnet. Detalhes e alternativas rejeitadas: [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md).

### Onboarding de produtos (`spoke/clusters/main/products/`)

`applicationsets.yaml` gera duas Applications do Argo CD por diretório `products/<app>/` (o diretório `_template/` é excluído):

| Diretório | AppProject | Responsável | Conteúdo |
|---|---|---|---|
| `onboarding/` | `product-onboarding` (privilégio mínimo: `Namespace` + tipos de guarda-corpo em `product-*`) | Plataforma | Namespace `product-<app>` com labels de PSA/ingress/`image-admission`, `NetworkPolicy`s default-deny + ingress do gateway, `ResourceQuota`, `LimitRange` |
| `workload/` | `products` (sem tipos de escopo de cluster; sem `NetworkPolicy`/`ResourceQuota`/`LimitRange`) | Produto | Deployment, Service, HTTPRoute, … referenciando `registry.internal.<dominio>/<org>/<app>@sha256:<digest>` |

## Permissões do Hub no Spoke (`hermes-observer`)

O Hermes (no Hub) nunca recebe credenciais `cluster-admin` irrestritas nem permissão de criar ou executar Pods no Spoke. O Spoke provisiona a conta de serviço e RBAC **`hermes-observer`** no namespace `monitoring`, concedendo acesso estritamente somente leitura (`get`/`list`/`watch`) a pods, deployments, eventos e logs necessários para diagnóstico e verificação pela fábrica.

## Ações Fixas do Housekeeper (`housekeeper-ops`)

`spoke/policies/rbac-housekeeper-ops.yaml` define um segundo ServiceAccount, `monitoring/housekeeper-ops`, usado apenas pelo script `aitown-hk-ops` (propriedade do root) no Hub. Ele tem `Role`s por namespace (sem `ClusterRole` nem `ClusterRoleBinding`), auditadas por `sec-hub-housekeeper-isolation`:

| Namespace | Permissões |
|---|---|
| `forge`, `ci`, `products` | `pods` get/list/delete; `deployments`/`statefulsets` get/list/patch |
| `ci-build` | `pods` get/list/delete |
| `renovate` | `pods` get/list/delete; `cronjobs` get/list; `jobs` get/list/create |
| `monitoring` | `deployments`/`statefulsets` get/list/patch |
| `argocd` | `applications.argoproj.io` get/list/patch |

Ele não tem acesso direto a Secrets, ConfigMaps, RBAC, nós nem a exec/attach/port-forward/logs de pods. **Risco residual:** o RBAC não restringe quais campos um `patch` ou `create` altera; portanto, quem tiver o token bruto poderia editar um template de pod ou criar um Job que monte um Secret daquele namespace, ou redirecionar uma Application do Argo CD dentro do seu AppProject. A barreira contra isso é o token exclusivo do root (`0600 root:root` no Hub) e os corpos de requisição fixos do script. Provisione com `aitown configure secrets bootstrap-housekeeper-ops` ([runbook de segredos](runbooks/secrets.md)).

## Acesso aos Painéis Internos

Via Tailnet (`internal-gateway` + Caddy/Envoy) ou via `aitown tunnel`:

- **Argo CD**: `:8080`
- **Forgejo**: `:3000`
- **Woodpecker CI**: `:8000`
- **Grafana**: `:3001`

## Próximos Passos

- [Exposição Segura de Produtos](exposing-products.md)
- [Software Factory Absorvida](software-factory.md)
- [ADR-0003: Forgejo & Woodpecker CI On-Premise](adr/ADR-0003-on-prem-forgejo-woodpecker.md)
