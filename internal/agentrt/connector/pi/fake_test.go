package pi

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/daviholandas/riseon.aitown/internal/agentrt"
	"github.com/daviholandas/riseon.aitown/internal/agentrt/agentrttest"
)

// command is one line the connector wrote to the fake pi.
type command struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Message  string `json:"message"`
	Provider string `json:"provider"`
	ModelID  string `json:"modelId"`
}

// fake is the program side of a scripted pi.
type fake struct {
	t *testing.T
	c *agentrttest.CLI
}

// next is the next command, which must be of the wanted type. It returns false when the process was killed.
func (f fake) next(kind string) (command, bool) {
	f.t.Helper()
	select {
	case line, open := <-f.c.Stdin:
		var got command
		if !open {
			f.t.Errorf("the process was killed before %s", kind)
			return got, false
		}
		if err := json.Unmarshal(line, &got); err != nil || got.Type != kind {
			f.t.Errorf("command = %s, want %s", line, kind)
			return got, false
		}
		return got, true
	case <-time.After(5 * time.Second):
		f.t.Errorf("no %s command", kind)
		return command{}, false
	}
}

func (f fake) answer(c command, data any) {
	f.c.PrintJSON(map[string]any{"type": "response", "id": c.ID, "command": c.Type, "success": true, "data": data})
}

func (f fake) refuse(c command, reason string) {
	f.c.PrintJSON(map[string]any{"type": "response", "id": c.ID, "command": c.Type, "success": false, "error": reason})
}

func (f fake) event(kind string, fields map[string]any) {
	line := map[string]any{"type": kind}
	for name, value := range fields {
		line[name] = value
	}
	f.c.PrintJSON(line)
}

// ready is what pi does before any command: it loads the guard and asks the sandbox server for its tools.
func (f fake) ready() {
	f.event("extension_ui_request", map[string]any{"id": "u1", "method": "setStatus", "statusKey": "aitown-guard", "statusText": "on"})
	f.c.MCP(`{"jsonrpc":"2.0","id":0,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`)
	f.c.MCP(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
}

// open does the start of a run and returns the prompt command, already accepted.
func (f fake) open() (command, bool) {
	f.t.Helper()
	f.ready()
	set, ok := f.next("set_model")
	if !ok {
		return set, false
	}
	f.answer(set, map[string]any{"provider": set.Provider, "id": set.ModelID})
	prompt, ok := f.next("prompt")
	if !ok {
		return prompt, false
	}
	f.answer(prompt, map[string]any{"disposition": "started"})
	return prompt, true
}

// say is the end of one answer of the model.
func (f fake) say(stop, text string, usage map[string]any) {
	f.event("message_end", map[string]any{"message": map[string]any{
		"role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}, "stopReason": stop, "usage": usage,
	}})
}

func (f fake) fail(errorMessage string) {
	f.event("message_end", map[string]any{"message": map[string]any{
		"role": "assistant", "content": []any{}, "stopReason": "error", "errorMessage": errorMessage,
		"usage": map[string]any{"input": 0, "output": 0},
	}})
}

func (f fake) user(text string) {
	f.event("message_end", map[string]any{"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": text}}}})
}

func (f fake) settle() { f.event("agent_settled", map[string]any{"aborted": false}) }

func (f fake) wait() int {
	<-f.c.Killed
	return 0
}

type tools struct {
	mu       sync.Mutex
	canceled int
}

func (*tools) List() []agentrt.Tool {
	return []agentrt.Tool{
		{Name: "sandbox_read_file", Description: "read a file", InputSchema: json.RawMessage(`{"type":"object"}`)},
		{Name: "sandbox_run_command", Description: "run a command", InputSchema: json.RawMessage(`{"type":"object"}`)},
	}
}

func (*tools) Call(context.Context, string, string, json.RawMessage) agentrt.ToolResult {
	return agentrt.ToolResult{Text: "ok"}
}
func (*tools) Cancel(string) {}
func (t *tools) CancelAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.canceled++
}

func (t *tools) count() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.canceled
}

type run struct {
	t     *testing.T
	host  *agentrttest.Host
	sess  agentrt.Session
	tools *tools

	mu     sync.Mutex
	events []agentrt.Event
}

func (r *run) all() []agentrt.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.events)
}

func (r *run) of(kind agentrt.EventKind) []agentrt.Event {
	return slices.DeleteFunc(r.all(), func(e agentrt.Event) bool { return e.Kind != kind })
}

// text is everything the events say, to look for what must be there or must not.
func (r *run) text() string {
	var b strings.Builder
	for _, e := range r.all() {
		b.WriteString(string(e.Kind) + " " + e.Text + "\n")
	}
	return b.String()
}

func start(t *testing.T, model string, script func(fake) int) (*run, error) {
	t.Helper()
	r := &run{t: t, tools: &tools{}}
	r.host = &agentrttest.Host{Script: func(c *agentrttest.CLI) int { return script(fake{t, c}) }}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	session, err := New().Start(ctx, agentrt.StartRequest{
		RunID: "run-1", Role: agentrt.Engineer, Model: model, Instructions: "You are the engineer.", Prompt: "Fix the test.",
		Host: r.host, Tools: r.tools, MCP: agentrt.NewMCPHandler(r.tools),
		Emit: func(e agentrt.Event) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.events = append(r.events, e)
		},
	})
	if session != nil {
		r.sess = session
		t.Cleanup(session.Close)
	}
	return r, err
}

func mustStart(t *testing.T, script func(fake) int) *run {
	t.Helper()
	r, err := start(t, "zai/glm-5.4", script)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return r
}

func (r *run) wait() (agentrt.Outcome, error) {
	ctx, cancel := context.WithTimeout(r.t.Context(), 10*time.Second)
	defer cancel()
	return r.sess.Wait(ctx)
}
