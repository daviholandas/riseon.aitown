[English](../../en/spoke-cluster.md) | [Português](spoke-cluster.md)

# Cluster do Spoke (K3s + Argo CD + Forgejo + Woodpecker CI)

O nó **Spoke** (`4 vCPU / 16 GB RAM / 200 GB`) executa um cluster **K3s** single-node endurecido dedicado ao ciclo on-premise de Git, CI/CD, GitOps, observabilidade e hospedagem segura de workloads.

## Arquitetura GitOps (`spoke/clusters/main/`)

O bootstrap instala o **Argo CD** no modelo App-of-Apps apontando para `spoke/clusters/main/`, reconciliando automaticamente plataforma, políticas e cargas de trabalho.

### Namespaces, Pod Security Admission e Rede

Todo namespace gerenciado impõe **NetworkPolicy padrão `default-deny`** (`sec-spoke-netpol-deny`) e rótulos rígidos de **Pod Security Admission (PSA)** (`sec-spoke-psa`):

| Namespace | Perfil PSA | Conteúdo Principal | Acesso Ingress |
|---|---|---|---|
| `argocd` | `baseline` | Controladores e UI do Argo CD | Somente `internal-gateway` |
| `forge` | `baseline` | Forgejo (Git + Registry OCI privado) | Somente `internal-gateway` |
| `monitoring` | `baseline` | VictoriaMetrics + Grafana | Somente `internal-gateway` |
| `ci` | `restricted` | Servidor Woodpecker, agentes e Pods de step comuns (`pool: steps`) | Somente `internal-gateway` |
| `ci-build` | `baseline` enforce (exceção documentada, [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md)); `restricted` audit/warn | Pods de build de imagem com Buildah rootless (`pool: build`) | Sem ingress |
| `renovate` | `restricted` | Automação de atualização de dependências | Sem ingress |
| `products` | `restricted` | Namespace compartilhado de produtos | Opt-in explícito em `public-gateway` |
| `product-<app>` | `restricted` | Um namespace por produto integrado (`products/<app>/onboarding/`) | Opt-in explícito em `public-gateway` |

## Forgejo & Woodpecker CI On-Premise

- **Forgejo**: Forja Git privada + Registry OCI containerizado na Tailnet, eliminando a necessidade de expor código-fonte proprietário ou fluxos internos antes da publicação.
- **Woodpecker CI (Backend Kubernetes + GitSecOps + Buildah Rootless)**:
  - Opera nativamente criando Pods no namespace `ci` sob perfil PSA `restricted` (`sec-spoke-woodpecker-k8s`), executando portões GitSecOps (`gitleaks`, `trivy` FS/imagem/SBOM CycloneDX) e Buildah rootless (`--digestfile`).
  - **Zero Docker-in-Docker (DinD)**: Imagens de container são construídas sem privilégios elevados e enviadas ao registry interno do Forgejo somente após passar nos scans.

### Pools de CI, webhooks e caminho do registry

- **Dois pools de agente:** `woodpecker-agent` (`pool=steps`, Pods de step em `ci`, PSA `restricted`) e `woodpecker-build-agent` (`pool=build`, Pods de step em `ci-build`). O workflow escolhe o pool com `labels: {pool: steps|build}`; os templates em `templates/pipelines/woodpecker/` já fazem isso.
- **Hardening por admissão:** o Woodpecker 3.5.2 não define security context de container, então `spoke/policies/ci-pod-hardening.yaml` (`MutatingAdmissionPolicy`, executa antes do PSA) os adiciona: Pods de `ci` ficam não-root, sem escalonamento de privilégio, `drop: ALL`, seccomp `RuntimeDefault`; Pods de `ci-build` recebem um conjunto mínimo de capabilities e o perfil seccomp `Localhost` local ao nó `aitown-buildah.json` (instalado pela role Ansible `k3s`). `spoke/policies/ci-build-rbac.yaml` concede ao agente apenas o necessário em `ci-build`.
- **Webhooks:** o Forgejo alcança o Woodpecker em `http://woodpecker-server.ci.svc.cluster.local` (`WOODPECKER_EXPERT_WEBHOOK_HOST`); `webhook.ALLOWED_HOST_LIST` do Forgejo permite exatamente esse host e as NetworkPolicies abrem apenas `forge → servidor ci:8000`. O login OAuth usa `WOODPECKER_EXPERT_FORGE_OAUTH_HOST` (URL pública do forge).
- **Registry e clone:** os Pods resolvem `forge.internal.<dominio>` e `registry.internal.<dominio>` para o Service do Envoy `internal-gateway` via `coredns-custom` (`platform/coredns-custom/`), com verificação TLS completa; os nós fazem pull por digest pelo nome da Tailnet. Detalhes e alternativas rejeitadas: [ADR-0007](adr/ADR-0007-ci-pod-security-and-registry-path.md).

### Onboarding de produtos (`spoke/clusters/main/products/`)

`applicationsets.yaml` gera duas Applications do Argo CD por diretório `products/<app>/` (o diretório `_template/` é excluído):

| Diretório | AppProject | Responsável | Conteúdo |
|---|---|---|---|
| `onboarding/` | `product-onboarding` (privilégio mínimo: `Namespace` + tipos de guarda-corpo em `product-*`) | Plataforma | Namespace `product-<app>` com labels de PSA/ingress, `NetworkPolicy`s default-deny + ingress do gateway, `ResourceQuota`, `LimitRange` |
| `workload/` | `products` (sem tipos de escopo de cluster; sem `NetworkPolicy`/`ResourceQuota`/`LimitRange`) | Produto | Deployment, Service, HTTPRoute, … referenciando `registry.internal.<dominio>/<org>/<app>@sha256:<digest>` |

## Permissões do Hub no Spoke (`hermes-observer`)

O Hermes (no Hub) nunca recebe credenciais `cluster-admin` irrestritas nem permissão de criar ou executar Pods no Spoke. O Spoke provisiona a conta de serviço e RBAC **`hermes-observer`** no namespace `monitoring`, concedendo acesso estritamente somente leitura (`get`/`list`/`watch`) a pods, deployments, eventos e logs necessários para diagnóstico e verificação pela fábrica.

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
