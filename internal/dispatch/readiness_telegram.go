package dispatch

import (
	"context"
	"crypto/rand"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// Readiness answers on Telegram follow the same in-memory Q&A wizard as /nova (telegram_new.go):
// one question at a time, explicit confirmation before saving, and a dashboard link for sensitive tasks.

const (
	telegramReadinessTTL      = 30 * time.Minute
	telegramReadinessSessions = 8
	telegramReadinessNA       = "Não se aplica"
)

type telegramReadinessSession struct {
	expires   time.Time
	repo      string
	number    int
	title     string
	digest    string
	questions []board.ReadinessQuestion
	answers   []readinessAnswerInput
	step      int
	buttons   []string
}

func (a *telegramAPI) dropReadiness(id string) {
	if d := a.readiness[id]; d != nil {
		for _, token := range d.buttons {
			delete(a.choices, token)
		}
		delete(a.readiness, id)
	}
}

func (a *telegramAPI) readinessButton(id string, d *telegramReadinessSession, action, label, style string, ask bool) tgview.Button {
	token, _ := a.newChoice(telegramChoice{expires: d.expires, command: "readiness", args: id + " " + action, ask: ask})
	if token != "" {
		d.buttons = append(d.buttons, token)
	}
	return tgview.Button{Label: truncateRunes(label, 48), Style: style, Token: token}
}

// startReadiness opens the one-by-one answer wizard for a task with open readiness questions.
func (a *telegramAPI) startReadiness(ctx context.Context, ref string, now time.Time) telegramReply {
	s := a.service
	item, _, _, ok := s.telegramFind(ref)
	if !ok {
		return telegramWarn("Task não encontrada", tgview.Text("Abra o board para ver as tasks de agora."))
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[strings.ToLower(item.Repo)].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, item.Repo, item.Number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.readinessTelegramSensitive(ctx, c) {
		return s.telegramItemWarn(item.Repo, item.Number, "Task sensível: responda às perguntas pelo painel web.")
	}
	r := s.state.data.Items[key(item.Repo, item.Number)]
	if r == nil || r.Archived != nil || r.Deleting != nil || r.Closing != nil || r.Closed != nil || r.isReturning() ||
		r.Readiness == nil || r.Readiness.State != board.ReadinessQuestions || len(r.Readiness.Questions) == 0 {
		return s.telegramItemWarn(item.Repo, item.Number, "Não há perguntas abertas nesta task.")
	}
	digest := contentVersion(c.issue)
	if r.Readiness.Digest != digest || c.item.Stage != "refining" || r.busy() {
		return s.telegramItemWarn(item.Repo, item.Number, "A task mudou. Abra o painel para conferir o estado atual.")
	}
	for len(a.readiness) >= telegramReadinessSessions {
		oldest := ""
		for id, d := range a.readiness {
			if oldest == "" || d.expires.Before(a.readiness[oldest].expires) {
				oldest = id
			}
		}
		a.dropReadiness(oldest)
	}
	id := rand.Text()
	d := &telegramReadinessSession{
		expires:   now.Add(telegramReadinessTTL),
		repo:      c.repo,
		number:    c.issue.Number,
		title:     c.issue.Title,
		digest:    digest,
		questions: slices.Clone(r.Readiness.Questions),
	}
	a.readiness[id] = d
	return a.readinessScreen(id, d, "")
}

func telegramReadinessGone() telegramReply {
	return telegramWarn("Essas perguntas venceram", tgview.Text("Abra a task de novo para responder."))
}

func (a *telegramAPI) readinessPress(args string, now time.Time) telegramReply {
	id, rest := cutWord(args)
	d := a.readiness[id]
	if d == nil {
		return telegramReadinessGone()
	}
	action, value := cutWord(rest)
	switch action {
	case "cancel":
		a.dropReadiness(id)
		out := telegramSay("✖️", "Cancelado. Nada mudou.")
		out.Toast = "Cancelado"
		return out
	case "na":
		if d.step >= len(d.questions) {
			return a.reviewReadiness(id, d, now)
		}
		d.answers = append(d.answers, readinessAnswerInput{ID: d.questions[d.step].ID, Answer: telegramReadinessNA})
		d.step++
	case "opt":
		if d.step >= len(d.questions) {
			return a.reviewReadiness(id, d, now)
		}
		idx, err := strconv.Atoi(value)
		q := d.questions[d.step]
		if err != nil || idx < 0 || idx >= len(q.Options) {
			return telegramReadinessGone()
		}
		d.answers = append(d.answers, readinessAnswerInput{ID: q.ID, Answer: q.Options[idx]})
		d.step++
	default:
		return telegramReadinessGone()
	}
	if d.step >= len(d.questions) {
		return a.reviewReadiness(id, d, now)
	}
	return a.readinessScreen(id, d, "")
}

func (a *telegramAPI) readinessAnswer(args, text string, now time.Time) telegramReply {
	id, rest := cutWord(args)
	d := a.readiness[id]
	if d == nil {
		return telegramReadinessGone()
	}
	if d.step >= len(d.questions) || rest != d.questions[d.step].ID {
		return telegramReadinessGone()
	}
	text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return a.readinessScreen(id, d, "O texto tem caracteres que não posso usar.")
	}
	text = strings.TrimSpace(cleanOwnerText(text, maxReadinessAnswerRunes))
	if text == "" {
		return a.readinessScreen(id, d, "Preciso de uma resposta (ou toque em Não se aplica).")
	}
	d.answers = append(d.answers, readinessAnswerInput{ID: d.questions[d.step].ID, Answer: text})
	d.step++
	if d.step >= len(d.questions) {
		return a.reviewReadiness(id, d, now)
	}
	return a.readinessScreen(id, d, "")
}

func (a *telegramAPI) readinessScreen(id string, d *telegramReadinessSession, problem string) telegramReply {
	for _, token := range d.buttons {
		delete(a.choices, token)
	}
	d.buttons = nil
	q := d.questions[d.step]
	topic := readinessTopicLabelPT[q.Topic]
	if topic == "" {
		topic = q.Topic
	}
	m := tgview.New("❓", fmt.Sprintf("#%d · Pergunta %d de %d", d.number, d.step+1, len(d.questions)))
	if problem != "" {
		m.Line(tgview.Join(" ", "⚠️", tgview.Text(problem)))
	}
	m.Fields(
		tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(d.title))},
		tgview.Field{Name: "Assunto", Value: tgview.Text(topic)},
	).Quote(tgview.Text(q.Question)).
		Line(tgview.Text("Responda a esta mensagem ou toque em uma opção.")).
		Footer(tgview.Text("Nada é salvo antes de você confirmar · vale 30 minutos"))

	var rows tgview.Rows
	for i, opt := range q.Options {
		rows = rows.Add(a.readinessButton(id, d, "opt "+strconv.Itoa(i), opt, "", false))
	}
	rows = rows.Add(
		a.readinessButton(id, d, "na", telegramReadinessNA, "", false),
		a.readinessButton(id, d, "cancel", "Cancelar", tgview.Danger, false),
	)
	out := telegramDocReply(m, rows)
	out.Ask = a.readinessButton(id, d, q.ID, "?", "", true).Token
	return out
}

