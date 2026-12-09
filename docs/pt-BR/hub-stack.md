[English](../../en/hub-stack.md) | [Português](hub-stack.md)

# Pilha do Hub (Docker Engine + gVisor + Komodo)

O nó **Hub** (`2 vCPU / 8 GB RAM / 100 GB`) hospeda o plano de controle privado, a malha Zero-Trust, a memória dos agentes e a execução isolada da Software Factory em uma arquitetura **100% containerizada** definida em `hub/`.

## Serviços do Hub

| Serviço | Papel | Superfície de Rede |
|---|---|---|
| `headscale` | Servidor de coordenação Tailnet + relay DERP integrado | Público `:443/tcp` (TLS-ALPN-01) e `:3478/udp` (DERP) |
| `caddy` | Proxy reverso privado Tailnet com TLS wildcard (Cloudflare DNS-01) | Somente Tailnet / Loopback (`*.internal.example.com`) |
| `komodo-core` & `komodo-periphery` | Gerenciamento declarativo e monitoramento das stacks Docker do Hub | Privado (Tailnet / Tunnel `:9120`) |
| `sandbox-egress-proxy` | Proxy L7 (`cmd/sandbox-egress-proxy`) com allowlist de registries e filtro anti-SSRF (`64m`) | `sandbox-net` + `edge-net` (`:3128`) |
| `sandbox-broker` | Daemon Go privilegiado na medida mínima que orquestra até 3 containers gVisor simultâneos e injeta `HTTP_PROXY` | Socket interno autenticado (nunca público) |
| `hermes` | Agente autônomo + fábrica absorvida (`factory/`) com `cryptography` (Hermes Mobile) e memória local **Holographic** SQLite+FTS5+HRR (~20 MB, 0 containers extras) | Privado (`:9119` via Caddy `https://hermes.internal.<dominio>`) |

Todas as imagens do Hub possuem digest imutável verificado em `security/images.lock.yaml` (`sec-hub-compose-digests`).

## Isolamento de Sandboxes com `sandbox-broker` + gVisor (`runsc`)

Para impedir que código gerado por IA ou ferramentas comprometidas dentro do `hermes` controlem o daemon Docker do host:

1. **Ausência Total de `docker.sock` no Hermes**: O container `hermes` não possui montagem de `/var/run/docker.sock` (`sec-hub-hermes-no-docker-sock`).
2. **Mediação pelo `sandbox-broker`**: Solicitações de execução do perfil `DockerGVisorEnvironment` são enviadas ao `sandbox-broker`, que valida:
   - Imagem pertencente à allowlist pinada (`aitown/sandbox-base:1.0.0`);
   - Runtime OCI obrigatório **`runsc` (gVisor)** (`sec-hub-broker-runsc`) com `--systemd-cgroup`;
   - Remoção de capabilities, quotas rígidas (até `3` workers simultâneos, `1.5` vCPU, teto de `2048 MiB` RAM, limite de `512` PIDs) e políticas estritas de bind mount (`sec-broker-policy`);
   - Limpeza automática por TTL ao fim da tarefa ou falha.
