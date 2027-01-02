package dispatch

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// The screens of the panel (docs/v2/telegram-ui.md). A screen only reads what the dispatcher already has, so its
// buttons never expire. The move and guide screens are the exception: they offer a change, so they read GitHub and
// make one-time choices.

const (
	telegramPageSize = 6
	// telegramOpenPrefix marks the views of a notification: the plugin keeps the alert and opens the screen below it.
	telegramOpenPrefix = "open-"
)

var (
	telegramRefPattern  = regexp.MustCompile(`^[a-f0-9]{10}$`)
	telegramPagePattern = regexp.MustCompile(`^[1-9][0-9]{0,2}$`)
)

// telegramViewReadsGitHub picks the screens that count against the budget of the commands.
func telegramViewReadsGitHub(view string) bool {
	view = strings.TrimPrefix(strings.TrimSpace(view), telegramOpenPrefix)
	return strings.HasPrefix(view, "move:") || strings.HasPrefix(view, "guide:") || strings.HasPrefix(view, "readiness:") || strings.HasPrefix(view, "return:") || strings.HasPrefix(view, "archive:") || strings.HasPrefix(view, "refine:")
}

// view shows a screen. Every part of the name is checked against a fixed set; anything else is the help.
func (a *telegramAPI) view(ctx context.Context, name string, now time.Time) telegramReply {
	s := a.service
	parts := strings.Split(strings.TrimPrefix(name, telegramOpenPrefix), ":")
	kind, args := parts[0], parts[1:]
	page := func(at int) (int, bool) {
		switch {
		case len(args) == at:
			return 1, true
		case len(args) == at+1 && telegramPagePattern.MatchString(args[at]):
			n, _ := strconv.Atoi(args[at])
			return n, true
		}
		return 0, false
	}
	ref := func() (string, bool) {
		if len(args) == 1 && telegramRefPattern.MatchString(args[0]) {
			return args[0], true
		}
		return "", false
	}
	switch {
	case kind == "att":
		if n, ok := page(0); ok {
			return s.telegramAttentionView(n)
		}
	case kind == "stage" && len(args) > 0 && slices.Contains(stages, args[0]):
		if n, ok := page(1); ok {
			return s.telegramStageView(args[0], n)
		}
	case kind == "item" || kind == "move" || kind == "guide" || kind == "readiness" || kind == "return" || kind == "archive" || kind == "refine":
		if id, ok := ref(); ok {
			return a.itemView(ctx, kind, id, now)
		}
	case kind == "metrics" && len(args) == 1 && slices.Contains(telegramPeriods, args[0]):
		return s.telegramMetricsView(now, args[0], "")
	case len(args) != 0:
	case kind == "home":
		return s.telegramHome(ctx, now)
	case kind == "board":
		return s.telegramBoard()
	case kind == "agents":
		return s.telegramAgents()
	case kind == "health":
		return s.telegramHealth(now)
	case kind == "servers":
		return s.telegramServers(ctx, now)
	case kind == "projects":
		return s.telegramProjects()
	case kind == "new":
		return a.newScreen(now)
	}
	return s.telegramHelp()
}

// telegramFooter ends every screen: back, then refresh and home.
func telegramFooter(rows tgview.Rows, view, back string) tgview.Rows {
	if back != "" {
		rows = rows.Add(tgview.Button{Label: "◀️ Voltar", View: back})
	}
	return rows.Add(tgview.Button{Label: "🔄 Atualizar", View: view}, tgview.Button{Label: "🏠 Home", View: "home"})
}

// telegramPager walks the pages in a circle and shows where the owner is.
func telegramPager(rows tgview.Rows, view string, page, pages int) tgview.Rows {
	if pages < 2 {
		return rows
	}
	at := func(n int) string { return view + ":" + strconv.Itoa((n+pages-1)%pages+1) }
	return rows.Add(
		tgview.Button{Label: "◀️", View: at(page - 1)},
		tgview.Button{Label: fmt.Sprintf("%d/%d", page, pages), View: at(page)},
		tgview.Button{Label: "▶️", View: at(page + 1)},
	)
}

// telegramItems is a copy of the board and whether it can be trusted.
func (s *Service) telegramItems() ([]board.Item, bool) {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	return slices.Clone(s.view.Items), s.view.GitHubOK && !s.view.Stale
}

func telegramProjectPrefix(repo string, multiple bool) string {
	if !multiple {
		return ""
	}
	return repoShortName(repo) + " "
}

func telegramItemLine(item board.Item, multiple bool) tgview.HTML {
	return tgview.Join(" ", tgview.Link("#"+strconv.Itoa(item.Number), item.URL),
		tgview.Text(telegramProjectPrefix(item.Repo, multiple)+truncateRunes(sanitizeNotifyTitle(item.Title), 60)))
}

func telegramItemButton(item board.Item, multiple bool) tgview.Button {
	label := telegramProjectPrefix(item.Repo, multiple) + "#" + strconv.Itoa(item.Number) + " " + sanitizeNotifyTitle(item.Title)
	return tgview.Button{Label: truncateRunes(label, 40), View: "item:" + itemRef(item.Repo, item.Number)}
}

