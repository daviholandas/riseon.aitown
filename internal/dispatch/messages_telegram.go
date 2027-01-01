package dispatch

import (
	"context"
	"errors"
	"fmt"
	"html"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// /orientar writes a "guide" message of the owner, with no model. It is confirmed like the other writes, and a
// sensitive or blocked item only accepts it on the dashboard.

const telegramGuideLimit = 20

const orientUsage = "Use /orientar número texto, ou /orientar projeto número texto."

// cutWord splits the first word from the rest, which keeps its lines.
func cutWord(s string) (word, rest string) {
	s = strings.TrimSpace(s)
	if i := strings.IndexFunc(s, unicode.IsSpace); i >= 0 {
		return s[:i], strings.TrimSpace(s[i:])
	}
	return s, ""
}

func itemNumber(raw string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(raw, "#"))
	return n, err == nil && n > 0
}

func (a *telegramAPI) orient(ctx context.Context, req telegramRequest, now time.Time) telegramReply {
	s := a.service
	if !s.agentMode() {
		return telegramText("Orientar um agente precisa do runtime de agentes.")
	}
	if strings.TrimSpace(req.Args) == "" {
		return a.runningTasks(now)
	}
	first, rest := cutWord(req.Args)
	rawRepo := ""
	number, ok := itemNumber(first)
	if !ok {
		rawRepo = first
		first, rest = cutWord(rest)
		if number, ok = itemNumber(first); !ok {
			return telegramText(orientUsage)
		}
	}
	repo, ambiguous, ok := a.resolveProject(rawRepo)
	if len(ambiguous) > 1 {
		return a.projectChoicesReply("Mais de um projeto tem esse nome. Escolha qual:", "orientar",
			func(r string) string { return strings.TrimSpace(r + " " + strconv.Itoa(number) + " " + rest) }, ambiguous, now)
	}
	if !ok || !validRepo(repo) {
		return telegramText("Projeto não encontrado. " + orientUsage)
	}
	if utf8.RuneCountInString(rest) > maxMessageRunes {
		return telegramText("A mensagem passa de 4000 caracteres.")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c, r, failure := s.telegramGuideCard(ctx, repo, number)
	if failure != "" {
		return telegramText(failure)
	}
	text := cleanMessageText(rest)
	if text == "" {
		name := strconv.Itoa(number)
		if len(s.projects) > 1 {
			name = repo + " " + name
		}
		return telegramText("Copie a mensagem e escreva a orientação depois do número.\n\n<pre>/orientar " + html.EscapeString(name) + " </pre>")
	}
	to, who := toEngineer, "o Engenheiro"
	// The Lead of a task in parts passes it on. With the specification written, the next run in Refinement is the
	// Engineer's.
	if r.planning() || (r.Active != nil && r.Active.Role == toLead) || (c.item.Stage == "refining" && !r.LeadDone && !hasSpec(c)) {
		to, who = toLead, "o Lead"
	}
	when := "Entra na próxima execução."
	if x, _ := messageTarget(r, to); x != nil && isRuntimeCLI(x.Work.Agent.CLI) {
		when = "Vai para " + x.Work.Agent.label() + ", que está trabalhando agora."
	}
	m := board.Message{ID: "tg-" + strconv.FormatInt(req.Update, 10), From: fromOwner, To: to, Mode: modeGuide, Text: text}
	return a.prepare(telegramConfirmation{repo: repo, number: number, message: &m}, now,
		fmt.Sprintf("Enviar para %s de #%d?\n%s\n\n%s\n\n%s\nA confirmação vence em 5 minutos.",
			who, number, telegramTitle(c.issue.Title), html.EscapeString(truncateRunes(text, 1200)), html.EscapeString(when)))
}

// telegramGuideCard reads the item and refuses what only the dashboard may do.
func (s *Service) telegramGuideCard(ctx context.Context, repo string, number int) (card, *record, string) {
	if s.fatal != nil || s.projects[strings.ToLower(repo)].Repo == "" {
		return card{}, nil, "Projeto indisponível."
	}
	c, err := s.readCard(ctx, repo, number)
	if err != nil {
		return card{}, nil, "Não foi possível ler o item no GitHub."
	}
	r := s.state.data.Items[key(repo, number)]
	link := telegramLink(s.dashboardItemURL(repo, number), "Abrir item")
	if !c.accepted || c.issue.State != "open" || c.item.Stage == "done" {
		return card{}, nil, "O item não está em andamento.\n" + link
	}
	if c.item.Stage == "staging" || (r != nil && r.PullMerged) {
		return card{}, nil, refusedAfterMerge + "\n" + link
	}
	if c.item.Sensitive || c.item.Blocked || (r != nil && r.BlockPending) ||
		(c.item.Type != nil && *c.item.Type == "security") || s.telegramSensitive(ctx, c) {
		return card{}, nil, "Este item só aceita orientação pelo painel.\n" + link
	}
	return c, s.record(repo, number), ""
}

// runningTasks offers the items an agent is working on.
func (a *telegramAPI) runningTasks(now time.Time) telegramReply {
	s := a.service
	multiple := len(s.projectSnapshot()) > 1
	s.mu.Lock()
	defer s.mu.Unlock()
	var buttons []telegramButton
	for _, k := range slices.Sorted(maps.Keys(s.state.data.Items)) {
		r := s.state.data.Items[k]
		repo, number := splitKey(k)
		if !r.busy() || s.projects[repo].Repo == "" || len(buttons) >= 8 {
			continue
		}
		label := "#" + strconv.Itoa(number)
		if multiple {
			label = repoShortName(repo) + " " + label
		}
		if r.LastItem != nil {
			label += " " + sanitizeNotifyTitle(r.LastItem.Title)
		}
		if button, ok := a.addChoice("orientar", repo+" "+strconv.Itoa(number), label, now); ok {
			buttons = append(buttons, button)
		}
	}
	if len(buttons) == 0 {
		return telegramText("Nenhum agente está trabalhando agora.\n" + orientUsage)
	}
	return telegramReply{Text: "Qual tarefa você quer orientar?", Buttons: buttons}
}

func (s *Service) confirmTelegramMessage(ctx context.Context, p telegramConfirmation, now time.Time) telegramReply {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, r, failure := s.telegramGuideCard(ctx, p.repo, p.number)
	if failure != "" {
		return telegramText(failure)
	}
	st := s.telegramStateLocked(now)
	if st.Guide >= telegramGuideLimit {
		return telegramText("Limite diário de orientações pelo Telegram atingido.\n" +
			telegramLink(s.dashboardItemURL(p.repo, p.number), "Abrir item"))
	}
	st.Guide++
	s.bumpItemEpochLocked(key(p.repo, p.number))
	m, err := s.addMessage(ctx, c, r, *p.message, false)
	if err != nil {
		st.Guide--
		var refused *messageError
		if errors.As(err, &refused) {
			return telegramText(html.EscapeString(refused.text))
		}
		return telegramText("A mensagem não foi registrada.")
	}
	done := "Guardada: entra na próxima execução."
	if m.State == board.MessageSent {
		done = "Enviada ao agente que está trabalhando."
	}
	return telegramText(fmt.Sprintf("#%d: %s %s", p.number, done, telegramLink(s.dashboardItemURL(p.repo, p.number), "Abrir item")))
}
