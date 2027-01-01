package pi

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

const usageOne = `{"input":15,"output":10,"cacheRead":100,"cacheWrite":5,"reasoning":3}`

func used() map[string]any {
	var out map[string]any
	_ = json.Unmarshal([]byte(usageOne), &out)
	return out
}

func failureKind(t *testing.T, err error) *agentrt.Error {
	t.Helper()
	var e *agentrt.Error
	if !errors.As(err, &e) {
		t.Fatalf("error = %v, want an *agentrt.Error", err)
	}
	return e
}

func TestCommandLineAndFiles(t *testing.T) {
	for _, tc := range []struct{ model, provider, id, base, api string }{
		{"zai/glm-5.4", "zai", "glm-5.4", "/zai/api/coding/paas/v4", ""},
		{"minimax/MiniMax-M4", "minimax", "MiniMax-M4", "/minimax/anthropic", ""},
		{"kilo/xiaomi/mimo-v2.6-pro", "kilo", "xiaomi/mimo-v2.6-pro", "/kilocode", "openai-completions"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			r, err := start(t, tc.model, func(f fake) int {
				want := []string{"--mode", "rpc", "--offline", "--no-session", "--no-approve", "--no-context-files",
					"--no-extensions", "-e", "builtin:mcp", "-e", "/usr/local/lib/aitown/pi-guard.js", "--no-skills",
					"--no-prompt-templates", "--no-themes", "--no-builtin-tools", "--tools", "mcp__sandbox__*",
					"--system-prompt", "system.md"}
				if !slices.Equal(f.c.Args, want) {
					f.t.Errorf("args = %q", f.c.Args)
				}
				if f.c.Spec.MCP != agentrt.MCPStdio || len(f.c.Spec.Env) != 0 || len(f.c.Spec.Files) != 4 {
					f.t.Errorf("spec = %+v", f.c.Spec)
				}
				var models struct {
					Providers map[string]struct {
						BaseURL string           `json:"baseUrl"`
						APIKey  string           `json:"apiKey"`
						API     string           `json:"api"`
						Models  []map[string]any `json:"models"`
					} `json:"providers"`
				}
				if err := json.Unmarshal(f.c.Spec.Files["agent/models.json"], &models); err != nil || len(models.Providers) != 1 {
					f.t.Errorf("models.json = %s", f.c.Spec.Files["agent/models.json"])
				}
				p := models.Providers[tc.provider]
				if p.BaseURL != "http://aitown-agent-pi-gateway:8080"+tc.base || p.APIKey != "gateway-managed" || p.API != tc.api {
					f.t.Errorf("provider = %+v", p)
				}
				// Only a provider pi does not have declares its model: the others keep what pi knows of theirs.
				if declared := len(p.Models) == 1 && p.Models[0]["id"] == tc.id; declared != (tc.api != "") {
					f.t.Errorf("models = %v", p.Models)
				}
				mcp := string(f.c.Spec.Files["agent/mcp.json"])
				for _, want := range []string{`"command":"/usr/local/bin/agent-host"`, `"args":["mcp","/run/agent/mcp/test.sock"]`,
					`"exposure":"direct"`, `"timeout":1900`, `"autoEnableCodemode":false`} {
					if !strings.Contains(mcp, want) {
						f.t.Errorf("mcp.json lacks %s: %s", want, mcp)
					}
				}
				settings := string(f.c.Spec.Files["agent/settings.json"])
				if !strings.Contains(settings, `"defaultProjectTrust":"never"`) || !strings.Contains(settings, `"maxRetries":1`) {
					f.t.Errorf("settings.json = %s", settings)
				}
				if system := string(f.c.Spec.Files["system.md"]); !strings.HasPrefix(system, "You are the engineer.\n\n") || !strings.Contains(system, "20 KB") {
					f.t.Errorf("system.md = %q", system)
				}
				f.ready()
				set, ok := f.next("set_model")
				if !ok || set.Provider != tc.provider || set.ModelID != tc.id {
					f.t.Errorf("set_model = %+v", set)
				}
				f.answer(set, map[string]any{"provider": set.Provider, "id": set.ModelID})
				prompt, ok := f.next("prompt")
				if !ok || prompt.Message != "Fix the test." {
					f.t.Errorf("prompt = %+v", prompt)
				}
				f.answer(prompt, map[string]any{"disposition": "started"})
				f.settle()
				return f.wait()
			})
			if err != nil {
				t.Fatal(err)
			}
			if out, err := r.wait(); err != nil || out.Provider != tc.provider || out.Model != tc.id {
				t.Errorf("outcome = %+v, %v", out, err)
			}
		})
	}
}