// telegramRunAgent names who does a run. A run without a CLI is from Hermes.
func telegramRunAgent(run board.Run) string {
	cli := run.CLI
	if cli == "" {
		cli = cliHermes
	}
	return AgentEntry{CLI: cli, Provider: run.Provider, Model: run.Model}.label()
}

func telegramWorking(item board.Item) bool {
	return !item.Removed && item.Run != nil && item.Run.FinishedAt == nil
}

// telegramNeeds says what an item asks of the owner: an answer or an approval, and an open problem.
func telegramNeeds(item board.Item) (waiting, problem bool) {
	if item.Closed != nil || item.Removed {
		return false, false
	}
	merge := item.Stage == "pull-request" && !item.Blocked && item.PR != nil && item.PR.Number > 0
	return item.NeedsOwner || merge, item.Problem != nil || item.Blocked
}

// telegramAttention lists what waits for the owner first, then the open problems, the oldest first.
func telegramAttention(items []board.Item) []board.Item {
	var out []board.Item
	for _, item := range items {
		if waiting, problem := telegramNeeds(item); waiting || problem {
			out = append(out, item)
		}
	}
	slices.SortStableFunc(out, func(a, b board.Item) int {
		wa, _ := telegramNeeds(a)
		wb, _ := telegramNeeds(b)
		switch {
		case wa != wb && wa:
			return -1
		case wa != wb:
			return 1
		}
		return a.StageSince.Compare(b.StageSince)
	})
	return out
}

// telegramAction says why the item needs attention, and what the owner has to do.
func telegramAction(item board.Item, question string) (icon, title, action string) {
	number := "#" + strconv.Itoa(item.Number)
	owner := ""
	if item.OwnerAction != nil {
		owner = *item.OwnerAction
	}
	switch {
	case question != "":
		return "❓", "O Lead perguntou sobre " + number, question
	case owner == "answer_readiness":
		return "❓", number + " precisa de informações", "Responda às perguntas de prontidão para continuar."
	case owner == "approve_spec":
		return "📝", number + " espera a sua aprovação", "Leia a especificação no painel web e aprove."
	case owner == "approve_production":
		return "🔀", "PR de produção de " + number + " espera o seu merge", "Revise e faça o merge do PR de produção."
	case owner == "accept_history":
		return "🚨", "Histórico de " + number + " não confirmado", "Confira as labels no GitHub e aceite o histórico no painel web."
	case item.Blocked:
		action = "Resolva o impedimento e desbloqueie no painel web."
		if item.Problem != nil && item.Problem.OwnerAction != "" {
			action = item.Problem.OwnerAction
		}
		return "🚨", number + " está bloqueado", action
	case item.Problem != nil:
		action = item.Problem.OwnerAction
		return "🚨", "Problema em " + number, action
	case item.Stage == "pull-request" && item.PR != nil:
		return "🔀", fmt.Sprintf("PR #%d pronto para o seu merge", item.PR.Number), "Revise e faça o merge do PR no GitHub."
	}
	return "🔔", number + " precisa de você", "Abra a task no painel web."
}

func (s *Service) telegramQuestion(item board.Item) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r := s.state.data.Items[key(item.Repo, item.Number)]; r != nil {
		return cleanOwnerText(r.Question, 1200)
	}
	return ""
}

func telegramReason(item board.Item) string {
	switch {
	case item.Problem != nil && item.Problem.Reason != "":
		return cleanOwnerText(item.Problem.Reason, 600)
	case item.Blocked && item.BlockedReason != nil:
		return cleanOwnerText(*item.BlockedReason, 600)
	}
	return ""
}

