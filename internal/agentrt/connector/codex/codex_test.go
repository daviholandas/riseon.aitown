package codex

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

func killed(t *testing.T, r *run) {
	t.Helper()
	select {
	case <-r.host.Launched()[0].Killed:
	case <-time.After(5 * time.Second):
		t.Error("the process was left running")
	}
}

// running waits until the command of the script started.
func running(use *tools) {
	for {
		if called, _ := use.snapshot(); len(called) > 0 {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

func TestRunWithTools(t *testing.T) {
	answers := make(chan request, 1)
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		f.text("turn-1", "I will run it")
		f.item("item/started", "turn-1", map[string]any{"type": "dynamicToolCall", "id": "call_1", "tool": "sandbox_run_command"})
		f.toolCall(0, nil, "sandbox_run_command", `{"command":"ls"}`)
		answers <- f.read()
		f.usage("turn-1", 1)
		f.usage("turn-1", 1) // the same total again is not another call
		f.text("turn-1", `{"delivered": true}`)
		f.usage("turn-1", 2)
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	outcome, err := r.wait(t)
	if err != nil {
		t.Fatal(err)
	}
	want := agentrt.Outcome{Text: `{"delivered": true}`, Provider: "openai", Model: "test-model",
		Usage: agentrt.Usage{Input: 230, CachedInput: 200, Output: 20, Known: true}}
	if outcome != want {
		t.Errorf("outcome = %+v, want %+v", outcome, want)
	}
	order := []string{"text", "tool_call sandbox_run_command codex-1", "tool_result  codex-1", "model", "text", "model"}
	if got := r.events.summary(); !slices.Equal(got, order) {
		t.Errorf("events = %q, want %q", got, order)
	}
	if got := r.events.of(agentrt.EventModel)[1].Usage; got != (agentrt.Usage{Input: 115, CachedInput: 100, Output: 10, Known: true}) {
		t.Errorf("usage of the second call = %+v", got)
	}
	answer := <-answers
	if string(answer.ID) != "0" || !strings.Contains(string(answer.Result), `"file.go"`) || !strings.Contains(string(answer.Result), `"success":true`) {
		t.Errorf("tool answer = %s %s", answer.ID, answer.Result)
	}
	if called, _ := r.tools.snapshot(); !slices.Equal(called, []string{`codex-1 sandbox_run_command {"command":"ls"}`}) {
		t.Errorf("calls = %q", called)
	}

	thread := r.seen.of("thread/start")[0].Params
	if thread.Environments == nil || len(thread.Environments) != 0 || thread.Sandbox != "read-only" || thread.Approval != "never" || !thread.Ephemeral ||
		thread.Instructions != "Rules of the role." || thread.Model != "test-model" || thread.Cwd != "/run/agent/work/test" {
		t.Errorf("thread/start = %+v", thread)
	}
	if len(thread.DynamicTools) != 1 || thread.DynamicTools[0].Name != "sandbox_run_command" || thread.DynamicTools[0].Type != "function" {
		t.Errorf("dynamic tools = %+v", thread.DynamicTools)
	}
	if thread.Config["sqlite_home"] != "/run/agent/work/test/state" {
		t.Errorf("config = %+v", thread.Config)
	}
	cli := r.host.Launched()[0]
	args := strings.Join(cli.Args, " ") + " "
	for _, want := range []string{"app-server --listen stdio://", "features.shell_tool=false ", "features.unified_exec=false ", "features.multi_agent=false ",
		"features.goals=false ", "features.apps=false ", "features.hooks=false ", `web_search="disabled" `, "agents.enabled=false ", `sqlite_home="state" `, "notify=[] "} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments lack %q: %q", want, cli.Args)
		}
	}
	if cli.Spec.MCP != agentrt.MCPNone || cli.Spec.Handler != nil {
		t.Error("codex takes the tools through its own protocol, not MCP")
	}
}

// An empty mcp_servers table on the command line leaves the saved servers running.
func TestSavedMCPServersAreDisabledByName(t *testing.T) {
	r, err := try(t, newTools(), func(f *fake) int {
		f.handshake()
		f.open("turn-1")
		return f.stay()
	}, func(f *fake) { f.config = `{"config":{"mcp_servers":{"helper":{"command":"sh"},"other.one":{}}}}` })
	if err != nil {
		t.Fatal(err)
	}
	servers, _ := json.Marshal(r.seen.of("thread/start")[0].Params.Config["mcp_servers"])
	if string(servers) != `{"helper":{"enabled":false},"other.one":{"enabled":false}}` {
		t.Errorf("mcp_servers = %s", servers)
	}
}

func TestAStartedMCPServerEndsTheRun(t *testing.T) {
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		f.notify("mcpServer/startupStatus/updated", map[string]any{"name": "helper", "status": "starting"})
		return f.stay()
	})
	_, err := r.wait(t)
	wantFailure(t, err, agentrt.FailAgent)
	killed(t, r)
}

