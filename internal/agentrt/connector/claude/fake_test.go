package claude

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

// The lines below are the shapes Claude Code 2.1.358 printed against a fake provider.

// input is one line the connector wrote.
type input struct {
	Type      string `json:"type"`
	UUID      string `json:"uuid"`
	Priority  string `json:"priority"`
	RequestID string `json:"request_id"`
	Origin    struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	Message struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"message"`
	Request struct {
		Subtype      string `json:"subtype"`
		CancelQueued bool   `json:"cancel_queued"`
	} `json:"request"`
	Response struct {
		Subtype   string `json:"subtype"`
		RequestID string `json:"request_id"`
	} `json:"response"`
}

func (in input) text() string {
	if len(in.Message.Content) == 0 {
		return ""
	}
	return in.Message.Content[0].Text
}

// fake is the program side of one scripted run.
type fake struct {
	*agentrttest.CLI
	t *testing.T
}

func (f fake) read() input {
	f.t.Helper()
	var in input
	select {
	case line, open := <-f.Stdin:
		if !open {
			return in
		}
		if err := json.Unmarshal(line, &in); err != nil {
			f.t.Errorf("connector wrote %q: %v", line, err)
		}
	case <-time.After(5 * time.Second):
		f.t.Error("the connector wrote nothing")
	}
	return in
}

func (f fake) lifecycle(uuid, state string) {
	f.PrintJSON(map[string]any{"type": "command_lifecycle", "command_uuid": uuid, "state": state})
}

func (f fake) init(tools ...string) {
	if tools == nil {
		tools = []string{"mcp__sandbox__sandbox_run_command"}
	}
	f.PrintJSON(map[string]any{"type": "system", "subtype": "init", "model": "test-model", "tools": tools,
		"mcp_servers": []any{map[string]any{"name": "sandbox", "status": "connected"}}})
}

// open reads the prompt and accepts it, as the CLI does at the start of a turn.
func (f fake) open() input {
	prompt := f.read()
	f.lifecycle(prompt.UUID, "queued")
	f.lifecycle(prompt.UUID, "started")
	f.init()
	f.replay(prompt)
	return prompt
}

func (f fake) replay(in input) {
	f.PrintJSON(map[string]any{"type": "user", "uuid": in.UUID, "isReplay": true,
		"message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": in.text()}}}})
}

// modelCall is the stream of one model call with its blocks. The assistant events carry the placeholder length.
func (f fake) modelCall(output int, blocks ...map[string]any) {
	start := map[string]any{"input_tokens": 10, "cache_read_input_tokens": 100, "cache_creation_input_tokens": 5, "output_tokens": 1}
	f.PrintJSON(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_start",
		"message": map[string]any{"id": "msg_1", "model": "test-model", "usage": start}}})
	for _, block := range blocks {
		f.PrintJSON(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg_1", "model": "test-model", "content": []any{block}, "usage": start}})
	}
	f.PrintJSON(map[string]any{"type": "stream_event", "event": map[string]any{"type": "message_delta", "usage": map[string]any{"output_tokens": output}}})
}

func text(value string) map[string]any { return map[string]any{"type": "text", "text": value} }

func toolUse(id, name string) map[string]any {
	return map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{"command": "ls"}}
}

func (f fake) toolResult(id, output string, failed bool) {
	f.PrintJSON(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": id, "is_error": failed, "content": []any{text(output)}}}}})
}

func (f fake) success(answer string, inputs ...string) {
	f.PrintJSON(map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": answer, "api_error_status": nil,
		"terminal_reason": "completed", "user_message_uuids": inputs,
		"usage": map[string]any{"input_tokens": 20, "cache_creation_input_tokens": 10, "cache_read_input_tokens": 200, "output_tokens": 20}})
}

func (f fake) apiError(status any, kind, apiError, answer string) {
	f.PrintJSON(map[string]any{"type": "result", "subtype": "success", "is_error": true, "result": answer,
		"api_error_status": status, "api_error_type": kind, "api_error": apiError, "terminal_reason": "api_error"})
}

func (f fake) retry(attempt int, delayMS float64, status int, kind string) {
	f.PrintJSON(map[string]any{"type": "system", "subtype": "api_retry", "attempt": attempt, "max_retries": 10,
		"retry_delay_ms": delayMS, "error_status": status, "error": kind})
}

// stay keeps the process alive until the connector kills it.
func (f fake) stay() int {
	<-f.Killed
	return 137
}

type tools struct {
	mu        sync.Mutex
	cancelled int
}

func (*tools) List() []agentrt.Tool { return nil }
func (*tools) Call(context.Context, string, string, json.RawMessage) agentrt.ToolResult {
	return agentrt.ToolResult{}
}
func (*tools) Cancel(string) {}
func (t *tools) CancelAll() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cancelled++
}
func (t *tools) cancels() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cancelled
}

type events struct {
	mu   sync.Mutex
	list []agentrt.Event
}

func (e *events) add(event agentrt.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, event)
}

func (e *events) all() []agentrt.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.list)
}

func (e *events) of(kind agentrt.EventKind) []agentrt.Event {
	return slices.DeleteFunc(e.all(), func(event agentrt.Event) bool { return event.Kind != kind })
}

// summary is the events as short strings, to compare their order.
func (e *events) summary() []string {
	var out []string
	for _, event := range e.all() {
		out = append(out, strings.TrimSpace(strings.Join([]string{string(event.Kind), event.Tool, event.CallID, string(event.Delivery)}, " ")))
	}
	return out
}

type run struct {
	host    *agentrttest.Host
	tools   *tools
	events  *events
	session agentrt.Session
}

func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

// try starts the connector on a scripted CLI and returns the error of Start.
func try(t *testing.T, prompt string, script func(fake) int) (*run, error) {
	t.Helper()
	r := &run{tools: &tools{}, events: &events{}}
	r.host = &agentrttest.Host{Script: func(cli *agentrttest.CLI) int { return script(fake{cli, t}) }}
	var err error
	r.session, err = New().Start(ctx(t), agentrt.StartRequest{
		RunID: "run-1", Role: agentrt.Engineer, Model: "test-model", Instructions: "Rules of the role.", Prompt: prompt,
		Host: r.host, Tools: r.tools, Emit: r.events.add,
		MCP: func(context.Context, json.RawMessage) json.RawMessage { return json.RawMessage(`{"ok":true}`) },
	})
	if r.session != nil {
		t.Cleanup(r.session.Close)
	}
	return r, err
}

func start(t *testing.T, script func(fake) int) *run {
	t.Helper()
	r, err := try(t, "do the task", script)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	return r
}

func (r *run) wait(t *testing.T) (agentrt.Outcome, error) {
	t.Helper()
	return r.session.Wait(ctx(t))
}

// newSilentHost runs a CLI that reads and never answers.
func newSilentHost() *agentrttest.Host {
	return &agentrttest.Host{Script: func(cli *agentrttest.CLI) int {
		<-cli.Killed
		return 137
	}}
}
