[English](../../en/adr/ADR-0003-on-prem-forgejo-woodpecker.md) | [Português](ADR-0003-on-prem-forgejo-woodpecker.md)

# ADR-0003: Forgejo & Woodpecker CI On-Premise (Backend Kubernetes)

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Forja de código no Spoke, registry OCI e integração contínua

## Contexto

Anteriormente, todos os repositórios de produto, runners de CI e registries OCI dependiam exclusivamente de plataformas hospedadas externas (GitHub + GHCR). Operar um Spoke dedicado de `4 vCPU / 16 GB` torna viável hospedar Git próprio, armazenamento de imagens OCI e pipelines privadas de CI sem filas externas de runners nem exposição pública de repositórios internos de produto — enquanto a integração externa com o GitHub segue útil para espelhos open-source ou projetos híbridos.

## Decisão

1. **Forgejo (namespace `forge`):** Implantado no Spoke via Argo CD (`spoke/clusters/main/`) para servir tanto repositórios Git privados quanto um registry OCI integrado.
2. **Woodpecker CI (namespace `ci`):** Configurado com o **backend Kubernetes**, eliminando containers privilegiados Docker-in-Docker (`DinD`). Builds de imagens executam via **Buildah rootless** dentro de pods com Pod Security Admission `restricted` e NetworkPolicies `default-deny`.
3. **Camada Plugável de Forja na Factory (`factory/plugin/forge/`):** Substituídas suposições rígidas exclusivas de GitHub no plugin de governança absorvido por uma interface limpa (`ForgejoClient` lado a lado com `GitHubClient`) para que a Factory opere nativamente contra Forgejo on-premise ou GitHub conforme a configuração do quadro do projeto.

## Consequências

- **Zero DinD privilegiado:** Remover Docker-in-Docker elimina vetores de escape de container entre jobs de CI e adere estritamente ao PSA `restricted` do K3s.
- **Ciclo completo de entrega privado:** Agentes podem criar branches, abrir PRs, disparar builds Buildah, publicar artefatos OCI no Forgejo Registry e promover implantações no Argo CD inteiramente dentro da Tailnet privada.
- **Portabilidade open-source:** Contribuidores externos ou fluxos híbridos ainda podem optar pelo GitHub através da interface unificada de adaptadores `forge/`.