func (s *Service) telegramHome(ctx context.Context, now time.Time) telegramReply {
	s.mu.Lock()
	ok := s.fatal == nil
	s.mu.Unlock()
	projects := s.projectSnapshot()
	multiple := len(projects) > 1
	items, fresh := s.telegramItems()

	d := tgview.New("🏭", "Painel da fábrica")
	health := "🟢 Fábrica disponível."
	if !ok || !fresh {
		health = "🔴 Fábrica com dados indisponíveis ou desatualizados."
	}
	d.Line(tgview.Text(health))

	counts := map[string]int64{}
	var most, open int64
	var working []board.Item
	problems, waiting := 0, 0
	for _, item := range items {
		if item.Removed {
			continue
		}
		counts[item.Stage]++
		// Done only grows, and would flatten the bars of the work.
		if item.Stage != "done" {
			open++
			most = max(most, counts[item.Stage])
		}
		if telegramWorking(item) {
			working = append(working, item)
		}
		w, p := telegramNeeds(item)
		if w {
			waiting++
		}
		if p {
			problems++
		}
	}
	rows := make([][]tgview.HTML, 0, len(stages))
	for _, stage := range stages {
		// One mark is one task until a stage has more than fits.
		bar := tgview.Bar(counts[stage], max(most, 8), 8)
		if stage == "done" {
			bar = ""
		}
		rows = append(rows, []tgview.HTML{tgview.Text(notifyStageLabel(stage)), tgview.Text(strconv.FormatInt(counts[stage], 10)), tgview.Text(bar)})
	}
	d.Section("📋", "Tasks por etapa").Table([]string{"Etapa", "Qtd", "Volume"}, rows, false)

	d.Section("⚙️", "Agora")
	var now6 []tgview.HTML
	for _, item := range working[:min(len(working), 6)] {
		now6 = append(now6, tgview.Join(" · ", telegramItemLine(item, multiple), tgview.Text(notifyRoleLabel(item.Run.Role)),
			tgview.Text(telegramRunAgent(*item.Run)), tgview.Ago(item.Run.StartedAt)))
	}
	if len(working) == 0 {
		d.Line(tgview.Text("Nenhuma execução em andamento."))
	}
	d.List(now6...)
	if len(working) > 6 {
		d.Line(tgview.Text(fmt.Sprintf("Mais %d em andamento.", len(working)-6)))
	}

	d.Section("🔔", "Atenção").Line(tgview.Text(fmt.Sprintf("Problemas abertos: %d · Aguardam você: %d", problems, waiting)))
	attention := telegramAttention(items)
	var top []tgview.HTML
	for _, item := range attention[:min(len(attention), 3)] {
		icon, _, _ := telegramAction(item, "")
		top = append(top, tgview.Join(" · ", tgview.Join(" ", tgview.Text(icon), telegramItemLine(item, multiple)),
			tgview.Text(truncateRunes(telegramReason(item), 100))))
	}
	d.List(top...)

	if agents := telegramAgentLines(s); len(agents) > 0 {
		d.Section("🤖", "Agentes")
		var lines []tgview.HTML
		for _, line := range agents {
			lines = append(lines, tgview.HTML(line))
		}
		d.List(lines...)
	}
	d.Section("🖥️", "Servidores").List(s.telegramNodeLines(ctx)...)
	d.Footer(tgview.Join(" ", tgview.Text("Atualizado"), tgview.At(now)))

	att := tgview.Button{Label: fmt.Sprintf("🔔 Atenção (%d)", len(attention)), View: "att"}
	if len(attention) > 0 {
		att.Style = tgview.Danger
	}
	keys := tgview.Rows{}.
		Add(att, tgview.Button{Label: fmt.Sprintf("📋 Board (%d)", open), View: "board"}).
		Add(tgview.Button{Label: "🤖 Agentes", View: "agents"}, tgview.Button{Label: "📊 Métricas", View: "metrics:today"}).
		Add(tgview.Button{Label: "🖥️ Servidores", View: "servers"},
			tgview.Button{Label: fmt.Sprintf("📦 Projetos (%d)", len(projects)), View: "projects"}).
		Add(tgview.Button{Label: "🩺 Saúde da factory", View: "health"}).
		Add(tgview.Button{Label: "➕ Nova task", Style: tgview.Primary, View: "new"}).
		Add(tgview.Button{Label: "🔄 Atualizar", View: "home"}, telegramURL("🌐 Painel web", s.cfg.Origin))
	return telegramDocReply(d, keys)
}

func (s *Service) telegramNodeLines(ctx context.Context) []tgview.HTML {
	unknown := []tgview.HTML{tgview.Text("⚪ Servidores: sem dados")}
	if s.cfg.MetricsURL == "" {
		return unknown
	}
	up, err := s.queryMetric(ctx, `max by(node_role)(up{job="node-exporter"})`)
	if err != nil {
		return unknown
	}
	var lines []tgview.HTML
	for _, node := range []string{"bright", "handover"} {
		mark, state := "⚪", "sem dados"
		if value, ok := up[node]; ok {
			mark, state = "🔴", "indisponível"
			if value > 0 {
				mark, state = "🟢", "disponível"
			}
		}
		lines = append(lines, tgview.Text(mark+" "+node+": "+state))
	}
	return lines
}

func (s *Service) telegramAttentionView(page int) telegramReply {
	multiple := len(s.projectSnapshot()) > 1
	items, _ := s.telegramItems()
	attention := telegramAttention(items)
	if len(attention) == 0 {
		d := tgview.New("✅", "Nada precisa de você").
			Line(tgview.Text("A fábrica segue sozinha. Para dar mais trabalho a ela, crie uma task."))
		rows := tgview.Rows{}.Add(tgview.Button{Label: "➕ Nova task", Style: tgview.Primary, View: "new"})
		return telegramDocReply(d, telegramFooter(rows, "att", ""))
	}
	// An item resolved since the button was made leaves the last page.
	page = min(page, len(attention))
	item := attention[page-1]
	question := s.telegramQuestion(item)
	icon, title, action := telegramAction(item, question)
	d := tgview.New(icon, title)
	fields := []tgview.Field{}
	if multiple {
		fields = append(fields, tgview.Field{Name: "Projeto", Value: tgview.Text(item.Repo)})
	}
	fields = append(fields,
		tgview.Field{Name: "Task", Value: telegramItemLine(item, false)},
		tgview.Field{Name: "Etapa", Value: notifyStageField(item.Stage)})
	if item.Run != nil {
		fields = append(fields, tgview.Field{Name: "Agente", Value: tgview.Text(notifyRoleLabel(item.Run.Role) + " · " + telegramRunAgent(*item.Run))})
	}
	fields = append(fields, tgview.Field{Name: "Desde", Value: tgview.Ago(item.StageSince)})
	d.Fields(fields...)
	if reason := telegramReason(item); reason != "" {
		d.Line(tgview.Text(reason))
	}
	d.Quote(tgview.Text(action))
	rows := tgview.Rows{}
	if item.PR != nil {
		pr := telegramURL("🔀 Abrir PR", item.PR.URL)
		pr.Style = tgview.Primary
		rows = rows.Add(pr)
	}
	if item.ProductionPRURL != nil {
		rows = rows.Add(telegramURL("🚀 PR de produção", *item.ProductionPRURL))
	}
	rows = rows.Add(tgview.Button{Label: "🧩 Ver task", View: "item:" + itemRef(item.Repo, item.Number)}, telegramURL("GitHub", item.URL))
	rows = telegramPager(rows, "att", page, len(attention))
	return telegramDocReply(d, telegramFooter(rows, "att:"+strconv.Itoa(page), ""))
}