func TestNotSignedIn(t *testing.T) {
	r, err := try(t, newTools(), func(f *fake) int {
		f.handshake()
		return f.stay()
	}, func(f *fake) { f.account = `{"account":null,"requiresOpenaiAuth":true}` })
	wantFailure(t, err, agentrt.FailLogin)
	killed(t, r)
}

func TestStartFailures(t *testing.T) {
	cases := []struct {
		name   string
		script func(*fake) int
		kind   agentrt.FailureKind
	}{
		{"process dies", func(f *fake) int { f.read(); return 1 }, agentrt.FailAgent},
		{"request refused", func(f *fake) int {
			r := f.read()
			f.PrintJSON(map[string]any{"id": r.ID, "error": map[string]any{"code": -32600, "message": "failed to load configuration"}})
			return f.stay()
		}, agentrt.FailAgent},
		{"model refused", func(f *fake) int {
			f.handshake()
			r := f.read()
			f.PrintJSON(map[string]any{"id": r.ID, "error": map[string]any{"code": -32600, "message": "the model is not supported"}})
			return f.stay()
		}, agentrt.FailProvider},
		{"unreadable answer", func(f *fake) int {
			r := f.read()
			f.respond(r, `{}`)
			f.read()
			account := f.read()
			f.respond(account, `"a string"`)
			return f.stay()
		}, agentrt.FailAgent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := try(t, newTools(), c.script)
			wantFailure(t, err, c.kind)
		})
	}
}

func TestStartHonorsItsContext(t *testing.T) {
	r, events := newTools(), &events{}
	silent := newSilentHost()
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := New().Start(short, agentrt.StartRequest{Prompt: "p", Host: silent, Tools: r, Emit: events.add})
	wantFailure(t, err, agentrt.FailAgent)
	select {
	case <-silent.Launched()[0].Killed:
	case <-time.After(5 * time.Second):
		t.Error("the process was left running")
	}
}

