package dispatch

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/board"
	"github.com/daviholandas/riseon.aitown/internal/tgview"
)

// panel is a Telegram test service that counts update ids.
type panel struct {
	t      *testing.T
	s      *Service
	h      http.Handler
	api    *telegramAPI
	update int64
}

func newPanel(t *testing.T, extra ...Project) *panel {
	t.Helper()
	s, _, h, api, _ := newTelegramTestService(t, extra...)
	return &panel{t: t, s: s, h: h, api: api, update: 1000}
}

// call checks what every reply has to hold: both forms within their limits and a keyboard the plugin accepts.
func (p *panel) call(command, args string) telegramReply {
	p.t.Helper()
	p.update++
	p.api.count, p.api.views = 0, 0
	code, r := callTelegram(p.t, p.h, testTelegramOwner, p.update, command, args)
	if code != 200 {
		p.t.Fatalf("%s %q: %d", command, args, code)
	}
	if r.Text == "" || r.Rich == "" || len([]rune(r.Text)) > tgview.MaxPlain || len([]rune(r.Rich)) > tgview.MaxRich {
		p.t.Fatalf("%s %q: forms %d/%d", command, args, len(r.Text), len(r.Rich))
	}
	if err := r.Rows.Validate(); err != nil {
		p.t.Fatalf("%s %q: %v %+v", command, args, err, r.Rows)
	}
	return r
}

func (p *panel) view(name string) telegramReply   { return p.call("view", name) }
func (p *panel) press(token string) telegramReply { return p.call("token", token) }

// button finds a button by a part of its label.
func button(t *testing.T, r telegramReply, label string) tgview.Button {
	t.Helper()
	for _, row := range r.Rows {
		for _, b := range row {
			if strings.Contains(b.Label, label) {
				return b
			}
		}
	}
	t.Fatalf("no button %q in %+v", label, r.Rows)
	return tgview.Button{}
}

func hasView(r telegramReply, view string) bool {
	for _, row := range r.Rows {
		for _, b := range row {
			if b.View == view {
				return true
			}
		}
	}
	return false
}

const hostile = `<script>x</script> "@owner" </b>` + "\u202e\x1b[31m"

// fill puts n items of one stage on the board, each with a hostile title.
func (p *panel) fill(stage string, n int, change func(int, *board.Item)) {
	p.s.viewMu.Lock()
	defer p.s.viewMu.Unlock()
	p.s.view.GitHubOK, p.s.view.Stale, p.s.view.Items = true, false, nil
	for i := 1; i <= n; i++ {
		item := board.Item{Repo: testRepo, Number: i, Title: hostile, Stage: stage, StageSince: utcNow(),
			URL: "https://github.com/" + testRepo + "/issues/" + strconv.Itoa(i)}
		if change != nil {
			change(i, &item)
		}
		p.s.view.Items = append(p.s.view.Items, item)
		p.s.details[key(item.Repo, i)] = board.Detail{Item: item}
	}
}

func clean(t *testing.T, name string, r telegramReply) {
	t.Helper()
	for _, form := range []string{r.Text, r.Rich} {
		if strings.Contains(form, "<script>") || strings.ContainsAny(form, "\u202e\x1b") {
			t.Fatalf("%s: unescaped title: %q", name, form)
		}
	}
}