// telegramBoard shows the eight stages with their counts and the first tasks of each one.
func (s *Service) telegramBoard() telegramReply {
	multiple := len(s.projectSnapshot()) > 1
	items, _ := s.telegramItems()
	d := tgview.New("📋", "Board")
	var buttons []tgview.Button
	var empty []string
	total := 0
	for _, stage := range stages {
		var group []tgview.HTML
		for _, item := range items {
			if !item.Removed && item.Stage == stage {
				group = append(group, telegramItemLine(item, multiple))
			}
		}
		total += len(group)
		buttons = append(buttons, tgview.Button{Label: fmt.Sprintf("%s (%d)", notifyStageLabel(stage), len(group)), View: "stage:" + stage})
		if len(group) == 0 {
			empty = append(empty, notifyStageLabel(stage))
			continue
		}
		shown := min(len(group), 3)
		d.Section("", fmt.Sprintf("%s (%d)", notifyStageLabel(stage), len(group))).List(group[:shown]...)
		if shown < len(group) {
			d.Line(tgview.Text(fmt.Sprintf("Mais %d nesta etapa.", len(group)-shown)))
		}
	}
	if total == 0 {
		d.Line(tgview.Text("O board está vazio. Crie a primeira task em ➕ Nova task."))
	} else if len(empty) > 0 {
		d.Footer(tgview.Text("Sem tasks: " + strings.Join(empty, ", ") + "."))
	}
	d.Line(tgview.Link("Abrir board", s.cfg.Origin+"/#board"))
	var rows tgview.Rows
	for pair := range slices.Chunk(buttons, 2) {
		rows = rows.Add(pair...)
	}
	return telegramDocReply(d, telegramFooter(rows, "board", ""))
}

func (s *Service) telegramStageView(stage string, page int) telegramReply {
	multiple := len(s.projectSnapshot()) > 1
	items, _ := s.telegramItems()
	var group []board.Item
	for _, item := range items {
		if !item.Removed && item.Stage == stage {
			group = append(group, item)
		}
	}
	d := tgview.New("📋", fmt.Sprintf("%s (%d)", notifyStageLabel(stage), len(group)))
	pages := max((len(group)+telegramPageSize-1)/telegramPageSize, 1)
	page = min(page, pages)
	var rows tgview.Rows
	var lines []tgview.HTML
	if len(group) > 0 {
		for _, item := range group[(page-1)*telegramPageSize : min(page*telegramPageSize, len(group))] {
			state := ""
			if item.WorkStatus != nil {
				state = item.WorkStatus.Label
			}
			lines = append(lines, tgview.Join(" · ", telegramItemLine(item, multiple), tgview.Text(cleanOwnerText(state, 120)),
				tgview.Ago(item.StageSince)))
			rows = rows.Add(telegramItemButton(item, multiple))
		}
		d.List(lines...)
	} else {
		d.Line(tgview.Text("Nenhuma task nesta etapa. Veja as outras no board."))
	}
	view := "stage:" + stage
	rows = telegramPager(rows, view, page, pages)
	return telegramDocReply(d, telegramFooter(rows, view+":"+strconv.Itoa(page), "board"))
}

// telegramFind returns the item of a reference. None, or more than one, is no item.
func (s *Service) telegramFind(ref string) (board.Item, []board.Run, *board.Plan, bool) {
	s.viewMu.RLock()
	defer s.viewMu.RUnlock()
	var found []board.Item
	for _, item := range s.view.Items {
		if itemRef(item.Repo, item.Number) == ref {
			found = append(found, item)
		}
	}
	if len(found) != 1 {
		return board.Item{}, nil, nil, false
	}
	detail := s.details[key(found[0].Repo, found[0].Number)]
	return found[0], slices.Clone(detail.Runs), detail.Plan, true
}

