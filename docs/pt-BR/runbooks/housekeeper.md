[English](../../en/runbooks/housekeeper.md) | [Português](housekeeper.md)

# Runbook: Factory Housekeeper

O Factory Housekeeper ([ADR-0013](../adr/ADR-0013-factory-housekeeper.md)) trabalha os cards de defeito `DF — …` criados por bloqueios de escopo da factory: um container `omp` efêmero e isolado por execução, um defeito por execução, uma branch e um pull request no repositório da factory, e um pedido de fechamento que a API de defeitos verifica no servidor. Ele é **opt-in** e está **implementado, mas ainda não verificado em um Hub real**: a execução sob gVisor, a folga do Hub, a demonstração de proteção de branch, a retenção do Telegram, o benchmark contra o Hermes e o comportamento concorrente do plugin escritor continuam em aberto (veja o ADR). Este runbook não faz nenhuma afirmação de velocidade, custo ou qualidade; os únicos números abaixo são padrões iniciais configurados.

## 1. O que você precisa

- Um Hub implantado ([runbook de bootstrap](bootstrap.md)) com o plugin da factory rodando no Hermes e o runtime `runsc` registrado.
- O repositório da factory no GitHub, com a proteção de branch da seção 3 aplicada **antes** de a credencial do runner existir.
- Uma execução do workflow `Hub Images` na `main` que construiu e assinou `aitown-housekeeper` (o runner) e `aitown-housekeeper-hub` (API e poller), e os digests de ambas.
- Os cinco perfis SOPS `hub-housekeeper-{api,writer,poller,agent,gateway}` do [§8 do runbook de segredos](secrets.md#8-perfis-do-factory-housekeeper-adr-0013): um bot de Telegram dedicado, três tokens de máquina distintos, um token de forge para push de branch e pull request, um token de forge somente leitura opcional para verificar o merge, e uma chave de LLM dedicada com orçamento rígido definido no provedor.

## 2. Habilitar

1. **Adicione as chaves opcionais ao `hub-core`** (`secrets/examples/hub-core.example.yaml` as mostra comentadas). Elas só são necessárias enquanto o perfil estiver habilitado; um Hub sem elas sobe exatamente como antes e mantém desabilitado o perfil housekeeper do broker:

   | Chave | Valor |
   |---|---|
   | `AITOWN_HOUSEKEEPER_DIGEST` | o digest de `aitown-housekeeper` da execução do Hub Images |
   | `AITOWN_HOUSEKEEPER_HUB_DIGEST` | o digest de `aitown-housekeeper-hub` da mesma execução |
   | `COMPOSE_PROFILES` | `housekeeper` |
   | `HOUSEKEEPER_MODEL` | o id do modelo que a chave de LLM dedicada pode chamar (`provedor/modelo`, provedor padrão `anthropic`) |
   | `HOUSEKEEPER_FORGE_REPO` | `<dono>/<repo>` do repositório da factory |
   | `HOUSEKEEPER_BROKER_SOCKET_GID` | opcional; padrão `10002`; precisa ser diferente de `DOCKER_GID` e `BROKER_SOCKET_GID` |

   Sem `HOUSEKEEPER_MODEL` e `HOUSEKEEPER_FORGE_REPO` o runner sai com código `2` antes de tocar em qualquer coisa, e a partida ainda conta no teto diário do scheduler.
2. **Aplique os segredos** (os perfis do housekeeper são validados juntos; um digest de token errado ou uma chave estranha faz falhar o apply inteiro):

   ```bash
   ./bin/aitown configure secrets apply --target hub --dry-run
   ./bin/aitown configure secrets apply --target hub
   ```

   O apply substitui o `hub/.env`: reexecute `aitown setup --role hub` (ou `make hub-env-sync`) depois, para que `DOCKER_GID` e `BROKER_SOCKET_GID` sejam restaurados.
3. **Verifique e baixe as imagens** (com `COMPOSE_PROFILES` contendo `housekeeper`, os dois digests extras também são verificados):

   ```bash
   make hub-images-verify AITOWN_REPOSITORY=<owner>/<repo>
   make hub-images-pull   AITOWN_REPOSITORY=<owner>/<repo>
   ```

4. **Suba.** O broker é recriado com seu perfil housekeeper, e o Hermes passa a ler o arquivo env opcional do writer:

   ```bash
   docker compose -f hub/compose.yaml up -d
   docker compose -f hub/compose.yaml ps housekeeper-api housekeeper-poller housekeeper-gateway housekeeper-egress-proxy housekeeper-scheduler
   ```

   As métricas de execução precisam que `/var/lib/aitown/textfile/housekeeper_scheduler.prom` exista; a role Ansible `hub_ops` o pré-cria, então reexecute essa role em um Hub provisionado antes de o housekeeper existir.
5. **Confirme que está vivo e não exposto:**
   - `docker logs aitown-housekeeper-scheduler` imprime uma linha JSON `tick` por intervalo. `"reason":"snapshot_stale"` é esperado até que o plugin da factory no Hermes tenha publicado o primeiro snapshot de defeitos (ele precisa de `HOUSEKEEPER_WRITER_TOKEN` e `AITOWN_HOUSEKEEPER_API_URL` no Hermes); `"reason":"no_eligible_defect"` significa que não há nada aberto.
   - Envie `/status` ao bot AITown Housekeeper a partir de uma conta da allowlist: ele responde `State: running`.
   - `docker port aitown-housekeeper-api` não imprime nada, e nada em `hub/caddy/Caddyfile` nem na ACL da Tailnet cita a API.
   - `docker exec aitown-hermes env | grep HOUSEKEEPER` imprime apenas `HOUSEKEEPER_WRITER_TOKEN` e o `AITOWN_HOUSEKEEPER_API_URL`, que não é segredo.

## 3. Demonstração de proteção de branch (aceitação S1 do ADR)

Faça uma vez antes de habilitar, e depois de qualquer mudança na proteção do repositório. Se **qualquer** passo não falhar como indicado, não habilite o runner: o portão de merge protegido é configuração do repositório, não o escopo do token.

1. **Proteção na branch padrão:** revisão de pull request obrigatória, checks de status obrigatórios (os mesmos que o repositório já exige), nenhum bypass para a credencial do runner nem para a sua conta (confira toda lista de bypass e todo ruleset), force push e exclusão bloqueados, e `CODEOWNERS` atribuindo ao operador `factory/housekeeper/**`, `hub/images/housekeeper*/**`, `hub/housekeeper/**`, `hub/credential-gateway/**`, `hub/sandbox/egress-allowlist.yaml`, `hub/compose.yaml`, `internal/sandboxbroker/**`, `internal/housekeeper/**`, `cmd/housekeeper-scheduler/**` e `.github/**`.
2. **Escopo do token:** o token fine-grained do runner é limitado ao repositório da factory com `Contents: read and write` e `Pull requests: read and write`, e não tem permissão `Administration` nem `Workflows`. O token opcional somente leitura tem apenas permissões de leitura.
3. **Um push na branch padrão falha.** A partir de um clone descartável, com o token fornecido por um credential helper ou prompt (nunca em uma linha de comando que você guarde):

   ```bash
   git switch -c housekeeper/protection-check
   git commit --allow-empty -m "protection check"
   git push origin HEAD:main            # esperado: rejeitado pela proteção de branch
   git push origin HEAD:housekeeper/protection-check   # esperado: aceito
   ```

4. **Um merge falha.** Abra um pull request de `housekeeper/protection-check` com o token do runner e tente fazer o merge com o mesmo token (`gh pr merge` ou o endpoint REST de merge). Esperado: recusado (revisão e checks obrigatórios pendentes, ou o token sem permissão). Depois apague a branch e feche o PR.
5. **O token somente leitura não consegue fazer push** (`git push origin HEAD:housekeeper/protection-check` falha com ele).
6. **Escopos na API.** A partir do host do Hub, com o token de um escopo, as rotas dos outros escopos precisam responder `403`. Por exemplo, com o token do agente (digitado no prompt, nunca armazenado):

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
7. **Fencing e idempotência** sob uma segunda execução concorrente são cobertos por `python -m pytest factory/tests/test_housekeeper_api.py`; não há procedimento ao vivo separado.

Registre a data e o resultado de cada passo no seu próprio changelog; o ADR lista esta demonstração em "Ainda não verificado em um Hub real" até que você a tenha feito.

## 4. Pausar e retomar

Fale com o bot **AITown Housekeeper** a partir de uma conta da allowlist (`TELEGRAM_OPERATOR_USER_IDS` no perfil do poller e, de forma independente, `HOUSEKEEPER_OPERATOR_USER_IDS` no perfil da API; os dois são conferidos).

| Comando | Efeito |
|---|---|
| `/status` | `State: running` ou `paused`; contagens de defeitos abertos, em tratamento, devolvidos, adiados e com aplicação pendente |
| `/defects` | os defeitos abertos (até 15) com as marcas `handling`, `handed-off`, `deferred`, `pending-apply` |
| `/pause` | persistido na API: nenhum lease novo é concedido e o scheduler adia todo tick com o motivo `paused`, então nenhum container é criado. Uma execução já em andamento **não** é encerrada |
| `/resume` | remove a pausa |

Para parar uma execução que já está trabalhando: `/handoff <id>` revoga o lease; o runner percebe no próximo heartbeat (a cada um terço do TTL do lease, 500 s com os padrões iniciais) e para sem escrever. Para parar na hora use `docker rm -f aitown-hk-<run-id>` (`docker ps --filter label=aitown.io/managed-by=sandbox-broker-housekeeper` lista as execuções).

## 5. Ler as métricas de execução

Todos os números vêm de componentes confiáveis (o scheduler, a API, o estado de saída dos próprios containers, o provedor), nunca do relato do agente.

| Fonte | O que mostra |
|---|---|
| `docker logs aitown-housekeeper-scheduler` | uma linha JSON por evento: `tick` (`outcome` = `started`, `deferred` ou `idle`, com `reason`, `defect_id`, `run_id`), `run_finished` (`outcome`, `exit_code`), `reaped`, e `api_error`, `broker_error`, `start_refused`, `start_failed`, `defer_report_failed` |
| textfile do node-exporter `/var/lib/aitown/textfile/housekeeper_scheduler.prom`, enviado ao VictoriaMetrics do Spoke pelo `vmagent` existente | `housekeeper_scheduler_runs_started_total`, `housekeeper_scheduler_deferred_total{reason}`, `housekeeper_scheduler_runs_finished_total{outcome}` (`exit_ok`, `max_cost`, `schema_violation`, `killed`, `oom_killed`, `exit_error`), `housekeeper_scheduler_runs_reaped_total`, `housekeeper_scheduler_run_seconds_total`, `housekeeper_scheduler_last_run_seconds`, `housekeeper_scheduler_day_starts`, `housekeeper_scheduler_last_start_timestamp_seconds`, `housekeeper_scheduler_last_tick_timestamp_seconds` |
| `docker logs aitown-hk-<run-id>` (apenas enquanto o container finalizado ainda existe, no máximo cerca de um tick do scheduler) | os eventos JSON do runner: `leased`, `omp_start` (`context_bytes`, `max_time_s`, `max_cost_usd`), `omp_done` (`exit_code`, `timed_out`, `elapsed_s`), `check` (`command`, `status`), `pr_opened`, `handoff`, `close_requested` |
| o card do defeito (comentários escritos pelo plugin da factory) e `/defects` | trilha durável por defeito: os marcadores de lease, checkpoint, handoff e pedido de fechamento, o motivo do handoff e o diagnóstico; `/defects` mostra as marcas |
| `docker image ls` | tamanhos das imagens |
| a página de uso do provedor para a chave dedicada | tokens e gasto; o runner passa `--max-cost` ao `omp` mas não reporta o gasto |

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

## 7. Benchmark: omp contra Hermes

O ADR (§8) proíbe qualquer afirmação de velocidade, custo ou qualidade até que esta medição exista. Não há harness no repositório; este é o procedimento que o benchmark precisa seguir, em um Hub e repositório de **staging**, nunca em produção.

1. **Fixture.** Escolha um defeito cuja causa raiz e correção correta sejam conhecidas, em uma cópia descartável do repositório fixada no commit anterior à correção. Mantenha o diff esperado privado. Renderize a tarefa uma vez (o módulo `render` do runner, a partir do defeito redigido, do playbook da categoria e do quality gate do `AGENTS.md`) e entregue o **mesmo arquivo de tarefa** aos dois braços.
2. **Igualar.** Mesmo modelo e provedor, mesma superfície de ferramentas (`read`, `grep`, `glob`, `edit`, `write`, `bash`), mesmo orçamento de tempo e custo, mesma allowlist de rede, mesmos limites de container. Para o braço Hermes, use um perfil Hermes de staging com o mesmo conjunto de ferramentas e orçamento. Registre a versão do `omp` (`19.8.2` na data desta escrita) e a do Hermes.
3. **Repetir.** Execute cada braço vezes suficientes para reportar mediana e dispersão (mínimo a máximo ou intervalo interquartil); registre N. Aleatorize a ordem e use um workspace novo a cada vez.
4. **Medir por execução:** tempo até o primeiro diagnóstico, tempo total, tokens de entrada e saída e tokens em cache, custo, chamadas de ferramenta e novas tentativas, sucesso. No braço `omp`, o tempo total vem de `omp_done.elapsed_s` e do evento `run_finished` do scheduler, e tokens e custo dos registros de uso do provedor para a chave dedicada. O tempo até o primeiro diagnóstico e as chamadas de ferramenta precisam do fluxo de eventos JSON do `omp` (`omp-events.jsonl`), que o runner grava no tmpfs `/work` e perde no reaping: capture-o em uma mudança exclusiva de staging, nunca adicionando uma montagem persistente em produção.
5. **Pontue o sucesso** com uma régua fixa decidida antes das execuções: a mudança produzida faz passar o check focado da fixture e corresponde ao comportamento esperado. Handoffs, resultados não verificados e timeouts contam como falhas, não como dado ausente.
6. **Reporte** N, versões, modelo, orçamentos, mediana e dispersão por métrica para os dois braços, e a régua. Só então atualize os objetivos do ADR com resultados.

## 8. Desabilitar e reverter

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
4. **Revogar o que o housekeeper guardava:** o token do BotFather (`/revoke`), os tokens de forge do runner e somente leitura no GitHub, a chave de LLM dedicada no provedor, e remova os perfis `hub-housekeeper-*` da workstation (`secrets/hub-housekeeper-*.sops.yaml`) se não pretende reabilitar. Feche os pull requests `housekeeper/*` abertos e apague suas branches.
5. **Dados:** os volumes `housekeeper-data` (estado dos defeitos, pedidos de fechamento), `housekeeper-poller-state` e `housekeeper-scheduler-state` são mantidos de propósito para auditoria. Apague-os com `docker volume rm` só quando não precisar mais desse histórico; um housekeeper reabilitado então começa com os tetos zerados.

## Documentação Relacionada

- [ADR-0013: Housekeeper da Factory](../adr/ADR-0013-factory-housekeeper.md)
- [Runbook de segredos §8: perfis do Housekeeper](secrets.md#8-perfis-do-factory-housekeeper-adr-0013)
- [Software Factory](../software-factory.md#factory-housekeeper-opt-in-adr-0013)
- [Stack do Hub](../hub-stack.md)
- [Modelo de Segurança](../security-model.md)
- [Runbook de observabilidade](observability.md)