func TestTelegramViewsOnAnEmptyFactory(t *testing.T) {
	p := newPanel(t)
	p.s.viewMu.Lock()
	p.s.view = board.Board{GitHubOK: true}
	p.s.viewMu.Unlock()
	for view, want := range map[string]string{
		"home": "Nenhuma execução em andamento.", "att": "Nada precisa de você", "att:9": "Nada precisa de você",
		"board": "O quadro está vazio", "stage:review": "Nenhuma tarefa nesta etapa", "stage:review:7": "Nenhuma tarefa",
		"item:0123456789": "Tarefa não encontrada", "move:0123456789": "Tarefa não encontrada",
		"guide:0123456789": "Tarefa não encontrada", "agents": "Sem runtime de agentes", "metrics:today": "Nada rodou",
		"metrics:7d": "média por dia", "metrics:30d": "Últimos 30 dias", "servers": "Servidores", "projects": testRepo,
		"new": "Que tipo de tarefa?", "help": "/painel",
	} {
		r := p.view(view)
		if !strings.Contains(r.Text, want) || r.Ask != "" {
			t.Errorf("%s without %q: %s", view, want, r.Text)
		}
		if view != "home" && !hasView(r, "home") {
			t.Errorf("%s without a way home: %+v", view, r.Rows)
		}
		if strings.HasPrefix(view, "metrics") && !hasView(r, view) {
			t.Errorf("%s without refresh: %+v", view, r.Rows)
		}
		// A notification opens the same screen.
		if opened := p.view("open-" + view); opened.Text != r.Text && view != "home" && view != "new" && view != "servers" {
			t.Errorf("open-%s differs: %s", view, opened.Text)
		}
	}
	home := p.view("home")
	if b := button(t, home, "Atenção"); b.Label != "🔔 Atenção (0)" || b.Style != "" || b.View != "att" {
		t.Fatalf("attention button: %+v", b)
	}
	if b := button(t, home, "Painel web"); b.URL != "https://factory.example.com" {
		t.Fatalf("web button: %+v", b)
	}
	if button(t, home, "Nova tarefa").Style != tgview.Primary || !hasView(home, "home") || len(tokens(home)) != 0 {
		t.Fatalf("home: %+v", home.Rows)
	}
	// The commands open the screens.
	for command, want := range map[string]string{"painel": "Painel da fábrica", "status": "Painel da fábrica",
		"quadro": "Quadro", "metricas": "Hoje (UTC)", "nova": "Nova tarefa", "ajuda": "Comandos da fábrica"} {
		if r := p.call(command, ""); !strings.Contains(r.Text, want) {
			t.Errorf("/%s: %s", command, r.Text)
		}
	}
}

func TestTelegramViewsRefuseOtherArguments(t *testing.T) {
	p := newPanel(t)
	help := p.view("help").Text
	for _, view := range []string{"", "nope", "home:1", "board:x", "att:0", "att:-1", "att:1000", "att:1:2", "stage",
		"stage:nope", "stage:review:x", "item", "item:XYZ", "item:0123456789:1", "item:012345678", "metrics",
		"metrics:1y", "move:../x", "agents:claude", "open-", "open-open-home", "confirm", "new:erro"} {
		if r := p.view(view); r.Text != help || len(tokens(r)) != 0 {
			t.Errorf("%q: %s", view, r.Text)
		}
	}
	// The commands of the one-time buttons are not commands of the socket.
	for _, command := range []string{"confirm", "pick", "preparar", "cancel", "draft"} {
		if r := p.call(command, "x"); !strings.Contains(r.Text, "Comando desconhecido") {
			t.Errorf("%s: %s", command, r.Text)
		}
	}
}

func TestTelegramBoardStagesAndItems(t *testing.T) {
	p := newPanel(t)
	typ, action := "bug", "unblock"
	p.fill("pull-request", 14, func(i int, item *board.Item) {
		item.Type = &typ
		if i == 1 {
			item.PR = &board.PR{Number: 70, URL: "https://github.com/" + testRepo + "/pull/70", Checks: "success"}
		}
		if i == 2 {
			item.Blocked, item.OwnerAction, item.NeedsOwner = true, &action, true
			item.Problem = &board.ProblemInfo{Reason: hostile, OwnerAction: "Decida <agora>."}
		}
	})
	for _, view := range []string{"home", "att", "att:2", "board", "stage:pull-request", "stage:pull-request:3",
		"item:" + itemRef(testRepo, 1), "item:" + itemRef(testRepo, 2), "projects"} {
		clean(t, view, p.view(view))
	}

	brd := p.view("board")
	if button(t, brd, "Pull request (14)").View != "stage:pull-request" || button(t, brd, "Backlog (0)").View != "stage:backlog" {
		t.Fatalf("board buttons: %+v", brd.Rows)
	}

	// Six a page, and the pages go round.
	first := p.view("stage:pull-request")
	if !hasView(first, "item:"+itemRef(testRepo, 6)) || hasView(first, "item:"+itemRef(testRepo, 7)) ||
		button(t, first, "1/3").View != "stage:pull-request:1" || button(t, first, "◀️").View != "stage:pull-request:3" ||
		!hasView(first, "board") {
		t.Fatalf("first page: %+v", first.Rows)
	}
	if last := p.view("stage:pull-request:99"); !hasView(last, "item:"+itemRef(testRepo, 14)) || button(t, last, "3/3").Label == "" ||
		button(t, last, "▶️").View != "stage:pull-request:1" {
		t.Fatalf("last page: %+v", last.Rows)
	}

	// Attention: one item a page, what waits for the owner first.
	att := p.view("att")
	if !strings.Contains(att.Text, "está bloqueado") && !strings.Contains(att.Text, "pronto para o seu merge") {
		t.Fatalf("attention: %s", att.Text)
	}
	blocked := p.view("att:1")
	for page := 2; page <= 14 && !strings.Contains(blocked.Text, "#2 está bloqueado"); page++ {
		blocked = p.view("att:" + strconv.Itoa(page))
	}
	if !strings.Contains(blocked.Text, "Decida &lt;agora&gt;.") || !strings.Contains(blocked.Rich, "<blockquote>") ||
		button(t, blocked, "Ver tarefa").View != "item:"+itemRef(testRepo, 2) || button(t, blocked, "GitHub").URL == "" {
		t.Fatalf("blocked attention: %s %+v", blocked.Text, blocked.Rows)
	}
	pr := p.view("att")
	for page := 2; page <= 14 && !strings.Contains(pr.Text, "PR #70"); page++ {
		pr = p.view("att:" + strconv.Itoa(page))
	}
	if b := button(t, pr, "Abrir PR"); b.Style != tgview.Primary || !strings.HasSuffix(b.URL, "/pull/70") {
		t.Fatalf("pr button: %+v", b)
	}
	if b := button(t, p.view("home"), "Atenção"); b.Style != tgview.Danger || b.Label != "🔔 Atenção (2)" {
		t.Fatalf("attention button: %+v", b)
	}
}