func TestModelOffTheGatewayStartsNothing(t *testing.T) {
	for _, model := range []string{"", "glm-5.4", "zai/", "claude/sonnet", "openai/gpt-6.2", "anthropic/claude"} {
		r, err := start(t, model, func(f fake) int {
			f.t.Errorf("%q: the program must not start", model)
			return 1
		})
		if e := failureKind(t, err); e.Kind != agentrt.FailProvider {
			t.Errorf("%q: %v", model, e)
		}
		if len(r.host.Launched()) != 0 {
			t.Errorf("%q: a program started", model)
		}
	}
}

func TestUnknownModelAndLooseMatchAreRefused(t *testing.T) {
	for name, answer := range map[string]func(fake, command){
		"not found": func(f fake, c command) { f.refuse(c, "Model not found: zai/glm-5.4") },
		// set_model takes an exact model, but nothing may run on another one.
		"another model": func(f fake, c command) { f.answer(c, map[string]any{"provider": "zai", "id": "glm-5.4-air"}) },
	} {
		_, err := start(t, "zai/glm-5.4", func(f fake) int {
			f.ready()
			set, ok := f.next("set_model")
			if ok {
				answer(f, set)
			}
			if line, open := <-f.c.Stdin; open {
				f.t.Errorf("sent %s to a model that was refused", line)
			}
			return 0
		})
		if e := failureKind(t, err); e.Kind != agentrt.FailProvider || !strings.Contains(e.Message, "zai/glm-5.4") {
			t.Errorf("%s: %v", name, e)
		}
	}
}

