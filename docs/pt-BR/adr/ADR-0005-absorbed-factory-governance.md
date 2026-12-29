[English](../../en/adr/ADR-0005-absorbed-factory-governance.md) | [Português](ADR-0005-absorbed-factory-governance.md)

# ADR-0005: Absorção da Governance Factory no `riseon.aitown` & Remoção da TUI

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Ciclo de vida da Software Factory, ergonomia da CLI e empacotamento open-source

## Contexto

Anteriormente, o projeto de plugin de governança do Hermes vivia em um repositório separado ao lado do repositório da VPS, embora ambos compartilhassem dependências rígidas em runtime: backends de sandbox, RBAC do K3s (`hermes-observer`), credenciais de forja e automação de workspace. Enquanto isso, a CLI em Go embutia uma TUI interativa pesada em Bubble Tea/Lipgloss que duplicava lógica de status, adicionava dependências de terceiros e era incômoda em fluxos de automação por agentes, SSH e CI. Além disso, nomes pessoais, IPs de servidor fixados em código e referências legadas impediam um lançamento open-source limpo.

## Decisão

1. **Absorver a Software Factory (`factory/`) em `riseon.aitown`:** Co-locar o plugin de governança do Hermes (`factory/plugin/`), perfis de papéis (`architect-lead`, `engineer`, `reviewer`), máquina de estados Kanban/meso-loop, `ForgejoClient`/`GitHubClient`, `ContainerSandboxProvider` (`docker-gvisor`) e sua suíte `pytest` (`make factory-test`), orquestrados via `aitown factory` (`internal/factorycli`).
2. **Substituir a TUI em Bubble Tea por `text/tabwriter` + `--json`:** Remover completamente Bubble Tea/Bubbles/Lipgloss de `go.mod`, reduzindo as dependências Go de terceiros estritamente a `cobra`, `yaml.v3`, `x/crypto` e `x/term`. Entregar saída tabular limpa em terminal (`aitown status`, `--watch`) além de `--json` determinístico para scripts e agentes de IA.
3. **Despersonalização do Zero & Documentação Bilíngue:** Estabelecer `github.com/daviholandas/riseon.aitown` (Apache-2.0) com documentação primária em inglês (`README.md`, `docs/en/`) e espelho 1:1 em português (`README.pt-BR.md`, `docs/pt-BR/`), apoiado por detecção estática de vazamentos (`sec-no-personal-data`).

## Consequências

- **Evolução atômica entre camadas:** Mudanças no `sandbox-broker`, nas políticas K3s do Spoke ou no roteamento do Forgejo podem atualizar `factory/` e seus testes no mesmo commit.
- **Cadeia de suprimentos mínima na CLI Go:** Menos pacotes externos para auditar, compilações mais rápidas entre plataformas e UX de CLI amigável para JSON/tabelas por agentes.
- **Base OSS com nível de portfólio:** Estrutura limpa com verificação em CI sobre ambas as suítes Go e Python (`pytest`).