func TestTelegramItemScreenActions(t *testing.T) {
	p := newPanel(t)
	typ, security := "bug", "security"
	p.fill("refining", 4, func(i int, item *board.Item) {
		item.Type, item.AllowedMoves = &typ, []string{"backlog", "ready"}
		switch i {
		case 2:
			item.Sensitive, item.AllowedMoves = true, []string{"ready"}
		case 3:
			item.Blocked, item.AllowedMoves = true, []string{"ready"}
		case 4:
			item.Type, item.AllowedMoves = &security, []string{"ready"}
		}
	})
	p.s.viewMu.Lock()
	detail := p.s.details[key(testRepo, 1)]
	detail.Runs = []board.Run{{InputTokens: 40, OutputTokens: 2}}
	detail.Plan = &board.Plan{Parts: []board.Part{{PartSpec: board.PartSpec{ID: "a", Title: hostile}, State: board.PartRunning}}}
	p.s.details[key(testRepo, 1)] = detail
	p.s.viewMu.Unlock()

	open := p.view("item:" + itemRef(testRepo, 1))
	clean(t, "item", open)
	if !strings.Contains(open.Text, "Tokens: 42") || !strings.Contains(open.Text, "trabalhando") ||
		!strings.Contains(open.Rich, "<table") || button(t, open, "Mover").View != "move:"+itemRef(testRepo, 1) ||
		!hasView(open, "stage:refining") || len(tokens(open)) != 0 {
		t.Fatalf("item: %s %+v", open.Text, open.Rows)
	}
	for number := 2; number <= 4; number++ {
		r := p.view("item:" + itemRef(testRepo, number))
		if !strings.Contains(r.Text, "só pelo painel web") || button(t, r, "Painel web").URL != p.s.dashboardItemURL(testRepo, number) {
			t.Fatalf("protected #%d: %s", number, r.Text)
		}
		for _, row := range r.Rows {
			for _, b := range row {
				if strings.HasPrefix(b.View, "move:") || strings.HasPrefix(b.View, "guide:") || b.Token != "" {
					t.Fatalf("protected #%d offers %+v", number, b)
				}
			}
		}
	}

	// Two tasks with one reference are no task.
	p.s.viewMu.Lock()
	p.s.view.Items = append(p.s.view.Items, p.s.view.Items[0])
	p.s.viewMu.Unlock()
	if r := p.view("item:" + itemRef(testRepo, 1)); !strings.Contains(r.Text, "não encontrada") {
		t.Fatalf("ambiguous: %s", r.Text)
	}
}

func TestTelegramViewsWithMoreThanOneProject(t *testing.T) {
	p := newPanel(t, Project{Repo: "octo-org/second"})
	p.fill("backlog", 2, func(i int, item *board.Item) {
		item.NeedsOwner = true
		if i == 2 {
			item.Repo = "octo-org/second"
		}
	})
	for view, want := range map[string]string{"board": "second &lt;script", "home": "second ", "att:2": "Projeto: ",
		"projects": "octo-org/second", "item:" + itemRef("octo-org/second", 2): "Projeto: octo-org/second"} {
		if r := p.view(view); !strings.Contains(r.Text, want) {
			t.Errorf("%s without %q: %s", view, want, r.Text)
		}
	}
	// A new task asks which project first.
	kinds := p.view("new")
	asked := p.press(button(t, kinds, "Erro").Token)
	if !strings.Contains(asked.Text, "Em qual projeto?") || asked.Ask != "" {
		t.Fatalf("project question: %+v", asked)
	}
	title := p.press(button(t, asked, "octo-org/second").Token)
	if title.Ask == "" || !strings.Contains(title.Text, "Título") {
		t.Fatalf("title question: %+v", title)
	}
}

