package dispatch

import (
	"context"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/daviholandas/riseon.aitown/internal/board"
)

// wellFormed fails on a tag that is open or crossed: Telegram refuses the whole message for one.
func wellFormed(t *testing.T, s string) {
	t.Helper()
	s = strings.NewReplacer("<br>", "<br/>", " striped compact>", ">", " compact>", ">", " expandable>", ">").Replace(s)
	dec := xml.NewDecoder(strings.NewReader("<r>" + s + "</r>"))
	for {
		if _, err := dec.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatalf("not well formed: %v\n%s", err, s)
		}
	}
}

type noticeCase struct {
	name  string
	kind  string
	emit  func(f *fixture)
	facts []string
	// external is the label and address of the button that leaves the panel.
	external, url string
	item          bool
	stage         bool
}

const testPRURL = "https://github.com/octo-org/example/pull/42"

func transition(prev, next board.Item) func(*fixture) {
	return func(f *fixture) {
		merged := next.Stage == "staging"
		f.s.emitItemTransitionLocked(next, snapshotNotifiedItem(prev, false), true, snapshotNotifiedItem(next, merged), &record{}, utcNow())
	}
}

func noticeCases(title, reason string) []noticeCase {
	base := board.Item{Repo: testRepo, Number: 12, Title: title, Stage: "in-progress"}
	with := func(change func(*board.Item)) board.Item {
		it := base
		change(&it)
		return it
	}
	pr := &board.PR{Number: 42, URL: testPRURL}
	c := card{repo: testRepo, issue: issue{Number: 12, Title: title}, item: board.Item{Stage: "in-progress"}}
	return []noticeCase{
		{name: "history", kind: "needs_owner", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.OwnerAction = ptr("accept_history") })),
			facts: []string{"📝 Histórico de labels aguarda sua confirmação", "Aceitar histórico"}},
		{name: "production", kind: "needs_owner", item: true, stage: true,
			emit: transition(base, with(func(i *board.Item) {
				i.OwnerAction, i.ProductionPRURL = ptr("approve_production"), ptr(testPRURL)
			})),
			facts: []string{"🔀 PR de produção pronto para sua aprovação"}, external: "Abrir PR de produção", url: testPRURL},
		{name: "spec", kind: "needs_owner", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.Stage, i.OwnerAction = "refining", ptr("approve_spec") })),
			facts: []string{"📝 Especificação pronta para aprovar", "▰▰▱▱▱▱▱▱ Refinamento", "aprove para Pronto"}},
		{name: "sensitive", kind: "needs_owner", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.Sensitive, i.OwnerAction = true, ptr("approve_spec") })),
			facts: []string{"📝 Item sensível aguardando aprovação"}},
		{name: "pull request", kind: "needs_owner", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.Stage, i.PR = "pull-request", pr })),
			facts: []string{"🔀 PR #42 pronto para o seu merge", "faça o merge"}, external: "Abrir PR #42", url: testPRURL},
		{name: "cancelled", kind: "done", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.Closed = &board.ItemClosure{Outcome: closeOutcomeCancelled} })),
			facts: []string{"✅ Tarefa cancelada", "Encerrada pelo dono."}},
		{name: "done", kind: "done", item: true, stage: true,
			emit:  transition(base, with(func(i *board.Item) { i.Stage = "done" })),
			facts: []string{"✅ Tarefa concluída", "▰▰▰▰▰▰▰▰ Concluído"}},
		{name: "merged", kind: "done", item: true, stage: true,
			emit: func(f *fixture) {
				p := f.s.projects[testRepo]
				p.DeployActor = ""
				f.s.projects[testRepo] = p
				transition(with(func(i *board.Item) { i.PR = pr }), with(func(i *board.Item) { i.Stage, i.PR = "staging", pr }))(f)
			},
			facts: []string{"✅ PR #42 mesclado", "não tem homologação configurada"}, external: "Abrir PR #42", url: testPRURL},
		{name: "blocked with reason", kind: "problem", item: true, stage: true,
			emit: transition(base, with(func(i *board.Item) {
				i.Blocked, i.BlockedReason = true, ptr(reasonEngineerBlocked)
				i.Run = &board.Run{ID: "r1", Role: "engineer", State: "succeeded", BlockedReason: reason}
			})),
			facts: []string{"🚨 O Engineer relatou um impedimento", "Tipo: ", "Quem age: ", "Motivo", "Abra o painel para responder"}},
		{name: "failed run", kind: "problem", item: true, stage: true,
			emit: transition(base, with(func(i *board.Item) {
				i.Run = &board.Run{ID: "r2", Role: "engineer", State: "failed", FailureKind: "timeout"}
			})),
			facts: []string{"🚨 A execução atingiu o tempo limite", "Tipo: ", "Quem age: "}},
		{name: "move", kind: "moved", item: true, stage: true,
			emit:  transition(with(func(i *board.Item) { i.Stage = "ready" }), base),
			facts: []string{"➡️ Pronto → Em desenvolvimento", "▰▰▰▰▱▱▱▱ Em desenvolvimento"}},
		{name: "group", kind: "problem",
			emit: func(f *fixture) {
				f.s.emitCauseGroupSummaryLocked(causeGroupState{Type: ProblemInfrastructure, Items: []string{testRepo + "#1", testRepo + "#2"}}, utcNow())
			},
			facts: []string{"🚨 2 tarefas pararam pela mesma causa", "Tipo: Infraestrutura", "Quem age: Operador / Dono", "• " + testRepo + "#2"}},
		{name: "login", kind: "needs_owner", item: true, stage: true,
			emit: func(f *fixture) {
				f.s.recordLoginExpiredLocked(c, &record{}, &board.Run{ID: "r3", Role: "engineer", State: "failed", Provider: "openai-codex", FailureKind: "login"}, "login", true)
			},
			facts: []string{"🔑 Login de Codex expirou", "e tente novamente"}},
		{name: "fallback login", kind: "needs_owner", item: true, stage: true,
			emit: func(f *fixture) {
				f.s.recordFallbackLoginExpiredLocked(c, &execution{Role: "engineer", Models: []ModelEntry{{Provider: "zai"}}},
					board.Run{ID: "r4", Role: "engineer", State: "succeeded", Provider: "minimax"},
					[]TraceStep{{Kind: "provider_switch", FromProvider: "zai", ReasonClass: "login"}})
			},
			facts: []string{"🔑 Login de Z.AI expirou", "continuou com outro provedor", "Não é necessário tentar novamente"}},
		{name: "daily limit", kind: "problem",
			emit: func(f *fixture) {
				f.s.cfg.DailyTokens, f.s.cfg.RunTokenReserve = 10, 5
				f.s.state.data.Days[utcNow().Format(time.DateOnly)] = budget{Tokens: 10}
				f.s.recordDailyLimitLocked()
			},
			facts: []string{"⏳ Limite diário de tokens atingido", "00:00 UTC"}},
		{name: "agent change", kind: "problem", item: true, stage: true,
			emit: func(f *fixture) {
				f.s.notifyAgentChangeLocked(c, board.Run{Role: "engineer", CLI: cliCodex, Model: "m1", TookOverFrom: "Claude Code", TakeoverReason: reason})
			},
			facts: []string{"🔁 Troca de agente do Engineer", "Saiu: Claude Code", "Assumiu: ", "Motivo"}},
		{name: "agent wait", kind: "needs_owner", item: true, stage: true,
			emit: func(f *fixture) {
				f.s.notifyAgentWaitLocked(c, agentWork{Role: "engineer", Waiting: "todos estão sem cota", Reason: reason})
			},
			facts: []string{"⏳ Nenhum agente disponível para o Engineer", "todos estão sem cota.", "Motivo", "continua sozinho"}},
		{name: "question", kind: "needs_owner", item: true, stage: true,
			emit:  func(f *fixture) { f.s.notifyQuestionLocked(c, "Qual formato?") },
			facts: []string{"❓ O Lead precisa de uma decisão", "Qual formato?", "Responda ao Lead"}},
	}
}

