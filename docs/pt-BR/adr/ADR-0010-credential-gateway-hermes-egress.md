[English](../../en/adr/ADR-0010-credential-gateway-hermes-egress.md) | [Português](ADR-0010-credential-gateway-hermes-egress.md)

# ADR-0010: Gateway de Credenciais e Bloqueio de Egress do Hermes

> **Nota (V2):** os nós agora se chamam `bright` (VPS 1, antes "Hub") e `handover` (VPS 2, antes "Spoke" ou "nó de produtos"). Este registro mantém os nomes da época.

- **Status:** Aceito
- **Escopo:** `cmd/credential-gateway`, `internal/credgateway`, `hub/credential-gateway/routes.yaml`, `hub/hermes/egress-allowlist.yaml`, `hub/compose.yaml` (`hermes`, `hermes-bootstrap`, `credential-gateway`, `hermes-egress-proxy`, `hermes-net`), `internal/secrets/{secrets.go,gateway.go}`, `internal/security/hubchecks.go` (`sec-hub-hermes-credential-boundary`), `hub/images/hermes/lock.sh`

## Contexto

O container `hermes` roda o Architect Lead, o despachante do Kanban e o gateway do Telegram. Ele lê conteúdo não confiável: issues, diffs de PR, resultados de busca na web, respostas de MCP e mensagens do Telegram. Por isso é preciso presumir uma prompt injection que alcance alguma ferramenta capaz de ler o ambiente ou fazer uma requisição HTTP.

Antes desta decisão, esse container guardava no ambiente:

- todas as chaves de API de LLM (Anthropic, OpenAI, Kilo Code, Google);
- o token do bot do Telegram;
- o token do Woodpecker;
- os três tokens de forge por papel;
- a senha do dashboard.

Ele ficava na `edge-net` com internet irrestrita, então uma única injeção bem-sucedida podia mandar tudo isso para qualquer host. Um bug separado ainda zerava a maioria desses valores: o bloco `environment:` do serviço redeclarava as chaves como `${VAR:-}`, e isso sobrescreve os valores do `env_file` com strings vazias.

O objetivo é que um processo Hermes comprometido tenha o mínimo de credenciais e alcance o mínimo de hosts. Quatro opções foram avaliadas:

| Opção | O que o Hermes passa a guardar | Custo e adequação |
|---|---|---|
| Vault / OpenBao (ou o `secrets:` SecretRef do próprio Hermes para Bitwarden/Vault) | Toda chave, em texto claro no ambiente do processo: o SecretRef resolve o segredo e o injeta no ambiente na inicialização | Chaves de API de LLM são estáticas, então os segredos dinâmicos do Vault não se aplicam. Adiciona um servidor com estado, procedimentos de unseal e backup e RAM num Hub cujos limites já passam da memória física. Muda onde as chaves ficam armazenadas, não quem consegue lê-las; SOPS + age já cobre as chaves em repouso. |
| Proxy de LLM (LiteLLM e similares) | Nenhuma chave de LLM | Coloca toda chave numa aplicação Python grande de terceiros, com sua própria árvore de dependências; o pacote do LiteLLM no PyPI foi comprometido em 2026-03-24. O componente que guarda todas as chaves precisa ser pequeno e revisável. Cobre só APIs de LLM, não Telegram nem Woodpecker. |
| Integração `iron-proxy` do Hermes | Inalterado | Protege os backends de terminal em sandbox do Hermes com um proxy que intercepta TLS, não o processo do Hermes, e exige uma CA de MITM confiada pelos clientes. |
| **Gateway de credenciais no repositório + bloqueio de rede** (escolhida) | Placeholders no lugar das credenciais de chave de API | Cerca de 720 linhas de Go só com stdlib no repositório, revisadas como o proxy de egress; um container a mais (64 MiB). |

## Decisão

