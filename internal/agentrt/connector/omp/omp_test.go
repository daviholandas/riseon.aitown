package omp_test

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/acp/acptest"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/connector/omp"
)

const (
	instructions = "You are the engineer. Answer with JSON."
	task         = "Fix the failing test."
	wantPrompt   = instructions + "\n\n---\n\nThe task to do now:\n\n" + task
)

// profilePattern is the name omp accepts for a profile.
var profilePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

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
		{Name: "sandbox_run_command", Description: "run a command", InputSchema: json.RawMessage(`{"type":"object"}`)},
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

// start runs one scripted omp through the connector. The request keeps every field it sets.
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
		req.Role = agentrt.Engineer
	}
	if req.Model == "" {
		req.Model = "zai/glm-5.4"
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
	sess, err := omp.New().Start(ctx, req)
	return &run{host: host, rec: rec, sess: sess}, err
}

// open answers initialize and session/new and returns the session/prompt request of the first
// turn. steering tells whether the program advertises the steering extension.
func open(t *testing.T, a *acptest.Agent, steering bool) (acptest.Message, bool) {
	t.Helper()
	m, ok := a.Next()
	if !ok || m.Method != "initialize" {
		t.Errorf("expected initialize, got %+v (ok=%v)", m, ok)
		return m, false
	}
	var init struct {
		ProtocolVersion    int            `json:"protocolVersion"`
		ClientCapabilities map[string]any `json:"clientCapabilities"`
	}
	if json.Unmarshal(m.Params, &init) != nil {
		t.Errorf("initialize params = %s", m.Params)
		return m, false
	}
	fs, _ := init.ClientCapabilities["fs"].(map[string]any)
	if init.ProtocolVersion != 1 ||
		fs["readTextFile"] != false || fs["writeTextFile"] != false ||
		init.ClientCapabilities["terminal"] != false {
		t.Errorf("initialize params = %s", m.Params)
		return m, false
	}
	res := map[string]any{"protocolVersion": 1, "agentCapabilities": map[string]any{"mcpCapabilities": map[string]any{"http": true}}}
	if steering {
		res["_meta"] = map[string]any{"steering": map[string]any{"supported": true}}
	}
	a.Reply(m.ID, res)
	m, ok = a.Next()
	if !ok || m.Method != "session/new" {
		t.Errorf("expected session/new, got %+v (ok=%v)", m, ok)
		return m, false
	}
	var params struct {
		Cwd        string `json:"cwd"`
		MCPServers []struct {
			Name    string           `json:"name"`
			Command string           `json:"command"`
			Args    []string         `json:"args"`
			HTTP    map[string]any   `json:"http"`
			Env     []map[string]any `json:"env"`
		} `json:"mcpServers"`
	}
	if json.Unmarshal(m.Params, &params) != nil || params.Cwd != "/run/agent/work/test" ||
		len(params.MCPServers) != 1 ||
		params.MCPServers[0].Name != "sandbox" ||
		params.MCPServers[0].Command != "/usr/local/bin/agent-host" ||
		!slices.Equal(params.MCPServers[0].Args, []string{"mcp", "/run/agent/mcp/test.sock"}) ||
		params.MCPServers[0].HTTP != nil {
		t.Errorf("session/new params = %s", m.Params)
		return m, false
	}
	a.Reply(m.ID, map[string]any{"sessionId": "s-1"})
	m, ok = a.Next()
	if !ok || m.Method != "session/prompt" {
		t.Errorf("expected session/prompt, got %+v (ok=%v)", m, ok)
		return m, false
	}
	return m, true
}

