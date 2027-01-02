package dispatch

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// Telegram "Devolver" flow: destination stage -> reason text answer -> confirmation.
// Sensitive tasks link to the dashboard. Keeping the code is always the default here.

func (s *Service) telegramReturnSensitive(ctx context.Context, c card) bool {
	return c.item.Sensitive || (c.item.Type != nil && *c.item.Type == "security") || s.telegramSensitiveChecked(ctx, c, false)
}

func (a *telegramAPI) returnView(ctx context.Context, repo string, number int, now time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[repo].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.telegramReturnSensitive(ctx, c) {
		return s.telegramItemWarn(repo, number, "Task sensível: devolva pelo painel web.")
	}
	r := s.state.data.Items[key(repo, number)]
	allowed := allowedReturns(c, r)
	if len(allowed) == 0 {
		return s.telegramItemWarn(repo, number, "Esta task não pode ser devolvida agora.")
	}
	var buttons []tgview.Button
	for _, to := range allowed {
		if btn, ok := a.addChoice("return_to", repo+" "+strconv.Itoa(number)+" "+to, notifyStageLabel(to), now); ok {
			buttons = append(buttons, btn)
		}
	}
	d := tgview.New("↩️", fmt.Sprintf("Devolver #%d para qual etapa?", number)).Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
		tgview.Field{Name: "Etapa atual", Value: tgview.Bold(notifyStageLabel(c.item.Stage))},
	).Line(tgview.Text("O código já escrito será mantido por padrão. Para começar do zero, use o painel web."))
	return telegramDocReply(d, telegramItemRows(repo, number, choiceRows(buttons)))
}

func (a *telegramAPI) returnAskReason(ctx context.Context, args string, problem string, now time.Time) telegramReply {
	rawRepo, rest := cutWord(args)
	rawNum, to := cutWord(rest)
	number, ok := itemNumber(rawNum)
	if !ok || !validRepo(rawRepo) || !slices.Contains(stages, to) {
		return telegramWarn("Devolução inválida")
	}
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[rawRepo].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, rawRepo, number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.telegramReturnSensitive(ctx, c) {
		return s.telegramItemWarn(rawRepo, number, "Task sensível: devolva pelo painel web.")
	}
	r := s.state.data.Items[key(rawRepo, number)]
	if !slices.Contains(allowedReturns(c, r), to) {
		return s.telegramItemWarn(rawRepo, number, "Esta task não pode ser devolvida para essa etapa agora.")
	}
	d := tgview.New("✏️", fmt.Sprintf("Motivo para devolver #%d para %s", number, notifyStageLabel(to)))
	if problem != "" {
		d.Line(tgview.Join(" ", "⚠️", tgview.Text(problem)))
	}
	d.Line(tgview.Text(sanitizeNotifyTitle(c.issue.Title))).
		Quote(tgview.Text("Responda a esta mensagem com o motivo (1 a 2000 caracteres)."))
	out := telegramDocReply(d, nil)
	out.Ask, _ = a.newChoice(telegramChoice{
		expires: now.Add(telegramAskTTL),
		command: "return_reason",
		args:    rawRepo + " " + strconv.Itoa(number) + " " + to,
		ask:     true,
	})
	return out
}

func (a *telegramAPI) returnConfirm(ctx context.Context, args, text string, now time.Time) telegramReply {
	reason, ok := cleanReturnReason(text)
	if !ok {
		return a.returnAskReason(ctx, args, "Escreva um motivo entre 1 e 2000 caracteres.", now)
	}
	rawRepo, rest := cutWord(args)
	rawNum, to := cutWord(rest)
	number, ok := itemNumber(rawNum)
	if !ok || !validRepo(rawRepo) || !slices.Contains(stages, to) {
		return telegramWarn("Devolução inválida")
	}
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[rawRepo].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, rawRepo, number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.telegramReturnSensitive(ctx, c) {
		return s.telegramItemWarn(rawRepo, number, "Task sensível: devolva pelo painel web.")
	}
	r := s.state.data.Items[key(rawRepo, number)]
	if !slices.Contains(allowedReturns(c, r), to) {
		return s.telegramItemWarn(rawRepo, number, "A task mudou ou não pode ser devolvida para essa etapa.")
	}
	d := tgview.New("↩️", fmt.Sprintf("Devolver #%d para %s?", number, notifyStageLabel(to))).Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
		tgview.Field{Name: "De", Value: tgview.Text(notifyStageLabel(c.item.Stage))},
		tgview.Field{Name: "Para", Value: tgview.Bold(notifyStageLabel(to))},
		tgview.Field{Name: "Código", Value: tgview.Text("Manter o código existente")},
	).Section("", "Motivo").Quote(tgview.Text(truncateRunes(reason, 1200)))
	return a.prepare(telegramConfirmation{
		repo:         rawRepo,
		number:       number,
		from:         c.item.Stage,
		to:           to,
		returnReason: reason,
		keepCode:     true,
	}, now, d)
}

