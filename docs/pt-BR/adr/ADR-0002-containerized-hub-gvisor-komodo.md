[English](../../en/adr/ADR-0002-containerized-hub-gvisor-komodo.md) | [Português](ADR-0002-containerized-hub-gvisor-komodo.md)

# ADR-0002: Hub 100% Containerizado com Docker + gVisor & Komodo

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** Runtime do Hub, orquestração de containers e sandboxing de agentes de IA

## Contexto

Historicamente, sandboxes baseadas em `bubblewrap` no host compartilhavam estado de toolchains do hospedeiro e exigiam gerenciamento delicado de sistema de arquivos e ferramentas no host. Além disso, executar componentes de orquestração diretamente como unidades systemd mistas complicava upgrades, rollback e isolamento. Contudo, montar `docker.sock` diretamente dentro do container do agente Hermes concederia controle equivalente a root sobre todo o host caso um prompt ou ferramenta do agente fosse comprometido.

## Decisão

1. **Pilha do Hub 100% Containerizada:** Toda aplicação do Hub (`headscale`, `caddy`, `komodo-core`, `komodo-periphery`, `sandbox-broker`, `sandbox-egress-proxy`, `hermes`) executa como container pinado por digest (`security/images.lock.yaml`), gerenciado declarativamente via Docker Compose e monitorado/operado via **Komodo**, com memória offline da factory via plugin `holographic` (SQLite+FTS5+HRR) dentro de `hermes-home` (só do Architect Lead desde a [ADR-0009](ADR-0009-lead-only-memory.md)).
2. **Sandboxes Intermediadas por Broker com gVisor (`runsc`):** Containers de execução dos agentes rodam sob o runtime kernel em user-space **`runsc` (gVisor)**, e NÃO sob o `runc` padrão.
3. **Zero `docker.sock` no Hermes:** O container `hermes` nunca monta `/var/run/docker.sock`. Em vez disso, todas as chamadas de ciclo de vida de sandbox passam por um socket/API interno autenticado para o **`sandbox-broker`** (`cmd/sandbox-broker` + `internal/sandboxbroker`), que valida imagens permitidas (de `images.lock.yaml`), impõe `Runtime: runsc`, remove capabilities, limita CPU/memória/PIDs, aplica políticas de bind de workspace e impõe TTLs aos containers.

## Consequências

- **Redução da superfície de ataque do kernel:** O gVisor intercepta chamadas de sistema (syscalls) da aplicação em user space, reduzindo drasticamente a exposição a fugas de container vindas de código não confiável gerado por IA em comparação ao `runc` ou `bubblewrap` no host.
- **Menor privilégio para agentes:** Mesmo execução arbitrária de código dentro do `hermes` não consegue inspecionar containers irmãos, alterar regras de firewall do host ou burlar as allowlists do `sandbox-broker`.
- **Sandboxing uniforme em containers:** 100% da execução dos workers (`engineer`, `reviewer`) roda exclusivamente em containers Hub `docker-gvisor` (`runsc`) na rede `aitown-sandbox-net` + `sandbox-egress-proxy`, eliminando RBAC de criação de Pods no Spoke e latência de scheduling em K8s.
