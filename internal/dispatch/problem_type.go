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
	// Unverifiable causes (memory, exit 4/config, broker/disk, checkout lost)
	// are left to the housekeeper repair flow in #121.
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

// reasonCatalog is the single source of truth mapping every dispatcher/runner
// stop reason to its problem type, who acts first, owner action text, and
// whether the stop consumes a task attempt.
var reasonCatalog = []reasonEntry{
	// Structured runner failure kinds (checked first from recorded runner metadata).
	{
		id:            "quota",
		typ:           ProblemProvider,
		failureKind:   "quota",
		actor:         "Factory (troca de provedor)",
		ownerAction:   "Nenhuma ação necessária agora. A Factory tenta outro provedor disponível ou aguarda a renovação da cota.",
		needsOwner:    false,
		causeKey:      "provider:quota",
		countsAttempt: true,
	},
	{
		id:            "login",
		typ:           ProblemProvider,
		failureKind:   "login",
		actor:         "Dono (renovar login)",
		ownerAction:   "Renove o login desse provedor no Hermes.",
		needsOwner:    true,
		causeKey:      "provider:login",
		countsAttempt: true,
	},
	{
		id:            "unavailable",
		typ:           ProblemProvider,
		failureKind:   "unavailable",
		actor:         "Factory (troca de provedor)",
		ownerAction:   "Nenhuma ação necessária agora. A Factory aguarda o provedor voltar ou usa outro provedor.",
		needsOwner:    false,
		causeKey:      "provider:unavailable",
		countsAttempt: true,
	},
	{
		id:            "unknown_model",
		typ:           ProblemProvider,
		failureKind:   "unknown_model",
		actor:         "Factory (troca de provedor)",
		ownerAction:   "Nenhuma ação necessária agora. Confira o modelo configurado na tela Agentes se persistir.",
		needsOwner:    false,
		causeKey:      "provider:unknown_model",
		countsAttempt: true,
	},

	// Infrastructure stops (Housekeeper acts first; never consume task attempts).
	{
		id:            "sandbox_memory",
		typ:           ProblemInfrastructure,
		exact:         reasonMemory,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper acompanha falhas de memória da infraestrutura.",
		needsOwner:    false,
		causeKey:      "infra:memory",
		countsAttempt: false,
	},
	{
		id:            "factory",
		typ:           ProblemInfrastructure,
		exact:         reasonFactory,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper verifica runner, broker e Hermes.",
		needsOwner:    false,
		causeKey:      "infra:factory",
		countsAttempt: false,
	},
	{
		id:            "interrupted",
		typ:           ProblemInfrastructure,
		exact:         reasonInterrupted,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. A Factory continua automaticamente quando o runner responder saudável (até 2 vezes).",
		needsOwner:    false,
		causeKey:      "infra:interrupted",
		countsAttempt: false,
	},
	{
		id:            "hermes_generic",
		typ:           ProblemInfrastructure,
		exact:         reasonRun,
		prefix:        reasonRun,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper verifica o Hermes e os logs locais.",
		needsOwner:    false,
		causeKey:      "infra:hermes",
		countsAttempt: false,
	},
	{
		id:            "hermes_incomplete",
		typ:           ProblemInfrastructure,
		prefix:        "O Hermes não concluiu a execução",
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper verifica o Hermes e os logs locais.",
		needsOwner:    false,
		causeKey:      "infra:hermes",
		countsAttempt: false,
	},
	{
		id:            "unconfirmed_result",
		typ:           ProblemInfrastructure,
		exact:         reasonUnconfirmedResult,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper verifica o Hermes e os logs locais.",
		needsOwner:    false,
		causeKey:      "infra:hermes",
		countsAttempt: false,
	},
	{
		id:            "checkout_lost",
		typ:           ProblemInfrastructure,
		exact:         reasonCheckoutLost,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O Housekeeper acompanha a perda do checkout preservado.",
		needsOwner:    false,
		causeKey:      "infra:checkout",
		countsAttempt: false,
	},

	// Provider stops from dispatcher policy checks.
	{
		id:            "unexpected_provider",
		typ:           ProblemProvider,
		exact:         reasonUnexpectedProvider,
		actor:         "Factory (troca de provedor)",
		ownerAction:   "Nenhuma ação necessária agora. Confira os modelos permitidos na tela Agentes se persistir.",
		needsOwner:    false,
		causeKey:      "provider:policy",
		countsAttempt: true,
	},
	{
		id:            "review_not_independent",
		typ:           ProblemProvider,
		exact:         reasonReviewNotIndependent,
		actor:         "Factory (troca de provedor)",
		ownerAction:   "Nenhuma ação necessária agora. Confira se o Reviewer usa um provedor diferente do Engineer.",
		needsOwner:    false,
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
		ownerAction:   "Revise no GitHub quem alterou as labels ou o controle desta issue.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "human_input",
		typ:           ProblemDecision,
		exact:         reasonInput,
		actor:         "Dono",
		ownerAction:   "Responda às dúvidas na issue para deixá-la completa.",
		needsOwner:    true,
		countsAttempt: true,
	},
	{
		id:            "engineer_blocked",
		typ:           ProblemDecision,
		exact:         reasonEngineerBlocked,
		actor:         "Dono",
		ownerAction:   "Leia a dúvida do Engineer e responda no painel para continuar.",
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
		ownerAction:   "Nenhuma ação obrigatória. Clique em Tentar novamente quando quiser retomar.",
		needsOwner:    false,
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
		typ:           ProblemDecision,
		exact:         reasonStopNotConfirmed,
		actor:         "Housekeeper",
		ownerAction:   "Nenhuma ação necessária agora. O item permanece aberto até a parada ser confirmada.",
		needsOwner:    false,
		causeKey:      "infra:stop",
		countsAttempt: false,
	},

	// Task stops (Agent, then Lead plans).
	{
		id:            "revisions",
		typ:           ProblemTask,
		exact:         reasonRevisions,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Para liberar novas rodadas, mova para Refinamento.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "branch_changed",
		typ:           ProblemTask,
		exact:         reasonBranch,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Confira a branch/PR no GitHub se persistir.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "unsafe_tree",
		typ:           ProblemTask,
		exact:         reasonUnsafe,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Ajuste a tarefa para não alterar caminhos protegidos se persistir.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "prompt_size",
		typ:           ProblemTask,
		exact:         reasonPromptSize,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Reduza ou divida a issue se persistir.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "spec_size",
		typ:           ProblemTask,
		exact:         reasonSpecSize,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Divida a feature em partes menores se persistir.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "invalid_spec",
		typ:           ProblemTask,
		exact:         reasonInvalidSpec,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. O Lead precisa revisar a especificação.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "run_limit",
		typ:           ProblemTask,
		exact:         reasonRunLimit,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Abra uma nova issue se precisar continuar.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "token_limit",
		typ:           ProblemTask,
		prefix:        reasonTokenLimitPrefix,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Divida a tarefa em partes menores se persistir.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "secret_change",
		typ:           ProblemTask,
		exact:         reasonSecretChange,
		prefix:        strings.TrimSpace(reasonSecretPathPrefix),
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Remova a possível credencial antes de publicar.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "no_changes",
		typ:           ProblemTask,
		exact:         reasonNoChanges,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Verifique se a tarefa já estava resolvida ou vaga.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "sensitive_policy",
		typ:           ProblemTask,
		exact:         reasonSensitivePolicy,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. O factory.yaml da branch padrão precisa estar válido.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "pr_not_draft",
		typ:           ProblemTask,
		exact:         reasonPRNotDraft,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. O PR não pôde voltar a rascunho.",
		needsOwner:    false,
		countsAttempt: true,
	},
	{
		id:            "pr_closed",
		typ:           ProblemTask,
		exact:         reasonPRClosed,
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. Reabra o PR ou mova para Refinamento se quiser retomar.",
		needsOwner:    false,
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
		actor:         "Agente, depois o Lead",
		ownerAction:   "Nenhuma ação obrigatória agora. A Factory tenta uma correção automática de formato.",
		needsOwner:    false,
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

// sanitizeSuspectedType validates an agent's optional opinion. It is ONLY for
// display and NEVER influences problem classification.
func sanitizeSuspectedType(raw string) string {
	switch strings.TrimSpace(strings.ToLower(raw)) {
	case ProblemInfrastructure, ProblemProvider, ProblemTask, ProblemDecision, ProblemUnknown:
		return strings.TrimSpace(strings.ToLower(raw))
	default:
		return ""
	}
}

// classifyProblem assigns exactly one problem type strictly from recorded
// dispatcher and runner facts. Untrusted text from repositories, commands, or
// agent messages is never passed here and can never pick the type.
func classifyProblem(reason, failureKind, provider string, hasProblems bool) *board.ProblemInfo {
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
			Actor:       "Operador",
			OwnerAction: "Nenhuma ação obrigatória. Se persistir, consulte os detalhes técnicos.",
			NeedsOwner:  false,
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
		Actor:       matched.actor,
		OwnerAction: matched.ownerAction,
		NeedsOwner:  matched.needsOwner,
	}
}

func isInfrastructureStop(reason, failureKind, provider string, hasProblems bool) bool {
	return classifyProblem(reason, failureKind, provider, hasProblems).Type == ProblemInfrastructure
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
	info := classifyProblem(effective, run.FailureKind, run.Provider, len(run.Problems) > 0)
	run.ProblemType = info.Type
	run.ProblemCause = info.CauseKey
	run.ProblemReasonID = info.ReasonID
	run.ProblemActor = info.Actor
	run.ProblemOwnerAct = info.OwnerAction
}

// autoContinueVerifiable reports whether the factory can verify with existing
// health checks (without changing the runner contract) that the cause is gone.
// Only runner interruption is verifiable today via GET /runs/ returning 404.
// Other infrastructure causes (memory, exit 4/config, Hermes crash, checkout
// lost) are left to #121 and are never auto-continued.
func autoContinueVerifiable(reasonID string) bool {
	return reasonID == "interrupted"
}

// runnerHealthy probes the runner HTTP server on its private Unix socket using
// the same lightweight request as healthcheck.py (GET /runs/ returns 404).
func (s *Service) runnerHealthy(ctx context.Context) bool {
	tctx, cancel := context.WithTimeout(ctx, infraHealthCheckTimeout)
	defer cancel()
	_, err := s.runner.call(tctx, http.MethodGet, "", nil)
	return errors.Is(err, errRunnerMissing) || err == nil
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