func (a *telegramAPI) itemView(ctx context.Context, kind, ref string, now time.Time) telegramReply {
	s := a.service
	item, runs, plan, ok := s.telegramFind(ref)
	if !ok {
		d := tgview.New("🔍", "Task não encontrada").
			Line(tgview.Text("Ela saiu do board ou este botão é antigo. Abra o board para ver as tasks de agora."))
		return telegramDocReply(d, telegramFooter(tgview.Rows{}.Add(tgview.Button{Label: "📋 Board", View: "board"}), "item:"+ref, ""))
	}
	switch kind {
	case "move":
		return a.moveStageButtons(ctx, item.Repo, item.Number, now)
	case "guide":
		return a.orient(ctx, telegramRequest{Command: "orientar", Args: item.Repo + " " + strconv.Itoa(item.Number)}, now)
	case "readiness":
		return a.startReadiness(ctx, ref, now)
	case "return":
		return a.returnView(ctx, item.Repo, item.Number, now)
	case "refine":
		return a.refineView(ctx, item.Repo, item.Number, now)
	case "archive":
		return a.prepareArchive(ctx, item.Repo, item.Number, now)
	}
	return s.telegramItem(item, runs, plan)
}

var telegramPartState = map[string]string{
	board.PartWaiting: "esperando", board.PartQueued: "na fila", board.PartRunning: "trabalhando",
	board.PartDelivered: "entregue", board.PartReturned: "devolvida", board.PartAccepted: "aceita",
	board.PartJoining: "juntando", board.PartJoined: "pronta", board.PartFailed: "falhou", board.PartCancelled: "cancelada",
}

var telegramChecks = map[string]string{"pending": "checks em andamento", "success": "checks ✅", "passing": "checks ✅",
	"failure": "checks ❌", "failing": "checks ❌"}

// telegramTypePT names a type as the buttons of a new task do.
func telegramTypePT(typ string) string {
	for _, kind := range telegramKinds {
		if telegramTemplates[kind.key].kind == typ {
			return kind.label
		}
	}
	return typ
}

// telegramDashboardOnly tells if the item is one whose approvals and guidance are only for the dashboard. It uses
// the facts of the board; the screens that change something check GitHub again.
func telegramDashboardOnly(item board.Item) bool {
	return item.Sensitive || item.Blocked || (item.Type != nil && *item.Type == "security")
}

func (s *Service) telegramItem(item board.Item, runs []board.Run, plan *board.Plan) telegramReply {
	multiple := len(s.projectSnapshot()) > 1
	d := tgview.New("🧩", "#"+strconv.Itoa(item.Number)+" "+sanitizeNotifyTitle(item.Title))
	var fields []tgview.Field
	add := func(name string, value tgview.HTML) { fields = append(fields, tgview.Field{Name: name, Value: value}) }
	if multiple {
		add("Projeto", tgview.Text(item.Repo))
	}
	add("Etapa", notifyStageField(item.Stage))
	if item.Type != nil {
		add("Tipo", tgview.Text(telegramTypePT(*item.Type)))
	}
	if item.Priority != nil {
		add("Prioridade", tgview.Text(telegramPriorityPT[*item.Priority]))
	}
	if item.WorkStatus != nil {
		add("Situação", tgview.Text(cleanOwnerText(item.WorkStatus.Label, 200)))
	}
	add("Na etapa", tgview.Ago(item.StageSince))
	if item.Run != nil {
		who := notifyRoleLabel(item.Run.Role) + " · " + telegramRunAgent(*item.Run)
		add("Agente", tgview.Join(" · ", tgview.Text(who), tgview.Ago(item.Run.StartedAt)))
	}
	var tokens int64
	for _, run := range runs {
		tokens += run.InputTokens + run.OutputTokens
	}
	if tokens > 0 {
		add("Tokens", tgview.Text(telegramCount(tokens)))
	}
	if item.PR != nil {
		checks := telegramChecks[item.PR.Checks]
		add("PR", tgview.Join(" · ", tgview.Link("#"+strconv.Itoa(item.PR.Number), item.PR.URL), tgview.Text(checks)))
	}
	if item.Division != nil && item.Division.Reason != "" {
		reasonLine := strings.Join(strings.Fields(cleanOwnerText(item.Division.Reason, 400)), " ")
		add("Divisão", tgview.Text(truncateRunes(reasonLine, 160)))
	}
	d.Fields(fields...)
	if plan != nil && len(plan.Parts) > 0 {
		var rows [][]tgview.HTML
		for _, part := range plan.Parts {
			rows = append(rows, []tgview.HTML{tgview.Text(truncateRunes(sanitizeNotifyTitle(part.Title), 60)),
				tgview.Text(telegramPartState[part.State])})
		}
		d.Section("🧱", "Partes").Table([]string{"Parte", "Situação"}, rows, false)
	}
	if item.Problem != nil || item.Blocked {
		_, title, action := telegramAction(item, "")
		d.Section("🚨", title).Line(tgview.Text(telegramReason(item))).Quote(tgview.Text(action))
	}
	if question := s.telegramQuestion(item); question != "" {
		d.Section("❓", "O Lead perguntou").Quote(tgview.Text(question))
	}
	only := telegramDashboardOnly(item)
	if only {
		d.Footer(tgview.Text("Task protegida: aprovação e orientação só pelo painel web."))
	}

	ref := itemRef(item.Repo, item.Number)
	rows := tgview.Rows{}
	if item.PR != nil {
		pr := telegramURL("🔀 Abrir PR", item.PR.URL)
		pr.Style = tgview.Primary
		rows = rows.Add(pr)
	}
	rows = rows.Add(telegramURL("GitHub", item.URL), telegramURL("🌐 Painel web", s.dashboardItemURL(item.Repo, item.Number)))
	var actions []tgview.Button
	if item.Closed == nil && !item.Removed {
		if item.OwnerTurn {
			if item.Sensitive || (item.Type != nil && *item.Type == "security") {
				actions = append(actions, telegramURL("🧭 Refinar", s.dashboardItemURL(item.Repo, item.Number)))
			} else {
				actions = append(actions, tgview.Button{Label: "🧭 Refinar", View: "refine:" + ref})
			}
		}
		movable := slices.ContainsFunc(item.AllowedMoves, func(to string) bool {
			return to == "backlog" || to == "refining" || (to == "ready" && !only)
		})
		if movable {
			actions = append(actions, tgview.Button{Label: "↔️ Mover", View: "move:" + ref})
		}
		if s.agentMode() && !only && !item.Merged && item.Stage != "staging" && item.Stage != "done" {
			actions = append(actions, tgview.Button{Label: "💬 Orientar", View: "guide:" + ref})
		}
		if !only && item.Stage == "refining" && item.Returning == nil && item.Closing == nil &&
			item.Readiness != nil && item.Readiness.State == board.ReadinessQuestions && item.Readiness.OpenQuestions > 0 {
			actions = append(actions, tgview.Button{Label: fmt.Sprintf("❓ Responder (%d)", item.Readiness.OpenQuestions), Style: tgview.Primary, View: "readiness:" + ref})
		}
		if len(item.AllowedReturns) > 0 {
			if item.Sensitive || (item.Type != nil && *item.Type == "security") {
				actions = append(actions, telegramURL("↩️ Devolver", s.dashboardItemURL(item.Repo, item.Number)))
			} else {
				actions = append(actions, tgview.Button{Label: "↩️ Devolver", View: "return:" + ref})
			}
		}
	}
	if !only && !item.Removed {
		if slices.Contains(item.AllowedActions, actionEdit) {
			actions = append(actions, telegramURL("✏️ Editar", s.dashboardItemURL(item.Repo, item.Number)))
		}
		if slices.Contains(item.AllowedActions, actionArchive) {
			actions = append(actions, tgview.Button{Label: "🗄️ Arquivar", View: "archive:" + ref})
		}
	}
	for pair := range slices.Chunk(actions, 2) {
		rows = rows.Add(pair...)
	}
	return telegramDocReply(d, telegramFooter(rows, "item:"+ref, "stage:"+item.Stage))
}

