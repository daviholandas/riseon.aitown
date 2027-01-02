package dispatch

import (
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

const (
	ProblemInfrastructure = "infrastructure"
	ProblemProvider       = "provider"
	ProblemTask           = "task"
	ProblemDecision       = "decision"
	ProblemUnknown        = "unknown"

	// Shared fixed reason strings used by both workflow/service and the single classification table.
	reasonRunLimit             = "Limite de execuções deste item atingido."
	reasonPRClosed             = "O PR foi fechado sem merge."
	reasonUnexpectedProvider   = "O Hermes informou um provedor ou modelo inesperado."
	reasonInvalidSpec          = "O Lead devolveu uma especificação inválida ou a issue mudou."
	reasonSpecSize             = "A especificação excede o limite de tamanho."
	reasonSecretChange         = "O trabalho contém uma possível credencial e não foi publicado."
	reasonSecretPathPrefix     = "O trabalho contém uma possível credencial em "
	reasonEngineerBlocked      = "O Engineer relatou um impedimento."
	reasonNoChanges            = "O Engineer devolveu uma árvore sem alterações."
	reasonSensitivePolicy      = "A política de caminhos sensíveis da branch padrão está indisponível ou inválida."
	reasonPRNotDraft           = "O trabalho não foi salvo porque o PR não pode voltar a rascunho."
	reasonReviewNotIndependent = "A revisão não usou um provedor independente no head esperado."
	reasonSecondReviewer       = "Não há modelo independente configurado para a segunda revisão desta tarefa sensível. Configure outro provedor para o Reviewer na tela Agentes e tente novamente."
	reasonTokenLimitPrefix     = "A execução foi interrompida por atingir o limite rígido de tokens"
	reasonUnconfirmedResult    = "O Hermes terminou sem confirmar o resultado ou o consumo. Tente novamente e, se persistir, peça ao operador para verificar os logs locais."
)

type reasonEntry struct {
	id            string
	typ           string
	exact         string
	prefix        string
	failureKind   string
	actor         string
	ownerAction   string
	needsOwner    bool
	causeKey      string
	countsAttempt bool
}

// problemState captures live recovery state so actor and ownerAction always
// reflect who actually acts TODAY. When #121 (Housekeeper repair) and #142
// (provider switch after chain exhaustion) land, only reasonCatalog needs
// updating.
type problemState struct {
	// agentNext is what the factory does by itself about a failed run: "retry" or "change".
	agentNext           string
	autoContinuePending bool
	// autoContinueUsed: the task has no automatic continuation left. autoContinueHeld: continuing would drop
	// work saved on its branch.
	autoContinueUsed        bool
	autoContinueHeld        bool
	formatCorrectionPending bool
}

// reasonCatalog is the single source of truth mapping every dispatcher/runner
// stop reason to its problem type, who acts TODAY, the concrete dashboard
// action available today, and whether the stop consumes a task attempt.
var reasonCatalog = []reasonEntry{
	// Structured runner failure kinds (checked first from recorded runner metadata).
	// Today no automatic provider switcher acts after the fallback chain is exhausted (#142).
	{
		id:            "quota",
		typ:           ProblemProvider,
		failureKind:   "quota",
		actor:         "Dono",
		ownerAction:   "Escolha outro provedor na tela Agentes e clique em Tentar novamente, ou aguarde a renovação da cota.",
		needsOwner:    true,
		causeKey:      "provider:quota",
		countsAttempt: true,
	},
	{
		id:            "login",
		typ:           ProblemProvider,
		failureKind:   "login",
		actor:         "Dono",
		ownerAction:   "Renove o login desse provedor no Hermes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:login",
		countsAttempt: true,
	},
	{
		id:            "unavailable",
		typ:           ProblemProvider,
		failureKind:   "unavailable",
		actor:         "Dono",
		ownerAction:   "Aguarde o provedor voltar ou escolha outro provedor na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:unavailable",
		countsAttempt: true,
	},
	{
		id:            "unknown_model",
		typ:           ProblemProvider,
		failureKind:   "unknown_model",
		actor:         "Dono",
		ownerAction:   "Confira o modelo configurado na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:unknown_model",
		countsAttempt: true,
	},

	// Failure kinds only the agent runtime reports. It changes the agent by itself.
	{
		id:            "provider",
		typ:           ProblemProvider,
		failureKind:   "provider",
		actor:         "Factory",
		ownerAction:   "Confira o estado da CLI na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:refused",
		countsAttempt: true,
	},
	{
		id:            "agent",
		typ:           ProblemTask,
		failureKind:   "agent",
		actor:         "Dono",
		ownerAction:   "Abra Ver detalhes técnicos, ajuste a issue se precisar e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	// Limits of the agent runtime: after them the owner decides.
	{
		id:            "no_agent_left",
		typ:           ProblemDecision,
		exact:         reasonNoAgentLeft,
		actor:         "Dono",
		ownerAction:   "Ajuste a issue ou a ordem dos agentes na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "agent_changes",
		typ:           ProblemDecision,
		prefix:        reasonAgentChanges,
		actor:         "Dono",
		ownerAction:   "Veja quem trabalhou e por que falhou. Clique em Tentar novamente para liberar novas trocas.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "plan_invalid",
		typ:           ProblemDecision,
		exact:         reasonPlanInvalid,
		actor:         "Dono",
		ownerAction:   "Mova o item para Refinamento para o Lead escrever a especificação de novo, ou restaure o texto aprovado e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: false,
	},
	{
		id:            "parts_failed",
		typ:           ProblemDecision,
		prefix:        reasonPartsFailed,
		actor:         "Dono",
		ownerAction:   "Veja as partes e por que falharam. Clique em Tentar novamente para fazê-las outra vez.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "lead_stuck",
		typ:           ProblemDecision,
		exact:         reasonLeadStuck,
		actor:         "Dono",
		ownerAction:   "Veja as decisões do Lead e clique em Tentar novamente, ou ajuste a issue.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "no_lead",
		typ:           ProblemDecision,
		exact:         reasonNoLead,
		actor:         "Dono",
		ownerAction:   "Confira a ordem dos agentes do Lead na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "plan_needs_runtime",
		typ:           ProblemInfrastructure,
		exact:         reasonPlanNeedsRuntime,
		actor:         "Dono",
		ownerAction:   "Configure o runtime de agentes no servidor e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "part_tokens",
		typ:           ProblemDecision,
		exact:         reasonPartTokens,
		actor:         "Dono",
		ownerAction:   "Peça ao Lead para dividir a parte ou clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "task_tokens",
		typ:           ProblemDecision,
		prefix:        reasonTaskTokens,
		actor:         "Dono",
		ownerAction:   "Clique em Tentar novamente para dar à tarefa um novo limite, ou divida-a em issues menores.",
		needsOwner:    true,
		countsAttempt: true,
	},

	// Proven infrastructure stops (never consume task attempts).
	// With continuations left, most of them continue by themselves once the cause is verified as gone
	// (continuation.go). These texts are for when they do not.
	{
		id:            "sandbox_memory",
		typ:           ProblemInfrastructure,
		exact:         reasonMemory,
		actor:         "Operador / Dono",
		ownerAction:   "A Factory não continua sozinha agora. Reduza o paralelismo de testes ou builds na tarefa e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "infra:memory",
		countsAttempt: false,
	},
	{
		id:            "factory",
		typ:           ProblemInfrastructure,
		exact:         reasonFactory,
		actor:         "Operador / Dono",
		ownerAction:   "Verifique o runner, o broker e os serviços no servidor e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "infra:factory",
		countsAttempt: false,
	},
	{
		id:            "interrupted",
		typ:           ProblemInfrastructure,
		exact:         reasonInterrupted,
		actor:         "Operador / Dono",
		ownerAction:   "Verifique se o runner está saudável e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "infra:interrupted",
		countsAttempt: false,
	},
	{
		id:            "checkout_lost",
		typ:           ProblemInfrastructure,
		exact:         reasonCheckoutLost,
		actor:         "Dono",
		ownerAction:   "Clique em Tentar novamente para recomeçar com um checkout novo.",
		needsOwner:    true,
		causeKey:      "infra:checkout",
		countsAttempt: false,
	},

	// Unproven Hermes exits/failures: classified explicitly as unknown (count attempts as before).
	{
		id:            "hermes_generic",
		typ:           ProblemUnknown,
		exact:         reasonRun,
		prefix:        reasonRun,
		actor:         "Operador / Dono",
		ownerAction:   "Abra Ver detalhes técnicos, verifique os logs locais do Hermes se persistir e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "hermes_incomplete",
		typ:           ProblemUnknown,
		prefix:        "O Hermes não concluiu a execução",
		actor:         "Operador / Dono",
		ownerAction:   "Abra Ver detalhes técnicos, verifique os logs locais do Hermes se persistir e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "unconfirmed_result",
		typ:           ProblemUnknown,
		exact:         reasonUnconfirmedResult,
		actor:         "Operador / Dono",
		ownerAction:   "Abra Ver detalhes técnicos, verifique os logs locais do Hermes se persistir e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},

	// Provider stops from dispatcher policy checks.
	{
		id:            "unexpected_provider",
		typ:           ProblemProvider,
		exact:         reasonUnexpectedProvider,
		actor:         "Dono",
		ownerAction:   "Confira os modelos permitidos na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:policy",
		countsAttempt: true,
	},
	{
		id:            "review_not_independent",
		typ:           ProblemProvider,
		exact:         reasonReviewNotIndependent,
		actor:         "Dono",
		ownerAction:   "Configure um provedor diferente para o Reviewer na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:independence",
		countsAttempt: true,
	},
	{
		id:            "second_reviewer",
		typ:           ProblemProvider,
		exact:         reasonSecondReviewer,
		actor:         "Dono",
		ownerAction:   "Configure outro provedor para o Reviewer na tela Agentes e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "provider:independence",
		countsAttempt: true,
	},

	// Decision stops (Owner acts first).
	{
		id:            "readiness_required",
		typ:           ProblemDecision,
		exact:         reasonReadinessRequired,
		actor:         "Factory",
		ownerAction:   "Aguarde o Lead verificar se a task tem todas as informações necessárias antes de ir para Pronto.",
		needsOwner:    true,
		countsAttempt: false,
	},
	{
		id:            "readiness_questions",
		typ:           ProblemDecision,
		exact:         reasonReadinessQuestions,
		actor:         "Dono",
		ownerAction:   "Responda às perguntas de prontidão na task ou edite o texto para continuar.",
		needsOwner:    true,
		countsAttempt: false,
	},
	{
		id:            "readiness_lead_unavailable",
		typ:           ProblemInfrastructure,
		exact:         reasonReadinessLeadUnavailable,
		actor:         "Operador / Dono",
		ownerAction:   "Verifique a disponibilidade do Lead na tela Agentes. A task será verificada novamente quando o Lead voltar.",
		needsOwner:    true,
		countsAttempt: false,
	},
	{
		id:            "approval",
		typ:           ProblemDecision,
		exact:         reasonApproval,
		actor:         "Dono",
		ownerAction:   "Leia a versão atual da issue e aprove movendo para Pronto.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "sensitive",
		typ:           ProblemDecision,
		exact:         reasonSensitive,
		actor:         "Dono",
		ownerAction:   "Revise o diff sensível no GitHub e, se estiver correto, aprove movendo para Pronto.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "accept_history",
		typ:           ProblemDecision,
		exact:         reasonHistory,
		actor:         "Dono",
		ownerAction:   "Confira as labels no GitHub e confirme em Aceitar histórico.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "tamper",
		typ:           ProblemDecision,
		prefix:        "Outro ator (",
		actor:         "Dono",
		ownerAction:   "Revise no GitHub quem alterou as labels ou o controle desta issue e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "human_input",
		typ:           ProblemDecision,
		exact:         reasonInput,
		actor:         "Dono",
		ownerAction:   "Responda às dúvidas na issue para deixá-la completa e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "engineer_blocked",
		typ:           ProblemDecision,
		exact:         reasonEngineerBlocked,
		actor:         "Dono",
		ownerAction:   "Leia a dúvida do Engineer e use Responder e continuar no painel.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "too_many_edits",
		typ:           ProblemDecision,
		exact:         reasonTooManyEdits,
		actor:         "Dono",
		ownerAction:   "Abra uma nova issue com o texto atualizado para continuar.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "stopped",
		typ:           ProblemDecision,
		exact:         reasonStopped,
		actor:         "Dono",
		ownerAction:   "Clique em Tentar novamente para retomar a execução.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "ended_by_owner",
		typ:           ProblemDecision,
		exact:         reasonEndedByOwner,
		actor:         "Dono",
		ownerAction:   "Nenhuma ação necessária; a tarefa foi encerrada.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "returned_by_owner",
		typ:           ProblemDecision,
		exact:         reasonReturnedByOwner,
		actor:         "Dono",
		ownerAction:   "Nenhuma ação necessária; a tarefa foi devolvida para uma nova rodada.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "stop_not_confirmed",
		typ:           ProblemInfrastructure,
		exact:         reasonStopNotConfirmed,
		actor:         "Operador / Dono",
		ownerAction:   "Verifique se o runner está respondendo. O item permanece aberto até a parada ser confirmada.",
		needsOwner:    true,
		causeKey:      "infra:stop",
		countsAttempt: false,
	},

	// Task stops: today the owner must take the concrete dashboard action.
	{
		id:            "revisions",
		typ:           ProblemTask,
		exact:         reasonRevisions,
		actor:         "Dono",
		ownerAction:   "Revise o CI e os pedidos de mudança no GitHub. Para liberar novas rodadas, mova para Refinamento.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "branch_changed",
		typ:           ProblemTask,
		exact:         reasonBranch,
		actor:         "Dono",
		ownerAction:   "Confira a branch e o PR no GitHub. Desfaça a alteração externa e clique em Tentar novamente, ou encerre a task.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "unsafe_tree",
		typ:           ProblemTask,
		exact:         reasonUnsafe,
		actor:         "Dono",
		ownerAction:   "Abra Ver detalhes técnicos, ajuste a tarefa para não alterar caminhos protegidos e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "prompt_size",
		typ:           ProblemTask,
		exact:         reasonPromptSize,
		actor:         "Dono",
		ownerAction:   "Reduza o texto da issue ou divida a tarefa em issues menores e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "spec_size",
		typ:           ProblemTask,
		exact:         reasonSpecSize,
		actor:         "Dono",
		ownerAction:   "Encurte a issue e clique em Tentar novamente, ou encerre a task e crie features menores.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "invalid_spec",
		typ:           ProblemTask,
		exact:         reasonInvalidSpec,
		actor:         "Dono",
		ownerAction:   "Revise o conteúdo atual da issue e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "run_limit",
		typ:           ProblemTask,
		exact:         reasonRunLimit,
		actor:         "Dono",
		ownerAction:   "Este item atingiu o limite de 50 execuções. Abra uma nova issue para continuar.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "token_limit",
		typ:           ProblemTask,
		prefix:        reasonTokenLimitPrefix,
		actor:         "Dono",
		ownerAction:   "Divida a tarefa em partes menores ou ajuste run_token_limit e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "secret_change",
		typ:           ProblemTask,
		exact:         reasonSecretChange,
		prefix:        strings.TrimSpace(reasonSecretPathPrefix),
		actor:         "Dono",
		ownerAction:   "Ajuste a tarefa para não incluir credenciais e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "no_changes",
		typ:           ProblemTask,
		exact:         reasonNoChanges,
		actor:         "Dono",
		ownerAction:   "Confira se a tarefa já estava resolvida ou se a especificação ficou vaga. Ajuste a issue e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "sensitive_policy",
		typ:           ProblemTask,
		exact:         reasonSensitivePolicy,
		actor:         "Dono",
		ownerAction:   "Corrija ou restaure o arquivo factory.yaml na branch padrão e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "pr_not_draft",
		typ:           ProblemTask,
		exact:         reasonPRNotDraft,
		actor:         "Dono",
		ownerAction:   "Verifique o PR no GitHub e clique em Tentar novamente após corrigir o estado de rascunho.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "pr_closed",
		typ:           ProblemTask,
		exact:         reasonPRClosed,
		actor:         "Dono",
		ownerAction:   "Reabra o PR no GitHub e clique em Tentar novamente, ou encerre a task.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "merged_during_review",
		typ:           ProblemTask,
		exact:         reasonMergedReview,
		actor:         "Factory",
		ownerAction:   "Nenhuma ação necessária; o PR já foi mesclado.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "invalid_output",
		typ:           ProblemTask,
		actor:         "Dono",
		ownerAction:   "Confira os problemas em Ver detalhes técnicos, ajuste a issue se precisar e clique em Tentar novamente.",
		needsOwner:    true,
		countsAttempt: true,
	},
}

func problemTypeLabel(typ string) string {
	switch typ {
	case ProblemInfrastructure:
		return "Infraestrutura"
	case ProblemProvider:
		return "Provedor"
	case ProblemTask:
		return "Tarefa"
	case ProblemDecision:
		return "Decisão"
	default:
		return "Não identificado"
	}
}

func classifyProblem(reason, failureKind, provider string, hasProblems bool) *board.ProblemInfo {
	return classifyProblemWithState(reason, failureKind, provider, hasProblems, problemState{})
}

// classifyProblemWithState assigns exactly one problem type strictly from
// recorded dispatcher and runner facts. Untrusted text from repositories,
// commands, or agent messages is never passed here and can never pick the type.
func classifyProblemWithState(reason, failureKind, provider string, hasProblems bool, st problemState) *board.ProblemInfo {
	reason = strings.TrimSpace(reason)
	fk := strings.TrimSpace(failureKind)
	var matched *reasonEntry

	if fk != "" && fk != "other" {
		for idx := range reasonCatalog {
			if reasonCatalog[idx].failureKind == fk {
				matched = &reasonCatalog[idx]
				break
			}
		}
	}
	if matched == nil && reason != "" {
		for idx := range reasonCatalog {
			e := &reasonCatalog[idx]
			if e.exact != "" && reason == e.exact {
				matched = e
				break
			}
		}
	}
	if matched == nil && reason != "" {
		for idx := range reasonCatalog {
			e := &reasonCatalog[idx]
			if e.prefix != "" && strings.HasPrefix(reason, e.prefix) {
				matched = e
				break
			}
		}
	}
	if matched == nil && (hasProblems || strings.Contains(reason, "violaram o contrato") || strings.Contains(reason, "violou o contrato")) {
		for idx := range reasonCatalog {
			if reasonCatalog[idx].id == "invalid_output" {
				matched = &reasonCatalog[idx]
				break
			}
		}
	}
	if matched == nil {
		return &board.ProblemInfo{
			Type:        ProblemUnknown,
			TypeLabel:   problemTypeLabel(ProblemUnknown),
			ReasonID:    "unknown",
			Reason:      reason,
			Actor:       "Operador / Dono",
			OwnerAction: "Abra Ver detalhes técnicos para investigar e clique em Tentar novamente quando resolver a causa.",
			NeedsOwner:  true,
		}
	}

	actor := matched.actor
	ownerAction := matched.ownerAction
	needsOwner := matched.needsOwner
	causeKey := matched.causeKey
	if autoContinueVerifiable(matched.id) {
		switch {
		case st.autoContinuePending:
			actor, needsOwner = "Factory", false
			ownerAction = pendingContinuation(matched.id)
		case st.autoContinueUsed:
			ownerAction = "As 2 continuações automáticas já foram usadas. " + strings.TrimPrefix(ownerAction, "A Factory não continua sozinha agora. ")
			// A group of its own, so that the alert of the same cause does not swallow this one.
			causeKey += ":used"
		case st.autoContinueHeld:
			ownerAction = "A Factory não recomeça sozinha porque a branch da tarefa não tem o que ela salvou. Confira a branch no GitHub e clique em Tentar novamente."
		}
	}
	if matched.id == "invalid_output" && st.formatCorrectionPending {
		actor = "Factory"
		ownerAction = "Nenhuma ação necessária agora. A Factory está executando uma correção automática de formato."
		needsOwner = false
	}

	if st.agentNext != "" {
		actor, needsOwner = "Factory", false
		ownerAction = "Nenhuma ação necessária: a Factory passa o trabalho para outro agente."
		if st.agentNext == "retry" {
			ownerAction = "Nenhuma ação necessária: a Factory tenta mais uma vez com o mesmo agente."
		}
	}
	if matched.typ == ProblemProvider && causeKey != "" {
		if pk := notifyProviderKey(provider); pk != "" {
			causeKey += ":" + pk
		}
	}
	if reason == "" {
		reason = problemTypeLabel(matched.typ)
	}
	return &board.ProblemInfo{
		Type:        matched.typ,
		TypeLabel:   problemTypeLabel(matched.typ),
		ReasonID:    matched.id,
		Reason:      reason,
		CauseKey:    causeKey,
		Actor:       actor,
		OwnerAction: ownerAction,
		NeedsOwner:  needsOwner,
	}
}

// pendingContinuation says what the factory does by itself, and what is left to the owner if it cannot.
func pendingContinuation(reasonID string) string {
	what := map[string]string{
		"interrupted":    "continua automaticamente quando o runner responder saudável",
		"factory":        "continua automaticamente quando o runner e os serviços da execução estiverem saudáveis",
		"checkout_lost":  "recomeça de um checkout novo da branch publicada (as alterações não publicadas da execução anterior se perderam)",
		"sandbox_memory": "continua automaticamente com mais memória no ambiente de trabalho",
	}[reasonID]
	return "Nenhuma ação necessária agora. A Factory " + what + " (até 2 vezes por tarefa). " +
		"Se em 15 minutos ela não continuar, verifique o servidor e clique em Tentar novamente."
}

func problemReasonID(reason, failureKind, provider string, hasProblems bool) (string, bool) {
	reason = strings.TrimSpace(reason)
	fk := strings.TrimSpace(failureKind)
	if fk != "" && fk != "other" {
		for idx := range reasonCatalog {
			if reasonCatalog[idx].failureKind == fk {
				return reasonCatalog[idx].id, true
			}
		}
	}
	if reason != "" {
		for idx := range reasonCatalog {
			e := &reasonCatalog[idx]
			if e.exact != "" && reason == e.exact {
				return e.id, true
			}
		}
		for idx := range reasonCatalog {
			e := &reasonCatalog[idx]
			if e.prefix != "" && strings.HasPrefix(reason, e.prefix) {
				return e.id, true
			}
		}
	}
	if hasProblems || strings.Contains(reason, "violaram o contrato") || strings.Contains(reason, "violou o contrato") {
		return "invalid_output", true
	}
	return "", false
}

func stampRunProblem(run *board.Run, reason string) {
	if run == nil {
		return
	}
	effective := reason
	if effective == "" && run.Error != nil {
		effective = *run.Error
	}
	if effective == "" && run.FailureKind == "" && len(run.Problems) == 0 {
		return
	}
	info := classifyProblemWithState(effective, run.FailureKind, run.Provider, len(run.Problems) > 0, problemState{agentNext: run.NextStep})
	run.ProblemType = info.Type
	run.ProblemCause = info.CauseKey
	run.ProblemReasonID = info.ReasonID
	run.ProblemActor = info.Actor
	run.ProblemOwnerAct = info.OwnerAction
}