func promptOf(t *testing.T, m acptest.Message) (sessionID, text string) {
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

func TestNormalRunWithTools(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		wantArgs := []string{"acp", "--no-tools", "--tools=", "--only-mcp=sandbox", "--approval-mode=always-ask", "--model", "zai/glm-5.4", "--untrusted-project", "--profile"}
		if len(c.Args) != len(wantArgs)+1 || !slices.Equal(c.Args[:len(wantArgs)], wantArgs) {
			t.Errorf("args = %q, want %q and a profile", c.Args, wantArgs)
		}
		profile := c.Args[len(wantArgs)]
		if !profilePattern.MatchString(profile) {
			t.Errorf("profile = %q, want the name omp accepts", profile)
		}
		if c.Spec.MCP != agentrt.MCPStdio {
			t.Errorf("mcp = %q, want stdio", c.Spec.MCP)
		}
		if len(c.Spec.Files) != 2 {
			t.Errorf("files = %v, want the settings and the models of the profile", c.Spec.Files)
		}
		if settings := string(c.Spec.Files[".omp/profiles/"+profile+"/agent/config.yml"]); !strings.Contains(settings, "maxRetries: 1") {
			t.Errorf("config.yml = %q, want few retries", settings)
		}
		config := string(c.Spec.Files[".omp/profiles/"+profile+"/agent/models.yml"])
		for _, want := range []string{
			"  zai:\n    baseUrl: http://aitown-agent-omp-gateway:8080/zai/api/anthropic\n",
			"  minimax-code:\n    baseUrl: http://aitown-agent-omp-gateway:8080/minimax/anthropic\n",
			"  kilo:\n    baseUrl: http://aitown-agent-omp-gateway:8080/kilocode\n    api: openai-completions\n",
			"api: anthropic-messages",
			"apiKey: gateway-managed",
		} {
			if !strings.Contains(config, want) {
				t.Errorf("models.yml misses %q:\n%s", want, config)
			}
		}
		listed := c.MCP(`{"jsonrpc":"2.0","id":9,"method":"tools/list"}`)
		if !strings.Contains(string(listed), "sandbox_read_file") {
			t.Errorf("tools/list = %s", listed)
		}
		start, ok := open(t, a, true)
		if !ok {
			return 1
		}
		sid, text := promptOf(t, start)
		if sid != "s-1" || text != wantPrompt {
			t.Errorf("first prompt = %q (session %q)", text, sid)
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "Reading the file."}})
		a.Update("s-1", map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "c1",
			"name":          "mcp__sandbox_read_file",
			"rawInput":      map[string]any{"path": "README.md"},
		})
		// A permission request that names no tool: the connector looks it up by id.
		a.Request("p1", "session/request_permission", map[string]any{
			"sessionId": "s-1",
			"toolCall":  map[string]any{"toolCallId": "c1"},
			"options": []map[string]any{
				{"optionId": "a1", "name": "Allow", "kind": "allow_once"},
				{"optionId": "r1", "name": "Reject", "kind": "reject_once"},
			},
		})
		ans, ok := a.Next()
		if !ok || !acptest.IsResponse(ans, "p1") || !strings.Contains(string(ans.Result), `"optionId":"a1"`) {
			t.Errorf("sandbox permission answer = %+v (ok=%v)", ans, ok)
			return 1
		}
		// A tool of the CLI itself is refused.
		a.Request("p2", "session/request_permission", map[string]any{
			"sessionId": "s-1",
			"toolCall":  map[string]any{"toolCallId": "c2", "name": "bash", "title": "Run bash"},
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
		a.Update("s-1", map[string]any{"sessionUpdate": "tool_call_update", "toolCallId": "c1", "status": "in_progress"})
		a.Update("s-1", map[string]any{
			"sessionUpdate": "tool_call_update",
			"toolCallId":    "c1",
			"status":        "completed",
			"rawOutput":     []map[string]any{{"type": "text", "text": "file body"}},
		})
		a.Update("s-1", map[string]any{
			"sessionUpdate": "usage_update", "used": 165, "size": 200000,
		})
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": `{"delivered":true}`}})
		a.Reply(start.ID, map[string]any{"stopReason": "end_turn", "usage": map[string]any{"inputTokens": 120, "outputTokens": 30, "cachedReadTokens": 10, "cachedWriteTokens": 5}})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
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
	if out.Text != `Reading the file.{"delivered":true}` {
		t.Errorf("text = %q", out.Text)
	}
	if out.Canceled || out.Provider != "zai" || out.Model != "glm-5.4" {
		t.Errorf("outcome = %+v", out)
	}
	if want := (agentrt.Usage{Input: 135, CachedInput: 15, Output: 30, Known: true}); out.Usage != want {
		t.Errorf("usage = %+v, want %+v", out.Usage, want)
	}

	events := r.rec.all()
	kinds := make([]agentrt.EventKind, 0, len(events))
	for _, ev := range events {
		kinds = append(kinds, ev.Kind)
	}
	wantKinds := []agentrt.EventKind{
		agentrt.EventText, agentrt.EventToolCall, agentrt.EventRefused,
		agentrt.EventToolResult, agentrt.EventText, agentrt.EventModel,
	}
	if !slices.Equal(kinds, wantKinds) {
		t.Fatalf("events = %v, want %v (%+v)", kinds, wantKinds, events)
	}
	if events[0].Text != "Reading the file." {
		t.Errorf("text event = %+v", events[0])
	}
	if ev := events[1]; ev.CallID != "c1" || ev.Tool != "mcp__sandbox_read_file" || ev.Input != `{"path":"README.md"}` {
		t.Errorf("tool_call event = %+v", ev)
	}
	if ev := events[2]; ev.Tool != "bash" || !strings.Contains(ev.Text, "refused") {
		t.Errorf("refused event = %+v", ev)
	}
	if ev := events[3]; ev.CallID != "c1" || ev.Output != `[{"text":"file body","type":"text"}]` || ev.IsError {
		t.Errorf("tool_result event = %+v", ev)
	}
	if ev := events[5]; ev.Provider != "zai" || ev.Model != "glm-5.4" || ev.Usage != (agentrt.Usage{Input: 135, CachedInput: 15, Output: 30, Known: true}) {
		t.Errorf("model event = %+v", ev)
	}

	r.sess.Close()
	r.sess.Close()
	select {
	case <-r.host.Launched()[0].Killed:
	default:
		t.Errorf("the process was not killed")
	}
}

func TestModelResolution(t *testing.T) {
	for _, tt := range []struct {
		model string
		want  string
	}{
		{"zai/glm-5.4", "zai/glm-5.4"},
		{"minimax/MiniMax-M4", "minimax-code/MiniMax-M4"},
		{"kilo/xiaomi/mimo-v2.6-pro", "kilo/xiaomi/mimo-v2.6-pro"},
	} {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			if i := slices.Index(c.Args, "--model"); i < 0 || i+1 >= len(c.Args) || c.Args[i+1] != tt.want {
				t.Errorf("%s: args = %q, want --model %s", tt.model, c.Args, tt.want)
			}
			m, ok := open(t, a, false)
			if !ok {
				return 1
			}
			a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
			<-c.Killed
			return 0
		}, agentrt.StartRequest{Model: tt.model})
		if err != nil {
			t.Fatalf("%s: Start: %v", tt.model, err)
		}
		if _, err := r.sess.Wait(t.Context()); err != nil {
			t.Errorf("%s: Wait: %v", tt.model, err)
		}
		r.sess.Close()
	}
}

