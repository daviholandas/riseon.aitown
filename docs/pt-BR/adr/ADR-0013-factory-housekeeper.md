[English](../../en/adr/ADR-0013-factory-housekeeper.md) | [Português](ADR-0013-factory-housekeeper.md)

# ADR-0013: Housekeeper da Factory — Runner omp Efêmero e Isolado no Hub para Defeitos da Factory

- **Status:** Aceito (implementado, opt-in; verificação no Hub real pendente)
- **Escopo:** `factory/housekeeper/{api,poller,runner}/` (API de defeitos, poller, runner com renderizador de tarefa e playbooks), `factory/plugin/housekeeper_client.py`, `hub/compose.yaml` (profile `housekeeper`: `housekeeper-api`, `housekeeper-poller`, `housekeeper-gateway`, `housekeeper-egress-proxy`, `housekeeper-scheduler`), `hub/housekeeper/`, `hub/images/{housekeeper,housekeeper-hub}/`, `internal/sandboxbroker` (perfil housekeeper), `internal/housekeeper`, `cmd/housekeeper-scheduler`, `internal/secrets`, `internal/security`, `cmd/aitown/housekeeper_ops.go` (os comandos da workstation), `factory/plugin/{__init__,boards,decisions,telegram_ui,tools}.py`, `factory/plugin/desktop/plugin.js`, `.github/workflows/hub-images.yml`, `security/images.lock.yaml`, `secrets/examples/`, `docs/{en,pt-BR}/{software-factory,security-model,architecture,hub-stack}.md`, `docs/{en,pt-BR}/runbooks/{secrets,housekeeper}.md`

## Contexto

### O que existe hoje (verificado neste repositório)

Quando um cartão de produto para por uma causa de escopo da factory (`needs_capability`, `needs_credential`, `worker_failure`, `transient` reincidente, `policy_conflict`), `route_factory_defects` faz upsert de um cartão `DF — …` por fingerprint no board `factory` e vincula os cartões de produto afetados uma única vez (`factory/plugin/gates_and_blockers.py`, também `factory/plugin/decisions.py`). O cartão pede uma correção outside-in: uma mudança no `riseon.aitown` (plugin, perfis, toolchains de sandbox, allowlists de egress, políticas do Spoke) ou em credenciais, aplicada de fora da factory em execução.

Concluir um cartão de defeito **não** retoma por si só os cartões de produto afetados. `recover_blocked_cards` só retoma um cartão de escopo factory depois que o cartão de defeito está `done` e, para conflitos de capacidade e de política, só depois de um probe de capacidade pronto; antes de qualquer destravamento os requisitos do próprio cartão são reverificados com um probe ao vivo do repositório, e sem um handle do Kanban nenhum defeito pode ser provado concluído (`factory/plugin/gates_and_blockers.py`, `factory/plugin/decisions.py`). Esse gate existente continua sendo o único caminho que retoma cartões de produto.

Por design, nenhum agente da factory pode agir nesses cartões:

- o despachante e o meso-loop pulam o board `factory` (`factory/plugin/__init__.py`, `factory/plugin/meso_loop.py`), e `route_factory_defects` retorna imediatamente quando o board em vista é o `factory`;
- o container `hermes` do Hub não consegue mudar a factory: monta `../factory` em somente leitura, não tem `docker.sock`, fica em `internal-net` e `hermes-net` (ambas `internal: true`) e não guarda nenhuma credencial real de provedor — as chaves de LLM, o token do bot do Telegram e o token do Woodpecker vivem no `credential-gateway`, que as injeta em rotas de upstream fixas (ADR-0010, `hub/compose.yaml`, `hub/credential-gateway/routes.yaml`).

O Hub já roda containers de worker efêmeros e isolados: o `sandbox-broker` é o único componente além do Komodo que detém `docker.sock`, e cria sandboxes sob uma política fixa — somente `runsc` (gVisor), uma única imagem allowlistada, `cap_drop: ALL`, rootfs somente leitura, scratch em tmpfs, uma rede de sandbox interna sem rota direta para fora, egress apenas pelo `sandbox-egress-proxy` contra uma allowlist de registros de pacotes, subcaminhos de workspace por tarefa, TTL com reaping, e tetos de concorrência, memória, CPUs, PIDs e tempo de exec (`internal/sandboxbroker/policy.go`, `internal/sandboxbroker/server.go`, `hub/compose.yaml`, `hub/sandbox/egress-allowlist.yaml`). Ele também recusa nomes de ambiente em formato de credencial (`*_API_KEY`, `TELEGRAM`, `WOODPECKER`, `ADMIN`, `APP_PRIVATE`, `DASHBOARD_PASSWORD`, …), de modo que um sandbox criado por ele não pode receber o token do bot nem uma chave de LLM por nome.

Hoje todo defeito espera pelo operador.

### Opções avaliadas

| Opção | Adequação |
|---|---|
| Novo agente Hermes dentro do container `hermes` do Hub | Precisaria de acesso de escrita à factory, direitos de deploy e redes de saída: exatamente as capacidades que a ADR-0010 remove do Hermes. Seria também um agente editando os próprios guardrails de dentro da caixa que deveria contê-lo. |
| omp na workstation, por um terminal Orca e um bot do Telegram | Outside-in, mas exige uma sessão interativa de longa duração, um terminal Orca e a workstation online. Rejeitada: o housekeeper não pode depender do Orca nem de uma máquina do operador. |
| Hermes efêmero no Spoke, como CronJob do Kubernetes | Substituída pela decisão do operador. Coloca um runner no Spoke, compete com os builds de produto por CI e admissão de imagens, depende de premissas não verificadas de Tailscale/Headscale e Pod Security, e paga um Pod por tick do agendamento mesmo com a fila vazia. |
| **Container omp efêmero e isolado no Hub, criado por um scheduler confiável** (escolhida) | Um container de curta duração por tarefa, no Hub onde o estado do defeito já vive, sem runner no Spoke e sem dependência do Orca. O container é criado e recolhido por um componente confiável, nunca pelo agente, e alcança a factory viva do Hub apenas pelos caminhos protegidos existentes. |

Para o board, GitHub Projects/Issues foi rejeitado: duplicaria o estado que o board `factory` já possui (deduplicação por fingerprint, gerações de reincidência, recuperação) e publicaria evidências de defeito fora das regras de acesso do próprio repositório. Note que a evidência de branch e pull request é visível para quem consegue ler o forge que hospeda `riseon.aitown`; a visibilidade desse forge é uma questão do S0, não uma premissa desta ADR.

## Objetivos

O housekeeper existe para encurtar o tempo entre um cartão de defeito e uma correção revisada e verificada, e para fazer isso a um custo limitado e medido. Os objetivos são:

- **Agilidade.** Uma tarefa por execução: o scheduler admite no máximo um defeito, inicia um container efêmero e o destrói quando a execução termina. Sem sessão de longa duração, sem esvaziar fila, sem lote de vários defeitos.
- **Eficiência.** Uma imagem de runner leve e um contexto enxuto: apenas o defeito redigido, o playbook da sua categoria e o resumo do gate do repositório entram na execução; sem memória de longo prazo (ADR-0009) e sem transcrição carregada entre execuções. Tamanho da imagem, tamanho do contexto, tempo de parede, tokens e custo são medidos por execução e reportados; nenhum alvo de tamanho ou de velocidade é comprometido antes da medição.
- **Sem dependência do Orca.** A execução é uma invocação não interativa e one-shot do `omp` em um container, sem multiplexador de terminal, sem workstation e sem aprovação interativa (verificado contra o omp 19.8.2, veja Decisões resolvidas).
- **Tetos limitados e configuráveis.** Tempo de parede, tokens, custo, concorrência, TTL de lease, tentativas por fingerprint e leases por dia são configuração, não constantes. Todo valor é calibrado pelo benchmark da §8; os números desta ADR são padrões iniciais, não compromissos.
- **Verificação barata.** Testes e builds pesados são adiados para a CI do Spoke quando ela está disponível. Uma execução só pode rodar verificações focadas no Hub quando o scheduler as admite como seguras (§3). Uma execução nunca afirma uma correção verificada quando as verificações exigidas não rodaram.
- **Admissão, não otimismo.** O scheduler verifica a folga de recursos do Hub e a prioridade dos workers antes de cada execução e adia com falha fechada quando elas não são atendidas.
- **Sem gate humano permanente e obrigatório de encerramento.** O encerramento é uma solicitação verificada no servidor; um humano é exigido apenas para os gates da §1 e onde a API não consegue verificar a evidência fora de banda.

## Achados do S0

### Verificados neste repositório

1. **Existe um caminho confiável de ciclo de vida de containers no Hub.** O `sandbox-broker` detém `docker.sock`, impõe `runsc`, uma única imagem allowlistada, `cap_drop: ALL`, rootfs somente leitura, rede de sandbox interna, egress apenas via `sandbox-egress-proxy`, subcaminhos de workspace por tarefa, reaping por TTL, e os tetos `BROKER_MAX_CONCURRENT=3`, 2 GiB, 1,5 vCPU, 512 PIDs, TTL 3600 s, exec 600 s padrão / 1800 s máx (`internal/sandboxbroker/policy.go`, `internal/sandboxbroker/server.go`, `hub/compose.yaml`). O comentário da política padrão descreve um VPS de Hub de 8 GB. O housekeeper roda dentro desse broker como um segundo perfil de política servido separadamente (veja Decisões resolvidas).
2. **O egress de sandbox é apenas para registros de pacotes.** `hub/sandbox/egress-allowlist.yaml` permite os registros de Go, Node, Python, Rust, .NET e Java e nada mais por padrão; `github.com`, `api.github.com`, `raw.githubusercontent.com` e release assets **não** são permitidos, e `allowed_tailnet_hosts` está vazio. Um container do housekeeper, portanto, não tem hoje caminho para um forge nem para um endpoint de LLM; qualquer caminho desses é uma mudança deliberada e revisada.
3. **Nomes em formato de credencial são recusados no ambiente do sandbox.** `internal/sandboxbroker/policy.go` bloqueia `*_API_KEY`, `AITOWN_*_LEAD_TOKEN`, `ADMIN`, `APP_TOKEN`, `APP_PRIVATE`, `WOODPECKER`, `TELEGRAM` e `DASHBOARD_PASSWORD`, então um container criado pelo broker não pode receber o token do bot nem uma chave de provedor pelo ambiente.
4. **O Hermes é confinado e sem credenciais.** Sem `docker.sock`, `../factory` em somente leitura, apenas redes internas, placeholders e valores `*_BASE_URL` apontando para o `credential-gateway` (ADR-0010, `hub/compose.yaml`).
5. **O gateway de credenciais injeta em upstreams fixos.** O chamador nunca escolhe o host, headers de credencial do chamador são descartados, faixas privadas/loopback/link-local/metadados são recusadas, a Tailnet só é usada onde a rota define `tailnet: true`, e uma credencial não definida responde `503` (`hub/credential-gateway/routes.yaml`). Não existe hoje rota para o housekeeper.
6. **As imagens do Hub são construídas, escaneadas, assinadas e fixadas por digest.** `.github/workflows/hub-images.yml` publica no GHCR por digest com gate do Trivy e cosign keyless; `security/images.lock.yaml` é referenciado por `aitown security audit --static`; `hub/compose.yaml` puxa toda imagem do Hub por digest.
7. **As métricas do próprio Hub vêm de um componente confiável do host.** O `node-exporter` lê um diretório textfile escrito por um timer systemd do host (role ansible `hub_ops`), descrito em `hub/compose.yaml` como o único componente autorizado a falar com o Docker para métricas de dia 2. As métricas de execução precisam ser produzidas por componentes confiáveis, não pelo container do agente.
8. **O acesso ao Kanban é in-process e `hermes-home` não é neutro.** O adaptador da factory alcança o Kanban pelos módulos in-process `hermes_cli.kanban_db*` com `HERMES_HOME` fixado (`factory/plugin/boards.py`), e `hub/compose.yaml` aponta `CLAUDE_CONFIG_DIR` para dentro de `hermes-home`. Um segundo escritor no mesmo banco do Kanban não está verificado como seguro, e uma montagem em leitura e escrita de `hermes-home` exporia credenciais e sessões do Hermes.

### Decisões resolvidas

As precondições que o S0 deixou em aberto foram decididas como abaixo; cada uma mantém seu padrão de falha fechada onde o sistema real não pode confirmar a entrada.

