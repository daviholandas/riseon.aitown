[English](../../en/hub-stack.md) | [Português](hub-stack.md)

# Pilha do Hub (Docker Engine + gVisor + Komodo)

O nó **Hub** (`2 vCPU / 8 GB RAM / 100 GB`) hospeda o plano de controle privado, a malha Zero-Trust, a memória dos agentes e a execução isolada da Software Factory em uma arquitetura **100% containerizada** definida em `hub/`.

## Serviços do Hub

| Serviço | Papel | Superfície de Rede |
|---|---|---|
| `headscale` | Servidor de coordenação Tailnet + relay DERP integrado | Público `:443/tcp` (TLS-ALPN-01) e `:3478/udp` (DERP) |
| `caddy` | Proxy reverso privado Tailnet com TLS wildcard (Cloudflare DNS-01) | Somente Tailnet / Loopback (`*.internal.example.com`) |
| `komodo-core` & `komodo-periphery` | Komodo v2: gerenciamento declarativo e monitoramento das stacks Docker do Hub; o Periphery conecta **para fora** no Core e os dois se autenticam com pares de chaves gerados (volume `komodo-keys`, sem passkey) | `internal-net`; UI via Caddy ou `aitown tunnel` |
| `komodo-mongo` | MongoDB do Komodo Core (obrigatório desde o Komodo v2); roda com o usuário `mongodb` da imagem (`999`), `cap_drop: ALL`, `512m` | Somente `internal-net` |
| `sandbox-egress-proxy` | Proxy L7 (`cmd/sandbox-egress-proxy`) com allowlist de registries e filtro anti-SSRF (`64m`) | `sandbox-net` + `edge-net` (`:3128`) |
| `sandbox-broker` | Daemon Go privilegiado na medida mínima que orquestra até 3 containers gVisor simultâneos e injeta `HTTP_PROXY` | Socket interno autenticado (nunca público) |
| `hermes` | Agente autônomo + fábrica absorvida (`factory/`) com `cryptography` (Hermes Mobile), memória local **Holographic** SQLite+FTS5+HRR (~20 MB, 0 containers extras) e binário `/usr/local/bin/claude` fixado por checksum estritamente como cliente de modelo sem estado (`CLAUDE_CONFIG_DIR=/var/lib/aitown/hermes-home/claude`, `1280m`); sem `docker.sock`, guarda **placeholders** no lugar das chaves de API ([ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md)) | Só `internal-net` + `hermes-net` (ambas `internal: true`): sem rota para internet, host ou Tailnet; dashboard `:9119` via Caddy `https://hermes.internal.<dominio>` |
| `credential-gateway` | Injeta as chaves de API de LLM, o token do bot do Telegram e o token do Woodpecker em rotas fixas (`cmd/credential-gateway`, `hub/credential-gateway/routes.yaml`); rootfs somente leitura, não-root `65532`, `cap_drop: ALL`, `64m`; único detentor dessas credenciais | `hermes-net` (`:8080`, sem porta publicada) + `edge-net` |
| `hermes-egress-proxy` | Segunda instância do `sandbox-egress-proxy` para o tráfego do próprio Hermes que não passa pelo gateway (`hub/hermes/egress-allowlist.yaml`) | `hermes-net` + `edge-net` (`:3128`) |
| `hermes-bootstrap` | Execução única do instalador da factory (perfis, plugins do GitHub, dependências de plugins do PyPI) antes de o Hermes subir; mesma imagem do `hermes`, **sem segredos e sem arquivo env** | Somente `edge-net` |

Todas as imagens do Hub possuem digest imutável verificado em `security/images.lock.yaml` (`sec-hub-compose-digests`).

### Serviços de dia 2 (métricas e backups)