func TestStartRefusesModelOffTheGateway(t *testing.T) {
	if _, err := omp.New().Start(t.Context(), agentrt.StartRequest{Model: ""}); err == nil {
		t.Errorf("an empty model was accepted")
	}
	for _, model := range []string{"claude/sonnet", "openai/gpt-6.2", "anthropic/claude", "zai/"} {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			t.Errorf("%s: the program must not start", model)
			return 1
		}, agentrt.StartRequest{Model: model})
		var e *agentrt.Error
		if !errors.As(err, &e) || e.Kind != agentrt.FailProvider {
			t.Errorf("%s: err = %v, want FailProvider", model, err)
		}
		if n := len(r.host.Launched()); n != 0 {
			t.Errorf("%s: %d programs started", model, n)
		}
	}
}

func TestQuotaWithResetTime(t *testing.T) {
	reset := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		a.ReplyError(m.ID, -32000, "provider quota exhausted, try again later", map[string]any{"retryAt": reset.Format(time.RFC3339)})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	_, err = r.sess.Wait(t.Context())
	var e *agentrt.Error
	if !errors.As(err, &e) || e.Kind != agentrt.FailQuota {
		t.Fatalf("Wait error = %v, want FailQuota", err)
	}
	if !e.RetryAt.Equal(reset) {
		t.Errorf("RetryAt = %v, want %v", e.RetryAt, reset)
	}
	if strings.Contains(e.Message, "provider quota exhausted") {
		t.Errorf("the message carries the raw answer: %q", e.Message)
	}
	var notice string
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventNotice {
			notice += ev.Text
		}
	}
	if !strings.Contains(notice, "provider quota exhausted") {
		t.Errorf("the notice misses the detail: %q", notice)
	}
}

