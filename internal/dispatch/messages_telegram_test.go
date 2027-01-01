package dispatch

import (
	"net/http"
	"strings"
	"testing"
)

// orientFixture is an agent fixture with the Telegram commands.
func orientFixture(t *testing.T) (*agentFixture, http.Handler) {
	t.Helper()
	f := newAgentFixture(t)
	withInbox(t, f)
	base := f.s.g.client.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	client := *f.s.g.client
	client.Transport = &factoryYAMLToggle{base: base, raw: "kind: cli\ndelivery: none\nsensitive_paths: [auth]\n"}
	f.s.g.client = &client
	f.s.cfg.NotifyURL, f.s.cfg.NotifyKey = "http://notify-gateway.test/notify/send", strings.Repeat("n", 32)
	h, err := f.s.TelegramHandler(testTelegramOwner, testTelegramKey)
	if err != nil {
		t.Fatal(err)
	}
	return f, h
}

func TestMessageFromTelegram(t *testing.T) {
	f, h := orientFixture(t)
	command := func(update int64, name, args string) telegramReply {
		t.Helper()
		code, answer := callTelegram(t, h, testTelegramOwner, update, name, args)
		if code != 200 {
			t.Fatalf("%s %q: %d", name, args, code)
		}
		return answer
	}
	if help := command(1, "ajuda", "").Text; !strings.Contains(help, "/orientar") {
		t.Fatalf("help: %s", help)
	}
	if answer := command(2, "orientar", ""); !strings.Contains(answer.Text, "Nenhum agente") {
		t.Fatalf("idle: %+v", answer)
	}
	f.agents.script(cliClaude, running("a.txt"))
	ready(f.fixture, "bug", testOwner)
	run := f.working(t, "engineer", 1)

	// Without arguments: the running tasks, and a button leads to a message to copy.
	list := command(3, "orientar", "")
	if len(tokens(list)) != 1 || !strings.Contains(tokens(list)[0].Label, "#12") {
		t.Fatalf("running tasks: %+v", list)
	}
	if picked := command(4, "token", tokens(list)[0].Token); !strings.Contains(picked.Text, "<pre>/orientar 12 </pre>") {
		t.Fatalf("picked: %+v", picked)
	}

	asked := command(5, "orientar", "12 Keep <both> totals.\nDo not round.")
	if confirmation(asked) == "" || !strings.Contains(asked.Text, "o Engenheiro") || !strings.Contains(asked.Text, "Claude Code") ||
		!strings.Contains(asked.Text, "&lt;both&gt;") {
		t.Fatalf("confirmation: %+v", asked)
	}
	if len(f.record12().Messages) != 0 {
		t.Fatal("sent before the confirmation")
	}
	if done := command(6, "token", confirmation(asked)); !strings.Contains(done.Text, "Enviada") {
		t.Fatalf("confirmed: %+v", done)
	}
	got := f.message(t, "tg-5")
	if got.From != "owner" || got.To != "engineer" || got.Mode != "guide" || got.RunID != run || got.Text != "Keep <both> totals.\nDo not round." {
		t.Fatalf("message: %+v", got)
	}

	// The daily limit.
	again := command(7, "orientar", "12 One more.")
	f.s.state.data.Telegram.Guide = telegramGuideLimit
	if over := command(8, "token", confirmation(again)); !strings.Contains(over.Text, "Limite") || len(f.record12().Messages) != 1 {
		t.Fatalf("limit: %+v", over)
	}
	f.s.state.data.Telegram.Guide = 0

	// A sensitive or blocked item only on the dashboard, also when it changed after the question.
	for _, control := range []string{"sensitive", "blocked"} {
		pending := command(9, "orientar", "12 Change it.")
		f.f.addLabel(12, control, testOwner)
		for _, answer := range []telegramReply{
			command(10, "token", confirmation(pending)),
			command(11, "orientar", "12 Change it."),
		} {
			if !strings.Contains(answer.Text, "pelo painel") || !strings.Contains(answer.Text, "https://factory.example.com") || confirmation(answer) != "" {
				t.Fatalf("%s: %+v", control, answer)
			}
		}
		f.f.removeLabel(12, control, testOwner)
		if len(f.record12().Messages) != 1 {
			t.Fatalf("%s: messages %+v", control, f.record12().Messages)
		}
	}
	if code, _ := callTelegram(t, h, testTelegramOwner+1, 12, "orientar", "12 x"); code != 403 {
		t.Fatalf("another user: %d", code)
	}
}

func TestMessageFromTelegramGoesToWhoRunsNext(t *testing.T) {
	f, h := orientFixture(t)
	f.agents.script(cliHermes, running())
	lead := f.working(t, "lead", 1)
	if _, asked := callTelegram(t, h, testTelegramOwner, 1, "orientar", "12 Mind the export."); !strings.Contains(asked.Text, "o Lead") {
		t.Fatalf("while the Lead works: %+v", asked)
	}
	f.end(lead)
	f.until(t, func() bool { return f.record12().LeadDone && f.record12().Active == nil })
	if _, asked := callTelegram(t, h, testTelegramOwner, 2, "orientar", "12 Mind the export."); !strings.Contains(asked.Text, "o Engenheiro") {
		t.Fatalf("with the specification waiting: %+v", asked)
	}
}

func TestMessageFromTelegramNeedsTheRuntime(t *testing.T) {
	_, _, h, _, _ := newTelegramTestService(t)
	_, help := callTelegram(t, h, testTelegramOwner, 1, "ajuda", "")
	_, answer := callTelegram(t, h, testTelegramOwner, 2, "orientar", "12 x")
	if strings.Contains(help.Text, "/orientar") || !strings.Contains(answer.Text, "precisa do runtime") || confirmation(answer) != "" {
		t.Fatalf("help %q answer %+v", help.Text, answer)
	}
}
