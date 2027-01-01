package agy_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp/acptest"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/agy"
)

const (
	instructions = "You are the reviewer. Read only and answer with JSON."
	task         = "Review the change."
)

// runNamePattern is the shape of the name acp.RunName returns.
var runNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

type recorder struct {
	mu     sync.Mutex
	events []agentrt.Event
}

func (r *recorder) emit(ev agentrt.Event) {
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
}

func (r *recorder) all() []agentrt.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]agentrt.Event(nil), r.events...)
}

type tools struct{}

func (tools) List() []agentrt.Tool {
	return []agentrt.Tool{
		{Name: "sandbox_read_file", Description: "read a file", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
}

func (tools) Call(context.Context, string, string, json.RawMessage) agentrt.ToolResult {
	return agentrt.ToolResult{Text: "ok"}
}

func (tools) Cancel(string) {}
func (tools) CancelAll()    {}

type run struct {
	host *agentrttest.Host
	rec  *recorder
	sess agentrt.Session
}

func start(t *testing.T, script func(*acptest.Agent, *agentrttest.CLI) int, req agentrt.StartRequest) (*run, error) {
	t.Helper()
	rec := &recorder{}
	host := &agentrttest.Host{Script: func(c *agentrttest.CLI) int {
		return script(acptest.New(c), c)
	}}
	if req.RunID == "" {
		req.RunID = "run-1"
	}
	if req.Role == "" {
		req.Role = agentrt.Reviewer
	}
	if req.Instructions == "" {
		req.Instructions = instructions
	}
	if req.Prompt == "" {
		req.Prompt = task
	}
	req.Host = host
	req.Tools = tools{}
	req.MCP = agentrt.NewMCPHandler(tools{})
	req.Emit = rec.emit
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	sess, err := agy.New().Start(ctx, req)
	return &run{host: host, rec: rec, sess: sess}, err
}

// open answers initialize and session/new and returns the session/prompt request of the first
// turn. wantSystem is the system prompt of the role, or empty when the program must get none.
func open(t *testing.T, a *acptest.Agent, wantSystem, model string) (acptest.Message, bool) {
	t.Helper()
	m, ok := a.Next()
	if !ok || m.Method != "initialize" {
		t.Errorf("expected initialize, got %+v (ok=%v)", m, ok)
		return m, false
	}
	a.Reply(m.ID, map[string]any{
		"protocolVersion":   1,
		"agentCapabilities": map[string]any{"mcpCapabilities": map[string]any{"http": true}},
	})
	m, ok = a.Next()
	if !ok || m.Method != "session/new" {
		t.Errorf("expected session/new, got %+v (ok=%v)", m, ok)
		return m, false
	}
	var params struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Name string         `json:"name"`
			HTTP map[string]any `json:"http"`
			Args []string       `json:"args"`
		} `json:"mcpServers"`
		Meta map[string]any `json:"_meta"`
	}
	if json.Unmarshal(m.Params, &params) != nil || params.Cwd != "/run/agent/work/test" ||
		len(params.MCPServers) != 1 || params.MCPServers[0].Name != "sandbox" ||
		params.MCPServers[0].HTTP["url"] != "http://127.0.0.1:4100/mcp/test" ||
		params.MCPServers[0].Args != nil {
		t.Errorf("session/new params = %s", m.Params)
		return m, false
	}
	got := ""
	if meta, ok := params.Meta["antigravity"].(map[string]any); ok {
		if sp, ok := meta["systemPrompt"].(map[string]any); ok {
			got, _ = sp["append"].(string)
		}
	}
	if got != wantSystem {
		t.Errorf("session/new system prompt = %q, want %q", got, wantSystem)
		return m, false
	}
	a.Reply(m.ID, map[string]any{"sessionId": "s-1"})
	if model != "" {
		sm, ok := a.Next()
		if !ok || sm.Method != "session/set_model" {
			t.Errorf("expected session/set_model, got %+v (ok=%v)", sm, ok)
			return m, false
		}
		var set struct {
			SessionID string `json:"sessionId"`
			Model     string `json:"model"`
		}
		if json.Unmarshal(sm.Params, &set) != nil || set.SessionID != "s-1" || set.Model != model {
			t.Errorf("set_model params = %s, want model %q", sm.Params, model)
			return m, false
		}
		a.Reply(sm.ID, map[string]any{})
	}
	m, ok = a.Next()
	if !ok || m.Method != "session/prompt" {
		t.Errorf("expected session/prompt, got %+v (ok=%v)", m, ok)
		return m, false
	}
	return m, true
}