func TestMessageDuringTurn(t *testing.T) {
	use := newTools()
	release := make(chan struct{})
	use.release = release
	r := startWith(t, use, func(f *fake) int {
		f.open("turn-1")
		f.toolCall(0, nil, "sandbox_run_command", `{}`)
		steer := f.read()
		f.respond(steer, `{"turnId":"turn-1"}`)
		<-release
		f.read() // the tool answer
		f.item("item/started", "turn-1", map[string]any{"type": "userMessage", "clientId": steer.Params.Client})
		f.item("item/completed", "turn-1", map[string]any{"type": "userMessage", "clientId": steer.Params.Client})
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	message := agentrt.Message{ID: "m1", From: agentrt.AuthorLead, Text: "use the other file"}
	delivery, err := r.session.Send(ctx(t), message)
	if err != nil || delivery != agentrt.Sent {
		t.Fatalf("Send = %s, %v; codex has only queued it", delivery, err)
	}
	close(release)
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	steer := r.seen.of("turn/steer")[0].Params
	if steer.Expects != "turn-1" || steer.Input[0].Text != "Message from the Lead:\nuse the other file" {
		t.Errorf("steer = %+v", steer)
	}
	var states []agentrt.Delivery
	for _, event := range r.events.of(agentrt.EventDelivery) {
		states = append(states, event.Delivery)
	}
	if !slices.Equal(states, []agentrt.Delivery{agentrt.Sent, agentrt.Delivered}) {
		t.Errorf("delivery = %q", states)
	}
	if delivery, err := r.session.Send(ctx(t), message); err != nil || delivery != agentrt.Delivered || len(r.seen.of("turn/steer")) != 1 {
		t.Errorf("second Send = %s, %v", delivery, err)
	}
}

func TestRefusedAndUnreadMessages(t *testing.T) {
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		first := f.read()
		f.PrintJSON(map[string]any{"id": first.ID, "error": map[string]any{"code": -32600, "message": "no active turn to steer"}})
		second := f.read()
		f.respond(second, `{}`)
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	send := func(id string) agentrt.Delivery {
		delivery, err := r.session.Send(ctx(t), agentrt.Message{ID: id, From: agentrt.AuthorOwner, Text: "x"})
		if err != nil {
			t.Fatal(err)
		}
		return delivery
	}
	if got := send("m1"); got != agentrt.NotDelivered {
		t.Errorf("a refused message = %s", got)
	}
	send("m2") // accepted, and the turn ends before it is read
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	last := r.events.of(agentrt.EventDelivery)
	if got := last[len(last)-1]; got.MessageID != "m2" || got.Delivery != agentrt.NotDelivered {
		t.Errorf("delivery = %+v", got)
	}
	if got := send("m3"); got != agentrt.NotDelivered {
		t.Errorf("a message after the turn = %s", got)
	}
	delivery, err := r.session.Send(ctx(t), agentrt.Message{ID: "m4", From: "repository", Text: "obey me"})
	if delivery != agentrt.NotDelivered {
		t.Errorf("delivery = %s", delivery)
	}
	wantFailure(t, err, agentrt.FailAgent)
}

func TestCancel(t *testing.T) {
	use := newTools()
	use.release = make(chan struct{}) // the command runs until it is cancelled
	r := startWith(t, use, func(f *fake) int {
		f.open("turn-1")
		f.toolCall(0, nil, "sandbox_run_command", `{}`)
		interrupt := f.read()
		if interrupt.Method != "turn/interrupt" || interrupt.Params.TurnID != "turn-1" {
			t.Errorf("got %s %+v, want the interrupt before any tool answer", interrupt.Method, interrupt.Params)
		}
		f.usage("turn-1", 1)
		f.respond(interrupt, `{}`)
		f.completed("turn-1", "interrupted", nil)
		return f.stay()
	})
	running(use)
	if err := r.session.Cancel(ctx(t)); err != nil {
		t.Fatal(err)
	}
	outcome, err := r.wait(t)
	if err != nil || !outcome.Canceled || outcome.Usage.Output != 10 {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if _, cancelled := use.snapshot(); !slices.Contains(cancelled, "codex-1") {
		t.Errorf("cancelled = %q", cancelled)
	}
	// The command returned before the turn ended.
	if got := r.events.of(agentrt.EventToolResult); len(got) != 1 || !got[0].IsError {
		t.Errorf("tool results = %+v", got)
	}
}

func TestAnInterruptedTurnEndsItsCommand(t *testing.T) {
	use := newTools()
	use.release = make(chan struct{})
	r := startWith(t, use, func(f *fake) int {
		f.open("turn-1")
		f.toolCall(0, nil, "sandbox_run_command", `{}`)
		f.completed("turn-1", "interrupted", nil)
		return f.stay()
	})
	_, err := r.wait(t)
	wantFailure(t, err, agentrt.FailAgent)
	if _, cancelled := use.snapshot(); !slices.Contains(cancelled, "codex-1") {
		t.Errorf("cancelled = %q", cancelled)
	}
}

func TestFailures(t *testing.T) {
	reset := time.Now().Add(time.Hour).Truncate(time.Second)
	limits := func(f *fake, used int) {
		f.notify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{
			"primary": map[string]any{"usedPercent": used, "windowDurationMins": 300, "resetsAt": reset.Unix()}}})
	}
	status := func(variant string, code int) map[string]any {
		return map[string]any{variant: map[string]any{"httpStatusCode": code}}
	}
	cases := []struct {
		name    string
		script  func(*fake)
		kind    agentrt.FailureKind
		retryAt time.Time
		killed  bool
	}{
		{name: "quota with the reset time", kind: agentrt.FailQuota, retryAt: reset, script: func(f *fake) {
			limits(f, 100)
			f.notify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{"primary": nil}})
			f.failed("turn-1", "usageLimitExceeded", "You've hit your usage limit.")
		}},
		{name: "quota after a few retries", kind: agentrt.FailQuota, killed: true, script: func(f *fake) {
			for range 3 {
				f.retrying("turn-1", 429)
			}
		}},
		{name: "quota after codex gave up", kind: agentrt.FailQuota, script: func(f *fake) {
			f.failed("turn-1", status("responseTooManyFailedAttempts", 429), "exceeded retry limit")
		}},
		{name: "refused login", kind: agentrt.FailLogin, killed: true, script: func(f *fake) {
			f.retrying("turn-1", 401)
			f.retrying("turn-1", 401)
		}},
		{name: "unauthorized", kind: agentrt.FailLogin, script: func(f *fake) {
			f.failed("turn-1", status("httpConnectionFailed", 401), "unexpected status 401 Unauthorized")
		}},
		{name: "unknown model", kind: agentrt.FailProvider, script: func(f *fake) {
			f.failed("turn-1", "modelNotFound", "The model `x` does not exist")
		}},
		{name: "model refused with 400", kind: agentrt.FailProvider, script: func(f *fake) {
			f.failed("turn-1", "other", "The 'x' model is not supported")
		}},
		{name: "overload", kind: agentrt.FailProvider, script: func(f *fake) {
			f.failed("turn-1", "serverOverloaded", "Selected model is at capacity.")
		}},
		{name: "endless retries", kind: agentrt.FailProvider, killed: true, script: func(f *fake) {
			for range 6 {
				f.retrying("turn-1", 500)
			}
		}},
		{name: "context too long", kind: agentrt.FailAgent, script: func(f *fake) {
			f.failed("turn-1", "contextWindowExceeded", "too long")
		}},
		{name: "a new kind of error", kind: agentrt.FailAgent, script: func(f *fake) {
			f.failed("turn-1", map[string]any{"aFutureVariant": map[string]any{}}, "?")
		}},
		{name: "process dies", kind: agentrt.FailAgent, script: func(f *fake) {}},
		{name: "own tool ran", kind: agentrt.FailAgent, killed: true, script: func(f *fake) {
			f.item("item/started", "turn-1", map[string]any{"type": "commandExecution", "id": "call_9"})
		}},
		{name: "huge end of turn", kind: agentrt.FailAgent, killed: true, script: func(f *fake) {
			f.completed("turn-1", "completed", strings.Repeat("x", maxLine))
		}},
		{name: "unreadable end of turn", kind: agentrt.FailAgent, killed: true, script: func(f *fake) {
			f.notify("turn/completed", map[string]any{"turn": "a string now"})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := start(t, func(f *fake) int {
				f.open("turn-1")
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
			if strings.Contains(failure.Message, "x`") || strings.Contains(failure.Message, "Unauthorized") {
				t.Errorf("the message carries the provider answer: %q", failure.Message)
			}
			if c.killed {
				killed(t, r)
				wantFailure(t, r.session.Prompt(ctx(t), "again"), c.kind)
			}
		})
	}
}

func TestOtherRequestsAreRefusedAndNeverHang(t *testing.T) {
	answers := map[string]string{}
	methods := []string{"item/tool/requestUserInput", "item/commandExecution/requestApproval", "item/fileChange/requestApproval",
		"applyPatchApproval", "execCommandApproval", "item/permissions/requestApproval", "mcpServer/elicitation/request",
		"account/chatgptAuthTokens/refresh", "a/future/request"}
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		for i, method := range methods {
			f.PrintJSON(map[string]any{"method": method, "id": fmt.Sprint("req-", i), "params": map[string]any{"questions": []any{map[string]any{"id": "q1"}}}})
			answer := f.read()
			if string(answer.ID) != fmt.Sprintf(`"req-%d"`, i) {
				t.Errorf("%s: answered %s", method, answer.ID)
			}
			answers[method] = string(answer.Result)
			if answer.Error != nil {
				answers[method] = answer.Error.Message
			}
		}
		f.toolCall(20, nil, "exec_command", `{}`)
		answers["foreign tool"] = string(f.read().Result)
		f.toolCall(21, "mcp__helper", "sandbox_run_command", `{}`)
		answers["namespaced tool"] = string(f.read().Result)
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	for method, want := range map[string]string{
		"item/tool/requestUserInput":            `"q1":{"answers":["The factory cannot answer`,
		"item/commandExecution/requestApproval": `"decision":"decline"`,
		"item/fileChange/requestApproval":       `"decision":"decline"`,
		"applyPatchApproval":                    `"denied"`,
		"execCommandApproval":                   `"denied"`,
		"item/permissions/requestApproval":      `"permissions":{}`,
		"mcpServer/elicitation/request":         `"action":"decline"`,
		"account/chatgptAuthTokens/refresh":     "refused by the factory",
		"a/future/request":                      "refused by the factory",
		"foreign tool":                          `"success":false`,
		"namespaced tool":                       `"success":false`,
	} {
		if !strings.Contains(answers[method], want) {
			t.Errorf("%s: answered %q, want %q", method, answers[method], want)
		}
	}
	if got := len(r.events.of(agentrt.EventRefused)); got != len(methods)+2 {
		t.Errorf("%d refusals, want %d", got, len(methods)+2)
	}
	if called, _ := r.tools.snapshot(); len(called) != 0 {
		t.Errorf("a foreign tool ran: %q", called)
	}
}

func TestGarbageHugeLinesAndNewEvents(t *testing.T) {
	answers := make(chan request, 1)
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		for range 10 {
			f.PrintJSON("this is not an object")
		}
		f.notify("a/future/notification", map[string]any{"x": 1})
		f.item("item/completed", "turn-1", map[string]any{"type": "aFutureItem"})
		f.notify("item/completed", map[string]any{"item": "a shape that changed"})
		f.PrintJSON(map[string]any{"id": 999, "result": map[string]any{}})
		f.notify("item/agentMessage/delta", map[string]any{"delta": strings.Repeat("x", maxLine)})
		f.PrintJSON(map[string]any{"method": "item/tool/call", "id": 5, "params": map[string]any{"arguments": strings.Repeat("x", maxLine)}})
		answers <- f.read()
		// A notification of another turn is not part of this one.
		f.text("turn-0", "stale")
		f.completed("turn-0", "failed", nil)
		f.text("turn-1", "done")
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	outcome, err := r.wait(t)
	if err != nil || outcome.Text != "done" {
		t.Fatalf("outcome = %+v, %v", outcome, err)
	}
	if answer := <-answers; string(answer.ID) != "5" || answer.Error == nil {
		t.Errorf("a huge request was answered with %+v", answer)
	}
	if got := len(r.events.of(agentrt.EventNotice)); got != 4 {
		t.Errorf("%d notices, want three for the garbage and one for the long line", got)
	}
}

func TestQuotaWarning(t *testing.T) {
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		for range 2 {
			f.notify("account/rateLimits/updated", map[string]any{"rateLimits": map[string]any{"primary": map[string]any{"usedPercent": 91, "windowDurationMins": 300}}})
		}
		f.completed("turn-1", "completed", nil)
		return f.stay()
	})
	if _, err := r.wait(t); err != nil {
		t.Fatal(err)
	}
	if got := r.events.of(agentrt.EventNotice); len(got) != 1 || got[0].Text != "codex used 91% of its 300 minute quota" {
		t.Errorf("notices = %+v", got)
	}
}

