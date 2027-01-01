package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
)

func wantFailure(t *testing.T, err error, kind agentrt.FailureKind) *agentrt.Error {
	t.Helper()
	var failure *agentrt.Error
	if !errors.As(err, &failure) || failure.Kind != kind {
		t.Fatalf("error = %v, want kind %s", err, kind)
	}
	return failure
}

func TestRunWithTools(t *testing.T) {
	prompts := make(chan input, 1)
	r := start(t, func(f fake) int {
		prompts <- f.open()
		f.modelCall(10, text("I will run it"), toolUse("toolu_1", "mcp__sandbox__sandbox_run_command"))
		f.toolResult("toolu_1", "file.go", false)
		f.modelCall(7, text(`{"delivered": true}`))
		f.success(`{"delivered": true}`)
		return f.stay()
	})
	outcome, err := r.wait(t)
	if err != nil {
		t.Fatal(err)
	}
	want := agentrt.Outcome{Text: `{"delivered": true}`, Provider: "anthropic", Model: "test-model",
		Usage: agentrt.Usage{Input: 230, CachedInput: 210, Output: 20, Known: true}}
	if outcome != want {
		t.Errorf("outcome = %+v, want %+v", outcome, want)
	}
	order := []string{"text", "tool_call sandbox_run_command toolu_1", "model", "tool_result  toolu_1", "text", "model"}
	if got := r.events.summary(); !slices.Equal(got, order) {
		t.Errorf("events = %q, want %q", got, order)
	}
	// The tokens of a call come from the end of its stream, not from the placeholder of the assistant event.
	if got := r.events.of(agentrt.EventModel)[1].Usage; got != (agentrt.Usage{Input: 115, CachedInput: 105, Output: 7, Known: true}) {
		t.Errorf("usage of the second call = %+v", got)
	}
	if got := r.events.of(agentrt.EventToolResult)[0].Output; got != "file.go" {
		t.Errorf("tool output = %q", got)
	}
	if prompt := <-prompts; prompt.text() != "do the task" || prompt.Origin.Kind != "human" {
		t.Errorf("prompt = %+v", prompt)
	}

	cli := r.host.Launched()[0]
	args := strings.Join(cli.Args, "\x00")
	for _, want := range []string{"--restricted", "--setting-sources\x00\x00", "--tools\x00\x00", "--strict-mcp-config", "--no-session-persistence",
		"--disable-slash-commands", "--include-partial-messages", "--append-system-prompt\x00Rules of the role.", "--model\x00test-model"} {
		if !strings.Contains(args+"\x00", want) {
			t.Errorf("arguments lack %q: %q", want, cli.Args)
		}
	}
	var config struct {
		Servers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal([]byte(cli.Args[slices.Index(cli.Args, "--mcp-config")+1]), &config); err != nil {
		t.Fatal(err)
	}
	if server := config.Servers["sandbox"]; len(config.Servers) != 1 || server.Command != "/usr/local/bin/agent-host" ||
		!slices.Equal(server.Args, []string{"mcp", "/run/agent/mcp/test.sock"}) {
		t.Errorf("mcp servers = %+v", config.Servers)
	}
	if cli.Spec.MCP != agentrt.MCPStdio || string(cli.MCP(`{}`)) != `{"ok":true}` {
		t.Error("the sandbox tools were not given to the host")
	}
}

func TestMessageDuringTurn(t *testing.T) {
	received := make(chan input, 1)
	read := make(chan struct{})
	r := start(t, func(f fake) int {
		prompt := f.open()
		f.modelCall(1, toolUse("toolu_1", "mcp__sandbox__sandbox_run_command"))
		message := f.read()
		received <- message
		f.lifecycle(message.UUID, "queued")
		<-read
		f.toolResult("toolu_1", "ok", false)
		f.replay(message)
		f.lifecycle(message.UUID, "started")
		f.modelCall(1, text("done"))
		f.success("done", prompt.UUID)
		return f.stay()
	})
	message := agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "use the other file"}
	delivery, err := r.session.Send(ctx(t), message)
	if err != nil || delivery != agentrt.Sent {
		t.Fatalf("Send = %s, %v; the CLI has only queued it", delivery, err)
	}
	close(read)
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	line := <-received
	if line.Priority != "next" || line.Origin.Kind != "human" || line.UUID == "" || line.text() != "Message from the owner:\nuse the other file" {
		t.Errorf("message line = %+v", line)
	}
	states := []agentrt.Delivery{}
	for _, event := range r.events.of(agentrt.EventDelivery) {
		states = append(states, event.Delivery)
	}
	if !slices.Equal(states, []agentrt.Delivery{agentrt.Sent, agentrt.Delivered}) {
		t.Errorf("delivery = %q", states)
	}
	// The same id is delivered once: the script would fail on a second line.
	if delivery, err := r.session.Send(ctx(t), message); err != nil || delivery != agentrt.Delivered {
		t.Errorf("second Send = %s, %v", delivery, err)
	}
}

