[English](../../en/adr/ADR-0007-ci-pod-security-and-registry-path.md) | [Português](ADR-0007-ci-pod-security-and-registry-path.md)

# ADR-0007: Segurança de Pods de CI, Pool de Build & Caminho de Entrega Dentro do Cluster

- **Status:** Aceito
- **Escopo:** CI do Spoke (`ci`, `ci-build`), webhooks Forgejo → Woodpecker, caminho do registry OCI, onboarding de produtos

## Contexto

Uma revisão do ciclo de entrega do Spoke (Forgejo → Woodpecker → Buildah → registry do Forgejo → Argo CD) concluiu que ele não funcionava de ponta a ponta. Cada ponto abaixo foi reproduzido em um cluster kind descartável com a mesma versão menor do Kubernetes do K3s (`v1.36`), com os charts Helm reais e os manifestos deste repositório:

1. **Webhooks bloqueados em três pontos:** as NetworkPolicies de egress de `forge` e ingress de `ci` não tinham regra `forge → ci`, o padrão `webhook.ALLOWED_HOST_LIST = external` do Forgejo rejeita hosts do cluster e `WOODPECKER_HOST` é um nome da Tailnet que o CoreDNS não resolve.
2. **Pods de step do Woodpecker 3.5.2 nunca atendem ao Pod Security `restricted`.** O backend Kubernetes não define `securityContext` em nível de container para steps não privilegiados (sem `allowPrivilegeEscalation: false`, sem `capabilities.drop: [ALL]`); `WOODPECKER_BACKEND_K8S_SECCTX_NONROOT` e o `backend_options.kubernetes.securityContext` por step (`runAsUser`, `runAsGroup`, `fsGroup`, `runAsNonRoot`, `seccompProfile`) só alcançam o security context do *Pod*. O backend não possui opção `hostUsers`.
3. **O Buildah não executa sob o seccomp `RuntimeDefault`.** Mesmo como uid 0 sem `CAP_SYS_ADMIN` ele se considera rootless e chama `unshare(CLONE_NEWUSER)`, bloqueado pelo perfil padrão do runtime (`Error during unshare(CLONE_NEWUSER): Operation not permitted`). `seccompProfile: Unconfined` funciona, mas é proibido pelo `baseline`.
4. **Os Pods não alcançavam o Forgejo pelos nomes anunciados.** O Forgejo anuncia `https://forge.internal.<dominio>/…` como URL de clone e como realm do token OCI (`Bearer realm="https://forge.internal.<dominio>/v2/token"`, derivado de `ROOT_URL`; `PUBLIC_URL_DETECTION=auto` não tem efeito no Forgejo 10). São nomes de Split-DNS da Tailnet: não resolvem dentro do cluster e `100.64.0.0/10` é excluído do egress de CI.
5. **O onboarding de produtos não sincronizava:** `products/_template/app.yaml` misturava `Namespace` e `NetworkPolicy`s (ambos proibidos pelo AppProject `products`) com a carga de trabalho, `products/` não estava no `include` do app raiz e a imagem era uma tag em um registry sem relação.
6. Vários defeitos menores apareceram ao executar a stack e foram corrigidos aqui (veja Consequências).

## Decisão

### 1. Dois pools de CI, um único servidor Woodpecker

| | Pool `steps` | Pool `build` |
|---|---|---|
| Agente | `woodpecker-agent` (release do chart `woodpecker`, junto com o servidor) | `woodpecker-build-agent` (release `woodpecker-build`, `server.enabled: false`) |
| Pod do agente executa em | `ci` | `ci` (restricted) |
| Pods de step executam em | `ci` — PSA **restricted** | `ci-build` — PSA **baseline** enforce, `restricted` audit/warn |
| Seletor no workflow | `labels: {pool: steps}` (label do agente `pool=steps`) | `labels: {pool: build}` (label do agente `pool=build`) |
| Label para NetworkPolicy | `aitown.io/ci-role: step` (`WOODPECKER_BACKEND_K8S_POD_LABELS` do agente) | `aitown.io/ci-role: build` |

Um workflow só executa em um agente que possua todos os labels declarados pelo workflow; assim um workflow `pool: build` nunca cai em `ci` e um `pool: steps` nunca cai em `ci-build`. Servidor, ambos os agentes e os Pods de step ficam separados por namespace; Pods de step e de build não têm rota até o servidor Woodpecker.

