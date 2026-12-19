[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook: Factory Housekeeper

O Factory Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) trabalha os cards de defeito `DF — …` criados por bloqueios de escopo da factory: um container `omp` efêmero e isolado por execução, um defeito por execução, uma branch e um pull request no repositório da factory, e um pedido de fechamento que a API de defeitos verifica no servidor. Ele é **opt-in** e está **implementado, mas ainda não verificado em um Hub real**: a execução sob gVisor, a folga do Hub, a demonstração de proteção de branch, a retenção do Telegram, o benchmark contra o Hermes e o comportamento concorrente do plugin escritor continuam em aberto (veja o ADR). Este runbook não faz nenhuma afirmação de velocidade, custo ou qualidade; os únicos números abaixo são padrões iniciais configurados.

## 1. O que você precisa

- Um Hub implantado ([runbook de bootstrap](bootstrap.md)) com o plugin da factory rodando no Hermes e o runtime `runsc` registrado.
- O repositório da factory no GitHub e o seu próprio token de administrador para ele. O `aitown configure housekeeper protect` usa esse token para aplicar e verificar a proteção de branch da seção 3 e nunca o armazena; a proteção fica ativa **antes** de a credencial do runner chegar ao Hub.
- Uma execução do workflow `Hub Images` na `main` que construiu e assinou `aitown-housekeeper` (o runner) e `aitown-housekeeper-hub` (API e poller). O `init` lê os dois digests da última execução bem-sucedida na `main`; se ainda não houver nenhuma, informa `pending-images`, grava todo o resto e basta reexecutá-lo depois.
- As três coisas que só você pode criar, listadas no passo 1 da seção 2: um bot de Telegram dedicado, o seu próprio token de forge fine-grained (sem a permissão `Administration`) e chaves de API dedicadas da MiniMax e da Z.ai, cada uma com orçamento rígido definido no respectivo provedor. Os três tokens de máquina e seus digests, os ids do operador no Telegram, os cinco perfis SOPS `hub-housekeeper-{api,writer,poller,agent,gateway}` ([§8 do runbook de segredos](secrets.md#8-perfis-do-factory-housekeeper-adr-0013)) e as chaves do `hub-core` são gerados e gravados para você.

## 2. Habilitar

1. **Crie à mão o que não dá para automatizar.** Nenhum destes tem API, e os comandos guiam você por eles com prompts:
   - **O bot de Telegram.** No Telegram abra `@BotFather`, envie `/newbot` e dê ao bot o nome **AITown Housekeeper** (qualquer username livre). Use um bot dedicado: nunca reutilize o bot do Hermes nem o do Alertmanager. Guarde o token para o prompt.
   - **O token de forge.** O seu próprio token fine-grained do GitHub, limitado ao repositório da factory com `Contents: read and write` e `Pull requests: read and write`, e `Administration: No access` (também sem `Workflows`). O GitHub informa o papel `admin` da sua conta para todo token que você emite em um repositório seu, então o `init` e o `protect` só o aceitam porque sondas de capacidade provam que o token não alcança a administração (modo de dono único, veja a seção 3). Tokens clássicos são recusados quando a conta é `admin` ou `maintain`. Você faz o merge dos pull requests manualmente; o runner só os abre. Uma conta de máquina separada ou um GitHub App é a configuração mais forte e restaura um portão de merge técnico. O token opcional somente leitura (`Contents` e `Pull requests` em leitura) permite que a API verifique merges por fora; sem ele, fechamentos que exigem um pull request mesclado são devolvidos a você.
   - **Limites de gasto nos dois provedores de LLM.** O Housekeeper usa exatamente dois provedores, MiniMax e Z.ai. Crie uma chave por provedor dedicada ao housekeeper e defina o orçamento rígido em cada provedor. Uma cadeia de modelos é um primário em um provedor e um fallback no outro, então o `init` exige as duas chaves.
2. **Execute o setup guiado.** Ele roda o `init`, depois o `protect`, e então imprime o checklist do que falta e os próximos comandos exatos. Segredos são aceitos apenas por prompt oculto, por uma flag `--*-stdin` ou por uma variável de ambiente nomeada por uma flag `--*-env`; nunca aparecem em argumento nem na saída:

   ```bash
   ./bin/aitown configure housekeeper setup
   ./bin/aitown configure housekeeper setup --live --apply --dry-run   # depois de novo sem --dry-run
   ```

   A cadeia de modelos tem como padrão `minimax-code/MiniMax-M4` (primário) e `zai/glm-5.4` (fallback). Substitua com `--model <provedor>/<modelo>` e `--fallback-model <provedor>/<modelo>` (o fallback precisa estar no outro provedor que não o do primário, e os dois provedores são `minimax-code` ou `zai`). Esses padrões **não têm benchmark por trás**; veja a seção 9.

   O `init` faz o seguinte:
   - gera os tokens agent, poller e writer e seus digests (reutilizados em uma nova execução, regenerados com `--rotate`);
   - confere o bot com `getMe` e descobre o seu chat id e user id do Telegram a partir de uma mensagem que você envia ao bot (`--discover-timeout`, padrão 1 min 30 s; ou passe `--operator-user-id` e `--operator-chat-id`);
   - valida o token de forge: acesso de push é exigido; para um papel de conta `admin` ou `maintain`, um token fine-grained só é aceito quando as sondas de capacidade provam que ele não tem acesso de administração (um token clássico é recusado), e um token somente leitura que consegue escrever é recusado;
   - coleta as chaves dedicadas da MiniMax e da Z.ai (`--minimax-key-stdin` ou `--minimax-key-env`, `--zai-key-stdin` ou `--zai-key-env`) e a cadeia de modelos, e exige as duas chaves; com o `omp` instalado, também confere se cada modelo está no catálogo do omp;
   - grava os cinco perfis `hub-housekeeper-*` e as chaves do `hub-core` da tabela abaixo.

   Com `--apply`, os perfis são entregues ao Hub (`configure secrets apply --target hub`) somente depois que o `protect` tiver sucesso; `--dry-run` imprime o que seria aplicado sem enviar. Todo passo é idempotente: uma nova execução mantém o que existe, `--reconfigure telegram,forge,forge-read,minimax,zai` pergunta de novo valores que um perfil já guarda, `--rotate` regenera os três tokens de máquina e reescreve todo perfil dependente, e `--digests-run <id>` fixa a execução do Hub Images de onde vêm os digests.
3. **O que o `init` grava no `hub-core`** (`secrets/examples/hub-core.example.yaml` mostra as chaves comentadas). Elas só são necessárias enquanto o perfil estiver habilitado; um Hub sem elas sobe exatamente como antes e mantém desabilitado o perfil housekeeper do broker:

   | Chave | Valor |
   |---|---|
   | `AITOWN_HOUSEKEEPER_DIGEST` | o digest de `aitown-housekeeper` da última execução bem-sucedida do Hub Images na `main` |
   | `AITOWN_HOUSEKEEPER_HUB_DIGEST` | o digest de `aitown-housekeeper-hub` da mesma execução |
   | `COMPOSE_PROFILES` | `housekeeper`, gravado somente quando os dois digests existem |
   | `HOUSEKEEPER_MODEL` | o modelo primário como `provedor/modelo` em `minimax-code` ou `zai` (padrão `minimax-code/MiniMax-M4`; sem benchmark por trás) |
   | `HOUSEKEEPER_FALLBACK_MODEL` | o modelo de fallback como `provedor/modelo` no outro provedor que não o do primário (padrão `zai/glm-5.4`; sem benchmark por trás) |
   | `HOUSEKEEPER_FORGE_REPO` | `<dono>/<repo>` do repositório da factory |
   | `HOUSEKEEPER_BROKER_SOCKET_GID` | opcional e não gravado pelo `init`; padrão `10002`; precisa ser diferente de `DOCKER_GID` e `BROKER_SOCKET_GID` |

   Sem `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FORGE_REPO` o runner sai com código `2` antes de tocar em qualquer coisa, e a partida ainda conta no teto diário do scheduler.
4. **Aplique os segredos** se você não passou `--apply` (os perfis do housekeeper são validados juntos; um digest de token errado ou uma chave estranha faz falhar o apply inteiro):

   ```bash
   ./bin/aitown configure secrets apply --target hub --dry-run
   ./bin/aitown configure secrets apply --target hub
   ```

   O apply substitui o `hub/.env`: reexecute `aitown setup --role hub` (ou `make hub-env-sync`) depois, para que `DOCKER_GID` e `BROKER_SOCKET_GID` sejam restaurados.
5. **Verifique e baixe as imagens** (com `COMPOSE_PROFILES` contendo `housekeeper`, os dois digests extras também são verificados):

   ```bash
   make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>
   make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>
   ```

6. **Suba.** O broker é recriado com seu perfil housekeeper, e o Hermes passa a ler o arquivo env opcional do writer:

   ```bash
   docker compose -f hub/compose.yaml up -d
   docker compose -f hub/compose.yaml ps housekeeper-api housekeeper-poller housekeeper-gateway housekeeper-egress-proxy housekeeper-scheduler
   ```

   As métricas de execução precisam que `/var/lib/aitown/textfile/housekeeper_scheduler.prom` exista; a role Ansible `hub_ops` o pré-cria, então reexecute essa role em um Hub provisionado antes de o housekeeper existir.
7. **Confirme que está vivo e não exposto:**
   - `docker logs aitown-housekeeper-scheduler` imprime uma linha JSON `tick` por intervalo. `"reason":"snapshot_stale"` é esperado até que o plugin da factory no Hermes tenha publicado o primeiro snapshot de defeitos (ele precisa de `HOUSEKEEPER_WRITER_TOKEN` e `AITOWN_HOUSEKEEPER_API_URL` no Hermes); `"reason":"no_eligible_defect"` significa que não há nada aberto.
   - Envie `/status` ao bot AITown Housekeeper a partir de uma conta da allowlist: ele responde `State: running`.
   - `docker port aitown-housekeeper-api` não imprime nada, e nada em `hub/caddy/Caddyfile` nem na ACL da Tailnet cita a API.
   - `docker exec aitown-hermes env | grep HOUSEKEEPER` imprime apenas `HOUSEKEEPER_WRITER_TOKEN` e o `AITOWN_HOUSEKEEPER_API_URL`, que não é segredo.

**Equivalente manual.** Sem os comandos, crie os cinco perfis à mão como no [§8 do runbook de segredos](secrets.md#8-perfis-do-factory-housekeeper-adr-0013) (gere os três tokens e seus digests SHA-256, `configure secrets import-file` de cada perfil), adicione as chaves do `hub-core` da tabela do passo 3, execute `configure secrets apply --target hub`, aplique e verifique você mesmo no GitHub a proteção da seção 3, e continue a partir do passo 5.

## 3. Proteção de branch (aceitação S1 do ADR)

O portão de merge protegido é configuração do repositório, não o escopo do token. O `setup` executa este passo por você; execute-o isoladamente depois de qualquer mudança na proteção do repositório ou no token do runner:

```bash
./bin/aitown configure housekeeper protect              # aplica a proteção e depois a verifica
./bin/aitown configure housekeeper protect --live       # também executa a sonda de push e merge
./bin/aitown configure housekeeper protect --verify-only   # não muda nada, só verifica
```

Se **qualquer** verificação falhar, o `protect` sai com código diferente de zero e você não deve habilitar o runner.

**Tokens.** Tokens nunca são argumentos. O seu token de administrador vem de `--admin-token-stdin`, de `GITHUB_TOKEN` ou de um prompt oculto; o token do runner vem de `--runner-token-stdin` ou do perfil criptografado `hub-housekeeper-agent` (apenas um dos dois pode vir do stdin). Apenas `api.github.com` é contatado.

**O que ele aplica** na branch padrão do repositório (`--branch` precisa nomear essa branch): revisão de pull request obrigatória com revisão do `CODEOWNERS` e aprovações antigas descartadas (no modo de dono único, um pull request obrigatório sem aprovação obrigatória, veja abaixo), checks de status obrigatórios, sem force push nem exclusão, e valendo também para administradores. Os checks obrigatórios padrão são os jobs estáveis de pull request dos workflows do repositório mais os checks que a branch já exige; jobs com filtro de caminho e de matriz, como os builds de imagem, ficam de fora, porque um check que nem sempre reporta bloquearia todo pull request. Substitua com `--check` (repetível). Quando um ruleset ativo já governa a branch, a proteção clássica não é empilhada por cima: o ruleset continua mandando e a verificação julga as regras efetivas.

**O que ele verifica** (sempre, e isso decide o código de saída):

- a proteção e os rulesets efetivos: revisão e checks obrigatórios, force push e exclusão bloqueados, e nenhum bypass para o runner nem curinga;
- o `CODEOWNERS` existe, seus donos resolvem e os caminhos que o ADR-0013 §1 reserva à revisão do operador estão cobertos: o housekeeper, o sandbox broker, o credential gateway e a política de egress, o stack do Hub e a cadeia de suprimento de imagens, o CI e o próprio `CODEOWNERS`, e os caminhos de política do Spoke;
- o escopo do token do runner: ele consegue fazer push, não consegue administrar (os endpoints de proteção de branch e de hooks, exclusivos de administração, são recusados) e sua conta é diferente da sua, ou é um token fine-grained provado limitado pelas sondas de capacidade (modo de dono único); o token opcional somente leitura é verificado do mesmo modo e não pode escrever.

**Modo de dono único.** O repositório tem um único dono, então o token do runner é o seu próprio token fine-grained (`Contents: read and write`, `Pull requests: read and write`, `Administration: no access`). O GitHub informa o papel da sua conta, `admin`, para todo token que você emite, sejam quais forem as permissões dele, então uma checagem de papel não distingue esse token do de um administrador. O `init` e o `protect` provam, por isso, o escopo com sondas não destrutivas: com o token, o endpoint `hooks` do repositório e o endpoint `protection` da branch padrão precisam responder `403` ou `404`; e o token opcional somente leitura também precisa ter uma requisição de criação de branch com um SHA de commit todo zerado recusada com `403` ou `404` (um token que consegue escrever recebe `422` e é recusado; nada é jamais criado). Só um token fine-grained pode ser aceito assim. Um token clássico cuja conta seja `admin` ou `maintain` continua recusado, porque o escopo `repo` dele não pode ser limitado. O relatório então diz "account role is owner; token scope proven limited by capability probes".

Duas consequências decorrem disso. Primeiro, o GitHub não deixa o autor de um pull request aprová-lo, e o runner abre seus pull requests como você, então uma aprovação obrigatória somada à aplicação para administradores deixaria você sem poder fazer merge de nada. Nesse modo o `protect` usa, por padrão, um pull request obrigatório **sem aprovação obrigatória** (e sem aprovação do `CODEOWNERS`, que você também não poderia dar ao seu próprio pull request), ainda com checks de status obrigatórios estritos, aplicação para administradores, sem force push nem exclusão e sem bypass. Um `--require-reviews <n>` explícito sempre prevalece. Segundo, o portão de merge passa a ser **você fazendo o merge manualmente**. O token do runner pertence à sua conta, então tecnicamente ele poderia fazer o merge do próprio pull request assim que os checks obrigatórios passassem; o `--live` registra essa tentativa como um achado, não como uma garantia. O que mantém o merge manual é o código do runner, que nunca chama um endpoint de merge (ele só abre e lê pull requests). O risco residual é um token ou um código do runner comprometido: ele poderia fazer o merge de um pull request cujos checks passam, inclusive uma mudança em caminhos protegidos. Uma conta de máquina separada, ou um GitHub App com identidade própria, restaura um portão de merge técnico, porque o token então não consegue fazer o merge e uma revisão do `CODEOWNERS` passa a ter sentido; o `protect` mantém suas asserções estritas sempre que as contas diferem.

**`--live`** demonstra o que a leitura da configuração não prova: que o push do runner é recusado e, quando a conta dele difere da sua, o merge também (no modo de dono único o merge é registrado como um achado, não afirmado). A branch padrão **nunca** é sondada, porque, se a proteção estivesse quebrada, a tentativa teria sucesso e levaria um commit à branch que todo o portão existe para defender. Em vez disso, a sonda cria uma branch descartável `housekeeper-protection-probe-<aleatório>` a partir da ponta da branch padrão e lhe dá o mesmo payload de proteção. Com o token do runner, ela tenta então fazer push de um commit direto na branch da sonda e abrir um pull request de `housekeeper/protection-check-<aleatório>` para ela e fazer o merge; o push precisa ser recusado e, com contas distintas, o merge também. Toda escrita é confinada por uma guarda à branch da sonda, às branches de check e a esse pull request, e a limpeza (fechar o pull request, apagar as branches de check, remover a proteção da sonda, apagar a branch da sonda) sempre roda. Se uma tentativa fosse aceita, o dano ficaria numa branch que é apagada em seguida. O pull request dispara uma vez os workflows `pull_request` do repositório, como qualquer pull request para uma branch protegida.

Duas coisas que o `protect` não cobre:

1. **Escopos na API.** A partir do host do Hub, com o token de um escopo, as rotas dos outros escopos precisam responder `403`. Por exemplo, com o token do agente (digitado no prompt, nunca armazenado):

   ```bash
   read -rs -p "agent token: " HK_TOKEN; echo; export HK_TOKEN
   img="$(docker inspect --format '{{.Config.Image}}' aitown-housekeeper-api)"
   docker run --rm -i --network aitown-housekeeper-ops-net -e HK_TOKEN --entrypoint python "$img" - <<'PY'
   import json, os, urllib.error, urllib.request
   base = "http://aitown-housekeeper-api:8080"
   def call(method, path):
       req = urllib.request.Request(base + path, method=method, data=b"{}", headers={
           "Authorization": "Bearer " + os.environ["HK_TOKEN"], "Content-Type": "application/json"})
       try:
           return urllib.request.urlopen(req, timeout=10).status
       except urllib.error.HTTPError as exc:
           return exc.code
   for method, path in [("POST", "/v1/control"), ("PUT", "/v1/snapshot"), ("GET", "/v1/intents"),
                        ("POST", "/v1/defects/x/operator-input")]:
       print(method, path, call(method, path))   # expected: 403 each
   PY
   unset HK_TOKEN
   ```

   Repita com o token do poller contra `POST /v1/defects/x/lease` e `POST /v1/defects/x/close` (esperado `403`).
2. **Fencing e idempotência** sob uma segunda execução concorrente são cobertos por `python -m pytest factory/tests/test_housekeeper_api.py`; não há procedimento ao vivo separado.

Registre a data e o resultado do `protect --live` no seu próprio changelog; o ADR lista a demonstração de proteção de branch em "Ainda não verificado em um Hub real" até que você a tenha feito.

## 4. Pausar e retomar

Fale com o bot **AITown Housekeeper** a partir de uma conta da allowlist (`TELEGRAM_OPERATOR_USER_IDS` no perfil do poller e, de forma independente, `HOUSEKEEPER_OPERATOR_USER_IDS` no perfil da API; os dois são conferidos).

| Comando | Efeito |
|---|---|
| `/status` | `State: running` ou `paused`; contagens de defeitos abertos, em tratamento, devolvidos, adiados e com aplicação pendente |
| `/defects` | os defeitos abertos (até 15) com as marcas `handling`, `handed-off`, `deferred`, `pending-apply` |
| `/pause` | persistido na API: nenhum lease novo é concedido e o scheduler adia todo tick com o motivo `paused`, então nenhum container é criado. Uma execução já em andamento **não** é encerrada |
| `/resume` | remove a pausa |

Os mesmos controles existem sem o bot em `aitown housekeeper …` (seção 7). Para parar uma execução que já está trabalhando: `/handoff <id>` revoga o lease; o runner percebe no próximo heartbeat (a cada um terço do TTL do lease, 500 s com os padrões iniciais) e para sem escrever. Para parar na hora use `docker rm -f aitown-hk-<run-id>` (`docker ps --filter label=aitown.io/managed-by=sandbox-broker-housekeeper` lista as execuções).

## 5. Ler as métricas de execução

Todos os números vêm de componentes confiáveis (o scheduler, a API, o estado de saída dos próprios containers, o provedor), nunca do relato do agente.

| Fonte | O que mostra |
|---|---|
| `docker logs aitown-housekeeper-scheduler` | uma linha JSON por evento: `tick` (`outcome` = `started`, `deferred` ou `idle`, com `reason`, `defect_id`, `run_id`), `run_finished` (`outcome`, `exit_code`), `reaped`, e `api_error`, `broker_error`, `start_refused`, `start_failed`, `defer_report_failed` |
| textfile do node-exporter `/var/lib/aitown/textfile/housekeeper_scheduler.prom`, enviado ao VictoriaMetrics do Spoke pelo `vmagent` existente | `housekeeper_scheduler_runs_started_total`, `housekeeper_scheduler_deferred_total{reason}`, `housekeeper_scheduler_runs_finished_total{outcome}` (`exit_ok`, `max_cost`, `schema_violation`, `killed`, `oom_killed`, `exit_error`), `housekeeper_scheduler_runs_reaped_total`, `housekeeper_scheduler_run_seconds_total`, `housekeeper_scheduler_last_run_seconds`, `housekeeper_scheduler_day_starts`, `housekeeper_scheduler_last_start_timestamp_seconds`, `housekeeper_scheduler_last_tick_timestamp_seconds` |
| `docker logs aitown-hk-<run-id>` (apenas enquanto o container finalizado ainda existe, no máximo cerca de um tick do scheduler) | os eventos JSON do runner: `leased`, `omp_start` (`context_bytes`, `max_time_s`, `max_cost_usd`), `omp_done` (`exit_code`, `timed_out`, `elapsed_s`), `check` (`command`, `status`), `pr_opened`, `handoff`, `close_requested` |
| o card do defeito (comentários escritos pelo plugin da factory) e `/defects` | trilha durável por defeito: os marcadores de lease, checkpoint, handoff e pedido de fechamento, o motivo do handoff e o diagnóstico; `/defects` mostra as marcas |
| `docker image ls` | tamanhos das imagens |
| a página de uso de cada provedor para a sua chave dedicada | tokens e gasto; o runner passa `--max-cost` ao `omp` mas não reporta o gasto |

Os motivos de adiamento são `paused`, `api_unavailable`, `snapshot_stale`, `broker_unavailable`, `product_sandbox_active`, `concurrency_limit`, `daily_cap`, `headroom_memory`, `headroom_load`, `headroom_disk`, `headroom_unavailable`, `broker_refused` e `start_failed`. Um adiamento é um resultado normal: nenhum container existe e o defeito recebe um `next_check_after` (inicialmente 300 s depois). Os códigos de saída do próprio runner (`0` resultado registrado, `1` falha inesperada, `2` erro de configuração, `10` sem lease, `11` lease perdido) aparecem todos como `exit_ok` ou `exit_error` nas métricas; o resultado real de um defeito está no card, não no código de saída.

Os logs por execução desaparecem com o container. Se precisar deles para o benchmark ou um incidente, capture-os pelo driver de log ou copie-os enquanto o container ainda existe; não amplie as montagens do container para persisti-los.

## 6. Devolver e tentar de novo

Um defeito é **devolvido** (handoff) quando o runner ou a API não consegue ou não deve terminá-lo; o bot do Hub passa então a mostrar o card no fluxo normal do operador, e o bot AITown Housekeeper envia uma notificação com o botão **Retry**. Um defeito com lease ativo mostra **Being handled by the Housekeeper** sem botões de aprovação; `/factory approve|unblock|changes|archive` no bot do Hub continua funcionando e revoga o lease.

| Ação do operador | Efeito |
|---|---|
| `/handoff <id>` (ou o botão **Hand off** em uma notificação de adiamento) | revoga um lease ativo e marca o defeito como devolvido: nenhuma execução o pegará |
| `/retry <id>` (ou **Retry**) | limpa o handoff, o adiamento e o `next_check_after` para que o próximo tick admitido possa pegá-lo; leases já concedidos continuam contando nos tetos por fingerprint e diário |
| `/applied <id>` | registra que você aplicou uma mudança que só um humano pode fazer (credencial, política ou deploy); um fechamento que a exige é rejeitado até que ela exista |

O que significa o motivo do handoff no card, e o que fazer:

| Motivo (prefixo) | Significado | O que fazer |
|---|---|---|
| `operator_action_required`, `cannot_fix` | nenhuma mudança no repositório resolve (sempre o caso de `needs_credential`) | siga o checklist numerado no comentário de progresso, depois `/applied <id>` se ele pedir, depois `/retry <id>` |
| `draft_pr` | o pull request toca caminhos do operador ou um check focado falhou; foi aberto como rascunho | revise como qualquer pull request; depois do merge, `/retry <id>` permite que uma execução posterior reverifique e peça o fechamento |
| `unverified`, `closure_rejected` | a evidência não foi aceita (a reverificação não passou, ou o merge e seus checks não puderam ser confirmados fora de banda, por exemplo sem token de forge somente leitura) | leia o motivo; corrija a causa (por exemplo provisione o token de forge somente leitura) e `/retry`, ou feche o card pelo fluxo normal |
| `omp_timeout`, `omp_max_cost`, `omp_schema_violation`, `omp_no_result`, `omp_invalid_result`, `omp_exit_*` | a execução atingiu o teto de tempo ou de custo, ou o `omp` não produziu um resultado válido | `/retry` uma vez; se repetir, trate o defeito você mesmo ou aumente os tetos deliberadamente (`BROKER_HOUSEKEEPER_*` do broker) |
| `clone_failed`, `forge_unavailable`, `push_failed`, `pr_failed` | o runner não conseguiu alcançar ou escrever no forge | confira o escopo e a validade do token, `hub/housekeeper/egress-allowlist.yaml` e `docker logs aitown-housekeeper-egress-proxy` |
| `secret_in_diff`, `diff_too_large`, `no_diff` | nada foi enviado | leia o comentário de diagnóstico; corrija à mão |
| `quality_gate_missing`, `unsupported_category`, `runner_error:*` | o repositório ou o card está fora do que o runner trata, ou houve uma falha inesperada | leia os comentários do card e o log do scheduler |

Quando um pull request está aberto, a execução libera o lease com um `next_check_after` de uma hora (o padrão embutido do runner): faça o merge ou rejeite-o, e uma execução posterior reverifica, pede o fechamento e a API o valida. O fechamento é aplicado pelo plugin da factory dentro do Hermes como a transição de operador com ator `housekeeper:<run-id>`; o defeito mostra `pending-apply` até ser confirmado. Fechar um defeito nunca retoma cards de produto sozinho: quem faz isso é o `recover_blocked_cards`, sob seus próprios portões.

Os tetos de tentativas são redes de segurança independentes: a API concede no máximo `HOUSEKEEPER_MAX_LEASES_PER_FINGERPRINT` (inicialmente 3, entre gerações) e `HOUSEKEEPER_MAX_LEASES_PER_DAY` (inicialmente 12) leases, e o scheduler aplica por cima `max_starts_per_fingerprint` e `max_starts_per_day` de `hub/housekeeper/scheduler.yaml`. Um defeito que esgotou seu teto fica com você; aumentar um teto é uma mudança deliberada de configuração (o perfil da API, ou `scheduler.yaml`, e depois recriar o container).

## 7. Trabalhar um defeito você mesmo, na sua workstation

Os controles de operador das seções 4 e 6 também existem sem o bot de Telegram, e o `work` inicia o mesmo agente, de forma interativa, na sua própria máquina. Todo comando abre um port-forward SSH de curta duração até a API de defeitos; a API continua sem ser publicada. Este caminho está **implementado, mas ainda não verificado em um Hub real**: ele pressupõe que o host do Hub consegue rotear para a rede Docker `aitown-housekeeper-ops-net`, onde alcança o endereço do container da API.

**O que você precisa na workstation:** `sops` e a chave age que descriptografa os seus perfis, `python3`, acesso SSH ao Hub como nos demais comandos do `aitown`, e o `omp` autenticado na MiniMax e na Z.ai com as suas próprias credenciais (nenhum gateway participa). Os tokens vêm dos perfis SOPS descriptografados `hub-housekeeper-poller` (chamadas de controle) e `hub-housekeeper-agent` (somente o brief de leitura do defeito do `work`) e nunca aparecem em argumento, no ambiente nem em log. O seu user id do Telegram precisa estar na allowlist de operadores exatamente como para o bot; usa-se o primeiro id de `TELEGRAM_OPERATOR_USER_IDS`, a menos que você passe `--operator-user-id`.

| Comando | Efeito |
|---|---|
| `aitown housekeeper status` | se o Housekeeper está pausado e quantos defeitos há em cada estado |
| `aitown housekeeper defects` | os defeitos que o Housekeeper conhece e o estado de cada um |
| `aitown housekeeper pause` | nenhum lease novo é concedido até retomar; uma execução em andamento não é encerrada |
| `aitown housekeeper resume` | remove a pausa |
| `aitown housekeeper handoff <id>` | tira o defeito do runner e revoga um lease ativo |
| `aitown housekeeper retry <id>` | devolve ao runner um defeito entregue ou adiado |
| `aitown housekeeper applied <id>` | registra que você aplicou o checklist do operador do defeito |
| `aitown housekeeper work <defect-id> [--repo-dir DIR] [--no-claim] [--model <provedor>/<modelo>] [--fallback-model <provedor>/<modelo>]` | busca o brief, protege o defeito do runner e inicia o `omp` interativo (abaixo) |

A API registra essas chamadas com `source=workstation`. Elas continuam sendo conferidas contra a allowlist de operadores, os update ids da workstation precisam ser no mínimo 2^40 (os do Telegram nunca usam essa faixa), a origem é gravada junto da entrada do operador e o comentário do card ganha uma linha `[source=workstation]`.

O `work` faz o seguinte, nesta ordem:

1. busca o brief redigido com o token do agente (uma chamada somente leitura) e renderiza o `task.md` com o renderizador do próprio runner, então você recebe a tarefa que o runner em sandbox receberia;
2. renderiza o seu overlay do omp com `python3 -m housekeeper_runner omp-config --mode workstation`: apenas roteamento de modelos, retry e fallback, prewalk e ajustes de eficiência, enquanto as suas credenciais e URLs base continuam sendo as suas;
3. entrega primeiro o defeito para que o runner não o pegue (`--no-claim` pula este passo com um aviso e aceita uma execução concorrente);
4. executa o `omp --config <overlay> @task.md` interativo em `--repo-dir` (padrão: o diretório atual), usando o seu próprio login do omp.

Não há gateway, chave placeholder, restrição de sandbox nem `--max-cost` nesta sessão: você e os seus planos nos provedores são os únicos limites. Depois disso o defeito continua entregue: `aitown housekeeper retry <id>` o devolve ao runner, e `applied <id>` registra uma correção que só você poderia fazer. `--model` e `--fallback-model` têm como padrão `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FALLBACK_MODEL` do `hub-core`, quando legíveis, e senão os padrões da seção 2.

## 8. O perfil do omp

A configuração do `omp` do runner tem uma única fonte, `factory/housekeeper/runner/housekeeper_runner/profile.py`. Imprima os documentos exatos com `python3 -m housekeeper_runner omp-config --mode runner` ou `--mode workstation` a partir de `factory/housekeeper/runner`. Cada item abaixo foi conferido contra o omp 19.8.2, e **as escolhas de modelo são padrões definidos sem medição**: nenhum benchmark as sustenta (seção 9).

| Ajuste | Valor | Observação |
|---|---|---|
| Provedores | somente `minimax-code` (MiniMax) e `zai` (Z.ai) | um primário em um e um fallback no outro; uma cadeia nunca contém o mesmo modelo duas vezes |
| Modelos padrão | primário `minimax-code/MiniMax-M4`, fallback `zai/glm-5.4` | `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FALLBACK_MODEL`, ou `--model` e `--fallback-model` de `init`, `setup` e `work` |
| Papéis | `default` é o primário no nível de raciocínio `high`; `smol` e `tiny` são o modelo flash barato do provedor do primário (`MiniMax-M3.1-Flash` ou `glm-4.7-flashx`) em `low` | níveis explícitos, porque o nível `auto` do omp custa uma requisição extra por prompt |
| Cadeias de fallback | cada papel cai para o seu equivalente no outro provedor | `maxRetries` 3 e `maxDelayMs` 30000; depois do failover, a execução fica no fallback; os retries da camada do provedor rodam antes (cerca de 49 s sem `Retry-After`) |
| Prewalk | desligado | o omp não tem modelo juiz nativo para esses provedores |
| Modo de edição | `replace` | `old_string` exato para `new_string`; uma falha ou uma correspondência ambígua falha de forma explícita |
| Compactação | ordem `shake`, `soft`; limite de 120000 tokens | evita o serviço spotlight de terceiros e o snapcompact, e limita o contexto de cada requisição |
| Ferramentas | `read`, `grep`, `glob`, `edit`, `write`, `bash`, `ast_grep`, `task` (mais `yield` vindo de `--output-schema`) | `ast_edit`, `lsp` e `eval` ficam desligados de propósito: o `ast_edit` exige uma ida e volta de prévia e resolução, e a imagem não tem language servers |
| Subagentes | um `explorer` personalizado somente leitura (`read`, `grep`, `glob`, `ast_grep`) no modelo `smol` | os agentes embutidos ficam desabilitados porque trazem `web_search` |
| Flags que o runner omite | sem `--offline`, sem `--model` | o `--offline` desabilitaria o fallback entre provedores, e o perfil escolhe os modelos |
| Modelos que o runner recusa | `minimax-code/MiniMax-M2.1-lightning`, `minimax-code/MiniMax-M2.5-lightning` e `zai/glm-5.3-flash` usam `/chat/completions`, que o gateway não atende; `zai/glm-4.5-flash`, `zai/glm-4.6v-flash` e `zai/glm-4.7-flash` não têm preço no catálogo, então o `--max-cost` não conseguiria contá-los | o runner os rejeita na partida com código de saída `2` |
| Rotas do gateway | exatamente duas: `minimax` para `api.minimax.io/anthropic` e `zai` para `api.z.ai/api/anthropic` | Bearer injetado, somente `POST`, caminho exato `/v1/messages`; uma rota cuja chave não está configurada responde `503` |
| Ambiente do runner | `HOUSEKEEPER_MINIMAX_BASE_URL` e `HOUSEKEEPER_ZAI_BASE_URL` apontam para o gateway | o runner guarda uma chave placeholder, nunca uma real |

O `internal/housekeeper/omp_e2e_test.go` executa um `omp` real contra as rotas reais do gateway do housekeeper com um upstream falso local: rotas, injeção de Bearer, o placeholder nunca saindo do runner, o fallback diante de um erro retentável e o `--max-cost` interrompendo a execução com código de saída `3`. Ele é pulado quando o `omp` não está instalado.

Ainda não verificado: se o `--max-cost` conta o gasto dos subagentes `explorer`, se a MiniMax e a Z.ai aceitam os valores de `anthropic-beta` que o omp envia (a rota da MiniMax remove dois deles) e o `ast_grep` dentro do container real.

## 9. Benchmark: omp contra Hermes, e a escolha dos modelos

O ADR (§8) proíbe qualquer afirmação de velocidade, custo ou qualidade até que esta medição exista, e o mesmo vale para as escolhas de modelo da seção 8: são padrões, e um modelo é escolhido para o Housekeeper medindo-o, não por suposição. Não há harness no repositório; este é o procedimento que o benchmark precisa seguir, em um Hub e repositório de **staging**, nunca em produção.

1. **Fixture.** Escolha um defeito cuja causa raiz e correção correta sejam conhecidas, em uma cópia descartável do repositório fixada no commit anterior à correção. Mantenha o diff esperado privado. Renderize a tarefa uma vez (o módulo `render` do runner, a partir do defeito redigido, do playbook da categoria e do quality gate do `AGENTS.md`) e entregue o **mesmo arquivo de tarefa** aos dois braços.
2. **Igualar.** Mesmo modelo e provedor, mesmo perfil do omp da seção 8 e mesma superfície de ferramentas (o braço Hermes recebe os equivalentes das ferramentas do perfil), mesmo orçamento de tempo e custo, mesma allowlist de rede, mesmos limites de container. Para o braço Hermes, use um perfil Hermes de staging com o mesmo conjunto de ferramentas e orçamento. Registre a versão do `omp` (`19.8.2` na data desta escrita) e a do Hermes.
3. **Repetir.** Execute cada braço vezes suficientes para reportar mediana e dispersão (mínimo a máximo ou intervalo interquartil); registre N. Aleatorize a ordem e use um workspace novo a cada vez.
4. **Medir por execução:** tempo até o primeiro diagnóstico, tempo total, tokens de entrada e saída e tokens em cache, custo, chamadas de ferramenta e novas tentativas, sucesso. No braço `omp`, o tempo total vem de `omp_done.elapsed_s` e do evento `run_finished` do scheduler, e tokens e custo dos registros de uso do provedor para a chave dedicada. O tempo até o primeiro diagnóstico e as chamadas de ferramenta precisam do fluxo de eventos JSON do `omp` (`omp-events.jsonl`), que o runner grava no tmpfs `/work` e perde no reaping: capture-o em uma mudança exclusiva de staging, nunca adicionando uma montagem persistente em produção.
5. **Pontue o sucesso** com uma régua fixa decidida antes das execuções: a mudança produzida faz passar o check focado da fixture e corresponde ao comportamento esperado. Handoffs, resultados não verificados e timeouts contam como falhas, não como dado ausente.
6. **Reporte** N, versões, modelo, orçamentos, mediana e dispersão por métrica para os dois braços, e a régua. Só então atualize os objetivos do ADR com resultados.
7. **Escolha modelos do mesmo jeito.** Para comparar primários e fallbacks candidatos nos dois provedores, mantenha constantes as fixtures, o perfil da seção 8 e os orçamentos e varie apenas `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FALLBACK_MODEL`; aplique a mesma régua e o mesmo relatório. Mude os padrões somente com essa evidência.

## 10. Desabilitar e reverter

Escolha o menor passo que faz o que você precisa.

1. **Parar novas execuções, manter tudo:** `/pause`, ou `docker compose -f hub/compose.yaml stop housekeeper-scheduler`.
2. **Devolver o trabalho em andamento a você:** `/handoff <id>` para cada defeito de `/defects` marcado `handling`, e então espere o runner parar ou use `docker rm -f` (seção 4).
3. **Desabilitar o profile:** no `hub-core`, remova `COMPOSE_PROFILES=housekeeper` (e os dois digests opcionais, o que também desabilita o perfil housekeeper do broker), aplique os segredos e depois:

   ```bash
   docker compose -f hub/compose.yaml --profile housekeeper stop housekeeper-scheduler housekeeper-poller housekeeper-api housekeeper-gateway housekeeper-egress-proxy
   docker compose -f hub/compose.yaml --profile housekeeper rm -f housekeeper-scheduler housekeeper-poller housekeeper-api housekeeper-gateway housekeeper-egress-proxy housekeeper-runner-image
   docker compose -f hub/compose.yaml up -d sandbox-broker hermes
   docker ps -a --filter label=aitown.io/managed-by=sandbox-broker-housekeeper
   ```

   Remova qualquer container de execução remanescente que o último comando listar (`docker rm -f`). Recriar o broker sem a imagem fecha o socket housekeeper dele; recriar o Hermes sem `hermes/housekeeper-writer.env` desliga o cliente do plugin, e os cards de defeito voltam ao fluxo normal do operador (os marcadores nos comentários ficam como histórico).
4. **Revogar o que o housekeeper guardava:** o token do BotFather (`/revoke`), os tokens de forge do runner e somente leitura no GitHub, as chaves dedicadas da MiniMax e da Z.ai nos respectivos provedores, e remova os perfis `hub-housekeeper-*` da workstation (`secrets/hub-housekeeper-*.sops.yaml`) se não pretende reabilitar. Feche os pull requests `housekeeper/*` abertos e apague suas branches.
5. **Dados:** os volumes `housekeeper-data` (estado dos defeitos, pedidos de fechamento), `housekeeper-poller-state` e `housekeeper-scheduler-state` são mantidos de propósito para auditoria. Apague-os com `docker volume rm` só quando não precisar mais desse histórico; um housekeeper reabilitado então começa com os tetos zerados.

## Documentação Relacionada

- [ADR-0013: Housekeeper da Factory](../adr/ADR-0013-factory-housekeeper.md)
- [Runbook de segredos §8: perfis do Housekeeper](secrets.md#8-perfis-do-factory-housekeeper-adr-0013)
- [Software Factory](../software-factory.md#factory-housekeeper-opt-in-adr-0013)
- [Stack do Hub](../hub-stack.md)
- [Modelo de Segurança](../security-model.md)
- [Runbook de observabilidade](observability.md)