1. **Gateway de credenciais** (`cmd/credential-gateway`, `internal/credgateway`). É um proxy reverso com rotas fixas (`hub/credential-gateway/routes.yaml`): `anthropic`, `openai`, `kilocode`, `google`, `telegram` e `woodpecker` (a ADR-0011 acrescenta `firecrawl`, com proveniência de URL).
   - Cada rota tem um upstream `https`, literal ou via `upstream_env` para a URL do Woodpecker na Tailnet. Upstreams com IP literal, userinfo, query ou fragmento são recusados.
   - Cada rota também lista seus métodos permitidos.

   Em toda requisição, o gateway:
   - remove qualquer credencial enviada pelo chamador: os cabeçalhos `Authorization`, `Proxy-Authorization`, `X-Api-Key`, `X-Goog-Api-Key`, `Api-Key` e `Cookie`, os cabeçalhos de encaminhamento e os parâmetros de query `key`, `api_key`, `apikey`, `access_token` e `token`;
   - injeta a credencial real como bearer, como cabeçalho nomeado ou no caminho `/bot<token>/` do Telegram;
   - mascara ecos da credencial nos cabeçalhos e nos corpos em streaming da resposta, e descarta `Set-Cookie`;
   - só disca para endereços públicos. Loopback, RFC 1918, link-local/metadados e CGNAT são recusados, exceto em rota com `tailnet: true`;
   - faz streaming de SSE sem buffer, com limite de corpo e de concorrência;
   - registra uma linha JSON de auditoria sem a credencial (o caminho do Telegram aparece como `/bot***/`).

   Ele recusa `CONNECT`, requisições em forma absoluta e `Upgrade`, então não serve como proxy genérico. As credenciais vêm só do próprio arquivo env (perfil SOPS `hub-credential-gateway`) e são removidas do ambiente do processo depois de carregadas. Uma rota sem credencial responde `503`. O container é somente leitura, não-root, com `cap_drop: ALL`, não publica portas e só é alcançável pela `aitown-hermes-net`.
2. **O Hermes guarda só placeholders.** O `aitown configure secrets apply` deriva o `hermes/credential-gateway.env` a partir do perfil do gateway. Para cada chave configurada, ele escreve:
   - o placeholder `aitown-credential-gateway` (`0:aitown-credential-gateway` para o Telegram);
   - a URL base da rota correspondente (`ANTHROPIC_BASE_URL`, `OPENAI_BASE_URL`, `KILOCODE_BASE_URL`, `MINIMAX_BASE_URL`, `GLM_BASE_URL`, `GEMINI_BASE_URL` ou `FIRECRAWL_API_URL`).

   Uma chave no perfil do gateway sem rota correspondente faz o apply falhar, então nenhuma chave cai silenciosamente no Hermes. Sob `gateway.multiplex_profiles=true` do Hermes, turnos roteados e workers gerenciados descartam as variáveis LLM/Firecrawl do container e leem apenas `<profile>/.env`. Na inicialização do runtime (`hub/images/hermes/entrypoint.sh`, registro do plugin `aitown-governance` e `install_profiles.py sync-gateway-env`), apenas placeholders e URLs internas validadas do gateway para provedores LLM e Firecrawl (nunca segredos reais e nunca `TELEGRAM_BOT_TOKEN` em perfis de worker) são espelhados para o `.env` de cada perfil com permissão `0600`, removendo placeholders obsoletos; `install_profiles.py check` e `aitown smoke` (`factory-profile-routes`) validam a convergência e a resolução das rotas multiplexadas. O instalador da factory aponta o Telegram para o gateway via `platforms.telegram.extra.base_url`/`base_file_url`. O plugin do Woodpecker usa `AITOWN_WOODPECKER_URL=http://aitown-credential-gateway:8080/woodpecker`. Todo segredo do Hermes vem de `env_file`, nunca de `environment:`.
3. **O Hermes não tem rota direta para fora.** Ele está ligado só à `internal-net` e à `aitown-hermes-net`, ambas `internal: true`: sem rota para a internet, para o host ou para a Tailnet. O DNS embutido do Docker não resolve nomes externos ali, o que também fecha o DNS como canal de exfiltração. Ele alcança só dois destinos:
   - o gateway, direto (`NO_PROXY`);
   - o `hermes-egress-proxy`, uma segunda instância do binário auditado `sandbox-egress-proxy` com allowlist própria (`hub/hermes/egress-allowlist.yaml`).

   A allowlist tem domínios sem curinga, cada um com justificativa: os provedores de inferência OAuth, o catálogo de metadados de modelos (`models.dev`), e o host MCP do Lead. (Os buscadores web que só recebem consultas, listados no início, foram substituídos pelo Firecrawl via gateway, ADR-0011.) A Wikipédia fica de fora porque edições anônimas a tornariam um canal público de escrita. O Forgejo entra por `allowed_tailnet_hosts`. IPs crus e endereços privados e de metadados continuam bloqueados.