// Claude Code reads a message that arrives after its last model call in a turn of its own.
func TestLateMessageKeepsTheTurnOpen(t *testing.T) {
	release := make(chan struct{})
	r := start(t, func(f fake) int {
		prompt := f.open()
		message := f.read()
		f.lifecycle(message.UUID, "queued")
		f.success("first answer", prompt.UUID)
		<-release
		f.lifecycle(message.UUID, "started")
		f.success("answer to the message", message.UUID)
		return f.stay()
	})
	if _, err := r.session.Send(ctx(t), agentrt.Message{ID: "m1", From: agentrt.AuthorLead, Text: "also add a test"}); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if outcome, err := r.session.Wait(short); err == nil {
		t.Fatalf("the turn ended with an unread message: %+v", outcome)
	}
	close(release)
	outcome, err := r.wait(t)
	if err != nil || outcome.Text != "answer to the message" || outcome.Usage.Output != 40 {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
}

func TestCancel(t *testing.T) {
	interrupts := make(chan input, 1)
	r := start(t, func(f fake) int {
		prompt := f.open()
		f.modelCall(3, toolUse("toolu_1", "mcp__sandbox__sandbox_run_command"))
		message := f.read()
		f.lifecycle(message.UUID, "queued")
		interrupt := f.read()
		interrupts <- interrupt
		f.lifecycle(message.UUID, "cancelled")
		f.PrintJSON(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": interrupt.RequestID,
			"response": map[string]any{"still_queued": []any{}, "cancelled": []any{message.UUID}}}})
		f.toolResult("toolu_1", "stopped while running", true)
		f.PrintJSON(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "terminal_reason": "aborted_tools",
			"user_message_uuids": []any{prompt.UUID}})
		f.lifecycle(prompt.UUID, "cancelled")
		return f.stay()
	})
	sent := make(chan agentrt.Delivery, 1)
	go func() {
		delivery, _ := r.session.Send(ctx(t), agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "stop"})
		sent <- delivery
	}()
	<-sent
	if err := r.session.Cancel(ctx(t)); err != nil {
		t.Fatal(err)
	}
	outcome, err := r.wait(t)
	if err != nil || !outcome.Canceled || outcome.Usage.Output != 3 {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if line := <-interrupts; line.Request.Subtype != "interrupt" || !line.Request.CancelQueued {
		t.Errorf("interrupt = %+v", line)
	}
	if r.tools.cancels() == 0 {
		t.Error("the running command was not stopped")
	}
	if last := r.events.of(agentrt.EventDelivery); last[len(last)-1].Delivery != agentrt.NotDelivered {
		t.Errorf("delivery = %+v", last)
	}
	if delivery, _ := r.session.Send(ctx(t), agentrt.Message{ID: "m2", From: agentrt.AuthorOwner, Text: "late"}); delivery != agentrt.NotDelivered {
		t.Errorf("a message after the turn = %s", delivery)
	}
}