func TestTelegramAgentsScreen(t *testing.T) {
	f, h := orientFixture(t)
	f.agents.set(cliAGY, func(c *cliStatus) { c.SignedIn = false })
	f.ticks(1)
	api := h.(*telegramAPI)
	p := &panel{t: t, s: f.s, h: h, api: api}
	f.s.mu.Lock()
	f.s.holdLocked(AgentEntry{CLI: cliClaude, Provider: defaultAgentEntries["lead"][0].Provider}, holdQuota, 0)
	f.s.state.data.AgentHolds[cliClaude+"/anthropic"] = agentHold{Kind: holdQuota, Since: utcNow(), Until: utcNow().Add(time.Hour)}
	f.s.mu.Unlock()
	r := p.view("agents")
	for _, want := range []string{"🔴 agy", "sem login", "cota esgotada", "🟢 Hermes", "Lead"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("agents without %q: %s", want, r.Text)
		}
	}
	if !strings.Contains(r.Rich, "<details><summary>Modelos por papel") || button(t, r, "painel").URL != "https://factory.example.com/#agents" {
		t.Fatalf("agents: %s %+v", r.Rich, r.Rows)
	}
	if home := p.view("home"); !strings.Contains(home.Text, "🟡 Claude Code") || !strings.Contains(home.Text, "🔴 agy") {
		t.Fatalf("capacity: %s", home.Text)
	}
}

// The guide screen asks for the text, and the answer follows the same confirmation as /orientar.
func TestTelegramGuideByQuestion(t *testing.T) {
	f, h := orientFixture(t)
	p := &panel{t: t, s: f.s, h: h, api: h.(*telegramAPI), update: 500}
	f.agents.script(cliClaude, running("a.txt"))
	ready(f.fixture, "bug", testOwner)
	f.working(t, "engineer", 1)
	ref := itemRef(testRepo, 12)
	item := p.view("open-item:" + ref)
	if button(t, item, "Orientar").View != "guide:"+ref || !strings.Contains(item.Text, "Claude Code") {
		t.Fatalf("item: %s %+v", item.Text, item.Rows)
	}
	asked := p.view("guide:" + ref)
	if asked.Ask == "" || !strings.Contains(asked.Text, "<pre>/orientar 12 </pre>") {
		t.Fatalf("question: %+v", asked)
	}
	// A question is not a button.
	if r := p.press(asked.Ask); !strings.Contains(r.Text, "vencida ou já usada") {
		t.Fatalf("pressed question: %s", r.Text)
	}
	confirm := p.call("answer", asked.Ask+" /mover 12 pronto\nsem arredondar")
	if confirmation(confirm) == "" || !strings.Contains(confirm.Text, "/mover 12 pronto\nsem arredondar") ||
		button(t, confirm, "Cancelar").Style != tgview.Danger || len(f.record12().Messages) != 0 {
		t.Fatalf("confirmation: %+v", confirm)
	}
	if r := p.call("answer", asked.Ask+" de novo"); !strings.Contains(r.Text, "venceu ou já foi respondida") || len(tokens(r)) != 0 {
		t.Fatalf("second answer: %s", r.Text)
	}
	// Cancel drops the change.
	cancelled := p.press(button(t, confirm, "Cancelar").Token)
	if !strings.Contains(cancelled.Text, "Cancelado. Nada mudou.") || cancelled.Toast != "Cancelado" {
		t.Fatalf("cancel: %+v", cancelled)
	}
	if r := p.press(confirmation(confirm)); !strings.Contains(r.Text, "vencida ou já usada") || len(f.record12().Messages) != 0 {
		t.Fatalf("confirmed after cancel: %s", r.Text)
	}
	// An expired question does nothing.
	asked = p.view("guide:" + ref)
	ch := p.api.choices[asked.Ask]
	ch.expires = utcNow().Add(-time.Second)
	p.api.choices[asked.Ask] = ch
	if r := p.call("answer", asked.Ask+" tarde"); !strings.Contains(r.Text, "venceu") {
		t.Fatalf("expired: %s", r.Text)
	}
}