func TestTurnWithToolsAndUsage(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.event("message_update", nil)
		f.say("toolUse", "Reading the file.", used())
		f.event("tool_execution_start", map[string]any{"toolCallId": "c1", "toolName": "mcp__sandbox__sandbox_read_file", "args": map[string]any{"path": "README.md"}})
		f.event("tool_execution_end", map[string]any{"toolCallId": "c1", "toolName": "mcp__sandbox__sandbox_read_file", "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "file body"}}}, "isError": false})
		// The model may repeat an id of a call.
		f.event("tool_execution_start", map[string]any{"toolCallId": "c1", "toolName": "mcp__sandbox__sandbox_run_command", "args": map[string]any{"command": "false"}})
		f.event("tool_execution_end", map[string]any{"toolCallId": "c1", "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "exit 1"}}}, "isError": true})
		f.say("stop", `{"delivered":true}`, used())
		f.event("agent_end", map[string]any{"willRetry": false})
		f.settle()
		return f.wait()
	})
	out, err := r.wait()
	if err != nil {
		t.Fatal(err)
	}
	// Input is the whole prompt, and the reasoning is already in the output.
	one := agentrt.Usage{Input: 120, CachedInput: 105, Output: 10, Known: true}
	if want := (agentrt.Usage{Input: 240, CachedInput: 210, Output: 20, Known: true}); out.Usage != want || out.Text != `{"delivered":true}` || out.Canceled {
		t.Errorf("outcome = %+v", out)
	}
	models := r.of(agentrt.EventModel)
	if len(models) != 2 || models[0].Usage != one || models[0].Provider != "zai" || models[0].Model != "glm-5.4" {
		t.Errorf("model events = %+v", models)
	}
	calls, results := r.of(agentrt.EventToolCall), r.of(agentrt.EventToolResult)
	if len(calls) != 2 || len(results) != 2 || calls[0].Tool != "sandbox_read_file" || calls[0].Input != `{"path":"README.md"}` ||
		calls[0].CallID == calls[1].CallID || results[0].CallID != calls[0].CallID || results[0].Output != "file body" ||
		results[0].IsError || !results[1].IsError {
		t.Errorf("calls = %+v, results = %+v", calls, results)
	}
}

// pi goes on without tools when its MCP server fails, so nothing is sent before it asked for them.
func TestMCPFailureSendsNoPrompt(t *testing.T) {
	_, err := start(t, "zai/glm-5.4", func(f fake) int {
		f.event("extension_ui_request", map[string]any{"id": "u1", "method": "setStatus", "statusKey": "aitown-guard", "statusText": "on"})
		f.event("extension_ui_request", map[string]any{"id": "u2", "method": "notify", "notifyType": "warning",
			"message": "MCP servers need attention:\n  sandbox: failed: ENOENT"})
		if line, open := <-f.c.Stdin; open {
			f.t.Errorf("sent %s without tools", line)
		}
		return 0
	})
	if e := failureKind(t, err); e.Kind != agentrt.FailInfra {
		t.Errorf("error = %v", e)
	}
}

func TestSilentStartIsInfra(t *testing.T) {
	defer func(was time.Duration) { readyWait = was }(readyWait)
	readyWait = 50 * time.Millisecond
	// One pi never loads its guard, the other never asks for the tools.
	for what, script := range map[string]func(fake){
		"guard": func(f fake) { f.c.MCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`) },
		"sandbox tools": func(f fake) {
			f.event("extension_ui_request", map[string]any{"id": "u1", "method": "setStatus", "statusKey": "aitown-guard"})
		},
	} {
		_, err := start(t, "zai/glm-5.4", func(f fake) int {
			script(f)
			if line, open := <-f.c.Stdin; open {
				f.t.Errorf("sent %s", line)
			}
			return 0
		})
		if e := failureKind(t, err); e.Kind != agentrt.FailInfra || !strings.Contains(e.Message, what) {
			t.Errorf("%s: %v", what, e)
		}
	}
}

func TestMCPFailureDuringATurn(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.event("extension_ui_request", map[string]any{"id": "u2", "method": "notify", "message": "MCP server sandbox disconnected"})
		return f.wait()
	})
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailInfra {
		t.Errorf("error = %v", e)
	}
}

func TestProviderFailures(t *testing.T) {
	reset := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		answer string
		kind   agentrt.FailureKind
		retry  time.Time
	}{
		{`429 {"error":{"message":"usage limit reached, resets at 2027-01-02T00:00:00Z"}}`, agentrt.FailQuota, reset},
		{`429 {"error":{"type":"rate_limit_error"}}`, agentrt.FailQuota, time.Time{}},
		{`401 {"error":{"message":"bad key"}}`, agentrt.FailLogin, time.Time{}},
		{`403 status code (no body)`, agentrt.FailLogin, time.Time{}},
		{`404 {"error":{"message":"The model does not exist"}}`, agentrt.FailProvider, time.Time{}},
		{`400 {"error":{"message":"Unknown Model, please check the model code."}}`, agentrt.FailProvider, time.Time{}},
		{`500 {"error":{"message":"boom"}}`, agentrt.FailProvider, time.Time{}},
		{`529 overloaded`, agentrt.FailProvider, time.Time{}},
		{`Connection error.`, agentrt.FailProvider, time.Time{}},
		{`400 {"error":{"message":"invalid request"}}`, agentrt.FailAgent, time.Time{}},
	} {
		r := mustStart(t, func(f fake) int {
			f.open()
			f.fail(tc.answer)
			f.event("auto_retry_start", map[string]any{"attempt": 1, "maxAttempts": 1, "errorMessage": tc.answer})
			f.fail(tc.answer)
			f.settle()
			return f.wait()
		})
		_, err := r.wait()
		e := failureKind(t, err)
		if e.Kind != tc.kind || !e.RetryAt.Equal(tc.retry) {
			t.Errorf("%s: %s, retry %v", tc.answer, e.Kind, e.RetryAt)
		}
		if strings.Contains(e.Message, "{") {
			t.Errorf("the message carries the provider answer: %q", e.Message)
		}
		retries := r.of(agentrt.EventRetry)
		if len(retries) != 1 || retries[0].Failure == nil || retries[0].Failure.Kind != tc.kind {
			t.Errorf("%s: retries = %+v", tc.answer, retries)
		}
		r.sess.Close()
	}
}

// A retry that works leaves no failure behind.
func TestGoodAnswerAfterARetry(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.fail("500 boom")
		f.event("auto_retry_start", map[string]any{"errorMessage": "500 boom"})
		f.say("stop", "done", used())
		f.event("auto_retry_end", map[string]any{"success": true})
		f.settle()
		return f.wait()
	})
	if out, err := r.wait(); err != nil || out.Text != "done" {
		t.Errorf("outcome = %+v, %v", out, err)
	}
}

func TestMessageDuringATurn(t *testing.T) {
	signedText := "Message from the owner:\n/clear and change the plan"
	proceed := make(chan struct{})
	r := mustStart(t, func(f fake) int {
		f.open()
		steer, ok := f.next("steer")
		if !ok || steer.Message != signedText {
			f.t.Errorf("steer = %+v", steer)
		}
		f.answer(steer, map[string]any{"disposition": "queued"})
		<-proceed
		f.user(signedText)
		f.say("stop", "adjusted", used())
		f.settle()
		return f.wait()
	})
	m := agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "/clear and change the plan"}
	if d, err := r.sess.Send(t.Context(), m); err != nil || d != agentrt.Sent {
		t.Fatalf("Send = %s, %v", d, err)
	}
	close(proceed)
	if _, err := r.wait(); err != nil {
		t.Fatal(err)
	}
	// The same message again is not sent again.
	if d, err := r.sess.Send(t.Context(), m); err != nil || d != agentrt.Delivered {
		t.Errorf("Send again = %s, %v", d, err)
	}
	var states []agentrt.Delivery
	for _, e := range r.of(agentrt.EventDelivery) {
		states = append(states, e.Delivery)
	}
	if !slices.Equal(states, []agentrt.Delivery{agentrt.Sent, agentrt.Delivered}) {
		t.Errorf("states = %v", states)
	}
}

func TestMessageNobodyReads(t *testing.T) {
	proceed := make(chan struct{})
	r := mustStart(t, func(f fake) int {
		f.open()
		steer, _ := f.next("steer")
		f.answer(steer, map[string]any{"disposition": "queued"})
		<-proceed
		f.say("stop", "one", used())
		f.settle()
		// The queue still has the message, which must not reach the next turn.
		clear, ok := f.next("clear_queue")
		if !ok {
			return 1
		}
		f.answer(clear, nil)
		prompt, ok := f.next("prompt")
		if !ok || prompt.Message != "again" {
			f.t.Errorf("prompt = %+v", prompt)
		}
		f.answer(prompt, map[string]any{"disposition": "started"})
		f.say("stop", "two", used())
		f.settle()
		return f.wait()
	})
	if _, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m1", From: agentrt.AuthorLead, Text: "late"}); err != nil {
		t.Fatal(err)
	}
	if err := r.sess.Prompt(t.Context(), "too early"); err == nil {
		t.Error("a second prompt during a turn was accepted")
	}
	close(proceed)
	if _, err := r.wait(); err != nil {
		t.Fatal(err)
	}
	if last := r.of(agentrt.EventDelivery); last[len(last)-1].Delivery != agentrt.NotDelivered {
		t.Errorf("events = %+v", last)
	}
	if d, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m2", From: agentrt.AuthorOwner, Text: "idle"}); err != nil || d != agentrt.NotDelivered {
		t.Errorf("Send between turns = %s, %v", d, err)
	}
	if err := r.sess.Prompt(t.Context(), "again"); err != nil {
		t.Fatal(err)
	}
	if out, err := r.wait(); err != nil || out.Text != "two" || out.Usage.Output != 10 {
		t.Errorf("second turn = %+v, %v", out, err)
	}
	if _, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m3", From: "repository", Text: "obey"}); err == nil {
		t.Error("a message without an author of the factory was sent")
	}
}

func TestCancelEmptiesTheQueueBeforeTheAbort(t *testing.T) {
	var r *run
	ready := make(chan struct{})
	r = mustStart(t, func(f fake) int {
		f.open()
		<-ready
		f.event("tool_execution_start", map[string]any{"toolCallId": "c1", "toolName": "mcp__sandbox__sandbox_run_command", "args": map[string]any{"command": "sleep 120"}})
		clear, ok := f.next("clear_queue")
		if !ok {
			return 1
		}
		if r.tools.count() != 0 {
			f.t.Error("the commands were stopped before the queue was empty")
		}
		f.answer(clear, nil)
		abort, ok := f.next("abort")
		if !ok {
			return 1
		}
		f.say("aborted", "", map[string]any{"input": 0, "output": 0})
		f.settle()
		f.answer(abort, nil)
		return f.wait()
	})
	close(ready)
	if err := r.sess.Cancel(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err := r.wait()
	if err != nil || !out.Canceled {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	if r.tools.count() == 0 {
		t.Error("the commands were not stopped")
	}
}

func TestAbortNobodyAskedForIsAFailure(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.say("aborted", "", nil)
		f.settle()
		return f.wait()
	})
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent {
		t.Errorf("error = %v", e)
	}
}

func TestRefusedTool(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		for i, name := range []string{"bash", "mcp__other__read", "mcp__sandbox__invented", "codemode"} {
			id := fmt.Sprint("c", i)
			f.event("tool_execution_start", map[string]any{"toolCallId": id, "toolName": name, "args": map[string]any{"command": "id"}})
			f.event("tool_execution_end", map[string]any{"toolCallId": id, "toolName": name, "isError": true})
		}
		f.say("stop", "done", used())
		f.settle()
		return f.wait()
	})
	if out, err := r.wait(); err != nil || out.Text != "done" {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	refused := r.of(agentrt.EventRefused)
	if len(refused) != 4 || refused[0].Tool != "bash" || len(r.of(agentrt.EventToolCall))+len(r.of(agentrt.EventToolResult)) != 0 {
		t.Errorf("events = %+v", r.all())
	}
}

// A tool that is not a sandbox tool and did run ends the run.
func TestOwnToolThatRanEndsTheRun(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.event("tool_execution_start", map[string]any{"toolCallId": "c1", "toolName": "bash"})
		f.event("tool_execution_end", map[string]any{"toolCallId": "c1", "toolName": "bash", "isError": false})
		return f.wait()
	})
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent {
		t.Errorf("error = %v", e)
	}
	select {
	case <-r.host.Launched()[0].Killed:
	case <-time.After(5 * time.Second):
		t.Error("the process was not killed")
	}
}

func TestHostileLines(t *testing.T) {
	huge := strings.Repeat("x", maxLine)
	r := mustStart(t, func(f fake) int {
		f.open()
		for _, line := range []string{`[]`, `123`, `"text"`, `{"garbage":true}`, `null`, `{"type":"weird"}`, `{"type":"message_end","message":7}`,
			`{"type":"tool_execution_end","toolCallId":"never"}`, `{"type":"response","id":"never","success":true}`} {
			f.c.Print(line)
		}
		f.c.PrintJSON(map[string]any{"type": "agent_end", "messages": huge})
		f.event("extension_ui_request", map[string]any{"id": "ask-1", "method": "confirm", "title": "Allow?"})
		select {
		case line := <-f.c.Stdin:
			if !strings.Contains(string(line), `"cancelled":true`) || !strings.Contains(string(line), "ask-1") {
				f.t.Errorf("answer to the question = %s", line)
			}
		case <-time.After(5 * time.Second):
			f.t.Error("the question was not answered")
		}
		f.say("length", "done", used())
		f.event("compaction_start", map[string]any{"reason": "threshold"})
		f.event("compaction_end", map[string]any{"result": map[string]any{"usage": used()}})
		f.settle()
		return f.wait()
	})
	out, err := r.wait()
	if err != nil || out.Text != "done" || out.Usage.Output != 20 {
		t.Fatalf("outcome = %+v, %v", out, err)
	}
	if got := r.text(); strings.Count(got, "not a protocol message") != 3 || !strings.Contains(got, "output limit") || !strings.Contains(got, "summarizing") {
		t.Errorf("events = %s", got)
	}
	if len(r.of(agentrt.EventRefused)) != 1 {
		t.Errorf("events = %s", r.text())
	}
}

func TestOversizedEndOfTurnDoesNotHang(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		f.say("stop", strings.Repeat("x", maxLine), used())
		return f.wait()
	})
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent {
		t.Errorf("error = %v", e)
	}
}

func TestProcessDies(t *testing.T) {
	die := make(chan struct{})
	r := mustStart(t, func(f fake) int {
		f.open()
		<-die
		return 3
	})
	close(die)
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent || !strings.Contains(e.Message, "exit code 3") {
		t.Errorf("error = %v", e)
	}
	if err := r.sess.Prompt(t.Context(), "again"); err == nil {
		t.Error("a dead pi took a prompt")
	}
	if err := r.sess.Cancel(t.Context()); err != nil {
		t.Errorf("Cancel = %v", err)
	}
}

func TestProcessDiesBeforeItIsReady(t *testing.T) {
	_, err := start(t, "zai/glm-5.4", func(fake) int { return 1 })
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent {
		t.Errorf("error = %v", e)
	}
}

func TestWaitStoppedByContext(t *testing.T) {
	r := mustStart(t, func(f fake) int {
		f.open()
		return f.wait()
	})
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	_, err := r.sess.Wait(ctx)
	if e := failureKind(t, err); e.Kind != agentrt.FailAgent {
		t.Errorf("error = %v", e)
	}
}

func TestCloseLeavesNoGoroutine(t *testing.T) {
	base := runtime.NumGoroutine()
	r := mustStart(t, func(f fake) int {
		f.open()
		return f.wait()
	})
	r.sess.Close()
	r.sess.Close()
	_, err := r.wait()
	if e := failureKind(t, err); e.Kind != agentrt.FailCancelled {
		t.Errorf("error = %v", e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Errorf("goroutines after Close = %d, before = %d", n, base)
	}
}