// emitNotice returns the single message a case queues.
func emitNotice(t *testing.T, c noticeCase, commands bool) queuedMessage {
	t.Helper()
	f, _, _ := newNotifyFixture(t, nil)
	baselineRepo(f.s, testRepo)
	f.s.mu.Lock()
	f.s.telegramCommands = commands
	c.emit(f)
	f.s.mu.Unlock()
	q := drainedQueue(f.s)
	if len(q) != 1 || q[0].Kind != c.kind {
		t.Fatalf("%s: queue %+v", c.name, q)
	}
	return q[0]
}

func TestNotificationsBothForms(t *testing.T) {
	for _, c := range noticeCases("Exportar relatório", "Preciso do formato.") {
		t.Run(c.name, func(t *testing.T) {
			m := emitNotice(t, c, true)
			t.Log("\n" + m.Text)
			wellFormed(t, m.Text)
			wellFormed(t, m.Rich)
			if !strings.HasPrefix(m.Rich, "<h3>") || !strings.Contains(m.Rich, "<footer>") {
				t.Fatalf("rich form: %s", m.Rich)
			}
			facts := c.facts
			if c.item {
				facts = append(facts, testRepo, "#12 Exportar relatório")
			}
			for _, want := range facts {
				plain, richForm := m.Text, strings.ReplaceAll(m.Rich, "</td><td>", ": ")
				if !strings.Contains(plain, want) || !strings.Contains(richForm, want) {
					t.Errorf("missing %q\nplain: %s\nrich: %s", want, plain, m.Rich)
				}
			}
			if c.stage != strings.Contains(m.Text, "Etapa: ") || strings.Contains(m.Text, "Etapa atual") {
				t.Errorf("stage: %s", m.Text)
			}
			if err := m.Rows.Validate(); err != nil || !m.Rows.ReadOnly() {
				t.Fatalf("rows %+v: %v", m.Rows, err)
			}
			link, view := "https://factory.example.com", ""
			if c.item {
				link += "/#item/octo-org/example/12"
				view = "open-item:" + itemRef(testRepo, 12)
			}
			var got []string
			for _, row := range m.Rows {
				for _, b := range row {
					got = append(got, b.Label+"="+b.URL+b.View+" "+b.Style)
				}
			}
			var want []string
			if c.external != "" {
				want = append(want, c.external+"="+c.url+" primary")
			}
			if view != "" {
				want = append(want, "Ver tarefa="+view+" ")
			}
			want = append(want, "Abrir no painel="+link+" ")
			if strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("buttons %q, want %q", got, want)
			}
			for _, row := range emitNotice(t, c, false).Rows {
				for _, b := range row {
					if b.View != "" {
						t.Errorf("view button with commands off: %+v", b)
					}
				}
			}
		})
	}
}