| Serviço | Finalidade | Isolamento |
|---|---|---|
| `node-exporter` | Métricas do host Hub + métricas textfile (saúde dos containers, timestamps de backup) em `127.0.0.1:9100` | namespace de rede do host, somente loopback, não-root `65534`, somente leitura, `cap_drop: ALL`, digest fixado; seu único mount é o diretório textfile legível por todos (**sem `docker.sock`, sem bind de `/`**) |
| `vmagent` | coleta o node-exporter e faz `remote_write` para o ingest do Spoke pela Tailnet (`SPOKE_TAILNET_IP:8428`, bearer token de `monitoring/.env`) com `node_role="hub"` | rede do host (alcança `tailscale0`), não-root, somente leitura, fila em tmpfs limitado, digest fixado |
| `backup` (profile `backup`, nunca iniciado por `up`) | cliente restic com digest fixado usado por `aitown-hub-backup` / `aitown-hub-restore-drill` | staging montado somente leitura; root apenas com `DAC_READ_SEARCH`, `CHOWN`, `FOWNER` para que os snapshots preservem os donos dos arquivos; rootfs somente leitura; sem `docker.sock` |

**Por que um timer systemd no host para os backups** (em vez de um serviço compose com agenda própria): uma cópia consistente precisa da API de backup online do SQLite sobre os arquivos dos volumes, e o exporter de saúde dos containers precisa de `docker inspect`; portanto a orquestração pertence ao único componente que legitimamente fala com o Docker — o host. O container restic em si permanece sem privilégios e apenas com rede. Scripts, units e diretórios são instalados pela role Ansible `hub_ops` (`aitown-hub-backup`, `aitown-hub-restore-drill`, `aitown-hub-container-metrics`). Veja os runbooks de [observabilidade](runbooks/observability.md) e [recuperação](runbooks/recovery.md#5-backups).

`DOCKER_GID` / `BROKER_SOCKET_GID` são descobertos automaticamente: o `aitown setup --role hub` lê o grupo `docker` do host e grava ambos em `hub/.env` (`make hub-env-sync` faz o mesmo manualmente; o `aitown configure secrets apply` substitui o `.env`, então reexecute-o depois). O mesmo comando agora executa `make hub-images-pull` (verificação cosign + SLSA de cada digest; exige `AITOWN_REPOSITORY` em `hub/.env`) e sobe a stack com `docker compose up -d --no-build --pull never`. Enquanto o `HUB_TAILNET_IP` não estiver atribuído no host (primeiro boot, antes do `aitown configure tailnet join`), ele sobe só o `headscale` e informa o status `awaiting-tailnet`, porque o Caddy não consegue ligar num endereço que a Tailnet ainda não entregou. O `make hub-images-pull` também baixa as imagens de terceiros pelo digest `sha256` fixado em `hub/compose.yaml` (essas não têm a assinatura verificada). O setup recria o `headscale` à força quando o `hub/headscale/config.yaml` renderizado muda (controlado por `config.yaml.applied`); depois de editar esse arquivo à mão, execute `docker compose -f hub/compose.yaml up -d --force-recreate headscale`.
O bootstrap e o Hermes compartilham `TOKENECONOMIZER_HOME=/var/lib/aitown/hermes-home/.tokeneconomizer` no volume persistente da home. Um checkout em `/home/aitown` pertence ao container descartável de bootstrap e desaparece quando ele termina.


## Cadeia de Suprimentos das Imagens do Hub (build no CI, deploy por digest)

As cinco imagens próprias (`hermes`, `sandbox-base`, `sandbox-broker`, `sandbox-egress-proxy`, `credential-gateway`) **não são construídas no host do Hub**. O workflow `.github/workflows/hub-images.yml` as constrói com buildx e:

- **Pull requests:** build, gate do Trivy (vulnerabilidades `HIGH`/`CRITICAL` com correção disponível e segredos falham o job; exceções somente pelo `.trivyignore.yaml`, com prazo de validade) e artefato SBOM SPDX. Nada é publicado.
- **`main` e tags `v*`:** push para `ghcr.io/<owner>/aitown-<nome>`, mesmo gate do Trivy sobre o digest publicado e, em seguida, assinatura keyless com cosign (GitHub OIDC), com proveniência de build SLSA e atestado de SBOM. Uma imagem que falha no gate nunca é assinada.

O `hub/compose.yaml` as consome como `${AITOWN_IMAGE_PREFIX}/aitown-<nome>@${AITOWN_<NOME>_DIGEST}`. Defina ambos no perfil `hub-core` (`secrets/examples/hub-core.example.yaml`; o `aitown configure secrets apply` substitui o `.env` do Hub por ele), cujos digests zerados são placeholders que nunca podem ser baixados. Copie os digests do resumo do job `publish` da execução do workflow e verifique antes de subir qualquer coisa:

```bash
make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>   # cosign verify + cosign verify-attestation (SLSA) dos cinco digests
make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>   # verifica, baixa (e as imagens de terceiros por digest), marca a base de sandbox como $SANDBOX_BASE_IMAGE
docker compose --env-file hub/.env --env-file /var/lib/aitown/hub-images.env -f hub/compose.yaml up -d   # remova o segundo arquivo se ele não existir
```

A identidade de verificação é `https://github.com/<owner>/<repo>/.github/workflows/hub-images.yml@refs/heads/main` (ou `refs/tags/v*`) com emissor `https://token.actions.githubusercontent.com`. Só o `cosign` é obrigatório, e o role Ansible `hub_ops` o instala no Hub a partir do `security/artifacts.lock.yaml`: o bundle de proveniência que o `hub-images.yml` publica no registry é lido por `cosign verify-attestation --type slsaprovenance1`, que não exige login no GitHub. Onde o `gh` estiver instalado e logado (uma workstation), o alvo também roda `gh attestation verify` contra a API de atestados do GitHub; o `gh` recusa esse comando sem login, então o Hub não o usa. A allowlist do broker e a factory continuam pedindo o alias local `aitown/sandbox-base:1.0.0`; `make hub-images-pull` marca o digest **verificado** com esse nome.

### Digests das imagens fora do SOPS (`/var/lib/aitown/hub-images.env`)

Os valores `AITOWN_*_DIGEST` não são segredos. Eles podem ficar num arquivo do root, `/var/lib/aitown/hub-images.env` (modo `0644`; o caminho pode ser trocado com `AITOWN_IMAGES_ENV_FILE`), de modo que atualizar uma imagem não exige editar o SOPS na workstation. Grave-o no Hub para o commit que você implanta (normalmente o checkout de `/opt/aitown`):

```bash
sudo aitown setup hub-images-sync --rev <SHA de commit com 40 hex>                # use --check-only para verificar sem gravar
```

O comando lê `AITOWN_REPOSITORY` e `AITOWN_IMAGE_PREFIX` de `--hub-env` (padrão `/opt/aitown/hub/.env`, nunca gravado), resolve no registry a tag `sha-<commit>` das cinco imagens e, para cada digest, executa `cosign verify` e `cosign verify-attestation --type slsaprovenance1` com a identidade acima, exigindo também que a proveniência aponte exatamente para esse commit. Só então o arquivo é substituído atomicamente, junto com `AITOWN_IMAGES_REVISION`. Enquanto o CI ainda não publicou alguma imagem, ele informa `waiting_ci` com os nomes que faltam, não grava nada e sai com `0`. Para um registry privado, execute `docker login` (o cosign usa essas credenciais) e defina `AITOWN_REGISTRY_TOKEN` no ambiente para a consulta dos digests.

**Precedência:** um digest em `hub-images.env` vence a mesma variável em `hub/.env`; uma variável ausente nele cai para `hub/.env`, então instalações existentes continuam funcionando sem mudanças. `make hub-images-verify`, `make hub-images-pull`, `make hub-toolchains-sync` e `aitown setup --role hub` aplicam essa ordem. Outros comandos compose, incluindo o timer de backup e a etapa de apply do Housekeeper, ainda leem apenas o `hub/.env`, então mantenha as variáveis de digest nele (elas precisam existir para o compose interpretar o arquivo). Ao subir serviços com `docker compose` à mão, passe os dois arquivos: `docker compose --env-file hub/.env --env-file /var/lib/aitown/hub-images.env -f hub/compose.yaml …`; caso contrário, valem os digests antigos do `hub/.env`.

**Toolchains:** depois do `up`, o `aitown setup --role hub` compara o digest da base de sandbox e o `hub/sandbox/mise.toml` com `/var/lib/aitown/sandbox-toolchains.applied`. Quando algum muda, ele executa `make hub-toolchains-sync` (uma falha reprova o setup) e depois refaz a sondagem de capacidades do executor da Factory dentro do `aitown-hermes` (melhor esforço; uma sondagem pulada aparece no detalhe do setup).

**Desenvolvimento local:** `hub/compose.build.yaml` é um override que constrói as imagens a partir do código-fonte (`make hub-images-build`, ou `docker compose --env-file hub/.env.example -f hub/compose.yaml -f hub/compose.build.yaml build`). Nunca o use no host de produção. `make hub-toolchains-sync` executa o perfil `sandbox-toolchains-init` com a imagem `aitown-sandbox-base` verificada e fixada por digest.

### Conteúdo reproduzível das imagens

- Todo `FROM` é fixado por digest `sha256` (a tag é mantida para o Renovate), espelhado em `security/images.lock.yaml`. As camadas Debian/Alpine também executam `apt-get upgrade` / `apk upgrade` para incluir correções publicadas após o digest da base; o gate do Trivy protege o resultado.
- O Hermes é instalado de `hub/images/hermes/requirements.txt` com `pip install --require-hashes` (versões exatas, todo artefato com hash verificado), e o próprio `hermes-agent` é obtido no commit imutável para o qual a tag da release aponta (`HERMES_AGENT_VERSION` + `HERMES_AGENT_COMMIT`, hoje `v1.0.0`; conferido com `git rev-parse` após o checkout e gravado nos labels da imagem `io.aitown.hermes-agent.{version,commit}`). O upstream bloqueia builds de wheel/sdist fora do Nix e resolve os assets embarcados a partir do layout do código-fonte; por isso ele é instalado em modo **editável** a partir do checkout verificado em `/opt/hermes-agent` (sem `.git`). Como não há `.git`, o build grava o `install-stamp.json` do Hermes com o `write_install_stamp.py` do upstream (versão, commit, `distribution: docker`, `updateMechanism: external`) e o marcador `/etc/hermes/image-provenance.json`: sem o selo o Hermes ≥ 1.0 informa a versão `unknown` e `hermes profile install` recusa os perfis da factory (por causa do `hermes_requires` deles), e o marcador avisa ao Hermes que o sistema de arquivos é uma imagem imutável que ele nunca deve atualizar no lugar.
- O lock é o próprio conjunto de dependências validado pelo Hermes: `make hermes-lock` (`hub/images/hermes/lock.sh`) confere que a tag resolve para o commit fixado, exporta o `uv.lock` do upstream naquele commit como restrições, aplica os `[tool.uv] override-dependencies` dele (por exemplo, o piso de segurança do Pillow), soma o `requirements.in` e trava o resultado com hashes para linux/amd64 CPython 3.14. Pacotes fora do lock do upstream precisam ter pelo menos 3 dias no PyPI, a mesma quarentena que o upstream aplica. Nada do checkout do Hermes é executado.
- **Mantendo o Hermes na última versão:** o Renovate acompanha as tags de release de `NousResearch/hermes-agent` com o datasource `git-tags` (sem precisar de token do GitHub; apenas `vX.Y.Z`, tags canary, rc e de data são ignoradas) e abre um PR revisado que sobe o `HERMES_AGENT_VERSION`. Rode `make hermes-lock` nessa branch: ele fixa o `HERMES_AGENT_COMMIT` no commit para o qual a tag aponta (o `git-tags` informa o objeto da tag anotada, então o Renovate nunca escreve o commit) e regenera o `requirements.txt`; `factory/tests/test_upstream_pins.py` mantém o PR vermelho até os dois registrarem a mesma release. Leia as notas de release em busca de quebras antes do merge e siga o [runbook de upgrades](runbooks/upgrades.md#5-hermes-agent-e-plugins-hermes).
- **Gerenciador de pacotes do Hermes (PM):** o Hermes ≥ 1.0 publica todo plugin pelo próprio PM, e uma instalação Docker precisa trazer o runtime do PM selado na imagem. O build prepara, como a imagem do upstream, as ferramentas fixadas no lock do próprio PM (verificadas por sha256 no download) na store somente leitura `/opt/hermes-runtime/tools` (`HERMES_RUNTIME_DIR`) e o runtime do PM em `/opt/hermes-runtime/pm-runtime`, e registra os dois no selo de instalação. O PM espera uv, node, ffmpeg e ripgrep, então eles são preparados. A etapa final da imagem instala o `libatomic1`, de que o node do PM depende, e o job de CI `build + scan (hermes)` falha se alguma ferramenta preparada não carregar as bibliotecas compartilhadas ou não rodar. O Chromium, opcional, fica de fora, porque o Hermes não roda navegador. npm e pnpm também ficam de fora, junto com o npm/npx embutido no node e o pip do Python do PM:
  - Toda versão do npm traz o tar 7, e a maioria dos avisos do tar 7 só tem correção no tar 8, uma API nova que o npm não carrega. Por isso o gate de scan da imagem não passa com o npm na imagem.
  - Este Hub nunca roda npm nem pnpm: o Hermes não alcança nenhum registry npm, servidores MCP via npx estão desativados por política e o pnpm é uma ferramenta só de build no upstream.
  - O PM reporta `install out of sync (npm: not installed or outdated; pnpm: …)` na inicialização. Nesta imagem esse aviso é esperado e não muda mais nada.
  - As árvores alteradas recebem digests novos do PM. O custo é o tamanho da imagem: cerca de 2,7 GB.
- **Extras opcionais embutidos:** o Hermes ≥ 1.0 distribui provedores, plataformas e backends de ferramentas como extras que o PM instala do PyPI no primeiro uso. O Hermes de runtime não tem rota para o PyPI e roda com `HERMES_DISABLE_LAZY_INSTALLS=1`, então o `lock.sh` trava no `requirements.txt` os extras que a factory usa: `anthropic` (provedor), `telegram` (plataforma do gateway), `firecrawl` (busca e leitura de páginas para todo perfil, via gateway de credenciais) e `mcp` (servidor MCP remoto do Lead). Adicione um extra ali antes de habilitar um provedor, plataforma ou ferramenta que precise dele.
- **Webapp do Hermes no navegador (`dist-webapp`):** o estágio `webapp_builder` executa `node apps/desktop/scripts/build-webapp.mjs` com o `pnpm` verificado do PM em um estágio descartável, copiando apenas o bundle estático compilado (`/opt/hermes-agent/apps/desktop/dist-webapp`) para a imagem final para que nem `npm`/`pnpm` nem `node_modules` entrem no runtime. Antes de o `webapp_builder` derivar de `builder`, a imagem define `defaultEnabled: true` no plugin desktop embutido do Kanban (`apps/desktop/src/plugins/kanban/plugin.tsx`), mantendo os hashes do código-fonte e do recibo de build alinhados para que `/kanban` e os boards fiquem ativos por padrão em todos os navegadores e dispositivos (ainda permitindo desativar explicitamente por navegador). O `factory/config/home.yaml` habilita o listener do Webapp no gateway (`webapp.enabled: true`, `0.0.0.0:9119`, `dashboard.trusted_proxies` restrito aos CIDRs internos do Docker) e `hub/images/hermes/entrypoint.sh` faz a ponte de `HERMES_DASHBOARD_PASSWORD` para o `BasicAuthProvider` do Hermes (usuário padrão `admin`, chave de assinatura persistida em `${HERMES_HOME}/dashboard_auth/basic-signing-secret`), servido via `aitown tunnel` (`http://127.0.0.1:9119`) e Caddy (`https://hermes.internal.<domínio>`).
- **SQLite:** o `libsqlite3` do Debian (3.40.1 no bookworm, 3.46.1 no trixie) tem o [bug de corrupção no reset do WAL](https://sqlite.org/wal.html#walresetbug), corrigido no 3.51.3; com uma biblioteca afetada o Hermes Agent ≥ 1.0 recua para `journal_mode=DELETE`, em que leitores do Kanban e das sessões bloqueiam a cada escrita. A imagem compila o SQLite a partir do tarball autoconf com checksum fixado (`sqlite` em `security/artifacts.lock.yaml`) sobre o mesmo digest base, coloca-o primeiro no caminho do loader para todo processo (o `sqlite3` do Python, o Hermes, os plugins, a memória Holographic) e falha o build se a biblioteca linkada não for ≥ 3.51.3 ou não passar num autoteste de FTS5 trigram, como a própria imagem do upstream faz.
- **Debian trixie:** as imagens do Hermes e do sandbox-base usam as bases slim do Debian 13 (`trixie`); as imagens Go usam Alpine `3.25`.
- **Versão do Python:** a imagem do Hermes roda Python `3.14` (o Hermes suporta `>=3.11,<3.15` e condiciona suas dependências principais ao 3.14), o `.mise.toml` fixa o mesmo `3.14.x` e a matriz de CI da factory testa `3.14` (runtime da imagem) e `3.15` (mais recente suportada) a partir do `factory/uv.lock` versionado.

## Fronteira de Credenciais do Hermes ([ADR-0010](adr/ADR-0010-credential-gateway-hermes-egress.md))

```
                 aitown-hermes-net (internal: true)
 hermes ──────────┬──────────────────────────────┐
 (placeholders)   │ http://aitown-credential-    │ HTTPS_PROXY=http://aitown-hermes-egress-proxy:3128
                  │ gateway:8080/<rota>,         │
                  │ http://aitown-firecrawl:8080 │
                  ▼                              ▼
          credential-gateway             hermes-egress-proxy
          (injeta a chave)               (hub/hermes/egress-allowlist.yaml)
                  │ edge-net                     │ edge-net
                  ▼                              ▼
    api.anthropic.com, api.openai.com,     provedores OAuth, host MCP,
    api.kilo.ai, generativelanguage...,    models.dev, Forgejo
    api.telegram.org, api.firecrawl.dev,
    Woodpecker (Tailnet)
```

- **Placeholders, não chaves.** O `aitown configure secrets apply` deriva o `hermes/credential-gateway.env` do perfil `hub-credential-gateway`. Para cada chave configurada, o Hermes recebe `aitown-credential-gateway` (Telegram: `0:aitown-credential-gateway`) e a URL base da rota dela no gateway: `ANTHROPIC_BASE_URL=…/anthropic`, `OPENAI_BASE_URL=…/openai/v1`, `KILOCODE_BASE_URL=…/kilocode`, `MINIMAX_BASE_URL=…/minimax/anthropic`, `GLM_BASE_URL=…/zai/api/coding/paas/v4`, `GEMINI_BASE_URL=…/google` e `FIRECRAWL_API_URL=http://aitown-firecrawl:8080`. Sob `gateway.multiplex_profiles=true` do Hermes, turnos roteados e workers gerenciados limpam as variáveis LLM/Firecrawl do ambiente do container e leem apenas `<profile>/.env`; na inicialização (`entrypoint.sh`, inicialização do `aitown-governance` e `install_profiles.py sync-gateway-env`), apenas placeholders não secretos e URLs internas validadas do gateway para provedores LLM e Firecrawl (nunca segredos reais e nunca `TELEGRAM_BOT_TOKEN` em perfis de worker) são espelhados para o `.env` de cada perfil, com verificação em `install_profiles.py check` e `aitown smoke` (`factory-profile-routes`). O instalador da factory aponta a plataforma do Telegram para `…/telegram/bot`, e o plugin do Woodpecker usa `…/woodpecker`. O gateway descarta qualquer credencial que o chamador envie e injeta a real.
- **O que o gateway recusa:**
  - rotas desconhecidas (`404`);
  - rotas sem credencial configurada (`503`);
  - métodos fora da lista da rota (`405`);
  - requisições `CONNECT`, em forma absoluta ou com `Upgrade` (`400`);
  - corpos acima de `max_request_body_mb` (`413`);
  - qualquer upstream que resolva para endereço loopback, privado, link-local/metadados ou CGNAT. Só a rota `woodpecker` pode alcançar a Tailnet;
  - caminhos fora da lista `paths` da rota (`404`);
  - requisições ao Firecrawl que falham na proveniência (`400`/`403`).

  Cada requisição vira uma linha JSON de log sem a credencial.
- **Pesquisa web ([ADR-0011](adr/ADR-0011-web-research-provenance.md)):** o `web_search` e o `web_extract` de todo perfil usam o Firecrawl. O `firecrawl-py` descarta o caminho da URL base, então o Hermes chega à rota `firecrawl` do gateway pelo alias de rede `aitown-firecrawl`, com `FIRECRAWL_API_URL=http://aitown-firecrawl:8080`. A rota só permite `/v2/search` e `/v2/scrape`, com campos JSON listados (sem `actions`, `headers` nem `webhook`). Ela só lê uma URL que uma busca na rota devolveu, ou uma página sem query num host de documentação confiável. Qualquer outra responde `403` sem chegar ao Firecrawl, e o gateway registra `provenance denied: <host>`.
- **O que ainda passa pelo proxy de egress:**
  - os provedores por assinatura via OAuth (`openai-codex`, `claude-subscription-directsdk` via `api.anthropic.com`/`platform.claude.com`/`claude.ai`/`claude.com`, `google-ai-ultra` via `oauth2.googleapis.com`/`generativelanguage.googleapis.com` e `nous`), cujos tokens o próprio Hermes renova e guarda no `hermes-home`;
  - o catálogo de metadados `models.dev`;
  - o servidor MCP do Lead;
  - o Forgejo.

  Todo host aparece com justificativa; GitHub e curingas reprovam a auditoria. O proxy registra cada recusa como linha JSON (`docker logs aitown-hermes-egress-proxy`), e é ali que um host faltando aparece.
- **Instalações acontecem antes do runtime, não durante.** O `hermes-bootstrap` roda `install_profiles.py apply` na `edge-net`, sem segredo, e termina; o Hermes só sobe depois que ele dá certo (`service_completed_successfully`). O `docker compose up -d` o executa de novo, então uma mudança em `factory/` é aplicada reimplantando a stack.
- **Auditado:** `sec-hub-hermes-credential-boundary` (veja o [Modelo de Segurança](security-model.md)).

## Isolamento de Sandboxes com `sandbox-broker` + gVisor (`runsc`)

Para impedir que código gerado por IA ou ferramentas comprometidas dentro do `hermes` controlem o daemon Docker do host:

1. **Ausência Total de `docker.sock` no Hermes**: O container `hermes` não possui montagem de `/var/run/docker.sock` (`sec-hub-hermes-no-docker-sock`).
2. **Mediação pelo `sandbox-broker`**: Solicitações de execução do perfil `DockerGVisorEnvironment` são enviadas ao `sandbox-broker`, que valida:
   - Imagem pertencente à allowlist pinada (`aitown/sandbox-base:1.0.0`);
   - Runtime OCI obrigatório **`runsc` (gVisor)** (`sec-hub-broker-runsc`) com `--systemd-cgroup`;
   - Remoção de capabilities, quotas rígidas (até `3` workers simultâneos, `1.5` vCPU, teto de `2048 MiB` RAM, limite de `512` PIDs) e políticas estritas de bind mount (`sec-broker-policy`);
   - Limpeza automática por TTL ao fim da tarefa ou falha.
3. **Internet Limitada nas Sandboxes (`sandbox-net` `internal: true` + `sandbox-egress-proxy`)**: A rede Docker `aitown-sandbox-net` opera sem rota direta de saída (`internal: true`). O `sandbox-broker` injeta obrigatoriamente `HTTP_PROXY`/`HTTPS_PROXY` apontando para `aitown-sandbox-egress-proxy:3128` e bloqueia overrides; o proxy permite apenas domínios de registries/Git declarados em `hub/sandbox/egress-allowlist.yaml` com bloqueio anti-DNS-rebinding contra loopback, RFC1918, metadados cloud e Tailnet (salvo hosts explícitos em `allowed_tailnet_hosts`). Sandboxes gVisor não usam o DNS embutido do Docker numa rede definida pelo usuário, então o broker grava o endereço do proxy na `aitown-sandbox-net` no `/etc/hosts` de cada sandbox (`ExtraHosts`) ao criá-la.
4. **Toolchains Multi-Stack (`hub/sandbox/mise.toml`)**: Executando `make hub-toolchains-sync`, o serviço one-shot `sandbox-toolchains-init` popula o volume `/toolchains` com **Go, Node.js/pnpm/Bun, Python/uv, Rust, .NET SDK e Java (Temurin JDK)** junto a ajustes compatíveis com gVisor (`DOTNET_EnableWriteXorExecute=0`, `JAVA_TOOL_OPTIONS=-XX:MaxRAMPercentage=65.0`, `CARGO_BUILD_JOBS=2`, `GOTMPDIR=/home/agent` e caches graváveis por tarefa). Nenhum CLI externo de coding agent é instalado inicialmente no Hub. O Node.js é provisionado duas vezes, a linha padrão e a linha LTS do Node 22: um worker monta `/toolchains` somente leitura e a allowlist de egress não tem host de download de toolchain, então um contrato que exige `toolchain:node@22` só é atendido quando a imagem já o traz. A primeira entrada fornece o `node` sem versão; um `mise.toml` de projeto em `/workspaces` seleciona a outra sem instalar nada.

### Endurecimento do broker: isolamento, escopo de exec, timeouts e acesso ao socket

- **Exec/delete somente em sandboxes gerenciadas.** Antes de `exec` ou `DELETE`, o broker inspeciona o alvo e exige o rótulo `aitown.io/managed-by=sandbox-broker` **e** `HostConfig.Runtime == "runsc"`; qualquer outro (`aitown-caddy`, `aitown-komodo-core`, um container rotulado com `runc`, nomes inexistentes) recebe `404 sandbox not found`, para que a API nunca confirme a existência de outros containers. O broker opera sobre o ID completo retornado pelo inspect, e o `workdir` do exec fica confinado a `/workspaces/<task-id>` (id da tarefa vindo do rótulo `aitown.io/task-id`).
- **Workspace por tarefa e toolchains somente leitura.** Cada sandbox monta apenas o próprio subdiretório do volume de workspaces (`VolumeOptions.Subpath`, Engine API 1.45) em `/workspaces/<task-id>`; o broker monta o volume e cria `<task-id>` (uid/gid 1000, modo `0750`) antes, pois o Docker exige que o subpath exista. `/toolchains` é montado **somente leitura**; apenas o perfil `sandbox-toolchains-init` escreve nele. Os caches de build graváveis (`GOCACHE`, `GOPATH`, `CARGO_HOME`, npm/pnpm/uv/bun/nuget/gradle, `MISE_CACHE_DIR`) usam `/cache`, uma montagem em disco somente de `<task-id>/.aitown-cache` (modo `0700`) do workspace da tarefa. Isso evita lotar um tmpfs de 1 GiB e contabilizar os pacotes no limite de memória do worker. Os caches persistem com o workspace da tarefa; não têm cota de disco própria, portanto monitore a capacidade do disco do Hub e remova somente caches de tarefas concluídas. `/tmp`, `/var/tmp` e o diretório home continuam em tmpfs com limites. A inicialização instala toolchains em série dentro do limite de memória existente. O SDK .NET 11.0.101 é o padrão; o SDK 10.0.405 permanece disponível para builds legados com seleção explícita.
  - **Trade-off:** os caches deixam de ser compartilhados entre tarefas, então cada tarefa baixa o que precisa pelo proxy de egress e pode reutilizar seu cache em disco numa nova tentativa; em troca, uma tarefa não lê nem altera mais o workspace de outra (incluindo plantar `.git/hooks`) nem envenena `/toolchains/shims` para todas as sandboxes futuras. As *instalações* de toolchains (mise, rustup, shims) continuam compartilhadas, porém imutáveis de dentro das sandboxes.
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
