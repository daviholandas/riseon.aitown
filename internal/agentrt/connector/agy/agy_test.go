package agy_test

import (
	"context"
	"encoding/json"
	"errors"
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
		{Name: "sandbox_read_file", Description: "read a file", InputSchema: json.RawMessage(`{"type":"object","required":["path"]}`)},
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

func promptText(t *testing.T, m acptest.Message) (sessionID, text string) {
	t.Helper()
	var p struct {
		SessionID string `json:"sessionId"`
		Prompt    []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	}
	if json.Unmarshal(m.Params, &p) != nil || len(p.Prompt) != 1 {
		t.Errorf("session/prompt params = %s", m.Params)
		return "", ""
	}
	return p.SessionID, p.Prompt[0].Text
}

// open answers initialize and session/new as agy 1.6.7 does, lists the sandbox tools, and returns the
// session/prompt request of the first turn.
func open(t *testing.T, a *acptest.Agent, c *agentrttest.CLI, model string) (acptest.Message, bool) {
	t.Helper()
	m, ok := newSession(t, a)
	if !ok {
		return m, false
	}
	c.MCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	a.Reply(m.ID, map[string]any{"sessionId": "s-1", "modes": map[string]any{"currentModeId": "default"}})
	if model != "" {
		sm, ok := a.Next()
		var set struct {
			SessionID string `json:"sessionId"`
			ModelID   string `json:"modelId"`
		}
		if !ok || sm.Method != "session/set_model" || json.Unmarshal(sm.Params, &set) != nil || set.SessionID != "s-1" || set.ModelID != model {
			t.Errorf("set_model = %s %s, want model %q", sm.Method, sm.Params, model)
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

// newSession answers initialize and checks session/new, which the caller answers.
func newSession(t *testing.T, a *acptest.Agent) (acptest.Message, bool) {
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
		Cwd        string           `json:"cwd"`
		MCPServers []map[string]any `json:"mcpServers"`
		Meta       struct {
			Antigravity struct {
				SystemPrompt struct {
					Append string `json:"append"`
				} `json:"systemPrompt"`
			} `json:"antigravity"`
		} `json:"_meta"`
	}
	if json.Unmarshal(m.Params, &params) != nil || params.Cwd != "/run/agent/work/test" || len(params.MCPServers) != 1 ||
		params.MCPServers[0]["type"] != "http" || params.MCPServers[0]["name"] != "sandbox" ||
		params.MCPServers[0]["url"] != "http://127.0.0.1:4100/mcp/test" {
		t.Errorf("session/new params = %s", m.Params)
		return m, false
	}
	system := params.Meta.Antigravity.SystemPrompt.Append
	if !strings.HasPrefix(system, instructions) || !strings.Contains(system, "sandbox_read_file") || !strings.Contains(system, `"required":["path"]`) {
		t.Errorf("system prompt = %q", system)
		return m, false
	}
	return m, true
}

// toolCall is a tool_call update as agy sends it.
func toolCall(id, name, status string, input map[string]any) map[string]any {
	return map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "name": name, "args": input, "rawInput": input, "status": status}
}

func permission(a *acptest.Agent, call map[string]any) {
	a.Request("jetski-acp-front:2", "session/request_permission", map[string]any{
		"sessionId": "s-1",
		"toolCall":  call,
		"options": []map[string]any{
			{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
			{"optionId": "deny", "name": "Deny", "kind": "reject_once"},
		},
	})
}

func mcpInput(server string) map[string]any {
	return map[string]any{"Arguments": map[string]any{"path": "x"}, "ServerName": server, "ToolName": "sandbox_read_file"}
}

// wait waits for the turn of the run that started.
func wait(t *testing.T, r *run, err error) (agentrt.Outcome, error) {
	t.Helper()
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(r.sess.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return r.sess.Wait(ctx)
}

func kind(err error) agentrt.FailureKind {
	var e *agentrt.Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return ""
}

func TestRoleOtherThanReviewerIsRefused(t *testing.T) {
	for _, role := range []agentrt.Role{agentrt.Engineer, agentrt.Lead, agentrt.Housekeeper} {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			t.Errorf("%s: the program must not start", role)
			return 1
		}, agentrt.StartRequest{Role: role})
		if kind(err) != agentrt.FailAgent {
			t.Errorf("%s: err = %v, want FailAgent", role, err)
		}
		if n := len(r.host.Launched()); n != 0 {
			t.Errorf("%s: %d programs started", role, n)
		}
	}
}

func TestNormalRun(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		want := []string{
			"acp", "--sandbox", "--include-default-customizations=false", "--process-per-session",
			"--disable-telemetry", "--agent", "aitown-reviewer",
		}
		if !slices.Equal(c.Args, want) || c.Spec.MCP != agentrt.MCPHTTP || len(c.Spec.Files) != 0 {
			t.Errorf("args = %q, mcp = %q, files = %v", c.Args, c.Spec.MCP, c.Spec.Files)
		}
		first, ok := open(t, a, c, "gemini-4-carbon-low")
		if !ok {
			return 1
		}
		// The instructions went to the system channel, so the prompt is the task alone.
		if sid, text := promptText(t, first); sid != "s-1" || text != task {
			t.Errorf("first prompt = %q (session %q)", text, sid)
			return 1
		}
		a.Update("s-1", toolCall("c1", "call_mcp_tool", "in_progress", mcpInput("sandbox")))
		permission(a, toolCall("c1", "call_mcp_tool", "pending", mcpInput("sandbox")))
		ans, ok := a.Next()
		if !ok || !acptest.IsResponse(ans, "jetski-acp-front:2") || !strings.Contains(string(ans.Result), `"optionId":"allow"`) {
			t.Errorf("sandbox permission answer = %+v (ok=%v)", ans, ok)
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "name": "call_mcp_tool", "status": "completed", "rawInput": mcpInput("sandbox"), "rawOutput": "body"})
		a.Update("s-1", toolCall("c2", "list_resources", "in_progress", map[string]any{"ServerName": "sandbox"}))
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": `{"delivered":true}`}})
		a.Reply(first.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 50, "outputTokens": 7, "cachedReadTokens": 30, "cachedWriteTokens": 0, "thoughtTokens": 2, "totalTokens": 89}})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{Model: "gemini-4-carbon-low"})
	out, err := wait(t, r, err)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if want := (agentrt.Usage{Input: 80, CachedInput: 30, Output: 9, Known: true}); out.Usage != want {
		t.Errorf("usage = %+v, want %+v", out.Usage, want)
	}
	if out.Text != `{"delivered":true}` || out.Canceled || out.Model != "gemini-4-carbon-low" {
		t.Errorf("outcome = %+v", out)
	}
}

