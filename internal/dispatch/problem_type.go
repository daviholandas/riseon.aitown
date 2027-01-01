package dispatch

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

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
	reasonTokenLimitPrefix     = "A execução foi interrompida por atingir o limite rígido de tokens"
	reasonUnconfirmedResult    = "O Hermes terminou sem confirmar o resultado ou o consumo. Tente novamente e, se persistir, peça ao operador para verificar os logs locais."

	// Bounded automatic continuation for infrastructure causes the factory can
	// verify directly today (currently only runner health after interruption).
	// Unverifiable causes (memory, exit 4/config, checkout lost) are left to
	// the Housekeeper repair flow in #121.
	infraAutoContinueMax      = 2
	infraAutoContinueCooldown = 30 * time.Second
	infraHealthCheckTimeout   = 3 * time.Second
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
	agentNext               string
	autoContinuePending     bool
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
	// Today only "interrupted" with continuations left continues automatically;
	// the others require manual action until #121 lands.
	{
		id:            "sandbox_memory",
		typ:           ProblemInfrastructure,
		exact:         reasonMemory,
		actor:         "Operador / Dono",
		ownerAction:   "Reduza o paralelismo de testes ou builds na tarefa e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "infra:memory",
		countsAttempt: false,
	},
	{
		id:            "factory",
		typ:           ProblemInfrastructure,
		exact:         reasonFactory,
		actor:         "Operador / Dono",
		ownerAction:   "Verifique runner, broker e Hermes no servidor e clique em Tentar novamente.",
		needsOwner:    true,
		causeKey:      "infra:factory",
		countsAttempt: false,
	},
	{
		id:            "interrupted",
		typ:           ProblemInfrastructure,
		exact:         reasonInterrupted,
		actor:         "Operador / Dono",
		ownerAction:   "As 2 continuações automáticas já foram usadas. Verifique se o runner está saudável e clique em Tentar novamente.",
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

	// Decision stops (Owner acts first).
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
	if matched.id == "interrupted" && st.autoContinuePending {
		actor = "Factory"
		ownerAction = "Nenhuma ação necessária agora. A Factory continua automaticamente quando o runner responder saudável (até 2 vezes)."
		needsOwner = false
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
	causeKey := matched.causeKey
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

// autoContinueVerifiable reports whether the factory can verify with existing
// health checks (without changing the runner contract) that the cause is gone.
// Only runner interruption is verifiable today via GET /runs/ returning 404.
// Other infrastructure causes (memory, exit 4/config, checkout lost) are left
// to #121 and are never auto-continued.
func autoContinueVerifiable(reasonID string) bool {
	return reasonID == "interrupted"
}

// runnerHealthy probes the runner HTTP server on its private Unix socket using
// the same lightweight request as healthcheck.py (GET /runs/ returns 404).
func (s *Service) runnerHealthy(ctx context.Context) bool {
	tctx, cancel := context.WithTimeout(ctx, infraHealthCheckTimeout)
	defer cancel()
	_, err := s.runner.call(tctx, http.MethodGet, "", nil)
	if !errors.Is(err, errRunnerMissing) && err != nil {
		return false
	}
	// With the agent runtime both servers must answer: either may hold the next run.
	return !s.agentMode() || s.agentRuntime.healthy(tctx)
}

func (s *Service) needsInfraHealthProbeLocked() bool {
	for _, r := range s.state.data.Items {
		if r == nil || !r.isAutoContinueCandidate() {
			continue
		}
		return true
	}
	return false
}

func (r *record) isAutoContinueCandidate() bool {
	if r == nil || r.Active != nil || r.Closing != nil || r.Closed != nil {
		return false
	}
	if r.tamperOpen() || r.BlockedReason == "" {
		return false
	}
	if r.InfraAutoContinues >= infraAutoContinueMax {
		return false
	}
	info := classifyProblem(r.BlockedReason, "", "", false)
	return info.Type == ProblemInfrastructure && autoContinueVerifiable(info.ReasonID)
}

func (s *Service) tryAutoContinueInfraLocked(ctx context.Context, c *card, r *record, runnerOK bool) (bool, error) {
	if !runnerOK || r == nil || !r.isAutoContinueCandidate() {
		return false, nil
	}
	if !c.item.Blocked || c.issue.State != "open" || !c.valid || s.isProjectPausedLocked(c.repo) {
		return false, nil
	}
	if len(c.undetermined) > 0 || len(unackedTampers(c.tampers, r.TamperAcks)) > 0 {
		return false, nil
	}
	if !s.dispatcherSetBlocked(*c) {
		return false, nil
	}
	now := utcNow()
	if !r.InfraLastContinueAt.IsZero() && now.Sub(r.InfraLastContinueAt) < infraAutoContinueCooldown {
		return false, nil
	}
	if len(r.Runs) > 0 {
		if fin := r.Runs[len(r.Runs)-1].FinishedAt; fin != nil && now.Sub(*fin) < infraAutoContinueCooldown {
			return false, nil
		}
	}
	if slices.ContainsFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" }) {
		if err := s.labels(ctx, *c, "", nil, []string{"blocked"}); err != nil {
			return false, err
		}
		c.issue.Labels = slices.DeleteFunc(c.issue.Labels, func(l label) bool { return l.Name == "blocked" })
	}
	r.InfraAutoContinues++
	r.InfraLastContinueAt = now
	r.BlockedReason = ""
	r.BlockPending = false
	c.item.Blocked = false
	slog.Info("infrastructure stop auto-continued after runner health check",
		"repo", c.repo, "issue", c.issue.Number, "attempt", r.InfraAutoContinues, "max", infraAutoContinueMax)
	if err := s.save(); err != nil {
		return false, err
	}
	s.phaseWake = true
	return true, nil
}
