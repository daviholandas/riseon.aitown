[English](../../en/hub-stack.md) | [Português](hub-stack.md)

# Pilha do Hub (Docker Engine + gVisor + Komodo)

O nó **Hub** (`2 vCPU / 8 GB RAM / 100 GB`) hospeda o plano de controle privado, a malha Zero-Trust, a memória dos agentes e a execução isolada da Software Factory em uma arquitetura **100% containerizada** definida em `hub/`.

## Serviços do Hub

| Serviço | Papel | Superfície de Rede |
|---|---|---|
| `headscale` | Servidor de coordenação Tailnet + relay DERP integrado | Público `:443/tcp` (TLS-ALPN-01) e `:3478/udp` (DERP) |
| `caddy` | Proxy reverso privado Tailnet com TLS wildcard (Cloudflare DNS-01) | Somente Tailnet / Loopback (`*.internal.example.com`) |
| `komodo-core` & `komodo-periphery` | Gerenciamento declarativo e monitoramento das stacks Docker do Hub | Privado (Tailnet / Tunnel `:9120`) |
| `sandbox-broker` | Daemon Go privilegiado na medida mínima que orquestra containers gVisor | Socket interno autenticado (nunca público) |
| `hermes` | Agente autônomo + fábrica absorvida (`factory/`) sem acesso ao `docker.sock` | Privado (`:9119` Dashboard / Control Panel) |
| `hindsight` (`hindsight-api` / `hindsight-ui`) + `pgvector` | Memória semântica e banco vetorial PostgreSQL | Rede interna Docker / Privado (`:8888` / `:3001`) |

Todas as imagens do Hub possuem digest imutável verificado em `security/images.lock.yaml` (`sec-hub-compose-digests`).

## Isolamento de Sandboxes com `sandbox-broker` + gVisor (`runsc`)

Para impedir que código gerado por IA ou ferramentas comprometidas dentro do `hermes` controlem o daemon Docker do host:

1. **Ausência Total de `docker.sock` no Hermes**: O container `hermes` não possui montagem de `/var/run/docker.sock` (`sec-hub-hermes-no-docker-sock`).
2. **Mediação pelo `sandbox-broker`**: Solicitações de execução do perfil `DockerGVisorEnvironment` são enviadas ao `sandbox-broker`, que valida:
   - Imagem pertencente à allowlist pinada (`aitown/sandbox-base:1.0.0`);
   - Runtime OCI obrigatório **`runsc` (gVisor)** (`sec-hub-broker-runsc`) com `--systemd-cgroup`;
   - Remoção de capabilities, quotas rígidas (`1.5` vCPU, teto de `2048 MiB` RAM, limite de `512` PIDs) e políticas estritas de bind mount (`sec-broker-policy`);
   - Limpeza automática por TTL ao fim da tarefa ou falha.
3. **Toolchains Multi-Stack (`hub/sandbox/mise.toml`)**: Executando `make hub-toolchains-sync`, o serviço one-shot `sandbox-toolchains-init` popula o volume `/toolchains` com **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK e Java (Temurin JDK)** junto a ajustes compatíveis com gVisor (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent` e caches em `/toolchains/cache/*`).

## Acesso Administrativo Privado

Nenhum painel administrativo do Hub escuta em interfaces públicas:

- Via **Headscale MagicDNS**: acesse diretamente os domínios internos (`*.internal.example.com`) roteados pelo Caddy com TLS válido.
- Via **`aitown tunnel`**: encaminhe portas localmente via SSH autenticado por chave (Hermes `:9119`, Komodo `:9120`, Hindsight API `:8888`, além das portas do Spoke).

## Próximos Passos

- [Cluster do Spoke](spoke-cluster.md)
- [Software Factory Absorvida](software-factory.md)
- [ADR-0002: Hub 100% Containerizado com gVisor e Komodo](adr/ADR-0002-containerized-hub-gvisor-komodo.md)
