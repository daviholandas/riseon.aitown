[English](../../en/adr/ADR-0001-dual-vps-hub-spoke.md) | [Português](ADR-0001-dual-vps-hub-spoke.md)

# ADR-0001: Separação Dual-VPS Hub & Spoke

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Topologia geral de infraestrutura

## Contexto

Executar agentes autônomos de IA, bancos de memória semântica, runtime de sandbox em container, hospedagem Git, runners de CI, controladores GitOps e workloads de produto em uma única VPS mistura o raio de explosão de builds/execuções não confiáveis com segredos de coordenação e estado de memória, além de sobrecarregar a memória RAM de instâncias modestas. Com dois nós VPS disponíveis (`2 vCPU / 8 GB / 100 GB` e `4 vCPU / 16 GB / 200 GB`), é possível isolar com clareza os planos de controle e de build.

## Decisão

Dividir a plataforma em dois nós fisicamente separados interligados por uma malha criptografada Headscale/WireGuard:

1. **Hub (`2 vCPU / 8 GB / 100 GB`)** — Dedicado ao **plano de controle e cérebro de IA**:
   - Servidor de coordenação Headscale + relay DERP
   - Proxy reverso interno Caddy na Tailnet
   - Gerenciamento de containers Komodo
   - `sandbox-broker` + sandboxes rápidos em Docker/gVisor (`runsc`)
   - Hermes Agent + Software Factory absorvida (`factory/`)
   - Memória offline SQLite+FTS5+HRR da factory (plugin `holographic` dentro de `hermes-home`; só do Architect Lead desde a [ADR-0009](ADR-0009-lead-only-memory.md))
2. **Spoke (`4 vCPU / 16 GB / 200 GB`)** — Dedicado a **CI/CD, GitOps de cluster e hospedagem de workloads**:
   - Cluster K3s single-node gerenciado via Argo CD (`spoke/clusters/main/`)
   - Forgejo (Git + registry de containers OCI)
   - Woodpecker CI (backend Kubernetes com Buildah rootless)
   - Envoy Gateway (`internal-gateway` vs `public-gateway` opt-in) + cert-manager
   - VictoriaMetrics + Grafana + Renovate + namespace isolado `products`

## Consequências

- **Forte isolamento de raio de explosão:** Builds de produtos não confiáveis, Pods de CI Kubernetes e eventuais apps públicos HTTPS residem no Spoke e não conseguem ler diretamente a memória dos agentes nem o estado de orquestração no Hub.
- **Computação dimensionada corretamente:** Builds pesados de CI, overhead do plano de controle Kubernetes e pods de produtos rodam no Spoke de `4 vCPU / 16 GB`, mantendo o Hub de `2 vCPU / 8 GB` determinístico e responsivo.
- **Fronteira de rede explícita:** O tráfego do Hub para o Spoke é estritamente governado por ACLs do Headscale e RBAC Kubernetes somente leitura (`hermes-observer`) ou tokens da API da forja.