### 2. Hardening de Pods de responsabilidade da plataforma com MutatingAdmissionPolicy

`spoke/policies/ci-pod-hardening.yaml` define dois pares `MutatingAdmissionPolicy` + binding (GA no Kubernetes 1.36; executam *antes* do Pod Security Admission, que valida o Pod já mutado). Selecionam apenas Pods com o label `woodpecker-ci.org/step` (definido pelo agente em todo Pod de step):

- **`ci` (`aitown.io/ci-pool: steps`)**: adiciona `allowPrivilegeEscalation: false`, `privileged: false`, `capabilities.drop: [ALL]`, `automountServiceAccountToken: false`, `seccompProfile: RuntimeDefault`, `runAsNonRoot: true` e assume `10001` como padrão de `runAsUser/runAsGroup/fsGroup`, além de `HOME` e `PLUGIN_HOME` em `/tmp` (diretório do netrc do plugin de clone) quando o step não os definiu. Um step que peça `privileged: true` é neutralizado (`CapEff: 0` na prova) em vez de contornar a política. Os templates de pipeline continuam declarando explicitamente os mesmos `backend_options` não-root.
- **`ci-build` (`aitown.io/ci-pool: build`)**: fixa `privileged: false`, `allowPrivilegeEscalation: false`, `capabilities.drop: [ALL]` mais a lista mínima de capabilities que o isolamento chroot do Buildah precisa e que o `baseline` permite (`CHOWN DAC_OVERRIDE FOWNER FSETID KILL SETFCAP SETGID SETPCAP SETUID SYS_CHROOT`), uid/gid `0` dentro do container (sem `hostPath`, sem namespaces do host, sem `SYS_ADMIN`) e o **perfil seccomp `Localhost` local ao nó `aitown-buildah.json`**.

O perfil seccomp (`spoke/policies/seccomp/aitown-buildah.json`) é o perfil padrão do Moby mais uma permissão incondicional para `unshare`, `setns`, `clone/clone3`, `mount*`, `umount*`, `pivot_root`, `fsopen/fsconfig/fsmount/fspick`, `open_tree`, `move_mount`, `sethostname`, `setdomainname`. Perfis `Localhost` são aceitos pelo `baseline`; `Unconfined` não. A role Ansible `k3s` o instala em `/var/lib/kubelet/seccomp/`.

`ci-build` é, portanto, o **único namespace autorizado a impor `baseline`** entre os que, de outra forma, precisam ser `restricted` (`internal/security/spoke.go`, `psaBaselineExceptions`): a auditoria estática exige que `audit` e `warn` permaneçam `restricted`, o label do pool, o binding e uma política que fixe `allowPrivilegeEscalation: false`, `privileged: false`, `drop: ["ALL"]` e seccomp do tipo `Localhost`. Todos os demais namespaces do conjunto obrigatório (`ci`, `renovate`, `products`, `product-*`) continuam obrigados a impor `restricted`, coberto por testes de mutação.

User namespaces (`hostUsers: false`) seriam o isolamento preferível, mas o Woodpecker 3.5.2 não consegue defini-los e Pods com `hostUsers: false` não iniciaram dentro do kind (`error mounting "sysfs"`), então não foram adotados. É o próximo passo recomendado: adicionar `hostUsers: false` à política de `ci-build` após validar em um nó K3s real, o que também deve permitir remover o perfil seccomp customizado.

### 3. Webhooks e OAuth

