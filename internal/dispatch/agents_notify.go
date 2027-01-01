package dispatch

import (
	"fmt"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// A change of agent sends one message. A retry with the same agent sends none.

func (s *Service) notifyAgentChangeLocked(c card, run board.Run) bool {
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	to := AgentEntry{run.CLI, run.Provider, run.Model}.label()
	detail := fmt.Sprintf("Troca de agente do %s: %s passou o trabalho para %s.", agentRoleLabel(run.Role), run.TookOverFrom, to)
	if run.TakeoverReason != "" {
		detail += " Motivo: " + run.TakeoverReason
	}
	return s.enqueueNotificationLocked("problem", formatNotifyMessage("problem", c.repo, c.issue.Number, c.issue.Title, detail,
		"Nenhuma ação necessária para o item. Veja o estado das CLIs na tela Agentes.", s.dashboardItemURL(c.repo, c.issue.Number), "Abrir no painel"), false, utcNow())
}

func (s *Service) notifyAgentWaitLocked(c card, w agentWork) bool {
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	detail := fmt.Sprintf("Nenhum agente pode fazer o trabalho do %s agora. %s.", agentRoleLabel(w.Role), w.Waiting)
	if w.Reason != "" {
		detail = w.Reason + " " + detail
	}
	return s.enqueueNotificationLocked("needs_owner", formatNotifyMessage("needs_owner", c.repo, c.issue.Number, c.issue.Title, detail,
		"O item continua sozinho quando um agente voltar. Confira os logins e a ordem na tela Agentes.", s.dashboardItemURL(c.repo, c.issue.Number), "Abrir no painel"), false, utcNow())
}