func (s *Service) telegramAgents() telegramReply {
	d := tgview.New("🤖", "Agentes")
	rows := tgview.Rows{}.Add(telegramURL("🌐 Escolher agentes no painel", s.cfg.Origin+"/#agents"))
	if !s.agentMode() {
		d.Line(tgview.Text("Sem runtime de agentes: todo o trabalho vai para o Hermes."))
		return telegramDocReply(d, telegramFooter(rows, "agents", ""))
	}
	_, reachable := s.cliState.snapshot()
	if !reachable {
		d.Quote(tgview.Text("O runtime de agentes não respondeu. Só o Hermes pode receber trabalho agora."))
	}
	var table [][]tgview.HTML
	var roles []tgview.HTML
	s.mu.Lock()
	for _, cli := range append(slices.Clone(runtimeCLIs), cliHermes) {
		mark, state, work := "⚪", "sem dados", ""
		status, found := s.cliState.status(cli)
		if found && status.MaxRuns > 0 {
			work = fmt.Sprintf("%d/%d", status.Running, status.MaxRuns)
		} else if found {
			work = strconv.Itoa(status.Running)
		}
		why := s.notEligible(cli)
		hold, held := s.activeHoldLocked(cli)
		switch {
		case cli != cliHermes && !reachable:
		case why != "":
			mark, state = "🔴", why
		case held:
			mark, state = "🟡", holdText(hold)
		case found && status.MaxRuns > 0 && status.Running >= status.MaxRuns:
			mark, state = "🟡", "cheia"
		default:
			mark, state = "🟢", "pronta"
		}
		table = append(table, []tgview.HTML{tgview.Text(mark + " " + cliLabel(cli)), tgview.Text(work), tgview.Text(state)})
	}
	for _, role := range agentRoles {
		var chain []string
		for _, e := range s.choices.current(role, s.models).Entries {
			chain = append(chain, e.label())
		}
		roles = append(roles, tgview.Join(": ", tgview.Bold(agentRoleLabel(role)), tgview.Text(strings.Join(chain, " → "))))
	}
	s.mu.Unlock()
	d.Table([]string{"Agente", "Em uso", "Situação"}, table, false)
	d.Details("Modelos por papel, na ordem de escolha", tgview.Join("\n", roles...))
	return telegramDocReply(d, telegramFooter(rows, "agents", ""))
}

