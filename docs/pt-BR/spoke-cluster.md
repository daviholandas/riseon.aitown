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
| `ci` | `restricted` | Woodpecker CI Server & Kubernetes Agent (Buildah rootless) | Somente `internal-gateway` |
| `renovate` | `restricted` | Automação de atualização de dependências | Sem ingress |
| `sandbox` | `restricted` | Pods efêmeros para tarefas de alto risco (`aitown-k8s-sandbox`) | Sem ingress (`default-deny`) |
| `products` | `restricted` | Aplicações construídas e promovidas pela fábrica | Opt-in explícito em `public-gateway` |

## Forgejo & Woodpecker CI On-Premise

- **Forgejo**: Forja Git privada + Registry OCI containerizado na Tailnet, eliminando a necessidade de expor código-fonte proprietário ou fluxos internos antes da publicação.
- **Woodpecker CI (Backend Kubernetes + GitSecOps + Buildah Rootless)**:
  - Opera nativamente criando Pods no namespace `ci` sob perfil PSA `restricted` (`sec-spoke-woodpecker-k8s`), executando portões GitSecOps (`gitleaks`, `trivy` FS/imagem/SBOM CycloneDX) e Buildah rootless (`--digestfile`).
  - **Zero Docker-in-Docker (DinD)**: Imagens de container são construídas sem privilégios elevados e enviadas ao registry interno do Forgejo somente após passar nos scans.

## Permissões do Hub no Spoke (`hermes-observer`)

O Hermes (no Hub) nunca recebe credenciais `cluster-admin` irrestritas. O Spoke provisiona a conta de serviço e RBAC **`hermes-observer`**, concedendo acesso somente leitura a pods, deployments, eventos e logs necessários para diagnóstico e verificação pela fábrica, além de regras delimitadas ao namespace `sandbox` quando o modo Kubernetes está ativo.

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
