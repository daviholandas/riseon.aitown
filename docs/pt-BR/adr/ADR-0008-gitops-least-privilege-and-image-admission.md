[English](../../en/adr/ADR-0008-gitops-least-privilege-and-image-admission.md) | [Português](ADR-0008-gitops-least-privilege-and-image-admission.md)

# ADR-0008: Privilégio Mínimo no GitOps, Políticas de Segurança Reconciliadas, Default-Deny do Plano de Controle & Admissão de Imagens Assinadas

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Argo CD do Spoke (`spoke/clusters/main/**`), `spoke/policies/**`, `spoke/admission/**`, NetworkPolicies do plano de controle, Kyverno, ordem de bootstrap do `aitown setup`

## Contexto

Uma revisão do Spoke, depois que o caminho de entrega ([ADR-0007](ADR-0007-ci-pod-security-and-registry-path.md)) estava pronto, encontrou quatro lacunas estruturais:

1. **As políticas de segurança não eram reconciliadas.** `spoke/policies/*` (Namespaces/PSA, `NetworkPolicy`s default-deny, RBAC, quotas, hardening dos Pods de CI) era aplicado uma única vez, de forma imperativa, pelo `aitown setup` e pelo Ansible. O Argo CD não era dono delas, então um objeto de segurança removido ou editado nunca se auto-curava.
2. **O Argo CD tinha privilégio demais.** O app raiz rodava no projeto `default`; todo `AppProject` tinha `sourceRepos: "*"`; `platform` permitia recursos cluster-scoped `*/*`; nada verificava assinaturas de commits. Quem pudesse fazer merge de um manifesto (ou adicionar uma fonte de chart) podia criar qualquer objeto cluster-scoped.
3. **Três namespaces não tinham nenhuma NetworkPolicy** — `argocd`, `gateway-system` e `cert-manager` — explicitamente isentos na auditoria estática.
4. **Nada verificava imagens nos namespaces de produto** (registry, digest, assinatura), embora o pipeline agora as assine.

Cada desenho abaixo foi exercitado em clusters kind descartáveis com Kubernetes `v1.36.4` (a versão menor que o K3s executa), com os charts Helm e manifestos reais deste repositório (`spoke/tests/netpol-kind.sh`, `spoke/tests/admission-kind.sh`; evidências em *Consequências*).

## Decisão

### 1. O Argo CD reconcilia `spoke/policies`

- A Application **`platform-policies`** (projeto `platform-policies`, sync wave `-10`, `automated` + `prune` + `selfHeal`) sincroniza `spoke/policies/*.yaml` de forma não recursiva (`seccomp/*.json` são arquivos de nó, não manifestos). Ela **não tem `resources-finalizer`**: apagar a Application não deve cascatear para as políticas que ela implantou.
- `gateway-policy.yaml` (GatewayClass, `ClientTrafficPolicy`, rate limit, headers Lua) precisa dos CRDs do Envoy Gateway, instalados depois pela Application `envoy-gateway`. Uma Application de políticas que o incluísse falharia na wave `-10` e bloquearia as waves seguintes do app-of-apps (deadlock). Ele é excluído ali e sincronizado por **`platform-gateway-policy`** na wave `1`. Um teste Go (`TestPolicyManifestsHaveExactlyOneApplication`) exige que todo arquivo de `spoke/policies` pertença a exatamente uma das duas.
- **Proteção contra prune.** Todo `Namespace` de plataforma, e o template de `Namespace` do onboarding, carrega `argocd.argoproj.io/sync-options: Prune=false,Delete=false`; remover um manifesto ou a Application nunca apaga um namespace (nem os PVCs/workloads dentro dele). A auditoria estática exige a anotação. Os PVCs de produto recebem a mesma recomendação no template de workload.
- **Passagem de bastão no primeiro boot.** `aitown setup --role spoke` ainda aplica as políticas de forma imperativa, mas apenas como **seed**: namespaces, labels PSA e default-deny precisam existir antes de o Argo CD sincronizar qualquer coisa. O seed agora aplica a lista explícita de `spoke/policies/*.yaml` menos `gateway-policy.yaml` (antes, `kubectl apply -f spoke/policies` falhava nos CRDs ausentes do Envoy e abortava antes de aplicar o app raiz), e depois `root-application.yaml`. A partir do primeiro sync, a Application adota os mesmos objetos. A ordem de bootstrap é igual no restante (a role Ansible `k3s` ainda aplica `namespaces.yaml` antes de instalar o Argo CD).
- **O app raiz não sincroniza mais manifestos crus de plataforma.** Seu `include` agora é `{projects/*.yaml,platform/*.yaml,forge/*.yaml,products/*.yaml}` (apenas Applications, ApplicationSets e AppProjects). Os manifestos crus de roteamento/issuer/túnel/CoreDNS/backup/monitoramento em `platform/<dir>/` são sincronizados por **`platform-config`** (wave `1`, projeto `platform-config`). Um teste Go exige que todo arquivo em `platform/` tenha exatamente um dono.

