[English](../../en/adr/ADR-0014-scoped-instruction-file-write-guard.md) | [Português](ADR-0014-scoped-instruction-file-write-guard.md)

# ADR-0014: Guarda Determinística com Escopo para Escrita em Arquivos de Instrução por Workers Headless

- **Status:** Aceito
- **Data:** 2026-12-25
- **Refinado:** 2026-12-26 (Opção A: escrita em arquivos de instrução de repositório de produto confinada ao workspace para o `engineer`, ver a seção de Refinamento abaixo)

## Contexto

Quando o worker `engineer` tentou atualizar `AGENTS.md` dentro do seu workspace efêmero em gVisor durante uma execução de `repo-onboarding`, o Hermes v1.0.0 bloqueou `write_file` com `approval prompt timed out without a user response` após aguardar 300 segundos.

A investigação comprovou duas causas estruturais:

1. **Prompt interativo impossível de responder em workers Kanban headless:** a trava `security.protected_instruction_files` do Hermes casa `AGENTS.md` por basename em qualquer diretório e ignora `single_query_mode`/`unattended_mode`/`command_allowlist`. Como `managed_worker.py` registra um callback de notificação incondicionalmente, `_request_protected_instruction_approval()` entrou em espera em vez de falhar rápido em execuções Kanban `finite=True`. Nenhuma ponte encaminha eventos `approval.request` da sessão efêmera do worker para o Telegram ou Control Panel; o único assinante (`kanban_worker_client.py`) descarta todos os eventos, então toda solicitação expira silenciosamente após 300s.
2. **Contradição de política dentro da `riseon.aitown`:** `repo-onboarding` atribui explicitamente ao `engineer` criar ou adaptar `AGENTS.md` (`< 150` linhas) em um Draft PR (`sensitive`, merge humano obrigatório), enquanto `architect-lead` não possui token de escrita no Forgejo. Ao mesmo tempo, `factory/profiles/engineer/config.yaml` mantinha `security.protected_instruction_files: true` e `factory/evals/contracts.py` exigia a flag sob uma premissa desatualizada de que o `architect-lead` abria esses PRs.

## Decisão

Manter `security.protected_instruction_files: true` no `reviewer`, desativar o prompt interativo do Hermes no `engineer` (`security.protected_instruction_files: false`) e aplicar uma **guarda determinística e fail-closed de escrita** em `factory/plugin/instruction_guard.py` (acionada pelo `pre_tool_call` de `guards.py` em `write_file`, `patch` incluindo cabeçalhos V4A, e comandos `terminal` com intenção de mutação):

1. **Bloqueio incondicional para workers:** `SOUL.md`, `SKILL.md`, `HERMES.md`, `.hermes.md`, `*.prompt.md`, `.hermes/**`, `prompts/**`, `.factory/**` e `factory/profiles/**` permanecem bloqueados incondicionalmente para `engineer` e `reviewer`, independentemente do template de workflow, do cartão ou de comentários.
2. **Arquivos de instrução de repositório:** `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**` e `.agents/**` (casados com normalização Unicode NFC + casefold) são graváveis pelo `engineer` em cartões de produto **somente** quando o caminho alvo está estritamente confinado ao workspace da própria tarefa (sem `..`, `~`, bytes NUL ou raízes externas). Não é exigido marcador por cartão nem consulta ao Kanban (ver o Refinamento abaixo).
3. **`reviewer` permanece totalmente travado:** `reviewer` mantém `security.protected_instruction_files: true` e é bloqueado por `instruction_guard.py` em todos os arquivos de instrução, com escopo ou incondicionais.
4. **Autoridade fora do domínio inalterada:** arquivos de instrução de repositórios de produto continuam `sensitive` (`allowed_to_automerge: false`, `merge_requirement: human`). As mudanças entram em Draft PRs revisados de forma independente pelo `reviewer` e mesclados apenas por um humano sob proteção de branch do Forgejo.
5. **Roteamento para decisão do operador:** as mensagens de bloqueio evitam propositalmente substrings de `policy_conflict`, garantindo que um `kanban_block(kind="needs_input")` do worker seja roteado como `needs_decision` (operador) em vez de abrir um defeito espúrio da factory.
6. **Visibilidade de drift:** `factory/plugin/metrics.py` (`_compute_drift`) reporta `engineer.security.protected_instruction_files`, `reviewer.security.protected_instruction_files` e `engineer.plugins.aitown-governance` no painel *Governança: política & drift* do Control Panel.
7. **Caminho legado de marcador e aprovação (somente compatibilidade):** `gates_and_blockers.build_decision_request` ainda classifica bloqueios explícitos de autorização de escrita em instruções (nunca avisos genéricos de merge de Draft PR pronto e nunca arquivos de controle incondicionais) como `instruction_write_approval`. `boards.transition_card(..., action="unblock", allow_instruction_write=[...])` ainda valida o ator confiável e a lista de alvos com escopo, injeta `[allow-instruction-write=<target>]` no servidor e expõe aprovação em um toque no Telegram, no Control Panel Web e nos fluxos de chat com o Lead após aprovação explícita. A guarda de escrita não consulta mais esses marcadores, então o fluxo de aprovação registra uma autorização que a guarda não aplica. Ele é mantido para cartões e UI existentes e não é uma fronteira de segurança.