func (s *Service) confirmTelegramReturn(ctx context.Context, p telegramConfirmation) telegramReply {
	originCtx := withOrigin(ctx, actorOwner, sourceTelegram)
	s.mu.Lock()
	if s.fatal != nil || s.projects[p.repo].Repo == "" {
		s.mu.Unlock()
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(originCtx, p.repo, p.number)
	if err != nil {
		s.mu.Unlock()
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.telegramReturnSensitive(originCtx, c) {
		s.mu.Unlock()
		return s.telegramItemWarn(p.repo, p.number, "Task sensível: devolva pelo painel web.")
	}
	rec := s.record(p.repo, p.number)
	if refusal := s.validateReturnLocked(originCtx, c, rec, p.from, p.to); refusal != nil {
		s.mu.Unlock()
		return s.telegramItemWarn(p.repo, p.number, refusal.message)
	}
	runIDs, err := s.startReturnLocked(originCtx, c, rec, p.to, p.returnReason, p.keepCode)
	if err != nil {
		s.mu.Unlock()
		return s.telegramItemWarn(p.repo, p.number, "Não foi possível registrar a devolução.")
	}
	s.bumpItemEpochLocked(key(p.repo, p.number))
	s.publishItem(c)
	s.mu.Unlock()

	for _, id := range runIDs {
		_ = s.requestRunnerStop(originCtx, id)
	}

	s.mu.Lock()
	rec = s.record(p.repo, p.number)
	if fresh, readErr := s.readCard(originCtx, p.repo, p.number); readErr == nil {
		c = fresh
	}
	_ = s.processReturnLocked(originCtx, &c, rec)
	s.bumpItemEpochLocked(key(p.repo, p.number))
	s.publishItem(c)
	done := rec.ReturnIntent == nil
	s.mu.Unlock()
	s.signalWake()

	msg := fmt.Sprintf("Devolução de #%d registrada para %s.", p.number, notifyStageLabel(p.to))
	if !done {
		msg = fmt.Sprintf("Devolução de #%d iniciada para %s. A fábrica está concluindo a parada e o GitHub.", p.number, notifyStageLabel(p.to))
	}
	d := tgview.New("✅", msg).Line(tgview.Link("Abrir task", s.dashboardItemURL(p.repo, p.number)))
	return telegramDocReply(d, telegramItemRows(p.repo, p.number, nil))
}

// refineView asks the owner to confirm that the task is corrected and the Lead may run again.
func (a *telegramAPI) refineView(ctx context.Context, repo string, number int, now time.Time) telegramReply {
	s := a.service
	s.mu.Lock()
	defer s.mu.Unlock()
	c, refusal := s.telegramRefineCardLocked(ctx, repo, number)
	if refusal != nil {
		return *refusal
	}
	d := tgview.New("🧭", fmt.Sprintf("Refinar #%d de novo?", number)).Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(c.issue.Title))},
	).Line(tgview.Text("O Lead lê o texto atual da task e o motivo da devolução. Corrija o texto antes, se faltar algo."))
	return a.prepare(telegramConfirmation{repo: repo, number: number, refine: true, digest: contentVersion(c.issue)}, now, d)
}

func (s *Service) telegramRefineCardLocked(ctx context.Context, repo string, number int) (card, *telegramReply) {
	refuse := func(out telegramReply) (card, *telegramReply) { return card{}, &out }
	if s.fatal != nil || s.projects[repo].Repo == "" {
		return refuse(telegramWarn("Projeto indisponível"))
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return refuse(telegramWarn("Não foi possível ler a task no GitHub"))
	}
	if s.telegramReturnSensitive(ctx, c) {
		return refuse(s.telegramItemWarn(repo, number, "Task sensível: refine pelo painel web."))
	}
	if refusal := refineRefusal(c, s.state.data.Items[key(repo, number)]); refusal != nil {
		return refuse(s.telegramItemWarn(repo, number, refusal.message))
	}
	return c, nil
}

func (s *Service) confirmTelegramRefine(ctx context.Context, p telegramConfirmation) telegramReply {
	ctx = withOrigin(ctx, actorOwner, sourceTelegram)
	s.mu.Lock()
	defer s.mu.Unlock()
	c, refused := s.telegramRefineCardLocked(ctx, p.repo, p.number)
	if refused != nil {
		return *refused
	}
	if _, refusal := s.requestRefineLocked(ctx, c, s.record(p.repo, p.number), ""); refusal != nil {
		return s.telegramItemWarn(p.repo, p.number, refusal.message)
	}
	d := tgview.New("✅", fmt.Sprintf("O Lead vai refinar #%d de novo", p.number)).
		Line(tgview.Link("Abrir task", s.dashboardItemURL(p.repo, p.number)))
	return telegramDocReply(d, telegramItemRows(p.repo, p.number, nil))
}
