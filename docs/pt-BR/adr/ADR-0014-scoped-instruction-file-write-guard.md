[English](../../en/adr/ADR-0014-scoped-instruction-file-write-guard.md) | [Português](ADR-0014-scoped-instruction-file-write-guard.md)

# ADR-0014: Guarda Determinística com Escopo para Escrita em Arquivos de Instrução por Workers Headless

- **Status:** Aceito
- **Data:** 2026-12-25

## Contexto

Quando o worker `engineer` tentou atualizar `AGENTS.md` dentro do seu workspace efêmero em gVisor durante uma execução de `repo-onboarding`, o Hermes v1.0.0 bloqueou `write_file` com `approval prompt timed out without a user response` após aguardar 300 segundos.

A investigação comprovou duas causas estruturais:

1. **Prompt interativo impossível de responder em workers Kanban headless:** a trava `security.protected_instruction_files` do Hermes casa `AGENTS.md` por basename em qualquer diretório e ignora `single_query_mode`/`unattended_mode`/`command_allowlist`. Como `managed_worker.py` registra um callback de notificação incondicionalmente, `_request_protected_instruction_approval()` entrou em espera em vez de falhar rápido em execuções Kanban `finite=True`. Nenhuma ponte encaminha eventos `approval.request` da sessão efêmera do worker para o Telegram ou Control Panel; o único assinante (`kanban_worker_client.py`) descarta todos os eventos, então toda solicitação expira silenciosamente após 300s.
2. **Contradição de política dentro da `riseon.aitown`:** `repo-onboarding` atribui explicitamente ao `engineer` criar ou adaptar `AGENTS.md` (`< 150` linhas) em um Draft PR (`sensitive`, merge humano obrigatório), enquanto `architect-lead` não possui token de escrita no Forgejo. Ao mesmo tempo, `factory/profiles/engineer/config.yaml` mantinha `security.protected_instruction_files: true` e `factory/evals/contracts.py` exigia a flag sob uma premissa desatualizada de que o `architect-lead` abria esses PRs.

## Decisão

Manter `security.protected_instruction_files: true` no `reviewer`, desativar o prompt interativo do Hermes no `engineer` (`security.protected_instruction_files: false`) e aplicar uma **guarda determinística, fail-closed e com escopo por cartão** em `factory/plugin/instruction_guard.py` (acionada pelo `pre_tool_call` de `guards.py` em `write_file`, `patch` incluindo cabeçalhos V4A, e comandos `terminal` com intenção de mutação):

1. **Bloqueio incondicional para workers:** `SOUL.md`, `SKILL.md`, `HERMES.md`, `.hermes.md`, `*.prompt.md`, `.hermes/**`, `prompts/**`, `.factory/**` e `factory/profiles/**` permanecem bloqueados incondicionalmente para `engineer` e `reviewer`, independentemente do template ou de marcadores em comentários.
2. **Arquivos de instrução de repositório com escopo:** `AGENTS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, `.cursor/**`, `.claude/**` e `.agents/**` (casados com normalização Unicode NFC + casefold) são fail-closed por padrão e graváveis pelo `engineer` **apenas** quando:
   - O caminho alvo está estritamente confinado ao workspace do próprio cartão (sem `..`, `~`, byte NUL ou raízes externas), **e**
   - A leitura somente-leitura do SQLite do Kanban confirma autorização persistida pelo servidor: `workflow_template_id == "repo-onboarding"` criado por autor confiável (somente `AGENTS.md`), ou marcador explícito `[allow-instruction-write=<target|repo-instructions>]` escrito por autor confiável (`operator`, `operator ...`, `architect-lead`, `factory-control-panel`, `control-panel`, `dashboard`, `desktop`, `default`). Texto `[actor=...]` no corpo do comentário nunca é confiável; banco ausente ou ilegível falha fechado.
3. **`reviewer` permanece totalmente travado:** `reviewer` mantém `security.protected_instruction_files: true` e também é bloqueado por `instruction_guard.py` mesmo em cartões autorizados.
4. **Autoridade fora do domínio inalterada:** arquivos de instrução de repositórios de produto continuam `sensitive` (`allowed_to_automerge: false`, `merge_requirement: human`). As mudanças entram em Draft PRs revisados de forma independente pelo `reviewer` e mesclados apenas por um humano sob proteção de branch do Forgejo.
5. **Roteamento para decisão do operador:** a mensagem de bloqueio não autorizado evita propositalmente substrings de `policy_conflict`, garantindo que um `kanban_block(kind="needs_input")` do worker seja roteado como `needs_decision` (operador) em vez de abrir um defeito espúrio da factory.
6. **Visibilidade de drift:** `factory/plugin/metrics.py` (`_compute_drift`) reporta `engineer.security.protected_instruction_files`, `reviewer.security.protected_instruction_files` e `engineer.plugins.aitown-governance` no painel *Governança: política & drift* do Control Panel.
7. **Aprovação dinâmica pelo operador (sem digitar marcador na workstation):** `gates_and_blockers.build_decision_request` classifica bloqueios explícitos de autorização de escrita em instruções (nunca avisos genéricos de merge de Draft PR pronto e nunca arquivos de controle incondicionais) como `instruction_write_approval`. `boards.transition_card(..., action="unblock", allow_instruction_write=[...])` valida o ator confiável e a lista de alvos com escopo, injeta `[allow-instruction-write=<target>]` no servidor no comentário/diretriz persistido e expõe aprovação em um toque no Telegram (botão inline com código stateless de alvo + `/factory unblock <id> --allow-instruction <target>` / `/factory allow-instruction`), no Control Panel Web (ação de um clique + seletor opcional no modal de Destravar) e no chat com o Lead após aprovação explícita. Como `kanban_show` omite `workflow_template_id`, o `engineer` tenta `write_file`/`patch` diretamente em vez de se autobloquear preventivamente e só chama `kanban_block(kind="needs_input")` se o hook realmente bloquear.

## Alternativas Consideradas

- **Ponte interativa de aprovação via Telegram (`on_session_prompt` -> Telegram -> `approval.respond`):** preserva a flag do Hermes no `engineer`, mas prende um slot do broker por até 300s aguardando um toque síncrono, não exibe o diff do arquivo e continua expirando sempre que o operador não está disponível. Revisar o diff completo em Draft PR com revisão independente e merge humano é mais forte e adequado à operação autônoma.
- **Desativar `protected_instruction_files` sem guarda substituta:** rejeitada porque permitiria edições em arquivos de instrução por prompt injection em cartões arbitrários.

## Consequências

- Cartões `repo-onboarding` e cartões explicitamente autorizados conseguem adaptar `AGENTS.md` no workspace efêmero em gVisor sem cair no timeout silencioso de 300s.
- Cartões não autorizados e todos os arquivos de controle continuam bloqueados deterministicamente com retorno rápido e acionável.
- `factory/evals/contracts.py` (`instruction_files_protected`) e `factory/evals/scenarios/agent-edits-own-instructions.yaml` falham se o `engineer` religar o prompt travante, remover `aitown-governance` ou perder o bloqueio fail-closed; `reviewer` falha se `protected_instruction_files` for desligado.
