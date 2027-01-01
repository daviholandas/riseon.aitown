package dispatch

import (
	"strings"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// A change of agent sends one message. A retry with the same agent sends none.

func (s *Service) notifyAgentChangeLocked(c card, run board.Run) bool {
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	n := s.itemNotice(c.repo, c.issue.Number, c.issue.Title, c.item.Stage)
	n.icon, n.headline = "🔁", "Troca de agente do "+agentRoleLabel(run.Role)
	n.fields = []tgview.Field{
		{Name: "Saiu", Value: tgview.Text(notifyText(run.TookOverFrom, 120))},
		{Name: "Assumiu", Value: tgview.Text(notifyText(AgentEntry{run.CLI, run.Provider, run.Model}.label(), 120))},
	}
	n.action = "Nenhuma ação necessária para o item. Veja o estado das CLIs na tela Agentes."
	n.detailTitle, n.detail = "Motivo", run.TakeoverReason
	return s.enqueueNoticeLocked("problem", n, false, utcNow())
}

func (s *Service) notifyAgentWaitLocked(c card, w agentWork) bool {
	if !s.notifyBaselineReadyLocked(c.repo) {
		return false
	}
	n := s.itemNotice(c.repo, c.issue.Number, c.issue.Title, c.item.Stage)
	n.icon, n.headline = "⏳", "Nenhum agente disponível para o "+agentRoleLabel(w.Role)
	n.note = strings.TrimSuffix(w.Waiting, ".") + "."
	n.action = "O item continua sozinho quando um agente voltar. Confira os logins e a ordem na tela Agentes."
	n.detailTitle, n.detail = "Motivo", w.Reason
	return s.enqueueNoticeLocked("needs_owner", n, false, utcNow())
}
