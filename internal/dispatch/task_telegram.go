package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

func (s *Service) telegramArchiveAllowed(c card, r *record) *telegramReply {
	if r != nil && (r.Archived != nil || r.Deleting != nil || r.isReturning() || r.Closing != nil) {
		msg := "Esta task não pode ser arquivada agora."
		if r.isReturning() {
			msg = msgReturningTask
		}
		out := s.telegramItemWarn(c.repo, c.issue.Number, msg)
		return &out
	}
	if c.item.Sensitive || c.item.Blocked || (c.item.Type != nil && *c.item.Type == "security") {
		out := s.telegramItemWarn(c.repo, c.issue.Number, "Arquivar task protegida só pelo painel.")
		return &out
	}
	return nil
}

func (a *telegramAPI) prepareArchive(ctx context.Context, repo string, number int, now time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	if s.fatal != nil || s.projects[repo].Repo == "" {
		s.mu.Unlock()
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		s.mu.Unlock()
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	r := s.state.data.Items[key(repo, number)]
	if refusal := s.telegramArchiveAllowed(c, r); refusal != nil {
		s.mu.Unlock()
		return *refusal
	}
	s.mu.Unlock()

	note := "Ela sai do board e continua no arquivo e nas métricas."
	if c.issue.State == "open" {
		note = "Ela será cancelada no GitHub e movida para o arquivo. O histórico e as métricas continuam salvos."
	}
	d := tgview.New("🗄️", fmt.Sprintf("Arquivar #%d?", number)).
		Fields(
			tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
			tgview.Field{Name: "Etapa", Value: tgview.Text(notifyStageLabel(c.item.Stage))},
		).
		Line(tgview.Text(note)).
		Line(tgview.Link("Abrir task no painel", s.dashboardItemURL(repo, number)))
	return a.prepare(telegramConfirmation{
		repo:    repo,
		number:  number,
		archive: true,
		digest:  contentVersion(c.issue),
	}, now, d)
}

func (a *telegramAPI) confirmTelegramArchive(ctx context.Context, p telegramConfirmation, _ time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	if s.fatal != nil || s.projects[p.repo].Repo == "" {
		s.mu.Unlock()
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, p.repo, p.number)
	if err != nil {
		s.mu.Unlock()
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	r := s.state.data.Items[key(p.repo, p.number)]
	if refusal := s.telegramArchiveAllowed(c, r); refusal != nil {
		s.mu.Unlock()
		return *refusal
	}
	s.mu.Unlock()

	_, status, errMsg := s.archiveTask(withOrigin(ctx, actorOwner, sourceTelegram), p.repo, p.number, "Arquivada pelo Telegram.")
	if errMsg != "" {
		if status == http.StatusConflict {
			return s.telegramItemWarn(p.repo, p.number, "Arquivamento iniciado; aguardando a parada da execução.")
		}
		return s.telegramItemWarn(p.repo, p.number, errMsg)
	}
	d := tgview.New("🗄️", "Task #"+strconv.Itoa(p.number)+" arquivada").
		Line(tgview.Text("Ela saiu do board. Histórico e métricas foram mantidos."))
	return telegramDocReply(d, telegramHomeRows(tgview.Rows{}.Add(tgview.Button{Label: "📋 Board", View: "board"})))
}
