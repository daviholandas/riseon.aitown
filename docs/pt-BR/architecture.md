[English](../en/architecture.md) | [Português](architecture.md)

# Arquitetura

O **AI Town** (`riseon.aitown`) implementa uma fábrica autônoma de software orientada a **GitSecOps** separada em dois nós VPS fisicamente isolados conectados exclusivamente por uma malha privada **Headscale/WireGuard**.

## Topologia Dual-VPS (Hub & Spoke)

```mermaid
flowchart LR
  WS["Workstation do Operador\n(CLI aitown + SOPS/age)"] -->|SSH + Tailnet| HUB
  WS -->|SSH + Tailnet| SPOKE
  subgraph HUB["Hub VPS (2 vCPU / 8 GB / 100 GB) - Docker + gVisor"]
    HS["Headscale (:443 TLS-ALPN-01, :3478 DERP)"]
    CAD["Caddy (TLS Tailnet DNS-01)"]
    KOM["Komodo Core & Periphery"]
    BRK["sandbox-broker (somente runsc)"]
    HER["Hermes Agent + Software Factory (factory/)"]
    MEM["Holographic só do Lead (SQLite + FTS5 + HRR offline)"]
    HER --> BRK
    HER --> MEM
  end
  subgraph SPOKE["Spoke VPS (4 vCPU / 16 GB / 200 GB) - K3s + GitSecOps (Zero Portas HTTP Públicas)"]
    CFD["cloudflared (Túnel Outbound para Cloudflare Edge)"]
    ARGO["Argo CD (spoke/clusters/main/)"]
    FG["Forgejo (Git + Registry OCI)"]
    WP["Woodpecker CI (Backend K8s + Buildah + gitleaks/Trivy)"]
    ENV["Envoy Gateway (internal vs public via Túnel)"]
    CM["cert-manager (Cloudflare DNS-01)"]
    OBS["VictoriaMetrics + Grafana + Renovate"]
    SBX["Namespace products (PSA restricted)"]
    CFD -->|Cluster-local :443| ENV
  end
  HUB -->|Tailnet + APIs / RBAC somente leitura| SPOKE
  CF_EDGE["Cloudflare Edge (CNAME app-&lt;nome&gt; proxied + WAF/DDoS)"] <-->|Outbound 7844/443| CFD
```

## Responsabilidades dos Nós

### 1. Hub (`2 vCPU / 8 GB / 100 GB`) — Plano de Controle e Agentes de IA

O Hub executa **100% em containers** via Docker Engine + **gVisor (`runsc`)** e gerenciamento declarativo pelo **Komodo**:

- **Headscale + DERP (`:443/tcp`, `:3478/udp`)**: Coordenação da malha privada WireGuard, Split-DNS privado (`hub.internal.*`, `spoke.internal.*`, além de todos os painéis internos) e ACLs estritas entre `workstation`, `hub` e `spoke`.
- **Caddy**: Proxy reverso interno na Tailnet com certificados wildcard emitidos via **Cloudflare DNS-01** (`*.internal.example.com`).
- **Komodo Core & Periphery**: Orquestração e observabilidade de stacks Docker no Hub.
- **`sandbox-broker` + gVisor (`runsc`)**: Broker dedicado (`cmd/sandbox-broker` + `internal/sandboxbroker`) que gerencia até **3 containers efêmeros simultâneos** dos workers usando obrigatoriamente o runtime `runsc`. O container do `hermes` **nunca** monta `/var/run/docker.sock`.
- **Hermes Agent + Software Factory (`factory/`) + Holographic**: Coordenação (`architect-lead`), execução (`engineer`), revisão (`reviewer`) e memória local **Holographic** só do Lead em arquivo único SQLite+FTS5+HRR (~20 MB, 100% offline, sem Postgres nem containers extras — liberando RAM no Hub para 3 workers paralelos; os workers não têm memória de longo prazo, [ADR-0009](adr/ADR-0009-lead-only-memory.md)).
- **Factory Housekeeper (opt-in, [ADR-0013](adr/ADR-0013-factory-housekeeper.md))**: com `COMPOSE_PROFILES=housekeeper`, `housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy` e `housekeeper-scheduler` rodam nas redes internas `housekeeper-net` e `housekeeper-ops-net`, e o perfil housekeeper do `sandbox-broker` cria um container runner gVisor efêmero por defeito da factory. Ele trabalha os cards de defeito `DF — …` pela API de defeitos e por um pull request; nunca faz merge, nunca faz deploy e nunca guarda chave de provedor. Veja o [runbook do Housekeeper](runbooks/housekeeper.md).

### 2. Spoke (`4 vCPU / 16 GB / 200 GB`) — CI/CD, GitOps e Workloads

O Spoke executa um cluster **K3s** single-node endurecido, reconciliado pelo **Argo CD App-of-Apps** (`spoke/clusters/main/`):

- **Forgejo (`forge`)**: Forja Git on-premise e Registry OCI privado integrado.
- **Woodpecker CI (`ci`)**: Executor nativo em Kubernetes com **Buildah rootless** em pods `restricted` (zero DinD), impondo portões **GitSecOps** (`gitleaks`, `trivy` FS/imagem/SBOM CycloneDX e promoção imutável `--digestfile`).
- **Envoy Gateway + `cloudflared` (`internal-gateway` vs `public-gateway`)**: Isolamento estrito entre painéis internos privados e rotas públicas opt-in de 1º nível (`app-<nome>.<dominio>`, compatível com o Universal SSL gratuito da Cloudflare). Por padrão (`spoke_public_ingress_mode: "tunnel"`), o `cloudflared` conecta-se outbound à Cloudflare Edge levando tráfego até o `public-gateway` sem expor nenhuma porta HTTP/HTTPS pública no firewall do Spoke.
- **SSH apenas na Tailnet pós-bootstrap**: `./bin/aitown security lockdown-ssh` fecha a porta pública `22/tcp` após validar conectividade `100.x` em `tailscale0`.
- **cert-manager**: Emissão automatizada de certificados TLS via Cloudflare DNS-01, mantendo a porta `80/tcp` fechada.
- **VictoriaMetrics + Grafana (`monitoring`) & Renovate (`renovate`)**: Métricas, painéis internos e atualização contínua de dependências.
- **Namespace `products` & `renovate`**: Hospedagem isolada de produtos publicados (`PSA restricted`) e automação de dependências (`renovate`), enquanto todos os workers da fábrica rodam no Hub via containers gVisor.

## As Quatro Camadas de Controle

1. **Infraestrutura (`terraform/`)**: Provisionamento sem backend remoto (`terraform init -backend=false`), chaves SSH e registros DNS iniciais.
2. **Convergência de Host (`ansible/`)**: Endurecimento de sistema operacional, `nftables` fail-closed + cadeia `DOCKER-USER`, configuração do Docker + gVisor no Hub e K3s endurecido no Spoke.
3. **Stacks e GitOps (`hub/` & `spoke/`)**: Compose pinado por digest no Hub e manifestos Argo CD + NetworkPolicies + Pod Security Admission no Spoke.
4. **CLI Enxuta em Go (`cmd/aitown/` + `internal/`)**: Interface operacional para pré-checagem, provisionamento, segredos SOPS/age por streaming, auditoria de segurança estática/runtime, túneis e operação da fábrica — utilizando saída tabular via `text/tabwriter` e `--json`, sem TUI pesada (Bubble Tea removido).

## Próximos Passos

- [Modelo de Segurança](security-model.md)
- [Guia Rápido](quickstart.md)
- [Referência da CLI](cli-reference.md)