func TestTelegramViewBudgetIsSeparate(t *testing.T) {
	p := newPanel(t)
	send := func(command, args string) int {
		p.update++
		code, _ := callTelegram(t, p.h, testTelegramOwner, p.update, command, args)
		return code
	}
	for i := range telegramViewBudget {
		if code := send("view", "help"); code != 200 {
			t.Fatalf("view %d: %d", i, code)
		}
	}
	if code := send("view", "help"); code != 429 {
		t.Fatalf("view over budget: %d", code)
	}
	// Commands keep their own 30, and the screens that read GitHub count with them.
	for i := range telegramCommandBudget - 1 {
		if code := send("ajuda", ""); code != 200 {
			t.Fatalf("command %d: %d", i, code)
		}
	}
	if code := send("view", "open-move:0123456789"); code != 200 {
		t.Fatalf("move view: %d", code)
	}
	for _, args := range []string{"guide:0123456789", "move:0123456789"} {
		if code := send("view", args); code != 429 {
			t.Fatalf("%s over budget: %d", args, code)
		}
	}
	if code := send("ajuda", ""); code != 429 {
		t.Fatalf("command over budget: %d", code)
	}
}

// answerDraft answers the question of a wizard reply.
func (p *panel) answerDraft(r telegramReply, text string) telegramReply {
	p.t.Helper()
	if r.Ask == "" {
		p.t.Fatalf("no question before %q: %s", text, r.Text)
	}
	return p.call("answer", r.Ask+" "+text)
}

// switches answers the four areas with "no" and picks a priority.
func (p *panel) switches(r telegramReply) telegramReply {
	p.t.Helper()
	r = p.press(button(p.t, r, "Nenhuma destas").Token)
	return p.press(button(p.t, r, "Média").Token)
}

func TestTelegramNewTaskByQuestions(t *testing.T) {
	s, fake, h, api, _ := newTelegramTestService(t)
	p := &panel{t: t, s: s, h: h, api: api, update: 2000}
	kinds := p.call("nova", "")
	title := p.press(button(t, kinds, "Funcionalidade").Token)
	if title.Ask == "" || !strings.Contains(title.Text, "pergunta 1 de 4") || len(title.Rows) != 0 {
		t.Fatalf("title: %+v", title)
	}
	again := p.answerDraft(title, "linha um\nlinha dois")
	if !strings.Contains(again.Text, "uma linha só") {
		t.Fatalf("two lines: %s", again.Text)
	}
	problem := p.answerDraft(again, "Exportar <relatório>")
	acceptance := p.answerDraft(problem, "/mover 12 pronto não é um comando aqui")
	long := p.answerDraft(acceptance, strings.Repeat("a", telegramAnswerRunes+1))
	if !strings.Contains(long.Text, "Use até") {
		t.Fatalf("long answer: %s", long.Text)
	}
	optional := p.answerDraft(long, "Gera o arquivo")
	if !strings.Contains(optional.Text, "(opcional)") || optional.Ask == "" {
		t.Fatalf("optional: %+v", optional)
	}
	sw := p.press(button(t, optional, "Pular").Token)
	// Nothing is assumed: no review until every switch has an answer.
	if strings.Contains(fmt.Sprint(sw.Rows), "Revisar") || strings.Count(sw.Text, "▫️ sem resposta") != 5 {
		t.Fatalf("switches: %s %+v", sw.Text, sw.Rows)
	}
	first := button(t, sw, "Login")
	sw = p.press(first.Token)
	if sw.Toast != "Login: Sim" || button(t, sw, "Login").Label != "✅ Login: Sim" {
		t.Fatalf("first press: %+v", sw)
	}
	if r := p.press(first.Token); !strings.Contains(r.Text, "vencida ou já usada") {
		t.Fatalf("old switch: %s", r.Text)
	}
	sw = p.press(button(t, sw, "Login").Token)
	if button(t, sw, "Login").Label != "❌ Login: Não" {
		t.Fatalf("second press: %+v", sw.Rows)
	}
	sw = p.press(button(t, sw, "Login").Token)
	// The rest is no only when the owner says so, and that keeps the yes.
	sw = p.press(button(t, sw, "Nenhuma outra").Token)
	if button(t, sw, "Login").Label != "✅ Login: Sim" || button(t, sw, "Segredos").Label != "❌ Segredos: Não" {
		t.Fatalf("none of the others: %+v", sw.Rows)
	}
	if strings.Contains(fmt.Sprint(sw.Rows), "Revisar") {
		t.Fatal("review without a priority")
	}
	sw = p.press(button(t, sw, "Alta").Token)
	confirm := p.press(button(t, sw, "Revisar").Token)
	for _, want := range []string{testRepo, "Funcionalidade", "Exportar &lt;relatório&gt;", "Alta", "Login: Sim",
		"Pagamento: Não", "Sensível: Sim", "/mover 12 pronto não é um comando aqui", "Gera o arquivo"} {
		if !strings.Contains(confirm.Text, want) {
			t.Errorf("confirmation without %q: %s", want, confirm.Text)
		}
	}
	if confirmation(confirm) == "" || fake.created != nil || len(api.drafts) != 0 {
		t.Fatalf("confirmation: %+v drafts %d", confirm, len(api.drafts))
	}
	done := p.press(confirmation(confirm))
	if !strings.Contains(done.Text, "criado") || fake.created == nil || fake.created.Title != "Exportar <relatório>" {
		t.Fatalf("created: %+v %+v", done, fake.created)
	}
	want := "## Problem & Goal\n\n/mover 12 pronto não é um comando aqui\n\n## Initial Acceptance Criteria\n\nGera o arquivo"
	labels := fmt.Sprint(fake.created.Labels)
	if fake.created.Body != want || !strings.Contains(labels, "sensitive") || !strings.Contains(labels, "priority:high") ||
		!strings.Contains(labels, "type:feature") {
		t.Fatalf("issue: %q %s", fake.created.Body, labels)
	}
	// The draft is remembered by the press that started it.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.data.Telegram.Create != 1 || len(s.state.data.Telegram.Created) != 1 {
		t.Fatalf("dedupe: %+v", s.state.data.Telegram)
	}
}

