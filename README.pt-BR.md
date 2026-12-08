# AI Town (`riseon.aitown`)

[![Licença](https://img.shields.io/badge/License-Apache--2.0-blue.svg)](LICENSE)
[![Go CLI](https://img.shields.io/badge/Go-1.27-00ADD8.svg)](go.mod)
[![Kubernetes](https://img.shields.io/badge/K3s-GitOps%20ArgoCD-326CE5.svg)](spoke/clusters/main/root-application.yaml)

**[English](README.md) | [Português (BR)](README.pt-BR.md)**

O **AI Town** é uma plataforma open-source de **Software Factory Autônoma Hub & Spoke em Duas VPS** com segurança como prioridade e GitOps auto-hospedado. A arquitetura separa completamente a orquestração de agentes de IA da execução de pipelines de CI/CD e cargas de aplicação entre dois servidores virtuais isolados conectados exclusivamente por uma malha Zero-Trust Headscale/Tailscale.

> Todos os serviços do **Hub** executam em containers endurecidos com sandboxing de workers via **gVisor (`runsc`)** (zero acesso ao `docker.sock` dentro dos containers de agentes). Todas as cargas do **Spoke** executam em **K3s + Argo CD + Forgejo + Woodpecker CI (backend Kubernetes)** protegidos por **Envoy Gateway** e **TLS via Cloudflare DNS-01**.

---

## Visão Geral da Arquitetura

```mermaid
flowchart LR
  subgraph WS["Estação do Operador (Controle Outside-In)"]
    CLI["CLI aitown & streaming de segredos (chave age fica local)"]
    TF["terraform/ & playbooks ansible/"]
  end

  subgraph HUB["VPS Hub (2 vCPU / 8 GB / 100 GB) - Docker + gVisor"]
    HS["Headscale (:443 TLS-ALPN-01, :3478 UDP DERP)"]
    CADDY["Caddy (TLS na Tailnet via Cloudflare DNS-01)"]
    KOMODO["Komodo (Gerenciador GitOps de Containers)"]
    HERMES["Hermes Agent + Governança factory/ Absorvida"]
    BROKER["sandbox-broker (Executor gVisor runsc)"]
    SBX["Sandboxes Efêmeras (aitown-docker-gvisor)"]
    HINDSIGHT["Memória Hindsight + pgvector"]
    HERMES -->|"/run/sandbox-broker/broker.sock"| BROKER
    BROKER --> SBX
  end

  subgraph SPOKE["VPS Spoke (4 vCPU / 16 GB / 200 GB) - Cluster K3s"]
    ENVOY_INT["Envoy internal-gateway (HTTPS apenas Tailnet)"]
    ENVOY_PUB["Envoy public-gateway (:443 public-ingress opt-in)"]
    ARGO["Argo CD (App-of-Apps GitOps)"]
    FORGEJO["Forgejo (Forja Git + Registry OCI)"]
    WOODPECKER["Woodpecker CI (Pods Kubernetes, Buildah rootless)"]
    CERT["cert-manager (Cloudflare DNS-01)"]
    APPS["Workloads de Produto (PSA restricted, NetPol default-deny)"]
    VM["VictoriaMetrics + Grafana + Renovate"]
  end

  CLI -->|"SSH StrictHostKeyChecking=yes"| HUB
  CLI -->|"SSH StrictHostKeyChecking=yes"| SPOKE
  HERMES -->|"API Forgejo/Woodpecker & kubectl somente leitura na Tailnet"| SPOKE
  HS ---|"Malha WireGuard + ACL Zero-Trust"| ENVOY_INT
```

---

## Princípios Arquiteturais

1. **Separação Dual-VPS Hub & Spoke:** O plano de controle de IA (`Hub 2 vCPU / 8 GB`) nunca compartilha kernel do host, socket Docker ou credenciais administrativas Kubernetes com pipelines de build ou aplicações (`Spoke 4 vCPU / 16 GB`).
2. **Hub Containerizado com gVisor (`runsc`):** O Hermes roda sem privilégios e sem `/var/run/docker.sock`. Sandboxes efêmeras de código (`engineer` / `reviewer`) sobem via `cmd/sandbox-broker` em Go usando kernel em espaço de usuário gVisor com `CapDrop: ALL`, `no-new-privileges`, `pidsLimit`, limites estritos de CPU/RAM e TTL automático.
3. **Forja On-Premises & CI Nativa Kubernetes:** O Forgejo entrega Git e Registry OCI privados, enquanto o Woodpecker CI cria Pods nativos no namespace `ci` (`PSA restricted`) com Buildah rootless e zero DinD privilegiado.
4. **Defesa em Profundidade de Rede e TLS:**
   - `nftables` nos dois nós opera fail-closed (`policy drop`) com guarda adicional `DOCKER-USER` no Hub.
   - **Superfície pública:** O Hub expõe apenas `:443/tcp` (Headscale TLS-ALPN-01) e `:3478/udp` (DERP); o Spoke expõe `:22/tcp` e `:443/tcp` opt-in (`public-gateway`) somente para namespaces explicitamente rotulados com `aitown.io/public-ingress: "allowed"`. A porta `80` permanece fechada permanentemente via **Cloudflare DNS-01**.
   - Painéis internos (Komodo, Hermes, Hindsight, Argo CD, Forgejo, Woodpecker, Grafana) são acessíveis apenas na Tailnet ou via `aitown tunnel`.
5. **Software Factory Absorvida (`factory/`):** Governança multi-agente SDLC (perfis Lead, Engineer, Reviewer, máquina de estados Kanban, motor de políticas, meso-loop de CI/review, painéis Desktop/Telegram) incorporada em `factory/` com adaptador plugável (`ForgejoClient` padrão, `GitHubClient` opcional) e roteamento por risco (`routine`/`feature` -> `docker-gvisor`; `sensitive`/`infra` -> `k8s`).
6. **Segredos Somente na Estação:** Chaves privadas SOPS+age nunca entram no Git nem nas VPS. Os segredos são descriptografados localmente em memória e enviados via streaming por `aitown secrets apply`.

---

## Estrutura do Repositório

| Caminho | Propósito |
|---|---|
| `cmd/aitown/` & `internal/` | CLI Go enxuto em inglês (`config`, `sshx`, `provider`, `secrets`, `security`, `provision`, `readiness`, `tunnel`, `repoharden`, `factorycli`, `agents`, `credentials`) + skills embutidas (`skills/`) |
| `cmd/sandbox-broker/` & `internal/sandboxbroker/` | Broker Go com política restrita ligando o Hermes a containers gVisor (`runsc`) via socket Unix |
| `terraform/` | Provisionamento modular (`providers/hostinger/` + `dns/cloudflare/` DNS-only) sem lock-in de backend remoto |
| `ansible/` | Convergência em roles (`base`, `nftables`, `tailscale`, `docker_gvisor`, `k3s`) com `hub.yml` e `spoke.yml` |
| `hub/` | Stack Docker Compose endurecido (`headscale`, `caddy`, `komodo`, `hindsight`, `pgvector`, `hermes`, `sandbox-broker`), ACLs Headscale, Caddyfile e Dockerfiles |
| `spoke/` | Políticas K3s (`namespaces.yaml` PSA, `network-policies.yaml` default-deny, `gateway-policy.yaml`, `rbac-hermes.yaml`) e App-of-Apps Argo CD (`platform/`, `forge/`, `products/_template/`) |
| `factory/` | Software Factory absorvida (`config/`, `profiles/`, `plugin/` com adaptadores `forge/`, `sandbox/` gVisor+K8s, `scripts/install_profiles.py`, 490 testes unitários) |
| `templates/pipelines/` | Templates Woodpecker CI (`go-cli`, `node-app`, `python-app`, `container-delivery`) e template opcional GitHub Actions |
| `security/` | Lockfiles pinados (`artifacts.lock.yaml`, `images.lock.yaml`) validados por `aitown security audit --static` |
| `docs/en/` & `docs/pt-BR/` | Documentação bilíngue completa 1:1, runbooks operacionais e ADRs |

---

## Início Rápido

```bash
# 1. Compilar CLI e inspecionar capacidades
make cli-build broker-build
./bin/aitown capabilities --json

# 2. Inicializar ~/.config/aitown/config.yaml e rodar preflight + auditoria estática
./bin/aitown init
./bin/aitown preflight
./bin/aitown security audit --static --json

# 3. Provisionar infraestrutura e DNS Cloudflare (módulo Hostinger ou qualquer VPS Ubuntu 24.04)
cd terraform && terraform init -backend=false && terraform plan

# 4. Confiar fingerprints SSH out-of-band e inicializar usuário admin
./bin/aitown host-key trust --host hub.example.com --fingerprint SHA256:...
./bin/aitown host-key trust --host spoke.example.com --fingerprint SHA256:...
./bin/aitown host init --target hub
./bin/aitown host init --target spoke

# 5. Gerar plano SHA-256 e convergir Hub antes do Spoke
./bin/aitown provision --dry-run
./bin/aitown provision --target all --approve-plan <hash>

# 6. Aplicar segredos SOPS+age por streaming e rodar prova ponta a ponta
./bin/aitown secrets apply --target all
./bin/aitown smoke
./bin/aitown tunnel
```

---

## Índice da Documentação

- **Português (BR):** [Arquitetura](docs/pt-BR/architecture.md) · [Modelo de Segurança](docs/pt-BR/security-model.md) · [Início Rápido](docs/pt-BR/quickstart.md) · [Stack do Hub](docs/pt-BR/hub-stack.md) · [Cluster Spoke](docs/pt-BR/spoke-cluster.md) · [Fábrica de Software](docs/pt-BR/software-factory.md) · [Exposição de Produtos](docs/pt-BR/exposing-products.md) · [Referência do CLI](docs/pt-BR/cli-reference.md) · [ADRs](docs/pt-BR/adr/README.md) · [Runbooks](docs/pt-BR/runbooks/bootstrap.md)
- **English:** [Architecture](docs/en/architecture.md) · [Security Model](docs/en/security-model.md) · [Quickstart](docs/en/quickstart.md) · [Hub Stack](docs/en/hub-stack.md) · [Spoke Cluster](docs/en/spoke-cluster.md) · [Software Factory](docs/en/software-factory.md) · [Exposing Products](docs/en/exposing-products.md) · [CLI Reference](docs/en/cli-reference.md) · [ADRs](docs/en/adr/README.md) · [Runbooks](docs/en/runbooks/bootstrap.md)

---

## Comunidade e Segurança

- Contribuições são bem-vindas — consulte [CONTRIBUTING.md](CONTRIBUTING.md) e [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
- Relatos de vulnerabilidade seguem [SECURITY.md](SECURITY.md).
- Distribuído sob a licença [Apache License 2.0](LICENSE).