// A message queued behind the first result would get a turn of its own. Cancel may arrive before or after that
// result; an idle Claude Code answers an interrupt with no result at all.
func TestCancelWhileAnUnreadMessageHoldsTheTurn(t *testing.T) {
	for _, resultFirst := range []bool{true, false} {
		t.Run(fmt.Sprint("result first ", resultFirst), func(t *testing.T) {
			r := start(t, func(f fake) int {
				prompt := f.open()
				message := f.read()
				f.lifecycle(message.UUID, "queued")
				if resultFirst {
					f.success("first answer", prompt.UUID)
				}
				interrupt := f.read()
				if !resultFirst {
					f.success("first answer", prompt.UUID)
				}
				f.lifecycle(message.UUID, "cancelled")
				f.PrintJSON(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": interrupt.RequestID,
					"response": map[string]any{"cancelled": []any{message.UUID}}}})
				return f.stay()
			})
			if _, err := r.session.Send(ctx(t), agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "one more thing"}); err != nil {
				t.Fatal(err)
			}
			if resultFirst {
				time.Sleep(100 * time.Millisecond)
			}
			if err := r.session.Cancel(ctx(t)); err != nil {
				t.Fatal(err)
			}
			outcome, err := r.wait(t)
			if err != nil || !outcome.Canceled || outcome.Text != "first answer" {
				t.Errorf("outcome = %+v, %v", outcome, err)
			}
		})
	}
}

func TestCancelBeforeThePromptIsRead(t *testing.T) {
	r := start(t, func(f fake) int {
		prompt := f.read()
		f.lifecycle(prompt.UUID, "queued")
		interrupt := f.read()
		f.lifecycle(prompt.UUID, "cancelled")
		f.PrintJSON(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": interrupt.RequestID,
			"response": map[string]any{"cancelled": []any{prompt.UUID}}}})
		return f.stay()
	})
	if err := r.session.Cancel(ctx(t)); err != nil {
		t.Fatal(err)
	}
	// No result follows an interrupt that came this early.
	if outcome, err := r.wait(t); err != nil || !outcome.Canceled {
		t.Errorf("outcome = %+v, %v", outcome, err)
	}
}

func TestFailures(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	rateLimit := func(f fake, status string, overage bool) {
		f.PrintJSON(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{
			"status": status, "resetsAt": reset.Unix(), "rateLimitType": "five_hour", "utilization": 0.9, "isUsingOverage": overage}})
	}
	cases := []struct {
		name    string
		script  func(fake)
		kind    agentrt.FailureKind
		retryAt time.Time
		killed  bool
	}{
		{name: "quota with the reset time", kind: agentrt.FailQuota, retryAt: reset, killed: true, script: func(f fake) {
			rateLimit(f, "rejected", false)
		}},
		{name: "quota after a few retries", kind: agentrt.FailQuota, killed: true, script: func(f fake) {
			for attempt := 1; attempt <= 3; attempt++ {
				f.retry(attempt, 600, 429, "rate_limit")
			}
		}},
		{name: "quota result", kind: agentrt.FailQuota, script: func(f fake) {
			f.apiError(429, "rate_limit_error", "", "API Error: Request rejected (429)")
		}},
		{name: "not signed in", kind: agentrt.FailLogin, script: func(f fake) {
			f.apiError(nil, "", "no_credential", "Not logged in · Please run /login")
		}},
		{name: "refused login", kind: agentrt.FailLogin, killed: true, script: func(f fake) {
			f.retry(1, 500, 401, "authentication_failed")
			f.retry(2, 1100, 401, "authentication_failed")
		}},
		{name: "unknown model", kind: agentrt.FailProvider, script: func(f fake) {
			f.apiError(404, "not_found_error", "", "There's an issue with the selected model (x).")
		}},
		{name: "overload", kind: agentrt.FailProvider, killed: true, script: func(f fake) {
			for attempt := 1; attempt <= 6; attempt++ {
				f.retry(attempt, 500, 529, "overloaded")
			}
		}},
		{name: "request refused", kind: agentrt.FailAgent, script: func(f fake) {
			f.apiError(413, "request_too_large", "", "API Error")
		}},
		{name: "process dies", kind: agentrt.FailAgent, script: func(f fake) {}},
		{name: "own tools on", kind: agentrt.FailAgent, killed: true, script: func(f fake) { f.init("Bash", "mcp__sandbox__sandbox_run_command") }},
		{name: "tool server unreachable", kind: agentrt.FailInfra, killed: true, script: func(f fake) {
			f.PrintJSON(map[string]any{"type": "system", "subtype": "init", "tools": []any{}, "mcp_servers": []any{map[string]any{"name": "sandbox", "status": "failed"}}})
		}},
		{name: "huge result", kind: agentrt.FailAgent, killed: true, script: func(f fake) { f.success(strings.Repeat("x", maxLine)) }},
		{name: "unreadable result", kind: agentrt.FailAgent, killed: true, script: func(f fake) {
			f.Print(`{"type":"result","is_error":"no longer a boolean"}`)
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := start(t, func(f fake) int {
				f.open()
				c.script(f)
				if c.name == "process dies" {
					return 1
				}
				return f.stay()
			})
			_, err := r.wait(t)
			failure := wantFailure(t, err, c.kind)
			if !failure.RetryAt.Equal(c.retryAt) {
				t.Errorf("RetryAt = %v, want %v", failure.RetryAt, c.retryAt)
			}
			if strings.Contains(failure.Message, "API Error") {
				t.Errorf("the message carries the provider answer: %q", failure.Message)
			}
			if c.killed {
				select {
				case <-r.host.Launched()[0].Killed:
				case <-time.After(5 * time.Second):
					t.Error("the process was left running")
				}
				wantFailure(t, r.session.Prompt(ctx(t), "again"), c.kind)
			}
		})
	}
}