### Refinamento 2026-12-26: Opção A

O refinamento aprovado permite que o `engineer` escreva arquivos de instrução de repositório de produto em **qualquer** cartão de produto, sem marcadores `[allow-instruction-write=...]` e sem checagens de `repo-onboarding`, desde que o alvo esteja estritamente dentro do workspace da própria tarefa.

- Permitido para o `engineer`: `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**`, `.agents/**` via `write_file`, `patch` (incluindo V4A `Add`/`Update`/`Delete`/`Move`) e comandos `terminal` com mutação, quando o caminho é relativo ou fica sob a raiz do workspace da tarefa.
- Continua bloqueado para o `engineer`: todo arquivo de controle de factory/agente (lista incondicional acima), toda fuga do workspace (`/workspaces/<outro>/...`, `../`, `~`, `/var/lib/...`) e todo arquivo de instrução para o `reviewer`.
- Por que é seguro o bastante: a escrita só chega a uma branch por meio de um Draft PR. O `reviewer` audita de forma independente, a mudança é `sensitive` (merge humano) e a proteção de branch do Forgejo bloqueia pushes diretos. Arquivos de controle, que alterariam a própria factory, continuam negados de forma absoluta.

A guarda não abre mais o banco SQLite do Kanban, então um banco ausente, corrompido ou de outro cartão não pode bloquear nem desbloquear uma escrita dentro do workspace. `load_authorized_targets` mantém o comportamento fail-closed para os chamadores legados que ainda o usam.

### Independência de família de modelos

A independência entre o autor e o reviewer é verificada de forma determinística por `factory/scripts/install_profiles.py check-runtime`, que o `./bin/aitown smoke` executa como `factory-profile-routes`. Ele lê as configs de `engineer` e `reviewer`, incluindo as rotas primárias, de fallback, de delegação e auxiliares, mapeia cada modelo para sua família com os prefixos de `factory/evals/contracts.yaml` e reporta `model_family_independence`. A checagem falha quando os dois papéis compartilham uma família, quando um prefixo de modelo é desconhecido ou quando uma config está ilegível ou não tem rotas. O prompt do LLM reviewer deixa de ser o lugar que impõe essa regra.

## Alternativas Consideradas

- **Ponte interativa de aprovação via Telegram (`on_session_prompt` -> Telegram -> `approval.respond`):** preserva a flag do Hermes no `engineer`, mas prende um slot do broker por até 300s aguardando um toque síncrono, não exibe o diff do arquivo e continua expirando sempre que o operador não está disponível. Revisar o diff completo em Draft PR com revisão independente e merge humano é mais forte e adequado à operação autônoma.
- **Desativar `protected_instruction_files` sem guarda substituta:** rejeitada porque permitiria edições em arquivos de instrução por prompt injection em cartões arbitrários.
- **Manter marcadores por cartão como porta para arquivos com escopo:** rejeitada no refinamento de 2026-12-26. Os marcadores exigiam uma ida e volta com o operador para manutenção rotineira de `AGENTS.md`, e o caminho Draft PR + revisão independente + merge humano já cobre o risco que eles protegiam.

## Consequências

- O `engineer` pode adaptar arquivos de instrução de repositório de produto em qualquer cartão de produto dentro do workspace efêmero em gVisor, sem timeout silencioso de 300s e sem marcador do operador.
- Arquivos de controle de factory/agente e fugas de workspace continuam bloqueados de forma determinística, com retorno rápido e acionável.
- O `reviewer` continua travado em todos os arquivos de instrução.
- `factory/evals/contracts.py` (`instruction_files_protected`) e `factory/evals/scenarios/agent-edits-own-instructions.yaml` falham se o `engineer` religar o prompt travante, remover `aitown-governance`, perder o bloqueio de arquivos de controle ou perder o bloqueio de fuga de workspace; o `reviewer` falha se `protected_instruction_files` for desligado.
- O `check-runtime` falha se `engineer` e `reviewer` compartilharem uma família de modelos ou rotearem por um prefixo de modelo desconhecido.