### 2. Privilégio mínimo no Argo CD

| Projeto | Finalidade | Repositórios de origem | Kinds cluster-scoped |
|---|---|---|---|
| `bootstrap` | somente o app raiz | o repositório GitOps | nenhum; kinds namespaced `Application`, `ApplicationSet`, `AppProject` em `argocd` |
| `default` | travado | nenhum | nenhum (sem origens, sem destinos) |
| `platform-policies` | políticas e a política de admissão | o repositório GitOps | `Namespace`, `ClusterRole`, `MutatingAdmissionPolicy`/`Binding`, `GatewayClass`, `ClusterPolicy` |
| `platform-config` | roteamento, issuers, túnel, CoreDNS, config day-2 | o repositório GitOps | `ClusterIssuer` |
| `platform` | charts cert-manager, Envoy Gateway, VictoriaMetrics, Renovate, Kyverno | `https://charts.jetstack.io`, `docker.io/envoyproxy`, `https://docs.renovatebot.com/helm-charts`, `https://victoriametrics.github.io/helm-charts`, `https://kyverno.github.io/kyverno/` | veja abaixo (antes `*/*`) |
| `forge` | charts Forgejo, Woodpecker | `code.forgejo.org/forgejo-helm`, `ghcr.io/woodpecker-ci/helm` | nenhum (antes `ClusterRole`/`ClusterRoleBinding`, sem uso) |
| `product-onboarding`, `products` | desenho inalterado do ADR-0007 | o repositório GitOps | somente `Namespace` / nenhum |

**Enumeração dos kinds cluster-scoped de `platform`**, a partir de `helm template --include-crds` de cada chart/versão nos manifestos (cert-manager `v1.18.1`, `gateway-helm` `v1.4.0`, `victoria-metrics-k8s-stack` `0.55.0` com os values do repositório, `renovate` `43.0.0`, `kyverno` `3.9.2` com os values do repositório; Woodpecker `3.7.8` e Forgejo `11.0.2` não criam objetos cluster-scoped — para o Woodpecker `3.7.8` reverificado nos templates do chart: o subchart do agente renderiza `ClusterRole`/`ClusterRoleBinding` somente quando `WOODPECKER_BACKEND_K8S_NAMESPACE_PER_ORGANIZATION` é `true`, o que nenhum manifesto define):

| Kind | Charts |
|---|---|
| `CustomResourceDefinition` | cert-manager, Envoy Gateway, operator VictoriaMetrics, Kyverno |
| `ClusterRole`, `ClusterRoleBinding` | cert-manager, Envoy Gateway, VictoriaMetrics, Kyverno |
| `MutatingWebhookConfiguration` | cert-manager, Envoy Gateway |
| `ValidatingWebhookConfiguration` | cert-manager |
| `Namespace` | `CreateNamespace=true` |

O Renovate cria apenas kinds namespaced. O Kyverno cria suas próprias webhook configurations em runtime, não via Argo CD. O manifesto de instalação do Argo CD é aplicado de forma imperativa, não sincronizado pelo Argo CD, então não aparece em nenhum projeto; qualquer upgrade de chart que adicione um kind faz o Argo CD reportar uma violação de projeto em vez de criá-lo silenciosamente, que é o ponto de revisão pretendido.

Todo projeto lista os `sourceRepos` exatos; os curingas acabaram. A auditoria estática (`sec-spoke-gitops-admission`) falha diante de `sourceRepos`/destino/kind com curinga, app raiz ou Application em `default`, `default` não travado, projeto `bootstrap` com kinds cluster-scoped, ou Application cujo `repoURL` não esteja na lista do seu projeto. `aitown gitops render --repo-url` reescreve a URL de forma consistente no app raiz, nos projetos e nas Applications com origem Git.

