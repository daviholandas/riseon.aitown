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

### Serviços de dia 2 (métricas e backups)

| Serviço | Finalidade | Isolamento |
|---|---|---|
| `node-exporter` | Métricas do host Hub + métricas textfile (saúde dos containers, timestamps de backup) em `127.0.0.1:9100` | namespace de rede do host, somente loopback, não-root `65534`, somente leitura, `cap_drop: ALL`, digest fixado; seu único mount é o diretório textfile legível por todos (**sem `docker.sock`, sem bind de `/`**) |
| `vmagent` | coleta o node-exporter e faz `remote_write` para o ingest do Spoke pela Tailnet (`SPOKE_TAILNET_IP:8428`, bearer token de `monitoring/.env`) com `node_role="hub"` | rede do host (alcança `tailscale0`), não-root, somente leitura, fila em tmpfs limitado, digest fixado |
| `backup` (profile `backup`, nunca iniciado por `up`) | cliente restic com digest fixado usado por `aitown-hub-backup` / `aitown-hub-restore-drill` | staging montado somente leitura; root apenas com `DAC_READ_SEARCH`, `CHOWN`, `FOWNER` para que os snapshots preservem os donos dos arquivos; rootfs somente leitura; sem `docker.sock` |

**Por que um timer systemd no host para os backups** (em vez de um serviço compose com agenda própria): uma cópia consistente precisa da API de backup online do SQLite sobre os arquivos dos volumes, e o exporter de saúde dos containers precisa de `docker inspect`; portanto a orquestração pertence ao único componente que legitimamente fala com o Docker — o host. O container restic em si permanece sem privilégios e apenas com rede. Scripts, units e diretórios são instalados pela role Ansible `hub_ops` (`aitown-hub-backup`, `aitown-hub-restore-drill`, `aitown-hub-container-metrics`). Veja os runbooks de [observabilidade](runbooks/observability.md) e [recuperação](runbooks/recovery.md#5-backups).

`DOCKER_GID` / `BROKER_SOCKET_GID` são descobertos automaticamente: o `aitown setup --role hub` lê o grupo `docker` do host e grava ambos em `hub/.env` (`make hub-env-sync` faz o mesmo manualmente; o `aitown secrets apply` substitui o `.env`, então reexecute-o depois). O mesmo comando agora executa `make hub-images-pull` (verificação cosign + SLSA de cada digest; exige `AITOWN_REPOSITORY` em `hub/.env`) e sobe a stack com `docker compose up -d --no-build --pull never`.

## Cadeia de Suprimentos das Imagens do Hub (build no CI, deploy por digest)

As quatro imagens próprias (`hermes`, `sandbox-base`, `sandbox-broker`, `sandbox-egress-proxy`) **não são construídas no host do Hub**. O workflow `.github/workflows/hub-images.yml` as constrói com buildx e:

- **Pull requests:** build, gate do Trivy (vulnerabilidades `HIGH`/`CRITICAL` com correção disponível e segredos falham o job; exceções somente pelo `.trivyignore.yaml`, com prazo de validade) e artefato SBOM SPDX. Nada é publicado.
- **`main` e tags `v*`:** push para `ghcr.io/<owner>/aitown-<nome>`, mesmo gate do Trivy sobre o digest publicado e, em seguida, assinatura keyless com cosign (GitHub OIDC), com proveniência de build SLSA e atestado de SBOM. Uma imagem que falha no gate nunca é assinada.

O `hub/compose.yaml` as consome como `${AITOWN_IMAGE_PREFIX}/aitown-<nome>@${AITOWN_<NOME>_DIGEST}` (defina ambos no `.env` do Hub; veja `hub/.env.example`, cujos digests zerados são placeholders que nunca podem ser baixados). Copie os digests do resumo do job `publish` da execução do workflow e verifique antes de subir qualquer coisa:

```bash
make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>   # cosign verify + gh attestation verify dos quatro digests
make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>   # verifica, baixa e marca a base de sandbox como $SANDBOX_BASE_IMAGE
docker compose -f hub/compose.yaml up -d
```

A identidade de verificação é `https://github.com/<owner>/<repo>/.github/workflows/hub-images.yml@refs/heads/main` (ou `refs/tags/v*`) com emissor `https://token.actions.githubusercontent.com`. A allowlist do broker e a factory continuam pedindo o alias local `aitown/sandbox-base:1.0.0`; `make hub-images-pull` marca o digest **verificado** com esse nome.

**Desenvolvimento local:** `hub/compose.build.yaml` é um override que constrói as imagens a partir do código-fonte (`make hub-images-build`, ou `docker compose --env-file hub/.env.example -f hub/compose.yaml -f hub/compose.build.yaml build`). Nunca o use no host de produção. `make hub-toolchains-sync` executa o perfil `sandbox-toolchains-init` com a imagem `aitown-sandbox-base` verificada e fixada por digest.

### Conteúdo reproduzível das imagens

- Todo `FROM` é fixado por digest `sha256` (a tag é mantida para o Renovate), espelhado em `security/images.lock.yaml`. As camadas Debian/Alpine também executam `apt-get upgrade` / `apk upgrade` para incluir correções publicadas após o digest da base; o gate do Trivy protege o resultado.
- O Hermes é instalado de `hub/images/hermes/requirements.txt` com `pip install --require-hashes` (versões exatas, todo artefato com hash verificado), e o próprio `hermes-agent` é obtido em um commit SHA imutável (`HERMES_AGENT_COMMIT`, conferido com `git rev-parse` após o checkout). O upstream bloqueia builds de wheel/sdist fora do Nix e resolve os assets embarcados a partir do layout do código-fonte; por isso ele é instalado em modo **editável** a partir do checkout verificado em `/opt/hermes-agent` (sem `.git`).
- Para atualizar o Hermes: defina o novo commit no Dockerfile, regenere o lock com `uv pip compile <pyproject do hermes nesse commit> hub/images/hermes/requirements.in --generate-hashes --python-platform x86_64-unknown-linux-gnu --python-version 3.14 --no-header -o hub/images/hermes/requirements.txt` e revise o diff. O Renovate intencionalmente não altera esses arquivos.
- **Versão do Python:** a imagem do Hermes roda Python `3.14` (o Hermes suporta `>=3.11,<3.15` e condiciona suas dependências principais ao 3.14), o `.mise.toml` fixa o mesmo `3.14.x` e a matriz de CI da factory testa `3.14` (runtime da imagem) e `3.15` (mais recente suportada) a partir do `factory/uv.lock` versionado.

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