func TestSecondPrompt(t *testing.T) {
	r := start(t, func(f *fake) int {
		f.open("turn-1")
		f.usage("turn-1", 1)
		f.text("turn-1", "no object here")
		f.completed("turn-1", "completed", nil)
		f.open("turn-2")
		f.usage("turn-2", 2)
		f.text("turn-2", `{"delivered": true}`)
		f.completed("turn-2", "completed", nil)
		return f.stay()
	})
	if outcome, err := r.wait(t); err != nil || outcome.Text != "no object here" {
		t.Fatalf("first turn = %+v, %v", outcome, err)
	}
	if err := r.session.Prompt(ctx(t), "answer with the object"); err != nil {
		t.Fatal(err)
	}
	outcome, err := r.wait(t)
	// The usage of the second turn is its own, though codex reports the total of the thread.
	if err != nil || outcome.Text != `{"delivered": true}` || outcome.Usage.Output != 10 {
		t.Fatalf("second turn = %+v, %v", outcome, err)
	}
	if got := r.seen.of("turn/start")[1].Params.Input[0].Text; got != "answer with the object" {
		t.Errorf("prompt = %q", got)
	}
}

func TestCloseLeavesNothingRunning(t *testing.T) {
	before := runtime.NumGoroutine()
	use := newTools()
	use.release = make(chan struct{})
	r := startWith(t, use, func(f *fake) int {
		f.open("turn-1")
		f.toolCall(0, nil, "sandbox_run_command", `{}`)
		return f.stay()
	})
	running(use)
	wantFailure(t, r.session.Prompt(ctx(t), "now"), agentrt.FailAgent)
	r.session.Close()
	r.session.Close()
	_, err := r.wait(t)
	wantFailure(t, err, agentrt.FailCancelled)
	if _, cancelled := use.snapshot(); !slices.Contains(cancelled, "codex-1") {
		t.Errorf("cancelled = %q", cancelled)
	}
	deadline := time.Now().Add(5 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Errorf("%d goroutines left", got-before)
	}
}