func TestNotificationsHostileText(t *testing.T) {
	title := "\x1b[31m<b>x</b>\u202e @owner\r\n" + strings.Repeat("á", 200)
	reason := "<b>y</b> @name \x00\x07" + strings.Repeat("ã<&", 1333)
	for _, c := range noticeCases(title, reason) {
		m := emitNotice(t, c, true)
		for _, form := range []string{m.Text, m.Rich} {
			wellFormed(t, form)
			for _, bad := range []string{"<b>x</b>", "<b>y</b>", "@owner", "@name", "\x1b", "\u202e", "\x00", "\x07", "\r"} {
				if strings.Contains(form, bad) {
					t.Errorf("%s: %q survived: %q", c.name, bad, form)
				}
			}
		}
		if utf8.RuneCountInString(m.Text) > 4096 || utf8.RuneCountInString(m.Rich) > 30000 {
			t.Errorf("%s: too long", c.name)
		}
	}
}

func TestNotificationUnsafeAddressHasNoButton(t *testing.T) {
	f, _, _ := newNotifyFixture(t, nil)
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	prev := board.Item{Repo: testRepo, Number: 12, Stage: "review"}
	next := prev
	next.Stage, next.PR = "pull-request", &board.PR{Number: 42, URL: "http://example.com/pull/42"}
	transition(prev, next)(f)
	m := f.s.state.data.Notify.Queue[0]
	if buttonURL(m, "Abrir PR #42") != "" || buttonURL(m, "Abrir no painel") == "" {
		t.Fatalf("rows: %+v", m.Rows)
	}
}

// A message queued by the version that only had text still goes out, and a new one carries both forms.
func TestNotifyDeliversOldAndNewQueueEntries(t *testing.T) {
	dir := t.TempDir()
	old := `{"Items":{},"Days":{},"Notify":{"queue":[{"id":"m1","kind":"done","text":"old","silent":false,"created_at":"` +
		utcNow().Format(time.RFC3339) + `"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "dispatcher.json"), []byte(old), 0600); err != nil {
		t.Fatal(err)
	}
	f, notes, mu := newNotifyFixture(t, nil)
	_ = f.s.Close()
	st, err := openState(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.s.state = st
	f.s.mu.Lock()
	n := f.s.itemNotice(testRepo, 12, "New", "done")
	n.icon, n.headline = "✅", "Tarefa concluída"
	f.s.enqueueNoticeLocked("done", n, false, utcNow())
	f.s.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); f.s.runNotifier(ctx) }()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && len(drainedQueue(f.s)) > 0 {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(*notes) != 2 {
		t.Fatalf("sent: %+v", *notes)
	}
	first, second := (*notes)[0], (*notes)[1]
	if first.Text != "old" || first.Rich != "" || first.Rows != nil {
		t.Fatalf("old entry: %+v", first)
	}
	if !strings.Contains(second.Rich, "<h3>") || len(second.Rows) == 0 || second.Text == "" {
		t.Fatalf("new entry: %+v", second)
	}
}