- `WOODPECKER_EXPERT_WEBHOOK_HOST=http://woodpecker-server.ci.svc.cluster.local` (Service do chart `woodpecker-server`: porta `80` → porta do container `8000`, gRPC `9000`). A variável se chama `WOODPECKER_EXPERT_WEBHOOK_HOST` na 3.5.2, e não `WOODPECKER_WEBHOOK_HOST`.
- Forgejo `webhook.ALLOWED_HOST_LIST: woodpecker-server.ci.svc.cluster.local` — exatamente esse host; qualquer outro host interno continua rejeitado.
- NetworkPolicies: egress de `forge` → pods `ci` com `app.kubernetes.io/name=server` na `8000`, ingress do servidor em `ci` ← pods `forge` com `app.kubernetes.io/name=forgejo` na `8000` (a NetworkPolicy compara a porta do Pod de destino, não a do Service).
- Login pelo navegador: `WOODPECKER_EXPERT_FORGE_OAUTH_HOST=https://forge.internal.<dominio>`, enquanto `WOODPECKER_FORGEJO_URL` mantém a URL interna para chamadas de API e dados do usuário. O Woodpecker 3.x monta **ambas** as URLs (authorize e access-token) a partir do host de OAuth (`server/forge/forgejo/forgejo.go`), então o servidor também troca o code de autorização em `forge.internal.<dominio>`, que o `coredns-custom` mapeia para o Service do Envoy `internal-gateway`; o servidor precisa, portanto, de egress para esses Pods proxy na `10443`. Sem isso todo login falha com `cannot authenticate user` e conexão recusada na `:443`.
- Demais fluxos agora liberados de forma explícita e estreita: servidor → API do Forgejo (`3000`), servidor → Envoy `internal-gateway` (`10443`, troca do code OAuth), agentes → gRPC do servidor (`9000`), agentes → kube-apiserver (`6443`, somente agentes), Pods de step/build → DNS, Envoy e `443` público. Pods de step e build **não** têm rota direta para a `3000` do Forgejo nem para o servidor Woodpecker.
- O backend do HTTPRoute do Woodpecker no Envoy apontava para a porta de Service `8000`, que não existe; o correto é `80`.

### 4. Caminho de registry e clone: nomes reais, TLS válido, dentro do cluster

Os Pods de CI usam os mesmos nomes de todos os demais — `https://forge.internal.<dominio>` (clone, realm do token) e `registry.internal.<dominio>` (push) — com verificação completa de certificado:

- Um ConfigMap `coredns-custom` (`spoke/clusters/main/platform/coredns-custom/`, carregado pelo CoreDNS embutido do K3s via `*.override`) reescreve exatamente esses dois nomes para o Service do Envoy `internal-gateway` para clientes dentro do cluster. O Gateway recebe um nome de Service fixo (`envoy-internal-gateway`) por meio de um `EnvoyProxy` (`infrastructure.parametersRef`; campo disponível no Envoy Gateway v1.4.0), tornando estável o alvo da reescrita.
- O egress de `ci`/`ci-build` permite apenas pods do Envoy `internal-gateway` na `10443` (porta do container por trás da porta de Service `443`) e `443` público. O Envoy encaminha ao Forgejo pela regra de ingress existente `gateway-system → forge:3000`.
- Os pipelines clonam com a URL de clone original do Forgejo; o host do netrc injetado pelo Woodpecker coincide. O workflow `container-delivery` faz push para `registry.internal.<dominio>` e imprime `registry.internal.<dominio>/<org>/<app>@sha256:<digest>`, exatamente o que os manifestos de produto referenciam.
- **Lado do nó:** o nó K3s resolve `registry.internal.<dominio>` pelo Split-DNS da Tailnet do Spoke, conecta ao mesmo `internal-gateway` com o mesmo certificado do cert-manager e faz pull por digest. Nenhum mirror em `registries.yaml` é necessário; se o nome da Tailnet deixasse de ser alcançável pelo nó, um mirror em `registries.yaml` apontando para o Service do Envoy seria o plano B (fora do escopo aqui).

Alternativas rejeitadas: push em HTTP puro para `forgejo-http.forge.svc:3000` (o login falha: o realm do token é o inalcançável `https://forge.internal.<dominio>/v2/token`, reproduzido); tornar `100.64.0.0/10` alcançável pelo CI (amplia o egress para toda a Tailnet); `PUBLIC_URL_DETECTION=auto` (sem efeito no Forgejo 10); sobrescrever o host de clone por pipeline (o Woodpecker sobrescreve `CI_NETRC_MACHINE` para plugins de clone confiáveis, então as credenciais não casariam).

### 5. Separação do onboarding de produtos