func (a *telegramAPI) reviewReadiness(id string, d *telegramReadinessSession, now time.Time) telegramReply {
	m := tgview.New("📝", fmt.Sprintf("Enviar respostas de #%d?", d.number)).
		Fields(tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(d.title))})
	for i, q := range d.questions {
		ans := d.answers[i].Answer
		m.Section("", fmt.Sprintf("%d. %s", i+1, truncateRunes(q.Question, 120))).Quote(tgview.Text(ans))
	}
	p := telegramConfirmation{
		repo:      d.repo,
		number:    d.number,
		digest:    d.digest,
		readiness: slices.Clone(d.answers),
	}
	a.dropReadiness(id)
	return a.prepare(p, now, m)
}

func (s *Service) readinessTelegramSensitive(ctx context.Context, c card) bool {
	return c.item.Sensitive || c.item.Blocked || (c.item.Type != nil && *c.item.Type == "security") || s.telegramSensitive(ctx, c)
}

func (s *Service) confirmTelegramReadiness(ctx context.Context, p telegramConfirmation) telegramReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fatal != nil || s.projects[strings.ToLower(p.repo)].Repo == "" {
		return telegramWarn("Projeto indisponível")
	}
	c, err := s.readCard(ctx, p.repo, p.number)
	if err != nil {
		return telegramWarn("Não foi possível ler a task no GitHub")
	}
	if s.readinessTelegramSensitive(ctx, c) {
		return s.telegramItemWarn(p.repo, p.number, "Task sensível: responda às perguntas pelo painel web.")
	}
	r := s.record(p.repo, p.number)
	item, actionErr := s.submitReadinessAnswersLocked(ctx, c, r, p.digest, p.readiness, sourceTelegram)
	if actionErr != nil {
		return s.telegramItemWarn(p.repo, p.number, actionErr.message)
	}
	d := tgview.New("✅", fmt.Sprintf("Respostas registradas em #%d", item.Number)).
		Line(tgview.Text("O Lead vai revisar as respostas e atualizar a verificação.")).
		Line(tgview.Link("Abrir task", s.dashboardItemURL(p.repo, p.number)))
	return telegramDocReply(d, telegramItemRows(p.repo, p.number, nil))
}