func (s *Service) telegramServers(ctx context.Context, now time.Time) telegramReply {
	d := tgview.New("🖥️", "Servidores")
	var rows [][]tgview.HTML
	var backups []tgview.HTML
	percent := func(v *float64) tgview.HTML {
		if v == nil {
			return "—"
		}
		return tgview.Text(fmt.Sprintf("%s %.0f%%", tgview.Bar(int64(*v), 100, 5), *v))
	}
	for _, node := range s.nodeStates(ctx) {
		mark := "⚪"
		if node.Up != nil {
			mark = "🔴"
			if *node.Up {
				mark = "🟢"
			}
		}
		rows = append(rows, []tgview.HTML{tgview.Text(mark + " " + node.Name), percent(node.CPU), percent(node.Memory), percent(node.Disk)})
		if node.Backup != nil {
			backups = append(backups, tgview.Join(" ", tgview.Text(node.Name+": último backup"), tgview.Ago(*node.Backup)))
		}
		if node.Restore != nil {
			backups = append(backups, tgview.Join(" ", tgview.Text(node.Name+": último teste de restauração"), tgview.Ago(*node.Restore)))
		}
	}
	d.Table([]string{"Servidor", "CPU", "Memória", "Disco"}, rows, false).List(backups...)
	if s.cfg.MetricsURL == "" {
		d.Quote(tgview.Text("As métricas dos servidores não estão configuradas."))
	}
	d.Footer(tgview.Join(" ", tgview.Text("Atualizado"), tgview.At(now)))
	return telegramDocReply(d, telegramFooter(nil, "servers", ""))
}

func (s *Service) telegramProjects() telegramReply {
	projects := s.projectSnapshot()
	items, _ := s.telegramItems()
	open := map[string]int{}
	for _, item := range items {
		if !item.Removed && item.Stage != "done" && item.Closed == nil {
			open[item.Repo]++
		}
	}
	d := tgview.New("📦", "Projetos")
	var rows [][]tgview.HTML
	s.mu.Lock()
	for _, p := range projects {
		state := "🟢 ativo"
		if s.isProjectPausedLocked(p.Repo) {
			state = "⏸️ pausado"
		}
		rows = append(rows, []tgview.HTML{tgview.Text(p.Repo), tgview.Text(strconv.Itoa(open[p.Repo])), tgview.Text(state)})
	}
	s.mu.Unlock()
	if len(rows) == 0 {
		d.Line(tgview.Text("Nenhum projeto conectado. Envie /projeto para conectar o primeiro."))
	} else {
		d.Table([]string{"Projeto", "Abertas", "Situação"}, rows, false).
			Line(tgview.Text("Para conectar outro repositório, envie /projeto."))
	}
	keys := tgview.Rows{}.Add(telegramURL("🌐 Projetos no painel", s.cfg.Origin+"/#projects"))
	return telegramDocReply(d, telegramFooter(keys, "projects", ""))
}

var telegramPeriods = []string{"today", "7d", "30d"}

const metricsUsage = "Use /metricas hoje|7d|30d [projeto]."

func (a *telegramAPI) telegramMetrics(now time.Time, args []string) telegramReply {
	s := a.service
	if len(args) == 0 {
		return s.telegramMetricsView(now, "today", "")
	}
	periods := map[string]string{"hoje": "today", "7d": "7d", "30d": "30d"}
	period := periods[strings.ToLower(args[0])]
	if len(args) > 2 || period == "" {
		return telegramWarn("Período não reconhecido", tgview.Text(metricsUsage))
	}
	repo := ""
	if len(args) == 2 {
		var ambiguous []string
		var ok bool
		repo, ambiguous, ok = a.resolveProject(args[1])
		if len(ambiguous) > 1 {
			return telegramWarn("Nome de projeto ambíguo", tgview.Text("Use organização/repositório."))
		}
		if !ok {
			return telegramWarn("Projeto não encontrado")
		}
	}
	return s.telegramMetricsView(now, period, repo)
}

func telegramUsage(used, limit int64) tgview.HTML {
	percent := fmt.Sprintf("%.0f%%", float64(used)/float64(max(limit, 1))*100)
	if percent == "0%" && used > 0 {
		percent = "menos de 1%"
	}
	return tgview.Text(tgview.Bar(used, limit, 10) + " " + percent + " de " + telegramCount(limit))
}

// telegramCount shortens a large number the way it is read: 14,2 mi.
func telegramCount(n int64) string {
	short := func(unit float64, name string) string {
		text := strconv.FormatFloat(float64(n)/unit, 'f', 1, 64)
		return strings.Replace(strings.TrimSuffix(text, ".0"), ".", ",", 1) + " " + name
	}
	switch {
	case n >= 999_950:
		return short(1e6, "mi")
	case n >= 1000:
		return short(1e3, "mil")
	}
	return strconv.FormatInt(n, 10)
}

func telegramDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()))
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}