func TestMessageDuringTurn(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, true)
		if !ok {
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "working"}})
		s, ok := a.Next()
		if !ok || s.Method != "_session/steering" {
			t.Errorf("expected _session/steering, got %+v (ok=%v)", s, ok)
			return 1
		}
		var sp struct {
			SessionID string `json:"sessionId"`
			Prompt    []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"prompt"`
		}
		if json.Unmarshal(s.Params, &sp) != nil || sp.SessionID != "s-1" || len(sp.Prompt) != 1 || sp.Prompt[0].Text != "change of plan" {
			t.Errorf("steering params = %s", s.Params)
			return 1
		}
		a.Reply(s.ID, map[string]any{})
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": " adjusted"}})
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	d, err := r.sess.Send(ctx, agentrt.Message{ID: "m1", From: agentrt.AuthorOwner, Text: "change of plan"})
	if err != nil || d != agentrt.Delivered {
		t.Fatalf("Send = %q, %v; want delivered", d, err)
	}
	out, err := r.sess.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if out.Text != "working adjusted" {
		t.Errorf("text = %q", out.Text)
	}
	delivered := false
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventDelivery && ev.MessageID == "m1" && ev.Delivery == agentrt.Delivered {
			delivered = true
		}
	}
	if !delivered {
		t.Errorf("no delivered event: %+v", r.rec.all())
	}
}

func TestRefusedMessageWithoutSteering(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		<-c.Killed
		_ = m
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	d, err := r.sess.Send(t.Context(), agentrt.Message{ID: "m2", From: agentrt.AuthorLead, Text: "hello"})
	if err != nil || d != agentrt.NotDelivered {
		t.Fatalf("Send = %q, %v; want not delivered", d, err)
	}
	var got *agentrt.Event
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventDelivery {
			ev := ev
			got = &ev
		}
	}
	if got == nil || got.MessageID != "m2" || got.Delivery != agentrt.NotDelivered {
		t.Errorf("delivery event = %+v", got)
	}
}

func TestCancel(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		a.Update("s-1", map[string]any{
			"sessionUpdate": "tool_call",
			"toolCallId":    "c1",
			"name":          "mcp__sandbox_sandbox_run_command",
			"rawInput":      map[string]any{"command": "sleep 120"},
		})
		n, ok := a.Next()
		if !ok || n.Method != "session/cancel" {
			t.Errorf("expected session/cancel, got %+v (ok=%v)", n, ok)
			return 1
		}
		var cp struct {
			SessionID string `json:"sessionId"`
		}
		if json.Unmarshal(n.Params, &cp) != nil || cp.SessionID != "s-1" {
			t.Errorf("cancel params = %s", n.Params)
			return 1
		}
		a.Reply(m.ID, map[string]any{"stopReason": "cancelled"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := r.sess.Cancel(ctx); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	out, err := r.sess.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if !out.Canceled {
		t.Errorf("outcome = %+v, want canceled", out)
	}
}

func TestSecondPromptAfterFirstTurn(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		first, ok := open(t, a, false)
		if !ok {
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "earlier", "content": map[string]any{"type": "text", "text": "draft"}})
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "final", "content": map[string]any{"type": "text", "text": "o"}})
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "messageId": "final", "content": map[string]any{"type": "text", "text": "ne"}})
		a.Reply(first.ID, map[string]any{"stopReason": "end_turn"})
		second, ok := a.Next()
		if !ok || second.Method != "session/prompt" {
			t.Errorf("expected the second session/prompt, got %+v (ok=%v)", second, ok)
			return 1
		}
		sid, text := promptOf(t, second)
		if sid != "s-1" || text != "again" {
			t.Errorf("second prompt = %q (session %q)", text, sid)
			return 1
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "two"}})
		a.Reply(second.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := r.sess.Prompt(ctx, "too early"); err == nil {
		t.Errorf("a second prompt during a turn was accepted")
	}
	first, err := r.sess.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if first.Text != "one" {
		t.Errorf("first text = %q", first.Text)
	}
	if err := r.sess.Prompt(ctx, "again"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	second, err := r.sess.Wait(ctx)
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if second.Text != "two" {
		t.Errorf("second text = %q", second.Text)
	}
}

func TestProcessDies(t *testing.T) {
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		_ = m
		return 3
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	_, err = r.sess.Wait(t.Context())
	var e *agentrt.Error
	if !errors.As(err, &e) || e.Kind != agentrt.FailAgent {
		t.Fatalf("Wait error = %v, want FailAgent", err)
	}
	if !strings.Contains(e.Message, "exit code 3") {
		t.Errorf("message = %q", e.Message)
	}
}

func TestGarbageHugeAndUnknownMessages(t *testing.T) {
	huge := `"` + strings.Repeat("x", 5<<20) + `"`
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
		if !ok {
			return 1
		}
		a.Line(`[]`)
		a.Line(`123`)
		a.Line(`"just a string"`)
		a.Line(`{"garbage":true}`)
		a.Line(`null`)
		a.Line(huge)
		a.Notify("weird/notification", map[string]any{"x": 1})
		a.Update("s-1", map[string]any{"sessionUpdate": "weird_update", "x": 1})
		a.Request("u1", "weird/request", map[string]any{})
		ans, ok := a.Next()
		if !ok || !acptest.IsResponse(ans, "u1") {
			t.Errorf("expected an error for the unknown request, got %+v (ok=%v)", ans, ok)
			return 1
		}
		if !strings.Contains(string(ans.Error), "-32601") {
			t.Errorf("answer to an unknown request = %s", ans.Error)
		}
		a.Update("s-1", map[string]any{"sessionUpdate": "agent_message_chunk", "content": map[string]any{"type": "text", "text": "done"}})
		a.Reply(m.ID, map[string]any{"stopReason": "end_turn"})
		<-c.Killed
		return 0
	}, agentrt.StartRequest{})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer r.sess.Close()
	out, err := r.sess.Wait(t.Context())
	if err != nil {
		t.Fatalf("Wait: %v", err)
	}
	if out.Text != "done" {
		t.Errorf("text = %q", out.Text)
	}
	notice := false
	for _, ev := range r.rec.all() {
		if ev.Kind == agentrt.EventNotice && strings.Contains(ev.Text, "oversized") {
			notice = true
		}
		if ev.Kind == agentrt.EventText && ev.Text != "done" {
			t.Errorf("unexpected text event: %+v", ev)
		}
	}
	if !notice {
		t.Errorf("no notice for the oversized line: %+v", r.rec.all())
	}
}

func TestCloseLeavesNoGoroutine(t *testing.T) {
	base := runtime.NumGoroutine()
	r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
		m, ok := open(t, a, false)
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
		t.Fatalf("Wait: %v", err)
	}
	r.sess.Close()
	r.sess.Close()
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > base && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if n := runtime.NumGoroutine(); n > base {
		t.Errorf("goroutines after Close = %d, before = %d", n, base)
	}
}

func TestProfileIsPerRunAndAcceptedByOmp(t *testing.T) {
	var profiles []string
	for _, runID := range []string{"run-1", "Run-1", "run 1/2", "run-1-2", strings.Repeat("long-id-", 20), "."} {
		r, err := start(t, func(a *acptest.Agent, c *agentrttest.CLI) int {
			open(t, a, false)
			return 1
		}, agentrt.StartRequest{RunID: runID})
		if err != nil {
			t.Fatalf("%q: Start: %v", runID, err)
		}
		r.sess.Close()
		args := r.host.Launched()[0].Args
		profile := args[len(args)-1]
		if !profilePattern.MatchString(profile) {
			t.Errorf("%q: profile = %q, want the name omp accepts", runID, profile)
		}
		if profile == "default" || strings.HasSuffix(profile, ".") || len(profile) > 64 {
			t.Errorf("%q: profile = %q", runID, profile)
		}
		profiles = append(profiles, profile)
	}
	seen := map[string]string{}
	for i, runID := range []string{"run-1", "Run-1", "run 1/2", "run-1-2", strings.Repeat("long-id-", 20), "."} {
		if prev, ok := seen[profiles[i]]; ok {
			t.Errorf("run ids %q and %q share the profile %q", prev, runID, profiles[i])
		}
		seen[profiles[i]] = runID
	}
}