func TestTelegramDraftLimitsCancelAndExpiry(t *testing.T) {
	p := newPanel(t)
	start := func() telegramReply { return p.press(button(t, p.view("new"), "Erro").Token) }

	// Cancel drops the draft.
	title := start()
	question := p.answerDraft(p.answerDraft(title, "Falha"), "descrição")
	question = p.answerDraft(question, "passos")
	sw := p.switches(p.answerDraft(question, "aceite"))
	review := button(t, sw, "Revisar")
	cancelled := p.press(button(t, sw, "Cancelar").Token)
	if !strings.Contains(cancelled.Text, "Cancelado. Nada mudou.") || len(p.api.drafts) != 0 {
		t.Fatalf("cancel: %s", cancelled.Text)
	}
	if r := p.press(review.Token); !strings.Contains(r.Text, "vencida ou já usada") {
		t.Fatalf("review after cancel: %s", r.Text)
	}

	// An expired draft takes no more answers.
	title = start()
	for _, d := range p.api.drafts {
		d.expires = utcNow().Add(-time.Second)
	}
	if r := p.call("answer", title.Ask+" Falha"); !strings.Contains(r.Text, "venceu") || r.Ask != "" || len(p.api.drafts) != 0 {
		t.Fatalf("expired: %+v", r)
	}

	// The drafts and the choices stay bounded, however often a screen is shown.
	for range 20 {
		start()
	}
	if len(p.api.drafts) != telegramDrafts || len(p.api.choices) > 32 {
		t.Fatalf("drafts %d choices %d", len(p.api.drafts), len(p.api.choices))
	}

	// The answers together fit in the confirmation.
	title = start()
	r := p.answerDraft(title, "Falha")
	r = p.answerDraft(r, strings.Repeat("<", 600))
	if r = p.answerDraft(r, strings.Repeat("b", 500)); !strings.Contains(r.Text, "longas demais") {
		t.Fatalf("total: %s", r.Text)
	}
}

func TestTelegramCountAndDuration(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 999: "999", 1000: "1 mil", 191400: "191,4 mil", 999_949: "999,9 mil", 999_950: "1 mi", 14_200_000: "14,2 mi"} {
		if got := telegramCount(n); got != want {
			t.Errorf("telegramCount(%d) = %q, want %q", n, got, want)
		}
	}
	for d, want := range map[time.Duration]string{30 * time.Second: "30 s", 7 * time.Minute: "7 min", 125 * time.Minute: "2 h 5 min"} {
		if got := telegramDuration(d); got != want {
			t.Errorf("telegramDuration(%s) = %q, want %q", d, got, want)
		}
	}
}