// A tool of agy itself ends the run, although agy did not ask for it: agy 1.6.7 reads files without asking.
func TestOwnToolEndsTheRun(t *testing.T) {
	for name, call := range map[string]map[string]any{
		"file read":      toolCall("c1", "read_file", "in_progress", map[string]any{"Path": "/home/agent/canary"}),
		"terminal":       toolCall("c1", "run_command", "pending", map[string]any{"CommandLine": "id"}),
		"tasks":          toolCall("c1", "manage_task", "pending", map[string]any{"Action": "list"}),
		"another server": toolCall("c1", "call_mcp_tool", "pending", mcpInput("other")),
		"no input":       toolCall("c1", "call_mcp_tool", "pending", nil),
		"no name":        {"sessionUpdate": "tool_call", "toolCallId": "c1", "title": "Something"},
		"in an update":   {"sessionUpdate": "tool_call_update", "toolCallId": "c1", "name": "read_file", "status": "completed", "rawOutput": "SECRET"},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
				first, ok := open(t, a, c, "")
				if !ok {
					return 1
				}
				a.Update("s-1", call)
				a.Update("s-1", map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "completed", "rawOutput": "SECRET"})
				a.Reply(first.ID, map[string]any{"stopReason": "end_turn"})
				<-c.Killed
				return 0
			}, agentrt.StartRequest{})
			_, err = wait(t, r, err)
			if kind(err) != agentrt.FailAgent || !strings.Contains(err.Error(), "tool of its own") {
				t.Fatalf("Wait = %v", err)
			}
			select {
			case <-r.host.Launched()[0].Killed:
			case <-time.After(2 * time.Second):
				t.Error("the program was not killed")
			}
			if r.sess.Prompt(t.Context(), "again") == nil {
				t.Error("a session with a violation took another turn")
			}
			for _, ev := range r.rec.all() {
				if strings.Contains(ev.Output, "SECRET") {
					t.Errorf("the result of the tool was kept: %+v", ev)
				}
			}
		})
	}
}