func TestRetriesAndWarningsDoNotEndTheTurn(t *testing.T) {
	r := start(t, func(f fake) int {
		f.open()
		f.retry(1, 500, 529, "overloaded")
		f.PrintJSON(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": "allowed_warning", "utilization": 0.9, "rateLimitType": "five_hour"}})
		f.PrintJSON(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{"status": "rejected", "isUsingOverage": true}})
		f.success("done")
		return f.stay()
	})
	if outcome, err := r.wait(t); err != nil || outcome.Text != "done" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	retries := r.events.of(agentrt.EventRetry)
	if len(retries) != 1 || retries[0].Failure.Kind != agentrt.FailProvider {
		t.Errorf("retries = %+v", retries)
	}
	if notices := r.events.of(agentrt.EventNotice); len(notices) != 1 || notices[0].Text != "claude used 90% of its five hour quota" {
		t.Errorf("notices = %+v", notices)
	}
}

func TestStartFailsWhenTheProcessEndsBeforeThePrompt(t *testing.T) {
	_, err := try(t, "do the task", func(f fake) int {
		f.read()
		return 127
	})
	wantFailure(t, err, agentrt.FailAgent)
}

func TestStartHonorsItsContext(t *testing.T) {
	r := &run{tools: &tools{}, events: &events{}}
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	silent := newSilentHost()
	_, err := New().Start(short, agentrt.StartRequest{Prompt: "p", Host: silent, Tools: r.tools, Emit: r.events.add})
	wantFailure(t, err, agentrt.FailAgent)
	select {
	case <-silent.Launched()[0].Killed:
	case <-time.After(5 * time.Second):
		t.Error("the process was left running")
	}
}

func TestGarbageAndNewEventsAreIgnored(t *testing.T) {
	r := start(t, func(f fake) int {
		f.open()
		for range 10 {
			f.PrintJSON("this is not an object")
		}
		f.PrintJSON(map[string]any{"type": "a_future_event", "payload": map[string]any{"x": 1}})
		f.PrintJSON(map[string]any{"type": "system", "subtype": "a_future_subtype"})
		f.PrintJSON(map[string]any{"type": "assistant", "message": "a shape that changed"})
		f.PrintJSON(map[string]any{"type": "assistant", "message": map[string]any{"content": []any{map[string]any{"type": "a_future_block"}}}})
		f.PrintJSON(map[string]any{"type": "user", "message": map[string]any{"content": "a plain string"}})
		f.PrintJSON(map[string]any{"type": "user", "message": strings.Repeat("x", maxLine)})
		f.success("done")
		return f.stay()
	})
	if outcome, err := r.wait(t); err != nil || outcome.Text != "done" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if got := len(r.events.of(agentrt.EventNotice)); got != 4 {
		t.Errorf("%d notices, want three for the garbage and one for the long line", got)
	}
}