4. **A instalação é separada da execução.** A instalação de plugins e perfis precisa de GitHub e PyPI e roda no `hermes-bootstrap`: um container de execução única da mesma imagem, na `edge-net`, sem segredo nem arquivo env. O Hermes de runtime só sobe depois que ele termina com sucesso.

   O Hermes de runtime pula o instalador (`AITOWN_SKIP_FACTORY_BOOTSTRAP=1`) e roda com `HERMES_DISABLE_LAZY_INSTALLS=1`. O Hermes ≥ 1.0 instala alguns provedores, plataformas e ferramentas do PyPI no primeiro uso. Por isso os que a factory usa (`anthropic`, `telegram`, `firecrawl`, `mcp`; `ddgs` até a ADR-0011) são travados por hash na imagem pelo `make hermes-lock`.
5. **Garantido pela auditoria.** `sec-hub-hermes-credential-boundary` (Critical) falha se:
   - faltar algum dos três serviços;
   - o Hermes entrar numa rede não interna ou usar `network_mode`;
   - aparecer variável com cara de segredo no `environment:` do Hermes;
   - as variáveis de proxy apontarem para outro lugar que não o `hermes-egress-proxy`;
   - o Hermes carregar o arquivo env do gateway;
   - o gateway for gravável, mantiver capabilities, publicar portas ou montar o `docker.sock`;
   - um upstream de rota não for `https`;
   - a allowlist do Hermes tiver curinga, domínio do GitHub ou conectar diretamente a um host atendido pelo gateway sem `direct_oauth: true` explícito na rota (permitido somente para `anthropic` em `api.anthropic.com` e `google` em `generativelanguage.googleapis.com`, e proibido por `internal/credgateway/config.go` em rotas com `provenance`/fetch, `tailnet` ou `telegram_path`).

   Cada caso tem um teste de mutação.

### Observação somente leitura do Spoke

O gateway também guarda `AITOWN_OBSERVER_TOKEN`, `AITOWN_OBSERVER_CA` e `AITOWN_VM_READ_TOKEN`. A rota `kube` permite caminhos GET exatos de listagem com CA K3s exclusiva. A rota `victoriametrics` permite apenas consultas instantâneas por um usuário separado do vmauth, somente leitura. O Hermes recebe apenas `AITOWN_OBSERVER_URL` e `AITOWN_VICTORIAMETRICS_URL`. Bootstrap e rotação rodam na workstation e persistem perfis criptografados; credenciais do observador nunca são montadas no Hermes.

### Ativação de repositório no Woodpecker (opcional)

A rota opcional `woodpecker-activate` (`POST /woodpecker-activate/activate`) ativa um repositório no Woodpecker CI depois de uma migração. Ela exige um token de admin do Woodpecker, que só o gateway guarda (`AITOWN_WOODPECKER_ADMIN_TOKEN`), e é restrita aos repositórios da organização `AITOWN_WOODPECKER_ACTIVATE_ORG`. A rota somente leitura `woodpecker` não muda. O Hermes recebe apenas `AITOWN_WOODPECKER_ACTIVATE_GATEWAY_URL`: não guarda token, não envia credencial, só aceita essa variável quando ela é exatamente `http://aitown-credential-gateway:8080/woodpecker-activate`, e apenas o Architect Lead pode pedir uma ativação. Uma ativação ausente ou com falha é informada como status e nunca faz a migração falhar.

### Importação de repositório privado