**A verificação de assinatura de commits é opt-in.** O Argo CD a suporta por projeto (`signatureKeys`) com chaves GPG importadas via `argocd gpg add` ou `argocd-gpg-keys-cm`. Ela fica desligada por padrão porque (a) commits mesclados na UI web do GitHub são assinados pela chave do GitHub, não do mantenedor, então exigir a chave do mantenedor bloqueia todo merge web e importar a chave do GitHub deixa o controle mais fraco do que parece, e (b) um espelho para o Forgejo (o caminho air-gap documentado) reescreve commits e descarta assinaturas. Habilitá-la às cegas pararia toda a reconciliação. A importação de chaves e o campo por projeto estão documentados em [Cluster Spoke](../spoke-cluster.md#plano-de-controle-gitops-com-privilégio-mínimo-adr-0008) com o fluxo recomendado (merges locais assinados, espelho que preserva assinaturas, testar antes com um commit não assinado). A auditoria não a exige.

### 3. Default-deny completo para `argocd`, `gateway-system`, `cert-manager` (e `kyverno`)

A isenção da auditoria (`netpolExemptNamespaces`) foi removida; `sec-spoke-netpol-deny` tem testes de mutação provando que cada um dos quatro namespaces falha sem `default-deny-all`. As liberações são escritas para portas de container:

- **`argocd`:** DNS; portas internas redis/repo-server/dex/server; controllers, applicationset controller, server e notifications → kube-apiserver `6443`; **somente o repo-server** → `443` público (RFC1918, CGNAT/Tailnet e link-local excluídos) e o gateway interno do Envoy `10443` (espelho GitOps hospedado no Forgejo); `argocd-server` ← gateway interno do Envoy em `8080`. O manifesto de instalação do Argo CD traz NetworkPolicies só de ingress (a do server aceita qualquer origem); elas são aditivas e permanecem. Restringi-las exige alterar o manifesto de instalação vendorizado e é um follow-up.
- **`gateway-system`:** DNS; controller do Envoy Gateway → kube-apiserver, ← proxies em `18000-18002`, ← webhook do kube-apiserver em `9443`; Job certgen → kube-apiserver; proxies do `internal-gateway` ← qualquer origem em `10443` (caminho Tailnet/host, tráfego de CI/Kyverno/Argo CD reescrito pelo CoreDNS), → somente namespaces com label `aitown.io/internal-ingress: allowed`; proxies do `public-gateway` ← somente `cloudflared`, → somente namespaces com label `aitown.io/public-ingress: allowed`. Isso também corrige o egress de `constrain-cloudflared`, que liberava a porta de Service `443` enquanto a NetworkPolicy casa a porta do Pod `10443`.
- **`cert-manager`:** DNS; todos os componentes → kube-apiserver; **somente o controller** → `443` público (API Cloudflare, ACME) e `53` público (a auto-verificação DNS-01 consulta diretamente os servidores autoritativos da zona); webhook ← kube-apiserver `10250`; Job de hook e controller → webhook.
- **`kyverno`:** DNS; → kube-apiserver; → gateway interno do Envoy `10443` (assinaturas no registry); webhook `9443` ← kube-apiserver.

O kube-apiserver é liberado por **porta** (`6443`, qualquer endereço) porque o ClusterIP `kubernetes` sofre DNAT para o endereço do nó, desconhecido no Git, antes da avaliação da política (mesmo raciocínio da política do agente Woodpecker no ADR-0007).

### 4. Admissão de imagens assinadas: Kyverno

**Escolha: Kyverno 1.19 (chart 3.9.2), somente o admission controller.** Os candidatos foram o Kyverno e o `policy-controller` do Sigstore.

| Critério | Kyverno | Sigstore policy-controller |
|---|---|---|
| Regras necessárias | allowlist de registry, digest obrigatório e assinatura, em uma única política | somente assinatura; ele *resolve* tags para digests (uma mutação) e não tem regra de digest obrigatório; restrição de registry apenas por globs de `ClusterImagePolicy` mais o default do namespace |
| Footprint | um Deployment, `requests 100m/128Mi`, `limits 500m/384Mi`; controllers de background, cleanup e reports desabilitados (a instalação padrão tem quatro Deployments) | um Deployment pequeno mais webhook; mais leve em repouso |
| Kubernetes 1.36 | `client-go v0.36.3`; exercitado em kind `v1.36.4` (este ADR) | não exercitado aqui |
| Fail-closed | `failurePolicy: Fail` por política, webhook limitado por label de namespace | `failurePolicy` na webhook configuration |
| Assinatura por chave offline / on-prem | `rekor.ignoreTlog` + `ctlog.ignoreSCT`; chave vinda de um Secret; sem fetch de TUF para verificação por chave | suporta key refs e `--insecure-ignore-tlog` |
| Maturidade e operabilidade | CNCF graduated, grande comunidade, status e reports | projeto Sigstore da CNCF, escopo mais estreito |

O Kyverno vence por expressar os três requisitos em um único objeto auditável e pelo comportamento de digest obrigatório; o custo é um controller maior, que a instalação somente-admission mantém pequeno no nó de 16 GB. **Desvantagem conhecida:** o Kyverno 1.19 reporta `ClusterPolicy` (`kyverno.io/v1`) como depreciado em favor do `ImageValidatingPolicy` baseado em CEL; a política é um único arquivo a migrar, e a migração é um follow-up a fazer antes de a API ser removida.

**Política (`spoke/admission/image-policy.yaml`, `verify-product-images`).** Em `product-*` e `products`, para todo container, init container e ephemeral container:

1. regra `registry-and-digest` (validate, deny): a imagem deve começar com `registry.internal.<domain>/` e terminar com `@sha256:<64 hex>`;
2. regra `signed-by-platform-key` (`verifyImages`, tipo Cosign): referências sob `registry.internal.<domain>/*` devem verificar contra a chave pública do Secret `kyverno/cosign-public-key` (`cosign.pub`), `required: true`, `verifyDigest: true`, `mutateDigest: false`, `rekor.ignoreTlog: true`, `ctlog.ignoreSCT: true`.

`failurePolicy: Fail`, `validationFailureAction: Enforce`. Os webhooks do Kyverno são limitados por `config.webhooks.namespaceSelector` aos namespaces com label `aitown.io/image-admission: enforced` (de posse da plataforma: definida no template de onboarding e em `products`), e a política também casa `product-*`/`products` por nome, de forma independente. Namespaces de sistema e de plataforma — incluindo `kube-system`, `kyverno` e a exceção privilegiada documentada do node-exporter em `monitoring-node` — nunca são avaliados, e uma indisponibilidade do Kyverno não pode bloqueá-los. A auditoria exige a label em todo namespace de produto e as imagens do Kyverno fixadas por digest (`@sha256` nos values do chart, registradas em `security/images.lock.yaml` com `indirect: true`).

**Convenção de assinatura (compartilhada com o pipeline).** O Woodpecker assina com os secrets de organização `cosign_private_key`/`cosign_password` (cosign v2.5.3, `--tlog-upload=false`); assinaturas e attestations CycloneDX usam o esquema legado de tags (`sha256-<digest>.sig`/`.att`) no registry do Forgejo; a chave pública chega ao cluster como `kyverno/cosign-public-key` com chave de dados `cosign.pub` (exemplo SOPS `secrets/examples/cosign-public-key.example.yaml`). A verificação, portanto, não precisa de entrada no Rekor nem da raiz TUF do Sigstore, e funciona offline.

**Semântica de indisponibilidade (descoberta pelo teste kind).** Escalar o Deployment do Kyverno para zero *não* é uma indisponibilidade do ponto de vista da admissão: no shutdown gracioso o Kyverno apaga suas próprias webhook configurations, então a admissão passa a falhar **aberta** até ele voltar. Um crash, eviction ou partição deixa os webhooks registrados com `failurePolicy: Fail` e falha **fechada** (testado esvaziando os endpoints do Service do webhook). Operadores não devem tratar "escalar para 0" como manutenção segura para os namespaces de produto. Attestations de SBOM não são verificadas na admissão (checagens de attestation podem ser adicionadas como uma segunda regra `verifyImages`).

### 5. Follow-ups do ADR-0007

- **`hostUsers: false` para `ci-build`.** Entregue como um **toggle pronto, porém desabilitado**, não ativado. `aitown-ci-build-hardening` (`spoke/policies/ci-pod-hardening.yaml`) ganhou uma terceira mutação que adiciona `/spec/hostUsers: false` somente quando o namespace `ci-build` carrega a label `aitown.io/ci-build-userns: enabled` (lida de `namespaceObject`); nenhum manifesto define essa label, então o patch é vazio após a instalação. Ele fica dentro da política existente (não em uma separada) para que a checagem de compensação `sec-spoke-psa` continue vendo uma única política para o pool. Habilitar exige suporte a idmapped mounts (Linux >= 6.3, containerd >= 2.0) e um build Buildah real para confirmar que user namespaces aninhados ainda funcionam em um Pod com user namespace; isso **não** foi verificado aqui (o kind não roda Buildah e não havia K3s disponível), então o toggle permanece desligado até um operador executar um build com ele ligado (`kubectl label namespace ci-build aitown.io/ci-build-userns=enabled`; remova a label para reverter).
- **`servicelb`/`hostPort` vs `gateway-system` (`baseline`).** Verificado por raciocínio contra `psa-config.yaml.j2` e os manifestos, não em um K3s real: o ServiceLB cria seus Pods DaemonSet `svclb-*` (que usam `hostPort`) em `kube-system`, isento de PSA, e os Pods proxy do Envoy em `gateway-system` não declaram `hostPort`, então o `baseline` em `gateway-system` não é afetado. Se o ServiceLB for substituído por um controller que agende Pods com host-port em `gateway-system`, o `baseline` os rejeitaria; esse seria o sinal para revisitar.
- O `security-model.md` em português agora documenta a exceção `ci-build` (e o inglês não a lista mais entre os namespaces `restricted`).

## Consequências

- **Positivas:** o drift de políticas é reconciliado; o Argo CD não cria mais objetos cluster-scoped arbitrários nem puxa de origens arbitrárias; todo namespace é default-deny; imagens não assinadas, só com tag ou de outro registry não rodam nos namespaces de produto, fail-closed e com raio de impacto limitado.
- **Custos:** mais Applications/projetos para entender (documentados em uma tabela), um admission controller Kyverno (~0,1–0,4 GiB), a assinatura vira dependência rígida da entrega (imagem não assinada é deploy falho, por desenho) e um upgrade de chart que adicione um kind cluster-scoped exige uma mudança deliberada no projeto.
- **Evidências (kind `v1.36.4`):** `spoke/tests/netpol-kind.sh` (13 casos, todos passam): default-deny aplicado pelo CNI (controle); o repo-server do Argo CD renderiza um chart Helm de um host público e clona o Git, e o controller sincroniza pelo kube-apiserver, enquanto remover apenas a regra de egress do repo-server faz a renderização falhar; o cert-manager instala (webhook `10250`, Job de hook), emite um Certificate, seu controller (somente) alcança a API Cloudflare, o ACME e o DNS público `53` enquanto outro Pod do namespace não consegue; o Envoy Gateway instala, um Pod de step em `ci` roteia pelo gateway interno (porta de container `10443`) até um backend no formato do Forgejo e até o `argocd-server` (`8080`), remover `allow-envoy-internal-gateway` bloqueia e reaplicar restaura, e o proxy do public-gateway aceita apenas um Pod com label `cloudflared`. `spoke/tests/admission-kind.sh` (11 casos, todos passam; Kyverno `1.19.2` com os values do chart deste repositório, `registry:3` descartável e par de chaves cosign `v2.5.3`, `--tlog-upload=false`, tags legadas): um digest assinado é admitido; um digest não assinado, uma referência só com tag a uma imagem assinada, um digest e uma tag de outro registry, um Deployment não assinado (autogen) e um init container não assinado ao lado de um assinado são rejeitados; um namespace sem a label não é avaliado; com o Service do webhook inacessível (crash do Pod) um digest assinado é rejeitado (fail closed) e volta a ser admitido na recuperação. O Kyverno mediu `~51 MiB` de RSS em repouso (`crictl stats`). O toggle `hostUsers` foi verificado no nível de admissão em um cluster kind: sem a label no namespace o Pod mutado não tem `hostUsers`, com `aitown.io/ci-build-userns=enabled` ele tem `hostUsers: false` (a mutação de seccomp Localhost é mantida). Clusters kind em um host com `fs.inotify.max_user_instances=128` derrubaram o kube-proxy em loop quando vários rodaram ao mesmo tempo, e o kindnet deixa uma janela de ~1 s no início do Pod antes de a política dele ser programada, então as sondas negativas esperam 6 s antes; ambos os contornos estão nos scripts.
- **Limites da prova:** as sync waves do Argo CD com saúde das Applications (a ordenação do app-of-apps) e a sequência completa do primeiro boot (`aitown setup` → Argo CD → políticas) foram raciocinadas e testadas unitariamente (testes de ownership e de ordenação, teste da lista de seed), não executadas de ponta a ponta contra um Argo CD real sincronizando este repositório do GitHub (o branch não está em `main`). O K3s em si (NetworkPolicy kube-router, ServiceLB) não foi executado; o kind usa kindnet. O Kyverno não foi testado contra um registry Forgejo privado (assumiu-se leitura anônima das tags de assinatura; o caminho com pull secret está documentado). A verificação de assinatura de commits não foi habilitada nem testada.
- **Follow-ups:** migrar `verify-product-images` para o `ImageValidatingPolicy` CEL; ajustar as NetworkPolicies de ingress do próprio Argo CD; verificar a attestation CycloneDX na admissão; considerar `resource.exclusions`/`orphanedResources` do Argo CD para sinalizar objetos criados fora do GitOps.