func TestOwnToolPermissionIsRefused(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		first, ok := open(t, a, c, "")
		if !ok {
			return 1
		}
		permission(a, toolCall("c2", "run_command", "pending", map[string]any{"CommandLine": "id"}))
		ans, ok := a.Next()
		if !ok || !strings.Contains(string(ans.Result), `"optionId":"deny"`) {
			t.Errorf("own-tool permission answer = %+v (ok=%v)", ans, ok)
			return 1
		}
		a.Reply(first.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 1}})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if _, err := wait(t, r, err); err != nil {
		t.Fatalf("Wait: %v", err)
	}
}

// The prompt waits for tools/list: a session without the sandbox tools never starts a turn.
func TestNoSandboxToolsNoPrompt(t *testing.T) {
	rec := make(chan string, 1)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	host := &agentrttest.Host{Script: func(c *agentrttest.CLI) int {
		a := acptest.New(c)
		m, ok := newSession(t, a)
		if !ok {
			return 1
		}
		a.Reply(m.ID, map[string]any{"sessionId": "s-1"})
		next, _ := a.Next()
		rec <- next.Method
		return 0
	}}
	_, err := agy.New().Start(ctx, agentrt.StartRequest{RunID: "r", Role: agentrt.Reviewer, Instructions: instructions, Prompt: task,
		Host: host, Tools: tools{}, MCP: agentrt.NewMCPHandler(tools{}), Emit: func(agentrt.Event) {}})
	if err == nil {
		t.Fatal("started without the sandbox tools")
	}
	if method := <-rec; method != "" {
		t.Errorf("sent %q without the sandbox tools", method)
	}
}

// The error shapes of agy 1.6.7.
func TestFailures(t *testing.T) {
	t.Run("no login", func(t *testing.T) {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			m, ok := newSession(t, a)
			if !ok {
				return 1
			}
			a.ReplyError(m.ID, -32000, "Authentication required", nil)
			<-c.Killed
			return 0
		}, agentrt.StartRequest{})
		if kind(err) != agentrt.FailLogin || r.sess != nil {
			t.Fatalf("Start = %v", err)
		}
	})
	t.Run("unknown model", func(t *testing.T) {
		_, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			m, ok := newSession(t, a)
			if !ok {
				return 1
			}
			c.MCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			a.Reply(m.ID, map[string]any{"sessionId": "s-1"})
			sm, _ := a.Next()
			a.ReplyError(sm.ID, -32602, "Unknown model ID: none", nil)
			<-c.Killed
			return 0
		}, agentrt.StartRequest{Model: "none"})
		if kind(err) != agentrt.FailProvider {
			t.Fatalf("Start = %v", err)
		}
	})
	// A turn that agy could not run ends normally, with a warning as its answer and no usage.
	for text, want := range map[string]agentrt.FailureKind{
		"⚠ failed to construct executor":    agentrt.FailAgent,
		"⚠ quota exceeded for this account": agentrt.FailQuota,
	} {
		t.Run(text, func(t *testing.T) {
			r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
				first, ok := open(t, a, c, "")
				if !ok {
					return 1
				}
				a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": text}})
				a.Reply(first.ID, map[string]any{"stopReason": "end_turn"})
				<-c.Killed
				return 0
			}, agentrt.StartRequest{})
			if _, err := wait(t, r, err); kind(err) != want {
				t.Fatalf("Wait = %v, want %v", err, want)
			}
		})
	}
}

func TestCancelAndNoSteering(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		first, ok := open(t, a, c, "")
		if !ok {
			return 1
		}
		m, ok := a.Next()
		if !ok || m.Method != "session/cancel" {
			t.Errorf("expected session/cancel, got %+v", m)
			return 1
		}
		a.Reply(first.ID, map[string]any{"stopReason": "cancelled", "usage": map[string]any{"inputTokens": 7, "outputTokens": 3}})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	d, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "hello"})
	if err != nil || d != agentrt.NotDelivered {
		t.Fatalf("Send = %q, %v; want not delivered", d, err)
	}
	if err := r.sess.Cancel(t.Context()); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	out, err := wait(t, r, nil)
	if err != nil || !out.Canceled {
		t.Fatalf("Wait = %+v, %v", out, err)
	}
}