3. **Internet Limitada nas Sandboxes (`sandbox-net` `internal: true` + `sandbox-egress-proxy`)**: A rede Docker `aitown-sandbox-net` opera sem rota direta de saída (`internal: true`). O `sandbox-broker` injeta obrigatoriamente `HTTP_PROXY`/`HTTPS_PROXY` apontando para `aitown-sandbox-egress-proxy:3128` e bloqueia overrides; o proxy permite apenas domínios de registries/Git declarados em `hub/sandbox/egress-allowlist.yaml` com bloqueio anti-DNS-rebinding contra loopback, RFC1918, metadados cloud e Tailnet (salvo hosts explícitos em `allowed_tailnet_hosts`).
4. **Toolchains Multi-Stack (`hub/sandbox/mise.toml`)**: Executando `make hub-toolchains-sync`, o serviço one-shot `sandbox-toolchains-init` popula o volume `/toolchains` com **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK e Java (Temurin JDK)** junto a ajustes compatíveis com gVisor (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent` e caches em `/toolchains/cache/*`). Nenhum CLI externo de coding agent é instalado inicialmente no Hub.

### Endurecimento do broker: isolamento, escopo de exec, timeouts e acesso ao socket

- **Exec/delete somente em sandboxes gerenciadas.** Antes de `exec` ou `DELETE`, o broker inspeciona o alvo e exige o rótulo `aitown.io/managed-by=sandbox-broker` **e** `HostConfig.Runtime == "runsc"`; qualquer outro (`aitown-caddy`, `aitown-komodo-core`, um container rotulado com `runc`, nomes inexistentes) recebe `404 sandbox not found`, para que a API nunca confirme a existência de outros containers. O broker opera sobre o ID completo retornado pelo inspect, e o `workdir` do exec fica confinado a `/workspaces/<task-id>` (id da tarefa vindo do rótulo `aitown.io/task-id`).
- **Workspace por tarefa e toolchains somente leitura.** Cada sandbox monta apenas o próprio subdiretório do volume de workspaces (`VolumeOptions.Subpath`, Engine API 1.45) em `/workspaces/<task-id>`; o broker monta o volume e cria `<task-id>` (uid/gid 1000, modo `0750`) antes, pois o Docker exige que o subpath exista. `/toolchains` é montado **somente leitura**; apenas o perfil `sandbox-toolchains-init` escreve nele. Os caches de build graváveis (`GOCACHE`, `GOPATH`, `CARGO_HOME`, npm/pnpm/uv/bun/nuget/gradle, `MISE_CACHE_DIR`) são redirecionados para um tmpfs privado com limite de tamanho em `/cache` (`BROKER_CACHE_TMPFS_MB`, padrão `1024`) que desaparece junto com a sandbox.
  - **Trade-off:** os caches deixam de ser compartilhados entre tarefas, então cada sandbox baixa de novo o que precisa (via proxy de egress) e a memória do cache conta no limite de memória da sandbox; em troca, uma tarefa não lê nem altera mais o workspace de outra (incluindo plantar `.git/hooks`) nem envenena `/toolchains/shims` para todas as sandboxes futuras. As *instalações* de toolchains (mise, rustup, shims) continuam compartilhadas, porém imutáveis de dentro das sandboxes.
- **Timeouts de exec.** O cliente Docker não tem timeout global (chamadas de controle usam 30 s, create/start 90 s); o exec é limitado por `timeout_seconds` (padrão `BROKER_DEFAULT_EXEC_SECONDS=600`, teto `BROKER_MAX_EXEC_SECONDS=1800`, nunca acima do TTL da sandbox; valores maiores recebem `400`). Como o Docker não tem API para matar exec, o comando é envolvido por `timeout --kill-after=10s <n>s --` do coreutils, que envia TERM e depois KILL ao grupo de processos dentro da sandbox (saída `124`/`137`, `timed_out: true` na resposta). O cliente Python aguarda `timeout + 10 s de kill + 15 s de drenagem + 10 s de margem`.
- **Concorrência.** A checagem do limite e a criação são serializadas por um mutex do broker, e containers `created`/`running`/`restarting`/`paused` contam para `BROKER_MAX_CONCURRENT`.
- **Acesso ao socket sem root.** O broker roda como uid `1000` com `group_add` do GID do socket Docker do host (`DOCKER_GID`, `getent group docker | cut -d: -f3`) e de `BROKER_SOCKET_GID`; ele cria `broker.sock` com modo `0660` e grupo `BROKER_SOCKET_GID` (chgrp para um grupo do qual já é membro não exige `CAP_CHOWN`). O Hermes entra no mesmo grupo via `group_add`. Defina as duas variáveis no `.env` do Hub (veja `hub/.env.example`). O broker também roda com `network_mode: none` e sistema de arquivos raiz somente leitura; ele precisa apenas de `broker.sock` e `docker.sock`.

## Acesso Administrativo Privado

Nenhum painel administrativo do Hub escuta em interfaces públicas:

- Via **Headscale MagicDNS**: acesse diretamente os domínios internos (`*.internal.example.com`) roteados pelo Caddy com TLS válido.
- Via **`aitown tunnel`**: encaminhe portas localmente via SSH autenticado por chave (Hermes `:9119`, Komodo `:9120`, além das portas do Spoke).

## Próximos Passos

- [Cluster do Spoke](spoke-cluster.md)
- [Software Factory Absorvida](software-factory.md)
- [ADR-0002: Hub 100% Containerizado com gVisor e Komodo](adr/ADR-0002-containerized-hub-gvisor-komodo.md)