// emitReadinessNoticeLocked enqueues one Telegram message listing all open questions for the current round.
// Sensitive tasks get only a dashboard link.
func (s *Service) emitReadinessNoticeLocked(item board.Item, r *record, now time.Time) bool {
	if !s.notifyEnabled() || r == nil || r.Readiness == nil {
		return false
	}
	rd := r.Readiness
	if rd.State != board.ReadinessQuestions || len(rd.Questions) == 0 || rd.NotifiedRound == rd.Rounds {
		return false
	}
	sensitive := item.Sensitive || item.Blocked || (item.Type != nil && *item.Type == "security")
	d := tgview.New("❓", fmt.Sprintf("#%d precisa de informações antes de ir para Pronto", item.Number)).
		Fields(
			tgview.Field{Name: "Task", Value: tgview.Text(sanitizeNotifyTitle(item.Title))},
			tgview.Field{Name: "Etapa", Value: notifyStageField(item.Stage)},
		)
	var lines []tgview.HTML
	for i, q := range rd.Questions {
		topic := readinessTopicLabelPT[q.Topic]
		if topic == "" {
			topic = q.Topic
		}
		line := fmt.Sprintf("%d. (%s) %s", i+1, topic, q.Question)
		if len(q.Options) > 0 {
			line += " [" + strings.Join(q.Options, " / ") + "]"
		}
		lines = append(lines, tgview.Text(line))
	}
	d.List(lines...)
	var rows tgview.Rows
	if sensitive {
		d.Quote(tgview.Text("Task sensível: responda às perguntas no painel web."))
	} else {
		d.Quote(tgview.Text("Responda a todas as perguntas para liberar a verificação do Lead."))
		if s.telegramCommands {
			rows = rows.Add(tgview.Button{Label: "💬 Responder perguntas", Style: tgview.Primary, View: "readiness:" + itemRef(item.Repo, item.Number)})
		}
	}
	if link := tgview.SafeURL(s.dashboardItemURL(item.Repo, item.Number)); link != "" {
		rows = rows.Add(tgview.Button{Label: "🌐 Abrir task", URL: link})
	}
	if !s.enqueueViewLocked("needs_owner", d, rows, false, now) {
		return false
	}
	rd.NotifiedRound = rd.Rounds
	return true
}