- `products/applicationsets.yaml` (no `include` do app raiz) define dois ApplicationSets com gerador git por diretório sobre `spoke/clusters/main/products/*`, excluindo `_template` (que, portanto, nunca é sincronizado; o `include` raiz também não o casa). O nome do diretório define o namespace `product-<dir>`.
- `onboarding/` (de responsabilidade da plataforma: `Namespace` com labels de PSA e `aitown.io/public-ingress`, `NetworkPolicy`s de default-deny, ingress do gateway e egress, `ResourceQuota`, `LimitRange`) é sincronizado pelo novo AppProject de privilégio mínimo `product-onboarding` (escopo de cluster: somente `Namespace`; com namespace: somente esses tipos de guarda-corpo; destinos `product-*`). O gerador é alimentado por diretórios que autores de produto podem adicionar, então este deliberadamente *não* é o todo-poderoso projeto `platform`.
- `workload/` (de responsabilidade do produto) é sincronizado pelo projeto `products`, que agora não possui recursos de escopo de cluster e tem uma whitelist de tipos de carga de trabalho com namespace (já havia blacklist de `NetworkPolicy`, `ResourceQuota`, `LimitRange`).
- A auditoria estática rejeita um manifesto Namespace cujo nome não seja `product-<seu diretório>` ou que esteja fora de `onboarding/`.
- A convenção staging (somente interno) vs produção (`aitown.io/public-ingress: "allowed"`, `HTTPRoute` para `public-gateway`) é mantida. Imagem do template: `registry.internal.<dominio>/<org>/<app>@sha256:<digest>`.

## Consequências

- **Positivas:** o ciclo é comprovável por partes (`spoke/tests/ci-psa-kind.sh`, entrega de webhook, clone, build + push + manifest por digest no kind); Pods de step em `ci` são realmente `restricted`; o único namespace relaxado é pequeno, rotulado, com egress limitado e protegido por uma exceção de auditoria que exige controles compensatórios; sem socket Docker, sem Pods privilegiados, sem enfraquecer o TLS do registry.
- **Custo:** um release de agente e um namespace extras, um perfil seccomp customizado que precisa estar no nó antes do primeiro build, dependência de um recurso de admissão GA e uma reescrita no CoreDNS cujo alvo é o Service do gateway interno. Os repositórios precisam usar os templates fornecidos (`labels.pool`, bloco `clone:`) para serem roteados e clonarem como não-root.
- **Limites da prova (não verificáveis localmente):** `hostUsers: false` (veja acima); o caminho `/var/lib/kubelet/seccomp` é a raiz padrão do kubelet no K3s e não foi exercitado em um nó K3s real; o kind usou um certificado autoassinado no gateway (confiado por uma CA montada, mantendo a verificação ligada) em vez de cert-manager/Let's Encrypt; as peças do Argo CD (fontes Helm OCI, ApplicationSets, projetos) foram validadas por schema (`kubeconform` com o catálogo de CRDs), por testes do padrão de include e dos limites dos projetos e contra o código-fonte do Argo CD v3.5.3 para a regra de `repoURL` OCI sem esquema — não por uma sincronização real do Argo CD.
- **Outros defeitos corrigidos no caminho** (cada um encontrado ao executar a stack): os charts Helm do Woodpecker e do Forgejo são somente OCI (o `repoURL` era uma URL Helm HTTP que retorna 404; o mesmo para a forma `oci://` do Envoy Gateway); o valor `email` do e-mail do admin do Forgejo é inválido, então `configure-gitea` falhava; `forge` tinha ResourceQuota mas nenhum LimitRange, então o Pod do Forgejo nunca era admitido; o chart 11 ainda implantava um cluster Redis de 6 pods (desativado; cache/sessão em memória, fila LevelDB); `RollingUpdate` em um único volume RWO com lock do LevelDB nunca conclui (`Recreate`); `WOODPECKER_BACKEND_K8S_STORAGE_RWX` tem padrão `true`, mas o local-path só suporta RWO; a quota de `ci` (limite de 3 CPU) era esgotada pelo plano de controle mais um Pod de step; o step de push do `container-delivery` passava uma referência `oci-archive:` ao `buildah push` (agora `buildah pull` antes); o Renovate não tinha regra de ingress para o Forgejo; `public-security-headers` usava um campo inexistente no `SecurityPolicy` do Envoy Gateway (agora um filtro Lua via `EnvoyExtensionPolicy` no `public-gateway`).