// telegramMetricsView shows a period. Today of the whole factory is what counts against the daily limits; the other
// periods and a project count the recorded runs.
func (s *Service) telegramMetricsView(now time.Time, period, repo string) telegramReply {
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	since, title, days := midnight, "Hoje (UTC)", int64(1)
	switch period {
	case "7d":
		since, title, days = now.AddDate(0, 0, -7), "Últimos 7 dias", 7
	case "30d":
		since, title, days = now.AddDate(0, 0, -30), "Últimos 30 dias", 30
	}
	report := s.report(since, now, repo)
	spentInWindow := report.Usage.Total
	s.mu.Lock()
	used := s.state.data.Days[now.Format(time.DateOnly)]
	s.mu.Unlock()
	count := tgview.Text(strconv.Itoa(report.Usage.Runs))
	spent := tgview.Text(telegramCount(spentInWindow))
	limit := tgview.HTML("")
	switch {
	case period == "today" && repo == "":
		// With the agent runtime there is no daily number of runs.
		count = tgview.Text(strconv.Itoa(used.Runs))
		if !s.agentMode() {
			count = tgview.Text(fmt.Sprintf("%d de %d", used.Runs, s.cfg.DailyRuns))
		}
		spent = tgview.Text(telegramCount(used.Tokens))
		limit = telegramUsage(used.Tokens, s.cfg.DailyTokens)
	case repo == "":
		limit = tgview.Join(" ", tgview.Text("média por dia"), telegramUsage(spentInWindow/days, s.cfg.DailyTokens))
	}
	if repo != "" {
		title += " · " + repo
	}
	hours := func(v float64) time.Duration { return time.Duration(v * float64(time.Hour)) }
	var average, cached, lead, waiting tgview.HTML
	if v := report.Usage.AverageRunHours; v != nil {
		average = tgview.Text(telegramDuration(hours(*v)) + " por execução")
	}
	if v := report.Usage.CachedPct; v != nil {
		cached = tgview.Text(fmt.Sprintf("%.0f%% da entrada", *v))
	}
	ops := report.Operations
	if v := ops.MedianLeadTimeHours; v != nil {
		noun := "tasks"
		if ops.LeadTimeSample == 1 {
			noun = "task"
		}
		lead = tgview.Text(fmt.Sprintf("%s (%d %s)", telegramDuration(hours(*v)), ops.LeadTimeSample, noun))
		waiting = tgview.Text(telegramDuration(hours(*ops.MedianOwnerWaitHours)))
	}
	d := tgview.New("📊", title).Fields(
		tgview.Field{Name: "Execuções", Value: count},
		tgview.Field{Name: "Tokens", Value: spent},
		tgview.Field{Name: "Em cache", Value: cached},
		tgview.Field{Name: "Limite diário", Value: limit},
		tgview.Field{Name: "Tempo médio", Value: average},
		tgview.Field{Name: "Concluídos", Value: tgview.Text(strconv.Itoa(ops.Done))},
		tgview.Field{Name: "Entrega (mediana)", Value: lead},
		tgview.Field{Name: "Esperando você", Value: waiting},
		tgview.Field{Name: "Intervenções", Value: tgview.Text(strconv.Itoa(ops.OwnerInterventions))},
	)
	if report.Usage.Runs == 0 && used.Runs == 0 {
		d.Quote(tgview.Text("Nada rodou neste período. Crie uma task ou aprove uma que esteja esperando."))
	}
	var buttons []tgview.Button
	for i, label := range []string{"Hoje", "7 dias", "30 dias"} {
		b := tgview.Button{Label: label, View: "metrics:" + telegramPeriods[i]}
		if telegramPeriods[i] == period {
			b.Label, b.Style = "• "+label, tgview.Primary
		}
		buttons = append(buttons, b)
	}
	rows := tgview.Rows{}.Add(buttons...).Add(telegramURL("🌐 Métricas no painel", s.cfg.Origin+"/#metrics"))
	return telegramDocReply(d, telegramFooter(rows, "metrics:"+period, ""))
}

type telegramCLIStatus struct{ Name, State, Mark string }
type telegramCLIStatusProvider interface{ telegramCLIStates() []telegramCLIStatus }

// telegramAgentLines returns escaped HTML, one line for each CLI.
func telegramAgentLines(source any) []string {
	provider, ok := source.(telegramCLIStatusProvider)
	if !ok {
		return nil
	}
	var lines []string
	for _, cli := range provider.telegramCLIStates() {
		lines = append(lines, string(tgview.Join(" ", tgview.Text(cli.Mark), tgview.Text(cli.Name+": "+cli.State))))
	}
	return lines
}

func (s *Service) telegramHelp() telegramReply {
	rows := [][]tgview.HTML{
		{"/painel", "abrir o painel (ou /status)"},
		{"/board", "ver as tasks por etapa"},
		{"/nova", "criar uma task respondendo perguntas"},
		{"/mover", "mudar a etapa"},
	}
	if s.agentMode() {
		rows = append(rows, []tgview.HTML{"/orientar", "[projeto] número texto — falar com o agente de uma task"})
	}
	rows = append(rows,
		[]tgview.HTML{"/projeto", "conectar um projeto"},
		[]tgview.HTML{"/metricas", "[hoje|7d|30d] [projeto] — uso da fábrica"},
		[]tgview.HTML{"/ajuda", "ver esta lista"})
	d := tgview.New("❔", "Comandos da fábrica").Table([]string{"Comando", "O que faz"}, rows, false).
		Footer("Toque nos botões para navegar. O que muda algo sempre pede confirmação.")
	return telegramDocReply(d, telegramFooter(nil, "help", ""))
}