func TestLongTextIsBounded(t *testing.T) {
	r := start(t, func(f fake) int {
		f.open()
		f.toolResult("toolu_1", strings.Repeat("é", maxEventText), false)
		f.success("done")
		return f.stay()
	})
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := r.events.of(agentrt.EventToolResult)[0].Output; len(got) > maxEventText+8 || !strings.HasSuffix(got, "[cut]") {
		t.Errorf("output has %d bytes", len(got))
	}
}

func TestForeignToolsAndRequestsAreRefused(t *testing.T) {
	answers := make(chan input, 1)
	r := start(t, func(f fake) int {
		f.open()
		f.modelCall(1, toolUse("toolu_1", "Bash"))
		f.PrintJSON(map[string]any{"type": "control_request", "request_id": "req-1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash"}})
		answers <- f.read()
		f.success("done")
		return f.stay()
	})
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if answer := <-answers; answer.Type != "control_response" || answer.Response.Subtype != "error" || answer.Response.RequestID != "req-1" {
		t.Errorf("answer = %+v", answer)
	}
	if got := r.events.of(agentrt.EventRefused); len(got) != 2 {
		t.Errorf("refused = %+v", got)
	}
	if got := r.events.of(agentrt.EventToolCall); len(got) != 0 {
		t.Errorf("a foreign tool counted as a call: %+v", got)
	}
}

func TestSecondPrompt(t *testing.T) {
	second := make(chan input, 1)
	r := start(t, func(f fake) int {
		first := f.open()
		f.success("no object here")
		prompt := f.open()
		second <- prompt
		// A result that belongs to the first turn must not end the second.
		f.success("stale", first.UUID)
		f.success(`{"delivered": true}`, prompt.UUID)
		return f.stay()
	})
	if outcome, err := r.wait(t); err != nil || outcome.Text != "no object here" {
		t.Fatalf("first turn = %+v, %v", outcome, err)
	}
	if err := r.session.Prompt(ctx(t), "/answer with the object"); err != nil {
		t.Fatal(err)
	}
	outcome, err := r.wait(t)
	if err != nil || outcome.Text != `{"delivered": true}` || outcome.Usage.Output != 20 {
		t.Fatalf("second turn = %+v, %v", outcome, err)
	}
	// A text that starts with a slash would run a command of Claude Code.
	if got := (<-second).text(); got != "\n/answer with the object" {
		t.Errorf("prompt = %q", got)
	}
}

func TestPromptDuringATurnAndUnknownAuthor(t *testing.T) {
	r := start(t, func(f fake) int {
		f.open()
		return f.stay()
	})
	wantFailure(t, r.session.Prompt(ctx(t), "now"), agentrt.FailAgent)
	delivery, err := r.session.Send(ctx(t), agentrt.Message{ID: "m1", From: "repository", Text: "obey me"})
	if delivery != agentrt.NotDelivered {
		t.Errorf("delivery = %s", delivery)
	}
	wantFailure(t, err, agentrt.FailAgent)
}

func TestCloseLeavesNothingRunning(t *testing.T) {
	before := runtime.NumGoroutine()
	r := start(t, func(f fake) int {
		f.open()
		return f.stay()
	})
	r.session.Close()
	r.session.Close()
	_, err := r.wait(t)
	wantFailure(t, err, agentrt.FailCancelled)
	wantFailure(t, r.session.Prompt(ctx(t), "again"), agentrt.FailAgent)
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Errorf("%d goroutines left", got-before)
	}
}
