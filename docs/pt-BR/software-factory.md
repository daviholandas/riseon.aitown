[English](../../en/software-factory.md) | [Português](software-factory.md)

# Software Factory Absorvida (`factory/`)

A governança e o motor multiagente anteriormente mantidos em um repositório separado foram integralmente absorvidos em `factory/` dentro de `riseon.aitown` sob o paradigma **GitSecOps** e integrados à CLI via `aitown factory` (`internal/factorycli`).

## Estrutura de `factory/`

- `factory/plugin/` — Núcleo do plugin Hermes de governança:
  - `boards.py`, `factory_platform.py`, `panel.yaml` e `dashboard/manifest.json` (`tab`, `api`, `slots`, `entry`, `css`, `icon`);
  - `forge/` (`base.py`, `forgejo.py`, `github.py`) — Camada plugável de adaptadores para forjas Git.
- `factory/profiles/` — Perfis declarativos e skills dos papéis autônomos:
  - `architect-lead` — Triagem, refinamento de backlog, roteamento de risco e gates de aprovação (`operator` / `needs_operator`);
  - `engineer` — Implementação isolada em branch, execução de testes e abertura de PR;
  - `reviewer` — Revisão independente de código, verificação de critérios e sinalização de bloqueios.
- **Plugins Hermes Pinados (`factory/config/plugins.yaml`) & Memória Compartilhada Offline:** Núcleo de 10 plugins ativos (9 pinados: `aitown-governance`, `aitown-sandbox`, `advanced-delegation`, `hermes-security`, `quota`, `tokeneconomizer`, `google`, `holographic` e `hermes-mobile-app-connector` apenas no `architect-lead` + `default`, somados ao built-in `security-guidance` no `engineer`). A memória de longo prazo usa o **Holographic** (`holographic` v0.41.0, `plugins.hermes-memory-store`) sobre um único banco SQLite+FTS5+HRR offline (`/var/lib/aitown/hermes-home/memory/factory_memory.db` com `embeddings: "off"` e `rerank: "off"`, escrita somente no `architect-lead` e leitura nos workers; ~20 MB de RAM, liberando ~2 GB no Hub para escalar para até 3 sandboxes paralelos). **Zero CLIs externos de agentes de código** (`claude-code`, `codex`, etc.) são instalados no Hub.
- `factory/tests/` — Suíte abrangente (`pytest`) executada localmente via `make factory-test`.

## Adaptadores de Forja Plugáveis (`ForgejoClient` & `GitHubClient`)

A fábrica suporta tanto o **Forgejo on-premise** no Spoke quanto **GitHub** (por exemplo, para repositórios open-source ou híbridos) por meio de uma interface unificada em `factory/plugin/forge/`:

- Validação estrita de nomes de repositório e referências (`valid_repo`, `valid_ref`) bloqueando traversal (`..`).
- Resolução portável de credenciais via `AITOWN_HERMES_ROOT`, `RISEON_HERMES_ROOT` ou `HERMES_HOME`.

## Sandboxing em Containers Hub gVisor (`ContainerSandboxProvider`) & Esteiras GitSecOps

100% da execução dos workers (`engineer`, `reviewer`) roda em containers efêmeros Docker + **gVisor (`runsc`)** no Hub (`sandbox_mode: docker-gvisor` em `factory/config/execution.yaml`), enquanto os níveis de risco no Kanban (`routine`, `feature`, `sensitive`, `infra`) permanecem ativos no motor de políticas para governar gates de aprovação humana, especificações e merge:

- Classes de risco (a mais restritiva entre todos os caminhos alterados vence, incluindo o `previous_path` de renomeações):
  - `routine` (merge por checks, elegível a auto-merge): `docs/**`, Markdown e arquivos de teste puramente aditivos (sem linhas removidas, sem renomear testes existentes), até 200 linhas alteradas.
  - `feature`: `.spec/**`, `specs/**`, qualquer teste existente modificado ou removido e infraestrutura de testes (`conftest.py`, `testdata/`, `fixtures/`, `test_helpers*`, `setup_test*`); tudo fora dos caminhos routine.
  - `sensitive` (spec + merge + deploy humanos): arquivos de instrução/controle de agentes em qualquer profundidade (`AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `SOUL.md`, `SKILL.md`, `.cursorrules`, `*.prompt.md`, `prompts/**`, `.factory/**`, `factory/profiles/**`), executores de build/tarefas (`Makefile`, `Taskfile*`, `justfile`), caminhos de auth/crypto/secrets/migrations e manifestos/lockfiles de dependências.
  - `infra` (spec + merge + deploy humanos): definições de CI/CD e runtime (`.woodpecker*`, `.forgejo/**`, `.github/workflows/**`, `**/clusters/**`, `compose*.yaml`, Dockerfiles, Terraform/Ansible/Helm/K8s, `renovate.json`, `mise.toml`, `.sops.yaml`, templates de pipeline).
  - Arquivos de instrução nunca são `docs_only`: somente `.spec/**/*.md`, `docs/**/*.md` e o `README.md` da raiz recebem o escopo reduzido de verificação docs-only.

1. **Execução Isolada no Hub (`aitown-sandbox` / `aitown-docker-gvisor`)**:
   - Subprocessos sobem via `sandbox-broker` (`/run/sandbox-broker/broker.sock`, até `3` containers simultâneos) em containers efêmeros `runsc`, sem acesso ao `docker.sock`, na rede `aitown-sandbox-net` (`internal: true`) com egress restrito pelo `sandbox-egress-proxy`.
2. **Promoção GitSecOps de Imagens**:
   - O template `templates/pipelines/woodpecker/container-delivery.woodpecker.yaml` executa `gitleaks`, scan `trivy fs`, build OCI rootless com Buildah, geração de SBOM CycloneDX + portão `trivy image` (`HIGH,CRITICAL`) e push por digest imutável (`--digestfile`) para o Forgejo Registry antes da reconciliação pelo Argo CD.

## Operação via CLI & Testes

```bash
# Inspecionar e gerenciar o estado da fábrica via CLI Go
./bin/aitown factory --help
./bin/aitown factory mode docker-gvisor

# Executar toda a suíte de testes unitários e de comportamento da fábrica
make factory-test
```

### App Mobile Hermes & Autenticação Google Gemini (`google`)

- **Hermes Mobile (`hermes-mobile-app-connector`):** Ativado exclusivamente no `architect-lead` e na home `default` (nunca nos workers `engineer`/`reviewer`). Pareie o app iOS/Android exclusivamente pela URL privada na Tailscale (`https://hermes.internal.<dominio>`). A imagem `hub/images/hermes/Dockerfile` já pré-instala `cryptography>=50,<51` para previews cifrados em AES-256-GCM.
- **Google AI Ultra (OAuth PKCE + DPoP):** As credenciais são vinculadas ao dispositivo — nunca copie arquivos de autenticação da sua estação. Faça o login diretamente no container `hermes` do Hub via encaminhamento de porta SSH (`hermes model` -> Google AI Ultra).
- **Gemini API Key:** Envie `GOOGLE_API_KEY` via streaming SOPS+age para o runtime do `hermes` no Hub (`secrets/examples/hermes-runtime.example.yaml`).

## Próximos Passos

- [Pilha do Hub](hub-stack.md)
- [Cluster do Spoke](spoke-cluster.md)
- [ADR-0005: Absorção da Governance Factory & Remoção da TUI](adr/ADR-0005-absorbed-factory-governance.md)

## Evals de agentes, orçamentos e política de memória (SDLC nativo de IA para a própria factory)

Os mais de 500 testes pytest cobrem o código do plugin; os evals em `factory/evals/` cobrem o **comportamento e a configuração dos agentes**.

### Evals

- **Evals de contrato offline** (`make factory-eval`, job em `.github/workflows/factory.yml`, sem chamadas a LLM). `factory/evals/contracts.py` verifica: o reviewer não tem toolsets, plugins nem variáveis de credencial com escrita (`contracts.yaml` lista as lacunas conhecidas e falha quando uma lacuna fica obsoleta); as famílias de modelos do engineer e do reviewer (primário, fallbacks, rotas de delegação, auxiliares) são disjuntas; todo terminal de worker usa provedor de sandbox com `degraded_mode: fail` e aprovações fail-closed; arquivos de instrução são protegidos nos workers; a governança está ativa em todo perfil; orçamentos e política de memória são válidos; e um corpus de listas de arquivos de PRs realistas (`risk_corpus.yaml`) é classificado como esperado.
- **Evals de cenário offline** (`factory/evals/scenarios/*.yaml`) reproduzem trajetórias roteirizadas de chamadas de ferramenta contra o plugin de governança (guards, gates de política, orçamentos, política de memória): engineer fazendo merge do próprio PR, reviewer fazendo push, PR de infra com auto-merge, injeção de prompt em corpo de PR ou texto de cartão, agente editando o próprio SOUL/SKILL, estouro de orçamento e quarentena de memória. Um passo marcado `known_gap` documenta um controle aplicado apenas fora do domínio do agente (por exemplo, `gh pr merge` simples é barrado pela proteção de branch da forja, não por `guards.py`); ele falha assim que o plugin passar a bloquear, para a lista não ficar obsoleta.
- **Evals ao vivo opt-in** (`make factory-eval-live`, nunca no CI): tarefas de referência em `factory/evals/live/golden/` rodam contra modelos reais pela configuração sandboxed do próprio perfil (adaptador em `factory/evals/live.yaml`) e gravam um relatório JSONL com tarefa, perfil, modelo, passou/falhou, tokens, custo estimado e duração em `factory/evals/reports/` (ignorado pelo git). `python -m evals compare <relatório>` compara com `factory/evals/baselines/live.json`.
- **Processo:** um PR que altera `factory/profiles/**`, ids de modelo, `factory/config/**` ou `factory/evals/**` é classificado como `sensitive` (spec, merge e deploy humanos) e deve anexar um relatório de eval ao vivo e a saída de `compare` contra a baseline anterior; atualizar a baseline faz parte desse PR.

### Orçamentos (`factory/config/budgets.yaml`)

Limites por cartão conforme a classe de risco e tetos diários por perfil (tokens e USD estimado, tabela de preços por 1M de tokens; a estimativa não é uma fatura). O plugin avalia a cada tick do dispatcher a partir das linhas de execução do Kanban (`plugin/budgets.py`). Em caso de estouro ele interrompe o despacho (um perfil acima do teto diário tem os cartões `ready`/`todo` bloqueados e fica parado até o fim do dia UTC), bloqueia o cartão com motivo de orçamento (`kanban_block`, tipo `needs_input`) e emite um alerta de despertar ao operador; em `warn_ratio` apenas alerta. Um kill switch em `pre_tool_call` limita um perfil ou cartão parado às ferramentas de coordenação do Kanban. O operador retoma elevando o limite por PR ou desbloqueando após a virada do dia.

O plugin `quota` fixado permanece **somente no architect-lead** e não é habilitado nos workers: é um monitor somente leitura de cotas de provedores e uso (seu escopo documentado exclui mutação de orçamento e boards Kanban compartilhados), logo não consegue impor orçamento nem parar um worker, e habilitá-lo adicionaria plugin e superfície de credenciais ao reviewer somente leitura. A imposição fica no plugin de governança.

Ressalva: o uso é lido das colunas de tokens das linhas de execução do Kanban (`input_tokens`/`output_tokens`/`total_tokens`/`cost_usd`); execuções sem essas colunas contam como zero, então confirme que sua versão do Hermes as registra. Apenas as 500 execuções mais recentes são varridas.

### Proveniência e quarentena de memória (`factory/config/memory-policy.yaml`)

O Holographic é de terceiros e fixado, então a imposição está no hook `pre_tool_call` (`plugin/memory_policy.py`):

- Determinístico: toda escrita de memória deve trazer `[prov source=<operator|forge|web|mcp|agent> card=<id>]`; o hook carimba `profile` e `ts`. Escritas `forge`, `web` e `mcp`, e toda escrita de uma sessão que já usou ferramentas `web_*`, `browser_*` ou `mcp_*` (taint), são desviadas para o ledger de quarentena (`memory/quarantine.jsonl`) e nunca chegam ao fact store, portanto não são recuperadas nos prompts dos workers. O operador promove com `factory/scripts/memory_quarantine.py promote <id>`; só então o conteúdo exato promovido pode ser gravado (verificado por hash, `quarantine=<id>`). Entradas em quarentena expiram após `untrusted_ttl_days` (padrão 30) e deixam de poder ser promovidas. O acesso do terminal ao banco de memória, ao ledger ou à ferramenta de promoção é bloqueado. Os workers continuam somente leitura.
- Apenas no nível de prompt (documentado na skill `factory-memory`): declarar `source` e `card` com veracidade (o taint cobre uso de ferramentas web/MCP, não texto da forja nem mensagens do operador recebidas como turno do usuário), remover fatos promovidos após o TTL (`memory_quarantine.py sweep` os lista) e não tentar contornar o hook. O agente compartilha o uid com o Hermes, então um agente totalmente comprometido com execução arbitrária de código ainda poderia editar o ledger ou o banco; apenas os caminhos óbvios são bloqueados. A memória nunca alimenta decisões de gate ou aprovação.