func promptText(t *testing.T, m acptest.Message) (sessionID, text string) {
	t.Helper()
	var p struct {
		SessionID string `json:"sessionId"`
		Prompt    []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"prompt"`
	}
	if json.Unmarshal(m.Params, &p) != nil || len(p.Prompt) != 1 || p.Prompt[0].Type != "text" {
		t.Errorf("session/prompt params = %s", m.Params)
		return "", ""
	}
	return p.SessionID, p.Prompt[0].Text
}

func TestRoleOtherThanReviewerIsRefused(t *testing.T) {
	for _, role := range []agentrt.Role{agentrt.Engineer, agentrt.Lead, agentrt.Housekeeper} {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			t.Errorf("%s: the program must not start", role)
			return 1
		}, agentrt.StartRequest{Role: role})
		var e *agentrt.Error
		if !errors.As(err, &e) || e.Kind != agentrt.FailAgent {
			t.Errorf("%s: err = %v, want FailAgent", role, err)
		}
		if n := len(r.host.Launched()); n != 0 {
			t.Errorf("%s: %d programs started", role, n)
		}
	}
}

func TestNormalRun(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		wantArgs := []string{
			"acp",
			"--sandbox",
			"--include-default-customizations=false",
			"--process-per-session",
			"--disable-telemetry",
			"--app-data-dir",
		}
		if len(c.Args) != len(wantArgs)+1 || !slices.Equal(c.Args[:len(wantArgs)], wantArgs) {
			t.Errorf("args = %q, want %q and the data directory of the run", c.Args, wantArgs)
		}
		if dir := c.Args[len(wantArgs)]; !strings.HasPrefix(dir, "run-run-1-2-") || !runNamePattern.MatchString(dir) {
			t.Errorf("app data dir = %q, want the name of the run", dir)
		}
		if c.Spec.MCP != agentrt.MCPHTTP {
			t.Errorf("mcp = %q, want http", c.Spec.MCP)
		}
		if len(c.Spec.Files) != 0 {
			t.Errorf("files = %v, want none", c.Spec.Files)
		}
		first, ok := open(t, a, instructions, "gemini-3-pro")
		if !ok {
			return 1
		}
		sid, text := promptText(t, first)
		// The instructions went to the system channel, so the prompt is the task alone.
		if sid != "s-1" || text != task {
			t.Errorf("first prompt = %q (session %q)", text, sid)
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Looking."}})
		a.Update("s-1", map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "c1",
			"name":          "sandbox_read_file",
			"rawInput":      map[string]any{"path": "README.md"},
		})
		a.Request("p1", "session/request_permission", map[string]any{
			"sessionId": "s-1",
			"toolCall":  map[string]any{"toolCallId": "c1", "name": "sandbox_read_file"},
			"options": []map[string]any{
				{"optionId": "a1", "kind": "allow_once"},
				{"optionId": "r1", "kind": "reject_once"},
			},
		})
		ans, ok := a.Next()
		if !ok || !acptest.IsResponse(ans, "p1") || !strings.Contains(string(ans.Result), `"optionId":"a1"`) {
			t.Errorf("sandbox permission answer = %+v (ok=%v)", ans, ok)
			return 1
		}
		// agy offers a tool of its own that cannot be turned off: refuse it and say so.
		a.Request("p2", "session/request_permission", map[string]any{
			"sessionId": "s-1",
			"toolCall":  map[string]any{"toolCallId": "c2", "title": "run_command", "name": "run_command"},
			"options": []map[string]any{
				{"optionId": "a2", "kind": "allow_once"},
				{"optionId": "r2", "kind": "reject_once"},
			},
		})
		ans, ok = a.Next()
		if !ok || !acptest.IsResponse(ans, "p2") || !strings.Contains(string(ans.Result), `"optionId":"r2"`) {
			t.Errorf("own-tool permission answer = %+v (ok=%v)", ans, ok)
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "completed", "rawOutput": []map[string]any{{"type": "text", "text": "body"}}})
		a.Update("s-1", map[string]any{"sessionUpdate": "usage_update", "usage": map[string]any{"inputTokens": 50, "outputTokens": 7}})
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": `{"delivered":true}`}})
		a.Reply(first.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{RunID: "run 1/2", Model: "gemini-3-pro"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	out, err := r.sess.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if out.Text != `Looking.{"delivered":true}` {
		t.Errorf("text = %q", out.Text)
	}
	if want := (agentrt.Usage{Input: 50, Output: 7, Known: true}); out.Usage != want {
		t.Errorf("usage = %+v, want %+v", out.Usage, want)
	}
	if out.Canceled || out.Model != "gemini-3-pro" {
		t.Errorf("outcome = %+v", out)
	}
	refused := false
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventRefused && ev.Tool == "run_command" {
			refused = true
		}
	}
	if !refused {
		t.Errorf("no refusal for the tool of agy: %+v", r.rec.all())
	}
}

func TestNoModelLeavesTheCliDefault(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, instructions, "")
		if !ok {
			return 1
		}
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := r.sess.Wait(t.Context()); err != nil {
		t.Errorf("Wait: %v", err)
	}
	r.sess.Close()
}

func TestLoginRefused(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := a.Next()
		if !ok || m.Method != "initialize" {
			t.Errorf("expected initialize, got %+v (ok=%v)", m, ok)
			return 1
		}
		a.Reply(m.ID, map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"mcpCapabilities": map[string]any{"http": true}}})
		m, ok = a.Next()
		if !ok || m.Method != "session/new" {
			t.Errorf("expected session/new, got %+v (ok=%v)", m, ok)
			return 1
		}
		a.ReplyError(m.ID, -32000, "Authentication required", nil)
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	var e *agentrt.Error
	if !errors.As(err, &e) || e.Kind != agentrt.FailLogin {
		t.Fatalf("Start error = %v, want FailLogin", err)
	}
	if r.sess != nil {
		t.Errorf("a session was opened without a login")
	}
	select {
	case <-r.host.Launched()[0].Killed:
	case <-time.After(2 * time.Second):
		t.Errorf("the program was not killed after the refused login")
	}
}

func TestSnakeCaseUpdatesAndMessageWithoutSteering(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		first, ok := open(t, a, instructions, "gemini-3-pro")
		if !ok {
			return 1
		}
		a.Update("s-1", map[string]any{"session_update": "tool_call", "tool_call_id": "c1", "name": "sandbox_read_file", "raw_input": map[string]any{"path": "a"}})
		a.Update("s-1", map[string]any{"session_update": "tool_call_update", "tool_call_id": "c1", "status": "failed", "raw_output": "boom"})
		a.Update("s-1", map[string]any{"session_update": "usage_update", "usage": map[string]any{"input_tokens": 11, "output_tokens": 2}})
		a.Update("s-1", map[string]any{"session_update": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "one"}})
		a.Reply(first.ID, map[string]any{"stop_reason": "end_turn"})
		second, ok := a.Next()
		if !ok || second.Method != "session/prompt" {
			t.Errorf("expected the second session/prompt, got %+v (ok=%v)", second, ok)
			return 1
		}
		if _, text := promptText(t, second); text != "again" {
			t.Errorf("second prompt = %q", text)
			return 1
		}
		a.Reply(second.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{Model: "gemini-3-pro"})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	// agy advertises no steering extension: a message cannot enter the running turn.
	d, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "hello"})
	if err != nil || d != agentrt.NotDelivered {
		t.Fatalf("Send = %q, %v; want not delivered", d, err)
	}
	out, err := r.sess.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if out.Text != "one" {
		t.Errorf("text = %q", out.Text)
	}
	if want := (agentrt.Usage{Input: 11, Output: 2, Known: true}); out.Usage != want {
		t.Errorf("usage = %+v, want %+v", out.Usage, want)
	}
	var call, result bool
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventToolCall && ev.CallID == "c1" && ev.Input == `{"path":"a"}` {
			call = true
		}
		if ev.Kind == agentrt.EventToolResult && ev.CallID == "c1" && ev.IsError && ev.Output == `"boom"` {
			result = true
		}
	}
	if !call || !result {
		t.Errorf("events = %+v", r.rec.all())
	}
	if err := r.sess.Prompt(t.Context(), "again"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	if _, err := r.sess.Wait(t.Context()); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}
