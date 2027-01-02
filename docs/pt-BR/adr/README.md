[English](../../en/adr/README.md) | [Português](README.md)

# Registros de Decisão Arquitetural (ADRs)

Este diretório documenta as decisões arquiteturais centrais do **AI Town** (`riseon.aitown`), explicando por que cada fronteira, runtime e tradeoff de segurança foi escolhido para uma fábrica autônoma de software auto-hospedada em duas VPS.

| ADR | Título | Status |
|---|---|---|
| [ADR-0001](ADR-0001-dual-vps-hub-spoke.md) | Separação Dual-VPS Hub & Spoke | Aceito |
| [ADR-0002](ADR-0002-containerized-hub-gvisor-komodo.md) | Hub 100% Containerizado com Docker + gVisor & Komodo | Aceito |
| [ADR-0003](ADR-0003-on-prem-forgejo-woodpecker.md) | Forgejo & Woodpecker CI On-Premise (Backend Kubernetes) | Aceito |
| [ADR-0004](ADR-0004-envoy-gateway-cert-manager-dns01.md) | Isolamento com Envoy Gateway & cert-manager DNS-01 TLS | Aceito |
| [ADR-0005](ADR-0005-absorbed-factory-governance.md) | Absorção da Governance Factory no `riseon.aitown` & Remoção da TUI | Aceito |
| [ADR-0006](ADR-0006-zero-trust-headscale-sops.md) | Malha Privada Zero-Trust via Headscale & SOPS/age Somente na Workstation | Aceito |
| [ADR-0007](ADR-0007-ci-pod-security-and-registry-path.md) | Segurança de Pods de CI, Pool de Build & Caminho de Entrega Dentro do Cluster | Aceito |
| [ADR-0008](ADR-0008-gitops-least-privilege-and-image-admission.md) | Privilégio Mínimo no GitOps, Políticas Reconciliadas, Default-Deny do Plano de Controle & Admissão de Imagens Assinadas | Aceito |
| [ADR-0009](ADR-0009-lead-only-memory.md) | Memória de Longo Prazo só do Lead (Holographic) e Workers sem Memória | Aceito |
| [ADR-0010](ADR-0010-credential-gateway-hermes-egress.md) | Gateway de Credenciais e Bloqueio de Egress do Hermes | Aceito |
| [ADR-0011](ADR-0011-web-research-provenance.md) | Pesquisa Web via Firecrawl com Proveniência de URL | Aceito |
| [ADR-0012](ADR-0012-guided-setup-tui.md) | TUI de Setup Guiado (`aitown configure`) e Configuração Derivada Gerada | Aceito |
| [ADR-0013](ADR-0013-factory-housekeeper.md) | Factory Housekeeper — Agente Ágil via Orca + `omp` (Zero Containers no Hub) | Aceito |
| [ADR-0014](ADR-0014-scoped-instruction-file-write-guard.md) | Guarda Determinística com Escopo para Escrita em Arquivos de Instrução por Workers Headless | Aceito |
| [ADR-0015](ADR-0015-factory-v2.md) | Fábrica V2 | Aceito |
| [ADR-0016](ADR-0016-agent-clis-and-coordinator.md) | Agents em CLIs coordenados pelo Hermes | Aceito |
| [ADR-0017](ADR-0017-pi-replaces-omp.md) | O pi substitui o omp | Aceito |
| [ADR-0018](ADR-0018-react-dashboard.md) | React e TypeScript no painel | Aceito |
| [ADR-0019](ADR-0019-factory-database.md) | Banco SQLite para o estado da fábrica | Aceita |

## Convenção & Nomenclatura

Todos os ADRs são mantidos em paralelo em [English](../../en/adr/README.md) e [Português](README.md) com identificadores e registros de decisão idênticos.