As importações privadas do GitHub usam a instalação conectada do GitHub App como única fonte de autorização dos repositórios. O gateway descobre os repositórios selecionados usando tokens somente de metadados e verifica o acesso atual antes de cada clone, mesmo com token de conteúdo em cache. Bloqueia os repositórios de infraestrutura da plataforma, fixa o endpoint de migração do Forgejo e a organização de destino, e emite tokens somente leitura para um repositório sem devolvê-los ao Hermes ou aos workers. O painel Integrações e a ferramenta do Lead recebem somente um catálogo sanitizado. O comando na workstation `aitown configure integrations github` descobre as instalações e persiste identidade/chave do App em SOPS, sem lista paralela de repositórios. Não migra nem publica; destinos vazios existentes continuam bloqueados para recuperação separada. A imagem do gateway e as rotas devem ser entregues juntas.

## Consequências

- **Positivas:** um processo Hermes comprometido não entrega mais chave de API de LLM, token do Telegram nem token do Woodpecker, e só alcança hosts da allowlist. As chaves ficam num componente pequeno e revisável que só o Hermes alcança.
- **Riscos residuais:**
  - **Os planos por assinatura via OAuth continuam no Hermes.** São o `openai-codex` (ChatGPT), `claude-subscription-directsdk` (Claude Pro/Max em `/var/lib/aitown/hermes-home/claude`), `google-ai-ultra` (Google AI Ultra) e `nous` (Nous Portal). O próprio Hermes renova esses tokens e os guarda no `hermes-home`, então o gateway não consegue injetá-los. As rotas de modo duplo (`anthropic` e `google`) declaram `direct_oauth: true` para que usuários por assinatura direta alcancem `api.anthropic.com` e `generativelanguage.googleapis.com` via `hermes-egress-proxy`, sem relaxar o isolamento de rotas fetch-capable (`api.firecrawl.dev`) nem de outros segredos. Passar esses níveis para chaves de API os colocaria atrás do gateway.
  - **Os tokens de forge por papel e a senha do dashboard continuam no Hermes.** O plugin da factory usa o token do papel em ação dentro do processo e o repassa, por exec, para o sandbox desse papel. A continuação prevista (fase 2) são tokens de capacidade curtos, por sandbox, emitidos pelo broker.
  - **Os hosts da allowlist ainda são canais teóricos de exfiltração.** A lista se limita a hosts cujo conteúdo um atacante não consegue ler de volta, e toda inclusão é uma mudança revisada.
  - **O gateway vira um alvo de alto valor.** Ele guarda toda chave de API em memória; isso é mitigado pelo tamanho reduzido, container somente leitura, nenhuma porta publicada e alcance apenas pela `aitown-hermes-net`.
  - **O mascaramento de ecos é de melhor esforço.** Ele casa os bytes exatos da credencial, não codificações dela.
- **Custo:**
  - um container a mais (64 MiB), mais a instância do proxy (64 MiB);
  - os quatro extras aumentaram a imagem do Hermes (cerca de 2,7 GB com as ferramentas exigidas pelo PM);
  - no Hub, uma mudança de plugins ou perfis passa a ser aplicada por `docker compose up -d`, que roda de novo o `hermes-bootstrap`, e não dentro do container em execução.
- **Verificado localmente** numa stack compose com as imagens reais:
  - o Hermes não teve resposta da internet direta nem resolveu nomes externos;
  - pelo proxy, um host da allowlist respondeu, o GitHub foi recusado e o IP de metadados foi recusado;
  - o ambiente do Hermes continha só placeholders;
  - o resolvedor de provedores do próprio Hermes gerou as URLs base do gateway para Anthropic, OpenAI e Kilo Code;
  - o SDK da Anthropic e o python-telegram-bot, configurados exatamente como o Hermes os configura, chegaram às APIs reais pelo gateway com chaves propositalmente inválidas (`401`/`InvalidToken`), o que comprova roteamento, TLS e injeção;
  - os quatro extras embutidos foram importados sem nenhuma instalação sob demanda;
  - uma busca web via `ddgs` trouxe resultados pelo proxy enquanto Wikipédia, Grokipedia e Startpage foram recusados (antes de a ADR-0011 substituí-la);
  - rotas desconhecidas responderam `404`, rotas não configuradas responderam `503`, e o log de auditoria não continha credencial.
- **Não verificado aqui:** implantação num Hub real, chamadas com chaves válidas e o build das imagens no CI.