| Tema | Resolução |
|---|---|
| omp não interativo | Modo print one-shot: `omp -p --no-session --mode json --max-time <s> --max-cost <usd> --output-schema <arquivo> --no-tools --tools read,grep,glob,edit,write,bash,ast_grep,task`, com a tarefa passada como arquivo, sem TTY e sem aprovador interativo. Verificado contra o omp 19.8.2: saída `3` significa teto de custo atingido e `4`, violação de schema. O resultado de uma execução é lido da API de defeitos, nunca do código de saída. |
| Empacotamento do omp | Um binário de release fixado (`security/artifacts.lock.yaml`) em `hub/images/housekeeper/`, junto de `git`, Python e um `pytest` com hashes travados; não é construída sobre a imagem do Hermes. O `hub-images.yml` a constrói, escaneia e assina, e a testa como não-root, somente leitura, sem rede e com `cap_drop: ALL`. |
| Caminho de credencial do omp | Um `models.yml` descartável substitui a URL base de cada um dos dois provedores (`HOUSEKEEPER_MINIMAX_BASE_URL`, `HOUSEKEEPER_ZAI_BASE_URL`) pela rota correspondente do `housekeeper-gateway` e fixa uma chave placeholder, verificado contra o omp 19.8.2. As chaves dos provedores, dedicadas e com orçamento, uma por provedor, ficam só nessa segunda instância do gateway. Nenhuma chave de LLM entra no runner. |
| Provedores de LLM e perfil do omp | Exatamente dois provedores, MiniMax (provedor omp `minimax-code`) e Z.ai (`zai`): um modelo primário em um e um fallback no outro, por padrão `minimax-code/MiniMax-M4` e `zai/glm-5.4`, definidos com `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FALLBACK_MODEL`. Esses modelos **não têm benchmark por trás** e devem ser escolhidos por medição (§8). Uma única fonte, `factory/housekeeper/runner/housekeeper_runner/profile.py`, renderiza tanto o perfil omp do runner quanto o overlay do operador na workstation: papéis `default`, `smol` e `tiny` com cadeias de fallback para o outro provedor (nunca o mesmo modelo duas vezes), `maxRetries` 3 e `maxDelayMs` 30000, prewalk desligado porque não existe modelo juiz nativo para esses provedores, `edit.mode: replace`, compactação `shake` e depois `soft` a 120000 tokens, as ferramentas acima com um subagente `explorer` personalizado somente leitura no modelo barato e os agentes embutidos desabilitados, e `ast_edit`, `lsp` e `eval` desligados. O runner não passa `--offline` (ele desabilita o fallback entre provedores) nem `--model`. Modelos que o omp chama por `/chat/completions`, ou que não têm preço no catálogo e portanto o `--max-cost` não conseguiria contá-los, são recusados. O `internal/housekeeper/omp_e2e_test.go` executa um omp real contra as rotas reais do gateway com um upstream falso local (rotas, injeção de Bearer, o placeholder nunca saindo do runner, fallback diante de erro retentável, `--max-cost` interrompendo com saída `3`). Detalhes: [§8 do runbook do housekeeper](../runbooks/housekeeper.md#8-o-perfil-do-omp). |
| Hospedagem da API de defeitos | Opção A: um serviço separado `housekeeper-api` (Python stdlib, SQLite em modo WAL) que nunca escreve no banco do Kanban e não monta `hermes-home` nem `docker.sock`. A opção B não foi seguida. |
| Caminho de dados do Kanban | Sem volume compartilhado. O plugin da factory, o único escritor do Kanban, envia um snapshot redigido dos cards `DF — …` abertos, drena e confirma as intenções enfileiradas e reporta transições do operador, tudo com o token de writer. O cliente é um no-op silencioso, a menos que `AITOWN_HOUSEKEEPER_API_URL` e `HOUSEKEEPER_WRITER_TOKEN` estejam definidos. |
| Scheduler | Um segundo perfil nomeado `housekeeper` do `sandbox-broker`, servido em socket próprio compartilhado apenas com o scheduler (imagem, rede, limites e `runsc` fixos; cria, aguarda e recolhe em execução única), mais um serviço separado sem docker, `cmd/housekeeper-scheduler`, que decide a admissão: folga lida do host, recusa enquanto qualquer sandbox de produto estiver ativo, concorrência, tetos e estado de pausa da API. Limites são política, nunca campos da requisição. |
| Caminho de rede | Redes `housekeeper-net` e `housekeeper-ops-net` (ambas `internal: true`); um segundo gateway de credenciais com exatamente duas rotas de LLM, `minimax` e `zai` (Bearer injetado, somente `POST` no caminho exato `/v1/messages`); um segundo proxy de egress (`hub/housekeeper/egress-allowlist.yaml`: GitHub e os registries Go e Python). As allowlists do Hermes e dos sandboxes não mudam. |
| Forge, checks e fechamento | O forge é o GitHub. O token do runner só empurra branches e abre pull requests. Um token opcional somente leitura permite à API verificar o merge e os checks do commit de merge fora de banda; sem ele, um fechamento por mudança no repositório é rejeitado e entregue ao operador. Uma correção que exige deploy também exige um `applied` do operador e um gancho de liveness cujo padrão é "não consigo verificar". O runner reexecuta sozinho apenas checks focados da allowlist; checks pesados ficam com o CI. |
| Canal do Telegram | Long polling, sem porta de entrada, sem webhook. O poller só avança o offset depois que a API confirmou a atualização. |
| Canal do operador sem o bot | `aitown housekeeper status\|defects\|pause\|resume\|handoff\|retry\|applied` e `aitown housekeeper work <defect-id>`, executados na workstation do operador. Cada comando abre um port-forward SSH de curta duração até o endereço do container da API em `aitown-housekeeper-ops-net`, então a API continua sem ser publicada. As chamadas de controle usam o token de escopo poller e o brief somente leitura do `work` o token de escopo agent, ambos dos perfis SOPS descriptografados da workstation e nunca em argumento, no ambiente nem em log. As chamadas levam `source: workstation`. O `work` renderiza a mesma tarefa do runner, entrega o defeito primeiro para que o runner não o pegue e inicia o omp interativo com o login do próprio operador na MiniMax e na Z.ai: sem gateway, sem sandbox. |
| Tetos | Configuração com padrões iniciais, não compromissos: a API concede no máximo 3 leases por fingerprint e 12 por dia com 1 lease concorrente; o perfil do broker limita uma execução a 900 s de tempo do omp, USD 2,0, TTL de container de 1200 s, 2 GiB, 1 CPU e 256 PIDs; o scheduler roda a cada 120 s e aplica pisos de folga. Seguem não validados até existir o benchmark do §8. |

### Ainda não verificado em um Hub real

Tudo acima é coberto apenas por testes unitários e verificações estáticas. Estes itens precisam de um Hub real antes de confiar no housekeeper:

- um container runner criado pelo perfil do broker sob gVisor (`runsc`) em um host Docker real, incluindo a rede com hosts fixados;
- folga do Hub com workers de produto e Hermes rodando, e o custo medido de uma execução;
- a demonstração de proteção de branch do §1: um push e um merge com a credencial do runner precisam ser ambos recusados (`aitown configure housekeeper protect --live` a executa em uma branch descartável protegida com o mesmo payload e nunca escreve na branch padrão; ainda não foi executada contra um repositório real);
- a janela de retenção de atualizações do Telegram;
- o benchmark de omp contra o Hermes e das escolhas de modelo (§8);
- os comandos da workstation: eles pressupõem que o host do Hub roteia para a rede Docker `aitown-housekeeper-ops-net`, o que não foi testado;
- o perfil omp contra o container e os provedores reais: se o `--max-cost` conta o gasto dos subagentes `explorer`, se a MiniMax e a Z.ai aceitam os valores de `anthropic-beta` que o omp envia, e o `ast_grep` dentro do container;
- o comportamento concorrente do plugin escritor: aplicar intenções no banco do Kanban enquanto o dispatcher do Hermes roda.

## Decisão

### 1. Papéis, capacidades e gates

O housekeeper diagnostica um defeito, prepara a correção em uma branch, abre um pull request no `riseon.aitown`, adia a verificação pesada para a CI, reverifica a causa onde consegue e **solicita** o encerramento com evidência. Os gates abaixo não dependem de o agente obedecer instruções.

| Gate | Mecanismo | O que precisa valer, e o que precisa ser verificado |
|---|---|---|
| Merge protegido | Uma credencial de forge escopada para push de branch, abertura de pull request e leitura de checks, sem permissão de merge, de administração nem de workflow. | Essas permissões **não** proíbem por si só um merge. O gate é configuração do repositório: proteção de branch no branch padrão com revisão obrigatória e checks obrigatórios, a credencial fora de toda lista de bypass, e revisão por `CODEOWNERS` nos caminhos protegidos. O S1 precisa demonstrar que um push e um merge no branch padrão com essa credencial falham; se algum funcionar, o runner não é habilitado (falha fechada). **Modo de dono único:** a credencial pode ser o próprio token fine-grained do dono do repositório (`Contents` e `Pull requests` em leitura e escrita, sem `Administration`), porque o GitHub informa o papel da conta, não o escopo do token, então uma checagem de papel não consegue recusar utilmente o token de um dono. Sondas de capacidade a substituem: os endpoints `hooks` e `protection` do branch padrão precisam responder `403` ou `404` para o token, e a criação de ref com SHA falso do token somente leitura também; um token clássico em uma conta `admin` ou `maintain` continua recusado. Nesse modo o push continua demonstrado como recusado, mas o merge é um achado registrado, não uma garantia: a conta do token pode fazer o merge do próprio pull request assim que os checks obrigatórios passarem. O GitHub proíbe o autor de aprovar o próprio pull request, então a aprovação obrigatória padrão é 0 (um pull request continua obrigatório, com checks estritos, aplicação para administradores, sem force push, sem exclusão e sem bypass); o operador faz o merge manualmente e o código do runner nunca chama um endpoint de merge. Uma conta de máquina separada ou um GitHub App restaura um gate de merge técnico. |
| Ciclo de vida de host e container | O container do agente é criado, limitado e recolhido por um scheduler confiável. | O agente nunca detém `docker.sock`, nunca fala com o Komodo, nunca monta caminho do host e não pode pedir os próprios privilégios. A especificação do container é fixada pela política do scheduler: `runsc`, `cap_drop: ALL`, rootfs somente leitura, não-root, sem `hermes-home`, sem chave age, rede interna com allowlist de egress explícita. O S3 precisa mostrar que uma execução não consegue ampliar os próprios limites. |
| Credenciais | O agente não tem chave age nem acesso administrativo a nenhum provedor. | Defeitos `needs_credential` terminam em um checklist do operador e um handoff. |
| Ações destrutivas e deploy | O agente não tem acesso de escrita a SSH, Komodo, Argo CD ou Kubernetes. | Mudanças no Hub e no Spoke são aplicadas pelo operador pelos caminhos existentes. |
| Override do operador | O operador pode retomar qualquer defeito a qualquer momento. | Um `handoff` ou `retry` do operador revoga um lease vivo incrementando sua versão de fencing, e qualquer transição do operador feita pelo bot existente do Hub precisa invalidar o lease do housekeeper para aquele cartão (S2). |

`CODEOWNERS` atribui ao operador `factory/housekeeper/**`, `hub/images/housekeeper/**`, os caminhos de política do scheduler e do broker, `hub/credential-gateway/**`, `hub/sandbox/egress-allowlist.yaml`, `hub/compose.yaml`, `.github/**` e todo caminho de política do Spoke que o housekeeper possa propor mudar. Um pull request que toque esses caminhos nunca é apresentado como pronto pelo housekeeper; ele faz o handoff do cartão.

Não existe exigência permanente de que um humano confirme todo encerramento. O encerramento é verificado no servidor (§2); um humano é exigido apenas para os gates acima e onde a API não consegue verificar a evidência fora de banda.

### 2. API de defeitos

A API de defeitos é o único canal entre o runner e o estado da factory no Hub. A opção (A) foi implementada; a opção (B) fica apenas como a alternativa que ambas precisavam satisfazer com o mesmo contrato:

- **(A) um serviço separado no Hub** (`housekeeper-api`) que é dono do seu estado e nunca escreve no banco do Kanban; ou
- **(B) uma rota de plugin do Hermes dentro do processo Hermes existente**, se o S1 verificar que um plugin consegue registrar rotas de token exatas e um provedor de credencial de máquina. O runner também não pode receber uma sessão do dashboard nessa opção.

Contrato, idêntico para ambas:

**Transporte e autenticação.** JSON sobre HTTP em uma rede interna do Hub alcançável apenas pelo container do runner, pelo poller e pelos componentes do próprio Hub. A API não é publicada no Caddy, na Tailnet nem em nenhum listener público. Somente `Authorization: Bearer <token>`; tokens nunca são aceitos em query string. Se TLS é exigido dentro dessa rede é decisão do S1; o padrão de falha fechada é não publicar fora do Hub. Três credenciais mutuamente distintas, cada uma revogável de forma independente e cada uma escopada no servidor:

| Credencial | Quem guarda | Pode fazer |
|---|---|---|
| token do agente | o container do runner | ler defeitos, tomar e liberar leases, comentar, fazer handoff, solicitar encerramento |
| token do poller (canal do operador) | `poller` | ler a lista de defeitos, registrar input do operador, pausar e retomar |
| token do writer | o plugin da factory dentro do container `hermes` do Hub | ler as intents de Kanban enfileiradas e confirmá-las |

A API guarda apenas digests SHA-256 dos tokens (valores aleatórios de ≥256 bits, comparação em tempo constante). Um token de um escopo é rejeitado em toda rota de outro escopo; o token do agente não alcança as rotas de input do operador, de controle ou do writer, e o token do poller não faz lease, comentário, handoff nem encerramento.

**Estado e escrita única.** Lease, fencing, idempotência, tetos, estado de pausa, adiamentos e solicitações de encerramento vivem em um armazenamento durável de propriedade exclusiva da API (seu próprio volume, escrita única, transacional — por exemplo SQLite com `BEGIN IMMEDIATE` e WAL). A API nunca escreve no banco do Kanban. Mutações no Kanban (comentários, a transição de encerramento) são enfileiradas como **intents** e aplicadas pelo plugin da factory dentro do container Hermes, o escritor único existente, por meio de `boards._HermesKanbanAdapter`; a API reporta o defeito como `pending_apply` até a intent ser confirmada. Leituras vêm de uma visão somente leitura dos dados do Kanban publicada por esse plugin ou de uma montagem escopada à subárvore do Kanban — nunca de uma montagem em leitura e escrita de `hermes-home` (achado 8 do S0).

**Lease transacional com fencing.** `POST /v1/defects/{id}/lease` adquire o lease em uma única transação e retorna `{run_id, version, expires_at}`, onde `version` é um token de fencing monotonicamente crescente por defeito e `expires_at` vem do relógio do servidor. Toda requisição mutante carrega `run_id` e `lease_version`; uma requisição cuja versão não é a atual é rejeitada com `409`, de modo que uma execução cujo lease expirou e foi assumido não consegue escrever. Um comentário `checkpoint` renova o lease apenas para a versão atual. Comentários no cartão são replicação de auditoria escrita depois do commit da transação; nunca são lidos de volta como estado, e qualquer divergência é reconciliada reescrevendo o marcador. Um lease nunca é derivado de uma lista de comentários.

**Idempotência.** Toda requisição mutante carrega `idempotency_key`. A API armazena `(idempotency_key, rota, defect_id)` com um digest da requisição e da resposta; um replay retorna a resposta armazenada, e a mesma chave com payload diferente retorna `409`. O input do operador é adicionalmente idempotente por `update_id` do Telegram.

**Autorização humana, provada de forma independente do agente.** Um chamador não confiável pode afirmar qualquer id de usuário do Telegram, então um id de usuário informado no corpo da requisição nunca prova nada. Ações do operador vindas do Telegram chegam à API apenas pelo poller, que é determinístico, não tem LLM, nunca executa texto fornecido pelo agente e lê as atualizações do próprio Telegram (§5). A API exige o token do poller, toma a identidade do registro que o poller fez da atualização que ele buscou — chat id, user id, `update_id` —, confere essa identidade contra uma allowlist de operadores guardada no próprio segredo e registra `update_id`, o id de usuário e a ação. O poller não expõe nenhuma interface que aceite atualizações fornecidas por um chamador. O input do operador do qual um encerramento depende — um `applied` para uma mudança que exigiu ação humana — precisa chegar por esse caminho (ou pela origem workstation abaixo) e ser registrado no defeito antes da solicitação de encerramento que se apoia nele.

**Origem workstation.** O operador também pode agir da própria workstation (`aitown housekeeper …`, §5). Essas chamadas levam `source: workstation`, usam o token de escopo poller e continuam sendo conferidas contra a mesma allowlist; a API grava a origem junto da entrada do operador, e o comentário do cartão ganha uma linha `[source=workstation]`. Duas regras mantêm as origens separadas: um `update_id` de workstation precisa ser no mínimo 2^40 e um do Telegram não pode usar essa faixa, então os dois não colidem na tabela de deduplicação compartilhada. A troca é explícita: aqui a identidade é afirmada por um cliente que guarda o token do poller, não observada pelo poller, então a prova é a posse desse token (descriptografável só com a chave age do operador) mais conhecer um user id da allowlist. O token do agente continua sem alcançar essas rotas.

**A identidade do cartão não muda.** O housekeeper não cria cartões e nunca edita título, responsável, fingerprint, corpo, geração ou vínculos de afetados de um cartão de defeito; `is_factory_defect_card` continua verdadeiro e o responsável continua `architect-lead`. Ele apenas adiciona comentários e, quando as condições de encerramento se cumprem, aplica a transição de operador existente pelo plugin.

| Método e caminho | agente | poller | writer | Semântica |
|---|---|---|---|---|
| `GET /v1/defects` | sim | sim | não | `{paused, defects: [Defect]}` com cartões `DF — …` abertos, mais novos primeiro |
| `GET /v1/defects/{id}` | sim | não | não | `Defect` mais `body`, `comments[]` redigidos e `affected[].blocked_reason` |
| `POST /v1/defects/{id}/lease` `{run_id, ttl_s, idempotency_key}` | sim | não | não | `200 {lease}`; `409` quando outra execução detém um lease vivo; `423` quando a factory está pausada, o cartão está em handoff ou um teto foi atingido; `ttl_s` ≤ o teto de TTL do scheduler |
| `DELETE /v1/defects/{id}/lease` `{run_id, lease_version, idempotency_key}` | sim | não | não | libera um lease detido por `run_id` na `lease_version` |
| `POST /v1/defects/{id}/comments` `{run_id, lease_version, idempotency_key, kind, text, next_check_after?}` | sim | não | não | `kind` é `progress` ou `checkpoint`; `text` ≤ o teto de tamanho configurado, tratado como não confiável e redigido no servidor; exige o lease atual; um `checkpoint` o renova |
| `POST /v1/defects/{id}/handoff` `{run_id, lease_version, idempotency_key, reason}` | sim | não | não | devolve o cartão ao fluxo do operador e descarta o lease |
| `POST /v1/defects/{id}/close` `{run_id, lease_version, idempotency_key, evidence}` | sim | não | não | registra uma **solicitação de encerramento**; nunca transiciona o cartão por si só (abaixo) |
| `POST /v1/defects/{id}/operator-input` `{update_id, telegram_user_id, action, text?, source?}` | não | sim | não | `action` ∈ `retry`, `handoff`, `applied`, `note`; `handoff` e `retry` revogam um lease vivo; `source` ∈ `telegram` (padrão), `workstation`; com `telegram` a identidade é a que o poller observou, não a que o chamador afirma |
| `POST /v1/control` `{update_id, telegram_user_id, action, source?}` | não | sim | não | `action` ∈ `pause`, `resume`; persistido no armazenamento da API |
| `GET /v1/intents` / `POST /v1/intents/{id}/ack` | não | não | sim | o plugin drena as intents de Kanban enfileiradas e confirma cada uma |

`Defect` = `{id, title, status, fingerprint, generation, category, cause, owner, source_board, affected: [{board, id}], lease: {run_id, version, expires_at} | null, handoff: bool, attempts: int, attempt_cap: int, next_check_after: int | null, deferred: {reason, at} | null, closure_request: {request_id, state, evidence_digest, created_at} | null, operator_inputs: [{update_id, action, telegram_user_id, source, at}], apply_state: "synced" | "pending_apply"}`.

**Encerrar é uma solicitação, não uma afirmação.** `POST …/close` registra a solicitação e a valida no servidor; o cartão só é transicionado quando todas as condições abaixo se cumprem, e caso contrário a solicitação é rejeitada e o defeito vai para handoff.

- a evidência corresponde à categoria do defeito. Uma mudança de repositório é evidenciada por `pr_url` e `merge_sha` (40 hex) mais `reverification`; uma correção de credencial, política ou operação **não** tem pull request nem merge SHA — exigir um tornaria esses defeitos incuráveis — e é evidenciada por `reverification`, mais o `applied` do operador quando a correção exigiu ação humana. Um tipo de evidência que não pertence à categoria é `422`;
- **uma execução nunca afirma verificação que não tem.** Evidência que afirma checks aprovados só é aceita quando a API confirma os checks exigidos fora de banda. Se os checks exigidos não rodaram, ou a CI estava indisponível, ou uma verificação focada foi recusada pelo scheduler, a execução reporta a correção como não verificada e a solicitação de encerramento é rejeitada — o defeito vai para handoff com a evidência anexada, não é encerrado;
- o merge, quando alegado, é verificado **fora de banda** pela API com uma credencial de forge somente leitura que ela mesma guarda. Se essa credencial não estiver provisionada, a solicitação não pode ser encerrada pelo agente e o operador encerra o cartão pelo fluxo existente;
- uma mudança que exige deploy só é encerrada depois de um `applied` do operador registrado pelo handler confiável **e** de uma verificação fora de banda de que a mudança está no ar. Se a API não consegue fazer essa verificação, ela falha fechada: sem encerramento, handoff;
- a transição é aplicada pelo plugin como a transição de operador existente, com a execução solicitante registrada como ator e, quando o encerramento se apoiou em um input do operador, esse input registrado junto. A API nunca toca em cartões de produto; `recover_blocked_cards` os retoma sob os próprios gates.

Regras do lado do servidor, aplicadas seja o que for que o cliente peça:

- **Teto de tentativas:** no máximo `HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT` leases por fingerprint, contados entre gerações no armazenamento durável, de modo que o housekeeper nunca repete a própria regressão. Nenhuma mudança no roteador é necessária e nenhuma é feita. O valor é configuração calibrada na §8.
- **Teto diário:** no máximo `HOUSEKEEPER_MAX_LEASES_PER_DAY` leases por dia. Configuração, calibrada na §8.
- **Redação e texto não confiável:** todo comentário, notificação e payload de tarefa passa pela mesma redação da evidência de defeito; caracteres de controle são removidos e tamanhos são limitados por configuração.
- **Pausa:** enquanto pausada, nenhum lease é concedido.
- **Adiamento:** um defeito que o scheduler recusou por folga ou prioridade é registrado como adiado com motivo e `next_check_after`; um defeito adiado nunca é reportado como trabalhado.

Marcadores no cartão (comentários no cartão de defeito, escritos após o commit, apenas auditoria):

| Marcador | Escrito por |
|---|---|
| `[housekeeper-lease=<run_id>@<unix_expiry>#<version>]` | `lease` |
| `[housekeeper-checkpoint=<run_id>]` (opcionalmente `next_check_after=<unix>`) | `comments` com `kind=checkpoint` |
| `[housekeeper-input=<update_id>:<action>]` | `operator-input` (a entrada vinda da workstation acrescenta uma linha `[source=workstation]`) |
| `[housekeeper-handoff=<run_id>]` | `handoff` |
| `[housekeeper-close-request=<request_id>]` / `[housekeeper-closed=<request_id>@<merge_sha>]` | solicitação de `close` / encerramento aplicado |

### 3. Runner: um container omp efêmero e isolado no Hub

**Scheduler confiável.** Um componente fora do agente decide se uma execução acontece, cria o container e o recolhe. Ele não tem LLM, não é alcançável pelo agente para nada além da solicitação de início documentada, e nunca aceita limites vindos de parâmetros fornecidos pelo agente. O `sandbox-broker` existente é estendido com um perfil de housekeeper servido separadamente, e a admissão fica em um scheduler dedicado sem docker (`cmd/housekeeper-scheduler`); sem imagem configurada nenhum container é criado.

**Admissão, falha fechada.** Antes de cada execução o scheduler verifica, apenas a partir de fontes confiáveis:

- folga de recursos do Hub — CPU, memória e disco medidos no host contra pisos configurados, não contra um Hub presumidamente ocioso; entrada ilegível adia a execução;
- prioridade dos workers — o housekeeper cede aos sandboxes de workers de produto; quando o trabalho de produto está ativo no limite de prioridade ou acima dele, a execução é adiada;
- concorrência — no máximo `HOUSEKEEPER_MAX_CONCURRENT` containers de housekeeper, e nunca acima do teto geral de sandboxes do Hub;
- estado de pausa e tetos vindos da API.

Se qualquer verificação falhar, nenhum container é criado, o defeito é registrado como adiado com o motivo, e nada é afirmado. Adiamento é um resultado normal, não um erro a ser repetido em laço.

**Isolamento.** O container é criado sob uma política fixa: `runsc` (gVisor), `cap_drop: ALL`, `no-new-privileges`, rootfs somente leitura com scratch em tmpfs, usuário não-root, sem `docker.sock`, sem bind mounts do host, sem `hermes-home`, sem chave age, sem acesso ao Komodo, e uma rede sem rota para `internal-net` nem `hermes-net` — apenas a API de defeitos, o forge e os dois endpoints de LLM (MiniMax e Z.ai) pelo gateway de credenciais, mais os registros de pacotes que a allowlist existente já permite. A allowlist de egress e a tabela de rotas do gateway são estendidas apenas por mudança revisada, host a host, cada um com justificativa (achados 2 e 5 do S0). Uma regra genérica "TCP 443 para endereços públicos" não é aceitável.

**Uma tarefa por execução.** O scheduler seleciona no máximo um defeito candidato — aberto, sem lease vivo, sem handoff, abaixo dos tetos, `next_check_after` decorrido, factory não pausada —, renderiza o arquivo de tarefa a partir do payload redigido e inicia o container. A execução toma o lease, busca o defeito, trabalha a tarefa e libera o lease a menos que um encerramento tenha sido aplicado ou o cartão esteja em handoff. O resultado é lido do estado da API e do cartão, nunca do código de saída do processo.

**Orçamentos.** Tempo de parede, tokens, custo e iterações de ferramenta são limitados por configuração e impostos fora do agente sempre que o omp não puder impor por si: o TTL e o teto de exec do scheduler, os limites de memória/CPU/PIDs do container, e credenciais de LLM dedicadas, uma por provedor, cada uma com orçamento duro no respectivo provedor. O gasto é contabilizado pela API de uso do provedor ou pelos registros do próprio gateway; o gasto autodeclarado pelo agente nunca é confiável. Todo teto é reportado junto da execução e recalibrado pela §8.

**Política de verificação.** Testes e builds pesados são adiados para a CI do Spoke quando ela está disponível; a execução publica a branch e deixa a CI decidir. Uma execução só pode rodar verificações focadas dentro do próprio container quando o scheduler as admite como seguras: tempo de parede e memória limitados, nenhuma rede além da allowlist, nenhuma operação privilegiada, nenhuma escrita fora do workspace da tarefa. Quando os checks exigidos estão indisponíveis, a execução reporta a correção como não verificada e faz handoff; ela nunca afirma que uma correção está verificada.

**Desmontagem.** O container é removido no encerramento e no TTL; o reaping é responsabilidade do scheduler e precisa ser observável. Um container vazado é um defeito do scheduler, não uma condição de runtime a contornar.

**Limites existentes do Hub, inalterados.** O housekeeper roda dentro dos tetos de sandbox existentes do Hub; ele não eleva `BROKER_MAX_CONCURRENT`, nem os limites de memória, CPU ou PIDs dos workers de produto. Se o Hub não consegue hospedar uma execução dentro desses tetos, a execução é adiada.

### 4. Runtime do housekeeper (`factory/housekeeper/`)

- **Renderização de tarefa:** o arquivo de tarefa é construído a partir do payload redigido do defeito, do playbook da sua categoria e do gate de qualidade do repositório de `AGENTS.md`. Nada mais entra no contexto por padrão; sem memória de longo prazo (ADR-0009), sem transcrição carregada entre execuções. O tamanho do contexto é medido por execução.
- **Playbooks:** um por categoria de defeito, curtos e específicos. Descrevem o caminho de correção e a evidência que a API vai exigir; não concedem capacidades.
- **Ferramentas:** as ferramentas de defeito sobre a API com o token do agente, mais as ferramentas de repositório e shell às quais o omp é restrito. Pode reaproveitar as verificações determinísticas de `factory/plugin/guards.py` onde elas se aplicam a uma execução isolada; limites de capacidade e validação da API continuam sendo os controles primários.
- **Não instalado no Hermes do Hub:** nenhum perfil nem plugin do Hermes é adicionado para o housekeeper; `factory/config/profiles.yaml` e `factory/config/plugins.yaml` — os dois registros que `factory/scripts/install_profiles.py` lê — permanecem inalterados para todo perfil do Hub.
- **Nome de branch:** `housekeeper/<defect-id>`. Tudo o que é escrito em uma branch ou pull request é redigido antes.
- **Imagem:** `hub/images/housekeeper/Dockerfile` constrói um runner leve — omp mais `git` e a toolchain mínima que a tarefa precisa — e não pode ser layered sobre a imagem do Hermes (cerca de 2,7 GB segundo a ADR-0010). Segue o caminho de entrega existente do Hub: construída em `.github/workflows/hub-images.yml`, escaneada, assinada, fixada por digest em `hub/compose.yaml` e registrada em `security/images.lock.yaml`. Seu tamanho é medido e reportado; nenhum alvo de tamanho é comprometido antes da medição.
- **Gasto de LLM:** credenciais de provedor dedicadas, uma chave da MiniMax e uma da Z.ai, cada uma com orçamento duro definido no respectivo provedor, guardadas pelo segundo gateway de credenciais e não pelo container. O acesso segue as regras existentes do gateway — upstream fixo, credencial injetada no servidor, headers de credencial do chamador descartados, faixas privadas recusadas — em exatamente duas rotas (`hub/housekeeper/gateway-routes.yaml`). Uma cadeia de modelos é um primário em um provedor e um fallback no outro, então as duas chaves são obrigatórias.
- **Perfil do omp:** as configurações do omp do runner, a lista de ferramentas e o subagente `explorer` somente leitura vêm de um único perfil (veja as Decisões resolvidas), também renderizado para o omp do próprio operador em uma workstation.
- **Uso na workstation:** `aitown housekeeper work <defect-id>` executa a mesma tarefa na máquina do operador (veja as Decisões resolvidas); as garantias do runner (isolamento, orçamento, gateway) não valem para essa sessão, limitada apenas pelo operador e pelos planos dele nos provedores.

### 5. Bot do Telegram AITown Housekeeper

O operador cria um bot dedicado, **AITown Housekeeper**, pelo BotFather; este é um passo manual em `docs/en/runbooks/secrets.md`. Somente o `poller` guarda seu token.

O bot é independente do agente:

- o poller é um componente determinístico separado, sem LLM; nunca executa texto fornecido pelo agente e nunca renderiza texto do agente como comando, como destino de link ou como payload de callback;
- lê as atualizações do próprio Telegram (long polling; sem porta de entrada, sem webhook por padrão) e só confirma um offset de atualização depois de a API confirmar o recebimento;
- roda em uma rede que o container do agente não alcança, e o token do bot nunca está no ambiente nem nas montagens do agente — a política de ambiente do broker já recusa nomes `TELEGRAM*` (achado 3 do S0);
- nenhum webhook é usado; se algum dia for adicionado, ele precisa ser verificado contra um token secreto do Telegram e essa capacidade verificada antes, não presumida.

Comandos: `/status`, `/defects`, `/pause`, `/resume`, `/retry <id>`, `/handoff <id>`, `/applied <id>`. As notificações usam templates fixos e botões de ação fixos. As mesmas ações existem sem o bot como `aitown housekeeper status|defects|pause|resume|handoff|retry|applied` na workstation do operador, por um port-forward SSH até a API não publicada (§2, Origem workstation).

O input é processado na próxima execução admitida, então o atraso é o intervalo do agendamento, o resultado da admissão e a duração da execução atual; não é um limite fixo. O Telegram mantém atualizações pendentes apenas por uma janela finita (a confirmar no S0), então inputs enviados durante uma indisponibilidade longa podem ser perdidos e o operador os reenvia.

O bot da factory no Hub mantém seu papel nos boards de produto. Um cartão de defeito com lease vivo do housekeeper é exibido como **"Being handled by the Housekeeper"**, sem botões de aprovação, em `telegram_ui.py`, na fila de atenção em `decisions.py` e na Torre de Controle do desktop; o estado do lease é lido da API, não de comentários. Um cartão em handoff, um cartão adiado ou um cujo lease expirou volta ao fluxo normal do operador. O `/factory approve` do operador continua sendo um override e invalida o lease.

### 6. Segredos (perfis SOPS)

| Perfil | Destino | Chaves |
|---|---|---|
| `hub-housekeeper-api` | arquivo de env da API de defeitos | `HOUSEKEEPER_AGENT_TOKEN_SHA256`, `HOUSEKEEPER_POLLER_TOKEN_SHA256`, `HOUSEKEEPER_WRITER_TOKEN_SHA256`, `HOUSEKEEPER_OPERATOR_USER_IDS`, a configuração de tetos e orçamentos, e a credencial de forge somente leitura quando a verificação de merge fora de banda estiver habilitada |
| `hub-housekeeper-writer` | container `hermes` do Hub | `HOUSEKEEPER_WRITER_TOKEN` |
| `hub-housekeeper-poller` | container do poller | `TELEGRAM_BOT_TOKEN`, `TELEGRAM_OPERATOR_CHAT_ID`, `TELEGRAM_OPERATOR_USER_IDS`, `HOUSEKEEPER_POLLER_TOKEN` |
| `hub-housekeeper-agent` | container do runner | `HOUSEKEEPER_AGENT_TOKEN` e a credencial de forge escopada para push de branch e abertura de pull request. Sem chave de LLM, sem token do Telegram, sem chave age, sem sessão do dashboard |
| `hub-housekeeper-gateway` | arquivo env do gateway do housekeeper | `HOUSEKEEPER_MINIMAX_API_KEY` e/ou `HOUSEKEEPER_ZAI_API_KEY`: as chaves de provedor dedicadas e com orçamento, uma por provedor. Guardadas por nenhum outro componente |

Cada perfil tem um exemplo em `secrets/examples/` e é entregue pelo caminho existente `aitown configure secrets apply`. A allowlist de operadores existe tanto no poller quanto, de forma independente, no perfil da API. O scheduler não guarda segredo próprio, a menos que o S0 escolha um socket separado, e nesse caso esse socket é uma nova fronteira de confiança revisada.

### 7. Auditoria

Novas verificações estáticas em `aitown security audit --static`, cada uma com um teste de mutação:

- a política do container do housekeeper é `runsc`, `cap_drop: ALL`, somente leitura, não-root, sem `docker.sock`, sem bind mount do host, sem `hermes-home` e sem chave age;
- a imagem do runner é fixada por digest, listada em `security/images.lock.yaml` e construída pelo workflow de imagens do Hub;
- o Secret do Telegram é montado apenas pelo poller, a credencial de forge apenas pelo runner, e nenhum perfil do housekeeper além de `hub-housekeeper-gateway` contém chave de LLM, e nenhum contém segredo de sessão do dashboard ou chave age;
- a rede do housekeeper alcança apenas a API de defeitos, o forge e as duas rotas de LLM do gateway (o gateway expõe exatamente `minimax` e `zai`), e sua allowlist de egress não contém nenhuma faixa privada, CGNAT, link-local ou de metadados;
- a API de defeitos não é publicada no Caddy, na Tailnet nem em nenhum listener público;
- a API de defeitos não tem montagem em leitura e escrita de `hermes-home` nem `docker.sock`, e roda em somente leitura com `cap_drop: ALL`;
- a decisão de admissão do scheduler não lê nenhum limite fornecido pelo agente, e uma execução adiada não cria container;
- não existe perfil nem plugin do Hermes para o housekeeper em `factory/config/profiles.yaml` ou `factory/config/plugins.yaml`.

A auditoria é evidência, não o controle: cada verificação acima também precisa valer porque a política do scheduler, a API, a política de rede e a proteção de branch a impõem.

### 8. Observabilidade e benchmark

Toda execução é medida por componentes confiáveis — o scheduler e a API, mais os registros de uso do provedor — nunca pelo autorrelato do agente:

- resultado da admissão (iniciada, adiada com motivo), latência entre fila e início, tempo de parede e confirmação de desmontagem;
- tokens de entrada/saída, tokens em cache, chamadas de ferramenta, retentativas e custo segundo o provedor;
- pico de memória e CPU do container, tamanho da imagem e tamanho do contexto do arquivo de tarefa;
- resultado: solicitação de encerramento aceita ou rejeitada, handoff, correção não verificada ou falha, com o motivo.

O benchmark compara omp e Hermes em uma tarefa equivalente: o mesmo defeito de fixture, o mesmo modelo, a mesma superfície de ferramentas, o mesmo orçamento, repetido o suficiente para reportar mediana e dispersão. Ele reporta tempo até o primeiro diagnóstico, tempo de parede total, tokens, custo, chamadas de ferramenta e taxa de sucesso de ambos. **Nenhuma afirmação de velocidade, custo ou qualidade é feita nesta ADR nem em nenhum documento derivado dela até que essa medição exista**; até lá os objetivos de agilidade e eficiência são objetivos, não resultados. O mesmo vale para a escolha de modelos: `minimax-code/MiniMax-M4` e `zai/glm-5.4` são padrões que nada mediu, e o benchmark também é o caminho para escolher um primário e um fallback.

## Fatias de implementação

| Fatia | Conteúdo | Depende de |
|---|---|---|
| S0 | Verificação das precondições: omp não interativo e seu empacotamento e superfície de controle, medição da folga do Hub, viabilidade do scheduler, forge e demonstração do merge protegido, checks exigidos e seu caminho de status somente leitura, concorrência no Kanban, canal do Telegram, caminho de rede. **Aceitação: toda precondição ou vale com evidência ou tem um padrão explícito de falha fechada; se as precondições do omp não valerem, esta ADR não é implementada.** | — |
| S1 | Contrato da API de defeitos, armazenamento de estado durável, intents e caminho de escrita única no plugin; decisão de hospedagem (A ou B); transporte apenas interno; perfis `hub-housekeeper-api` e `hub-housekeeper-writer`. Aceitação (`aitown configure housekeeper protect`, com `--live` para a sonda de push e merge): um push e um merge no branch padrão com a credencial do runner falham; o token do agente é rejeitado em toda rota de operador, de controle e do writer; a API é inalcançável de fora do Hub; fencing e idempotência se comportam sob uma segunda execução concorrente | S0 |
| S2 | Bot do Hub, fila de atenção e Torre de Controle cientes do lease, incluindo invalidação do lease em transições do operador e o estado adiado | estado do S1 |
| S3 | Imagem do runner, renderizador de tarefa, playbooks, admissão do scheduler, ciclo de vida e reaping, orçamentos, política de verificações focadas, adiamento de verificações pesadas para a CI do Spoke, métricas de execução. Aceitação: uma execução não consegue ampliar os próprios limites; uma admissão recusada não cria container; uma execução com checks indisponíveis reporta correção não verificada | S0, S1 |
| S4 | Bot AITown Housekeeper: poller independente do agente, prova de autorização, templates e botões fixos, notificações | S1, S3 |
| S5 | Benchmark de omp contra Hermes em tarefa equivalente, verificações de auditoria com testes de mutação, `software-factory.md`, `security-model.md`, `runbooks/secrets.md` e `runbooks/housekeeper.md` nos dois idiomas | todas |

Todas as fatias estão implementadas como um profile opt-in; os itens de aceitação do S0 e do S1 que exigem um Hub real, e o benchmark do S5, estão listados em "Ainda não verificado em um Hub real".

## Consequências

- **Positivas:**
  - defeitos da factory são diagnosticados, corrigidos e reverificados sem o operador no circuito sempre que a API consegue verificar a evidência; a parte do operador fica limitada aos gates que exigem um humano — merge protegido, credenciais, ações destrutivas e deploy — e nenhum gate humano permanente de encerramento é adicionado;
  - a fronteira do Hub (ADR-0010) fica inalterada para o Hermes, e o housekeeper alcança a factory apenas pelos caminhos protegidos;
  - o board da factory, sua deduplicação e sua recuperação continuam sendo a única fonte de verdade, e o housekeeper nunca muda a identidade de um cartão;
  - os gates se sustentam mesmo se o agente se comportar mal, porque são impostos por capacidades, escopos no servidor, política do scheduler, verificação independente de evidência e pelos gates humanos da §1, e não por instruções;
  - não existe runner no Spoke, nem dependência do Orca ou de uma workstation.

- **Riscos residuais:**
  - **Gate de merge de dono único.** Com o token do próprio dono como credencial do runner, nada no GitHub impede que a conta do runner faça o merge do próprio pull request assim que os checks obrigatórios passarem; o gate é o operador fazendo o merge manualmente e o código do runner nunca chamando um endpoint de merge. Um token ou um código do runner comprometido poderia, portanto, fazer o merge de uma mudança que passa nos checks, inclusive em caminhos protegidos, porque nenhuma aprovação é exigida (um autor não pode aprovar o próprio pull request). Esse risco é aceito para um repositório de dono único e removido por uma conta de máquina separada ou por uma identidade de GitHub App.
  - **O Hub é um ponto único.** O runner divide o Hub com o Hermes, o Komodo e o broker. Uma indisponibilidade do Hub interrompe a factory e o housekeeper juntos; um defeito que quebra o Hub também quebra o housekeeper, e esses ficam com o operador.
  - **Contenção de recursos em um único host.** Uma execução compete com os workers de produto, o Hermes e o gateway por CPU, memória e disco. A mitigação é admissão por folga e prioridade de workers com adiamento em falha fechada; um housekeeper que degrada o trabalho de produto é um defeito do scheduler, não uma troca aceitável.
  - **O runner está dentro da fronteira de rede do Hub.** O isolamento, portanto, precisa ser real: gVisor, sem `docker.sock`, sem montagens do host, sem `hermes-home`, sem rota para `internal-net` nem `hermes-net`, e allowlist de egress explícita. Separação de containers sozinha não é fronteira de segurança.
  - **Prompt injection.** Evidência de defeito, logs de produto, conteúdo de repositório e tudo o que o agente busca são input não confiável que chega a um LLM com shell. Os controles são limites de capacidade (sem merge, sem deploy, sem credenciais, sem token de bot, sem chave de LLM no container), validação no servidor de tudo o que o agente submete, templates fixos de notificação, verificação independente no servidor de toda solicitação de encerramento e handoff com falha fechada sempre que a API não conseguir verificar a evidência.
  - **Exposição de credenciais.** O runner guarda uma credencial de forge fora do gateway de credenciais, e a API de defeitos guarda seus próprios tokens. Mitigações: um segredo por container, a recusa do broker a nomes de ambiente em formato de credencial, conjunto mínimo de permissões do forge, allowlist de egress explícita, redação de tudo o que é escrito em branch e rotação independente. Uma fuga de container ou um erro em montagens exporia o que aquele container guarda; o design assume que isso pode acontecer e não depende de não acontecer.
  - **Evidência pública.** Seja qual for a visibilidade do forge, a evidência de branch e pull request é legível por quem consegue ler aquele repositório, então evidência de defeito redigida ainda assim sai das regras de acesso do próprio Hub.
  - **Correções não verificadas.** Quando a CI ou um check exigido está indisponível, uma execução pode produzir uma mudança plausível mas não verificada. A API rejeita encerramento que afirme verificação que ela não consegue confirmar fora de banda, e o defeito vai para handoff com a evidência anexada.
  - **Latência do operador.** O input espera a próxima execução admitida e pode ser perdido após uma indisponibilidade longa.

- **Custo:** um pequeno serviço sempre ligado no Hub para a API de defeitos, um para o poller, um caminho de scheduler, e um container de curta duração por execução admitida. Os serviços sempre ligados consomem CPU e memória continuamente e o container consome seus limites enquanto roda; a pegada real é medida em um Hub real e reportada por execução, não presumida aqui. Os tetos de sandbox existentes do Hub não são elevados para o housekeeper.

